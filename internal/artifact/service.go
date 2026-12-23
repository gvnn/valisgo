// Package artifact stores, caches, and serves package files. Protocol handlers
// decide what a file is called and whether a request is valid; everything that
// touches blob storage or file records goes through Service.
package artifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/registry"
	"valisgo/internal/storage"

	"golang.org/x/sync/singleflight"
)

// ErrExists is returned when publishing would replace an existing file.
var ErrExists = errors.New("file already exists")

// File identifies a package file and where it is stored.
type File struct {
	RepositoryID uint
	PackageID    uint
	Version      string
	Filename     string
	BlobKey      string

	// UniqueInRepository must be set when BlobKey does not include the package,
	// so that the same filename in another package counts as the same file.
	UniqueInRepository bool
}

type Service struct {
	packages   domain.PackageStore
	files      domain.PackageFileStore
	storage    storage.Storage
	cache      *proxy.CacheService
	downloadSF singleflight.Group
}

// NewService creates a Service. cache may be nil for protocols that do not
// support proxy repositories; FetchAndServe must not be called in that case.
func NewService(packages domain.PackageStore, files domain.PackageFileStore, storage storage.Storage, cache *proxy.CacheService) *Service {
	return &Service{
		packages: packages,
		files:    files,
		storage:  storage,
		cache:    cache,
	}
}

// EnsurePackage returns the package with the given normalized name, creating it
// if needed.
func (s *Service) EnsurePackage(repoID uint, name, normalizedName string) (*domain.Package, error) {
	pkg, err := s.packages.GetByNormalizedNameAndRepository(normalizedName, repoID)
	if err != nil {
		return nil, fmt.Errorf("failed to look up package: %w", err)
	}
	if pkg != nil {
		return pkg, nil
	}

	newPkg := &domain.Package{
		Name:           name,
		NormalizedName: normalizedName,
		RepositoryID:   repoID,
	}
	createErr := s.packages.Create(newPkg)
	if createErr == nil {
		return newPkg, nil
	}

	// Another request may have created it in the meantime.
	existing, err := s.packages.GetByNormalizedNameAndRepository(normalizedName, repoID)
	if err == nil && existing != nil {
		return existing, nil
	}
	return nil, fmt.Errorf("failed to create package: %w", createErr)
}

// Find returns the stored record for f, or nil if there is none. PackageID is
// not needed when UniqueInRepository is set.
func (s *Service) Find(f File) (*domain.PackageFile, error) {
	if f.UniqueInRepository {
		return s.files.GetByFilenameAndRepository(f.Filename, f.RepositoryID)
	}
	return s.files.GetByFilenameAndPackage(f.Filename, f.PackageID)
}

// HasLocalPackage reports whether a non-proxy member of a virtual repository has
// published files for a package. A package without files does not count: failed
// publishes leave one behind, and it must not hide a public package.
func (s *Service) HasLocalPackage(repo *domain.Repository, normalizedName string) (bool, error) {
	for _, member := range repo.VirtualMembers {
		if member.MemberRepo.Type == domain.RepositoryTypeProxy {
			continue
		}
		pkg, err := s.packages.GetByNormalizedNameAndRepository(normalizedName, member.MemberRepo.ID)
		if err != nil {
			return false, fmt.Errorf("failed to look up local package: %w", err)
		}
		if pkg == nil {
			continue
		}
		files, err := s.files.ListByPackage(pkg.ID)
		if err != nil {
			return false, fmt.Errorf("failed to list local package files: %w", err)
		}
		if len(files) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// MembersFor returns the members of a virtual repository that may answer
// requests for a package. If the package is published locally, proxies are left
// out whatever their priority, so that a public package of the same name cannot
// replace it and its name is not sent upstream. Callers must not fall back to
// all members, or respond with 404, when this fails.
func (s *Service) MembersFor(repo *domain.Repository, normalizedName string) ([]domain.VirtualRepoMember, error) {
	local, err := s.HasLocalPackage(repo, normalizedName)
	if err != nil {
		return nil, err
	}
	if !local {
		return repo.VirtualMembers, nil
	}
	var members []domain.VirtualRepoMember
	for _, member := range repo.VirtualMembers {
		if member.MemberRepo.Type != domain.RepositoryTypeProxy {
			members = append(members, member)
		}
	}
	return members, nil
}

// Publish stores a new file. It returns ErrExists, without touching storage, if
// the file has already been published.
func (s *Service) Publish(ctx context.Context, f File, r io.Reader) error {
	existing, err := s.Find(f)
	if err != nil {
		return fmt.Errorf("failed to look up file: %w", err)
	}
	if existing != nil {
		return ErrExists
	}
	return s.save(ctx, f, r)
}

func (s *Service) save(ctx context.Context, f File, r io.Reader) error {
	hasher := sha256.New()
	counter := &countingReader{r: io.TeeReader(r, hasher)}

	if err := s.storage.Put(ctx, f.BlobKey, counter); err != nil {
		return fmt.Errorf("failed to store file: %w", err)
	}

	// If this fails, keep the blob: a concurrent upload of the same file may
	// already have published this key, and an unused blob is safer than a
	// missing one.
	if err := s.files.Create(&domain.PackageFile{
		PackageID: f.PackageID,
		Version:   f.Version,
		Filename:  f.Filename,
		Hash:      fmt.Sprintf("%x", hasher.Sum(nil)),
		Size:      counter.n,
		BlobKey:   f.BlobKey,
	}); err != nil {
		return fmt.Errorf("failed to save file metadata: %w", err)
	}
	return nil
}

// Serve writes a stored file to the response. headers are only set once the
// file has been opened successfully.
func (s *Service) Serve(w http.ResponseWriter, req *http.Request, file *domain.PackageFile, headers map[string]string) {
	reader, err := s.storage.Get(req.Context(), file.BlobKey)
	if err != nil {
		slog.Error("Failed to read file from storage", "error", err, "blobKey", file.BlobKey)
		http.Error(w, "failed to read file from storage", http.StatusInternalServerError)
		return
	}
	defer reader.Close()

	for k, v := range headers {
		w.Header().Set(k, v)
	}
	io.Copy(w, reader)
}

// FetchAndServe streams a file from upstream to the client while caching it.
// Concurrent requests for the same file share one download; the others are
// served from storage, with headers, once it completes.
func (s *Service) FetchAndServe(w http.ResponseWriter, req *http.Request, f File, upstreamURL string, headers map[string]string) {
	tw := &trackedWriter{ResponseWriter: w}

	_, err, _ := s.downloadSF.Do(f.BlobKey, func() (interface{}, error) {
		if existing, err := s.Find(f); err == nil && existing != nil {
			return nil, nil // Already downloaded by another request
		}
		// The upstream length can be unknown, so save counts the bytes itself.
		return nil, s.cache.StreamAndSave(req.Context(), tw, upstreamURL, func(r io.Reader, _ int64) error {
			return s.save(req.Context(), f, r)
		})
	})
	if err != nil {
		slog.Error("Error during proxy download", "error", err, "filename", f.Filename, "upstreamURL", upstreamURL)
		registry.WriteProxyDownloadError(w, tw.written, err)
		return
	}
	if tw.written {
		return
	}

	file, err := s.Find(f)
	if registry.HandleInternalError(w, err) {
		return
	}
	if file == nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	s.Serve(w, req, file, headers)
}

type trackedWriter struct {
	http.ResponseWriter
	written bool
}

func (tw *trackedWriter) Write(b []byte) (int, error) {
	tw.written = true
	return tw.ResponseWriter.Write(b)
}

func (tw *trackedWriter) WriteHeader(statusCode int) {
	tw.written = true
	tw.ResponseWriter.WriteHeader(statusCode)
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
