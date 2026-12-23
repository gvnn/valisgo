package golang

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/registry"

	"github.com/go-chi/chi/v5"
)

func (p *GoProtocol) handleUpload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())

	if repo.Type == domain.RepositoryTypeVirtual {
		http.Error(w, "cannot upload to virtual repository", http.StatusBadRequest)
		return
	}
	if repo.Type == domain.RepositoryTypeProxy {
		http.Error(w, "cannot upload to proxy repository", http.StatusBadRequest)
		return
	}

	path := chi.URLParam(req, "*")

	modulePath, version, ext, err := ParsePath(path)

	if err == ErrInvalidPath {
		http.Error(w, "invalid goproxy path for upload", http.StatusBadRequest)
		return
	}

	if err != nil || ext == "list" {
		http.Error(w, "unsupported upload type", http.StatusBadRequest)
		return
	}

	if err := validateUploadTarget(modulePath, version); err != nil {
		slog.Warn("Rejected Go module upload", "error", err, "repository", repo.Name)
		http.Error(w, "invalid module path or version", http.StatusBadRequest)
		return
	}

	filename := fmt.Sprintf("%s%s", version, ext)
	slog.Info("Handling Go module file upload", "repository", repo.Name, "module", modulePath, "version", version, "file", filename)

	pkg, err := p.artifacts.EnsurePackage(repo.ID, modulePath, modulePath)
	if registry.HandleInternalError(w, err) {
		return
	}

	err = p.artifacts.Publish(req.Context(), newFile(repo.ID, pkg.ID, modulePath, version, filename), req.Body)
	if errors.Is(err, artifact.ErrExists) {
		slog.Warn("File already exists", "module", modulePath, "filename", filename, "repository", repo.Name)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		slog.Error("Failed to publish Go module file", "module", modulePath, "filename", filename, "error", err)
	}
	if registry.HandleInternalError(w, err) {
		return
	}

	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"success": true}`))
}
