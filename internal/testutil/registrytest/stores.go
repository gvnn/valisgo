package registrytest

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/storage"

	"gocloud.dev/blob"
)

var errDuplicateKey = errors.New("duplicate key value violates unique constraint")

// PackageStore keeps packages in memory and enforces the unique index of the
// real table. Methods that it does not implement panic. Set GetErr only while no
// request is running.
type PackageStore struct {
	domain.PackageStore
	GetErr error // returned by GetByNormalizedNameAndRepository if set

	mu   sync.Mutex
	pkgs []*domain.Package
}

// All returns every package in the order of creation.
func (s *PackageStore) All() []*domain.Package {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pkgs)
}

func (s *PackageStore) find(match func(*domain.Package) bool) *domain.Package {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.pkgs, match); i >= 0 {
		return s.pkgs[i]
	}
	return nil
}

func (s *PackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	if s.GetErr != nil {
		return nil, s.GetErr
	}
	return s.find(func(p *domain.Package) bool { return p.NormalizedName == name && p.RepositoryID == repoID }), nil
}

func (s *PackageStore) Create(pkg *domain.Package) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.pkgs, func(p *domain.Package) bool {
		return p.NormalizedName == pkg.NormalizedName && p.RepositoryID == pkg.RepositoryID
	}) {
		return errDuplicateKey
	}
	pkg.ID = uint(len(s.pkgs) + 1)
	s.pkgs = append(s.pkgs, pkg)
	return nil
}

// FileStore keeps package files in memory and enforces the unique index of the
// real table. Set ListErr, CreateErr, and HideExisting only while no request is
// running.
type FileStore struct {
	ListErr   error // returned by ListByPackage if set
	CreateErr error // returned by Create if set

	// HideExisting makes lookups miss while Create still hits the unique index,
	// as happens when another upload commits between the check and the insert.
	HideExisting bool

	packages *PackageStore
	mu       sync.Mutex
	files    []*domain.PackageFile
}

// All returns every file in the order of creation.
func (s *FileStore) All() []*domain.PackageFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.files)
}

func (s *FileStore) lookup(match func(*domain.PackageFile) bool) []*domain.PackageFile {
	if s.HideExisting {
		return nil
	}
	return slices.DeleteFunc(s.All(), func(f *domain.PackageFile) bool { return !match(f) })
}

func first(files []*domain.PackageFile) *domain.PackageFile {
	if len(files) == 0 {
		return nil
	}
	return files[0]
}

func (s *FileStore) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	return first(s.lookup(func(f *domain.PackageFile) bool {
		return f.Filename == filename && f.PackageID == packageID
	})), nil
}

func (s *FileStore) GetByFilenameAndRepository(filename string, repoID uint) (*domain.PackageFile, error) {
	return first(s.lookup(func(f *domain.PackageFile) bool {
		return f.Filename == filename && s.packages.find(func(p *domain.Package) bool {
			return p.ID == f.PackageID && p.RepositoryID == repoID
		}) != nil
	})), nil
}

func (s *FileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	if s.ListErr != nil {
		return nil, s.ListErr
	}
	return s.lookup(func(f *domain.PackageFile) bool { return f.PackageID == packageID }), nil
}

func (s *FileStore) Create(file *domain.PackageFile) error {
	if s.CreateErr != nil {
		return s.CreateErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.files, func(f *domain.PackageFile) bool {
		return f.Filename == file.Filename && f.PackageID == file.PackageID
	}) {
		return errDuplicateKey
	}
	file.ID = uint(len(s.files) + 1)
	s.files = append(s.files, file)
	return nil
}

// Storage keeps blobs in a temporary directory. Set PutErr only while no
// request is running.
type Storage struct {
	storage.Storage
	PutErr error // returned by Put if set

	bucket *blob.Bucket
}

func (s *Storage) Put(ctx context.Context, key string, data io.Reader) error {
	if s.PutErr != nil {
		return s.PutErr
	}
	return s.Storage.Put(ctx, key, data)
}

func (s *Storage) keys(t testing.TB) []string {
	t.Helper()
	var keys []string
	for it := s.bucket.List(nil); ; {
		obj, err := it.Next(context.Background())
		if errors.Is(err, io.EOF) {
			return keys
		}
		if err != nil {
			t.Fatalf("failed to list blobs: %v", err)
		}
		keys = append(keys, obj.Key)
	}
}
