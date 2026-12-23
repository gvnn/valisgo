package file

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/registry"
	"valisgo/internal/storage"

	"github.com/go-chi/chi/v5"
)

type FileProtocol struct {
	packageFileStore domain.PackageFileStore
	artifacts        *artifact.Service
}

// rootPackage holds every file of a repository, since generic files have no package.
const rootPackage = "root"

func NewFileProtocol(packageStore domain.PackageStore, packageFileStore domain.PackageFileStore, storage storage.Storage) *FileProtocol {
	return &FileProtocol{
		packageFileStore: packageFileStore,
		artifacts:        artifact.NewService(packageStore, packageFileStore, storage, nil),
	}
}

func (p *FileProtocol) MountRoutes() chi.Router {
	r := chi.NewRouter()

	r.Get("/*", p.handleDownload)
	r.Put("/*", p.handleUpload)
	r.Post("/*", p.handleUpload)

	return r
}

func (p *FileProtocol) handleDownload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())

	filePath := chi.URLParam(req, "*")
	if filePath == "" {
		http.Error(w, "bad request: empty path", http.StatusBadRequest)
		return
	}

	if repo.Type == domain.RepositoryTypeVirtual {
		registry.DispatchVirtualDownload(w, req, repo.VirtualMembers, p.MountRoutes())
		return
	}

	pkgFile, err := p.packageFileStore.GetByFilenameAndRepository(filePath, repo.ID)

	if registry.HandleInternalError(w, err) {
		return
	}

	if pkgFile == nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}

	p.artifacts.Serve(w, req, pkgFile, map[string]string{
		"Content-Type":   "application/octet-stream",
		"Content-Length": fmt.Sprintf("%d", pkgFile.Size),
	})
}

func extractPayload(req *http.Request, filePath string) (io.ReadCloser, string, error) {
	if !strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/form-data") {
		return req.Body, filePath, nil
	}

	if err := req.ParseMultipartForm(10 << 20); err != nil {
		return nil, "", fmt.Errorf("invalid form: %w", err)
	}

	file, header, err := req.FormFile("file")
	if err != nil {
		file, header, err = req.FormFile("content")
		if err != nil {
			return nil, "", errors.New("missing file or content field")
		}
	}

	if strings.HasSuffix(filePath, "/") {
		filePath += header.Filename
	}
	return file, filePath, nil
}

// isCleanPath reports whether a path has a single spelling, so that two paths
// cannot resolve to the same stored file (such as "a.txt" and "./a.txt").
func isCleanPath(p string) bool {
	return p != "." && p != ".." && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "../") &&
		!strings.ContainsRune(p, 0) && path.Clean(p) == p
}

func (p *FileProtocol) handleUpload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())

	filePath := chi.URLParam(req, "*")
	if filePath == "" {
		http.Error(w, "bad request: empty path", http.StatusBadRequest)
		return
	}

	if repo.Type == domain.RepositoryTypeVirtual {
		http.Error(w, "cannot upload to virtual repository", http.StatusBadRequest)
		return
	}

	reader, finalFilePath, err := extractPayload(req, filePath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if reader != req.Body {
		defer reader.Close()
	}

	if !isCleanPath(finalFilePath) {
		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}

	pkg, err := p.artifacts.EnsurePackage(repo.ID, rootPackage, rootPackage)
	if err != nil {
		slog.Error("Failed to get or create root package", "error", err)
	}
	if registry.HandleInternalError(w, err) {
		return
	}

	err = p.artifacts.Publish(req.Context(), artifact.File{
		RepositoryID: repo.ID,
		PackageID:    pkg.ID,
		Version:      "latest",
		Filename:     finalFilePath,
		BlobKey:      fmt.Sprintf("%d/%s", repo.ID, finalFilePath),
	}, reader)
	if errors.Is(err, artifact.ErrExists) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		slog.Error("Failed to publish file", "path", finalFilePath, "error", err)
	}
	if registry.HandleInternalError(w, err) {
		return
	}

	w.WriteHeader(http.StatusCreated)
}
