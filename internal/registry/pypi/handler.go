package pypi

import (
	"embed"
	"fmt"
	"html/template"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"github.com/go-chi/chi/v5"
)

type PyPIProtocol struct {
	packageStore     domain.PackageStore
	packageFileStore domain.PackageFileStore
	cacheService     *proxy.CacheService
	artifacts        *artifact.Service
}

//go:embed templates/*.html
var templateFS embed.FS

var (
	indexTemplate   = template.Must(template.ParseFS(templateFS, "templates/index.html"))
	packageTemplate = template.Must(template.ParseFS(templateFS, "templates/package.html"))
)

func NewPyPIProtocol(packageStore domain.PackageStore, packageFileStore domain.PackageFileStore, storage storage.Storage, cacheService *proxy.CacheService) *PyPIProtocol {
	return &PyPIProtocol{
		packageStore:     packageStore,
		packageFileStore: packageFileStore,
		cacheService:     cacheService,
		artifacts:        artifact.NewService(packageStore, packageFileStore, storage, cacheService),
	}
}

func (p *PyPIProtocol) MountRoutes() chi.Router {
	r := chi.NewRouter()

	r.Get("/simple/", p.handleSimpleIndex)
	r.Get("/simple/{package}/", p.handleSimplePackage)
	r.Get("/packages/{filename}", p.handleDownload)
	r.Post("/", p.handleUpload)

	return r
}

// newFile describes a distribution file. Files are stored by filename alone, so
// they have to be unique across the whole repository.
func newFile(repoID, packageID uint, version, filename string) artifact.File {
	return artifact.File{
		RepositoryID:       repoID,
		PackageID:          packageID,
		Version:            version,
		Filename:           filename,
		BlobKey:            fmt.Sprintf("%d/%s", repoID, filename),
		UniqueInRepository: true,
	}
}

func downloadHeaders(filename string) map[string]string {
	return map[string]string{
		"Content-Type":        "application/octet-stream",
		"Content-Disposition": fmt.Sprintf("attachment; filename=\"%s\"", filename),
	}
}
