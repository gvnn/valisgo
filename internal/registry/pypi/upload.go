package pypi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"valisgo/internal/domain"
	"valisgo/internal/registry"
)





func (p *PyPIProtocol) getOrCreatePackage(ctx context.Context, repoID uint, name, normalizedName string) (*domain.Package, error) {
	pkg, err := p.packageStore.GetByNormalizedNameAndRepository(normalizedName, repoID)
	if err != nil {
		return nil, fmt.Errorf("internal error: %w", err)
	}
	if pkg != nil {
		return pkg, nil
	}

	newPkg := &domain.Package{
		Name:           name,
		NormalizedName: normalizedName,
		RepositoryID:   repoID,
	}

	err = p.packageStore.Create(newPkg)
	if err == nil {
		return newPkg, nil
	}

	existingPkg, errGet := p.packageStore.GetByNormalizedNameAndRepository(normalizedName, repoID)
	if errGet == nil && existingPkg != nil {
		return existingPkg, nil
	}

	return nil, fmt.Errorf("failed to create package: %w", err)
}

func (p *PyPIProtocol) storeFileAndMetadata(ctx context.Context, repoID uint, pkg *domain.Package, meta *uploadMetadata) error {
	hasher := sha256.New()
	tee := io.TeeReader(meta.File, hasher)

	blobKey := fmt.Sprintf("%d/%s", repoID, meta.Filename)
	if err := p.storage.Put(ctx, blobKey, tee); err != nil {
		return fmt.Errorf("failed to store file")
	}

	hashString := fmt.Sprintf("%x", hasher.Sum(nil))

	pkgFile := &domain.PackageFile{
		PackageID: pkg.ID,
		Version:   meta.Version,
		Filename:  meta.Filename,
		Hash:      hashString,
		Size:      meta.Size,
		BlobKey:   blobKey,
	}

	if err := p.packageFileStore.Create(pkgFile); err != nil {
		// Keep the blob: a concurrent upload of the same file may already have
		// published this key, and an unused blob is safer than a missing one.
		return fmt.Errorf("failed to save file metadata")
	}

	return nil
}

// fileExists reports whether storing filename would replace a published file.
// Blob keys are shared by the whole repository, so other packages count too.
// Within a package the comparison ignores case, because PyPI filenames may
// legitimately be mixed case but some filesystems do not distinguish them.
func (p *PyPIProtocol) fileExists(filename string, repoID, pkgID uint) (bool, error) {
	existing, err := p.packageFileStore.GetByFilenameAndRepository(filename, repoID)
	if err != nil || existing != nil {
		return existing != nil, err
	}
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

	pkg, err := p.getOrCreatePackage(req.Context(), repo.ID, meta.Name, meta.NormalizedName)
	if err != nil {
		slog.Error("Failed to get or create package during upload", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	exists, err := p.fileExists(meta.Filename, repo.ID, pkg.ID)
	if registry.HandleInternalError(w, err) {
		return
	}
	if exists {
		slog.Warn("File already exists", "filename", meta.Filename)
		http.Error(w, "file already exists", http.StatusConflict)
		return
	}

	if err := p.storeFileAndMetadata(req.Context(), repo.ID, pkg, meta); err != nil {
		slog.Error("Failed to store file and metadata", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	slog.Info("Successfully uploaded PyPI package", "filename", meta.Filename, "repository", repo.Name)
	w.WriteHeader(http.StatusOK)
}
