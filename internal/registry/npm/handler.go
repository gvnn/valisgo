package npm

import (
	"fmt"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"github.com/go-chi/chi/v5"
)

type NPMProtocol struct {
	packageStore     domain.PackageStore
	packageFileStore domain.PackageFileStore
	cacheService     *proxy.CacheService
	artifacts        *artifact.Service
}

func NewNPMProtocol(packageStore domain.PackageStore, packageFileStore domain.PackageFileStore, storage storage.Storage, cacheService *proxy.CacheService) *NPMProtocol {
	return &NPMProtocol{
		packageStore:     packageStore,
		packageFileStore: packageFileStore,
		cacheService:     cacheService,
		artifacts:        artifact.NewService(packageStore, packageFileStore, storage, cacheService),
	}
}

func (p *NPMProtocol) MountRoutes() chi.Router {
	r := chi.NewRouter()

	r.Get("/{package}", p.handleMetadata)
	r.Get("/@{scope}/{package}", p.handleMetadata)
	r.Get("/{package}/-/{filename}", p.handleDownload)
	r.Get("/@{scope}/{package}/-/{filename}", p.handleDownload)

	r.Put("/{package}", p.handleUpload)
	r.Put("/@{scope}/{package}", p.handleUpload)

	return r
}

var downloadHeaders = map[string]string{"Content-Type": "application/octet-stream"}

// newFile describes a tarball. Tarballs are stored by filename alone, so they
// have to be unique across the whole repository.
func newFile(repoID, packageID uint, pkgName, filename string) artifact.File {
	return artifact.File{
		RepositoryID:       repoID,
		PackageID:          packageID,
		Version:            extractVersion(filename, pkgName),
		Filename:           filename,
		BlobKey:            fmt.Sprintf("%d/%s", repoID, filename),
		UniqueInRepository: true,
	}
}
