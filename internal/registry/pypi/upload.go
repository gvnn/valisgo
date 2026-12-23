package pypi

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/registry"
)

// hasCaseVariant reports whether the package already has this filename in any
// letter case. PyPI filenames may legitimately be mixed case, but some
// filesystems would store both spellings in the same file.
func (p *PyPIProtocol) hasCaseVariant(filename string, pkgID uint) (bool, error) {
	files, err := p.packageFileStore.ListByPackage(pkgID)
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if strings.EqualFold(f.Filename, filename) {
			return true, nil
		}
	}
	return false, nil
}

func (p *PyPIProtocol) handleUpload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())
	slog.Info("Handling PyPI package upload", "repository", repo.Name)

	if repo.Type == domain.RepositoryTypeVirtual {
		slog.Warn("Attempted upload to virtual repository")
		http.Error(w, "cannot upload to virtual repository", http.StatusBadRequest)
		return
	}

	meta, err := parseUploadForm(req)
	if err != nil {
		slog.Warn("Failed to parse upload form", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer meta.File.Close()

	slog.Info("Parsed upload form", "package", meta.Name, "version", meta.Version, "filename", meta.Filename)

	if !isValidPackageName(meta.Name) {
		slog.Warn("Rejected PyPI upload", "error", errInvalidPackageName, "package", meta.Name)
		http.Error(w, errInvalidPackageName.Error(), http.StatusBadRequest)
		return
	}
	if err := validateFilename(meta.Filename, meta.NormalizedName, meta.Version); err != nil {
		slog.Warn("Rejected PyPI upload", "error", err, "package", meta.Name, "version", meta.Version, "filename", meta.Filename)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	pkg, err := p.artifacts.EnsurePackage(repo.ID, meta.Name, meta.NormalizedName)
	if err != nil {
		slog.Error("Failed to get or create package during upload", "error", err)
	}
	if registry.HandleInternalError(w, err) {
		return
	}

	exists, err := p.hasCaseVariant(meta.Filename, pkg.ID)
	if registry.HandleInternalError(w, err) {
		return
	}
	if exists {
		err = artifact.ErrExists
	} else {
		err = p.artifacts.Publish(req.Context(), newFile(repo.ID, pkg.ID, meta.Version, meta.Filename), meta.File)
	}
	if errors.Is(err, artifact.ErrExists) {
		slog.Warn("File already exists", "filename", meta.Filename)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		slog.Error("Failed to publish file", "filename", meta.Filename, "error", err)
	}
	if registry.HandleInternalError(w, err) {
		return
	}

	slog.Info("Successfully uploaded PyPI package", "filename", meta.Filename, "repository", repo.Name)
	w.WriteHeader(http.StatusOK)
}
