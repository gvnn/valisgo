package golang

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/registry"
)

func (p *GoProtocol) handleDownload(w http.ResponseWriter, req *http.Request, modulePath, version, ext string) {
	repo := domain.RepositoryFromContext(req.Context())
	filename := fmt.Sprintf("%s%s", version, ext)

	slog.Info("Handling Go file download", "repository", repo.Name, "module", modulePath, "version", version, "ext", ext, "type", repo.Type)

	if repo.Type == domain.RepositoryTypeVirtual {
		registry.DispatchVirtualDownload(w, req, repo.VirtualMembers, p.MountRoutes())
		return
	}

	pkg, err := p.packageStore.GetByNormalizedNameAndRepository(modulePath, repo.ID)
	if registry.HandleInternalError(w, err) {
		return
	}
	if pkg == nil {
		p.handleNotFound(w, req, repo, modulePath, version, filename)
		return
	}

	pkgFile, err := p.packageFileStore.GetByFilenameAndPackage(filename, pkg.ID)
	if registry.HandleInternalError(w, err) {
		return
	}
	if pkgFile == nil {
		p.handleNotFound(w, req, repo, modulePath, version, filename)
		return
	}

	p.artifacts.Serve(w, req, pkgFile, downloadHeaders(filename))
}

func (p *GoProtocol) handleNotFound(w http.ResponseWriter, req *http.Request, repo *domain.Repository, modulePath, version, filename string) {
	if repo.Type == domain.RepositoryTypeProxy {
		p.proxyDownload(w, req, repo, modulePath, version, filename)
		return
	}
	http.Error(w, "file not found", http.StatusNotFound)
}

func (p *GoProtocol) proxyDownload(w http.ResponseWriter, req *http.Request, repo *domain.Repository, modulePath, version, filename string) {
	upstreamURL := fmt.Sprintf("%s/%s/@v/%s", strings.TrimSuffix(repo.UpstreamURL, "/"), modulePath, filename)

	pkg, err := p.artifacts.EnsurePackage(repo.ID, modulePath, modulePath)
	if registry.HandleInternalError(w, err) {
		return
	}

	p.artifacts.FetchAndServe(w, req, newFile(repo.ID, pkg.ID, modulePath, version, filename), upstreamURL, downloadHeaders(filename))
}

func newFile(repoID, packageID uint, modulePath, version, filename string) artifact.File {
	return artifact.File{
		RepositoryID: repoID,
		PackageID:    packageID,
		Version:      version,
		Filename:     filename,
		BlobKey:      goBlobKey(repoID, modulePath, filename),
	}
}

func downloadHeaders(filename string) map[string]string {
	contentType := "application/octet-stream"
	if strings.HasSuffix(filename, ".mod") {
		contentType = "text/plain; charset=utf-8"
	} else if strings.HasSuffix(filename, ".zip") {
		contentType = "application/zip"
	}
	return map[string]string{"Content-Type": contentType}
}
