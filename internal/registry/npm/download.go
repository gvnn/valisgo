package npm

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"

	"valisgo/internal/domain"
	"valisgo/internal/registry"

	"github.com/go-chi/chi/v5"
)

var errUpstreamTarballNotFound = errors.New("tarball not found upstream")

func (p *NPMProtocol) handleDownload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())
	filename := chi.URLParam(req, "filename")

	slog.Info("Handling NPM file download", "repository", repo.Name, "filename", filename, "type", repo.Type)

	if repo.Type == domain.RepositoryTypeVirtual {
		members, err := p.artifacts.MembersFor(repo, getPackageName(req))
		if err != nil {
			slog.Error("Failed to select virtual members", "error", err, "repository", repo.Name)
		}
		if registry.HandleInternalError(w, err) {
			return
		}
		registry.DispatchVirtualDownload(w, req, members, p.MountRoutes())
		return
	}

	pkgFile, err := p.findFile(repo.ID, getPackageName(req), filename)
	if registry.HandleInternalError(w, err) {
		return
	}
	if pkgFile != nil {
		p.artifacts.Serve(w, req, pkgFile, downloadHeaders)
		return
	}

	if repo.Type == domain.RepositoryTypeProxy {
		p.proxyDownload(w, req, repo, filename)
		return
	}
	http.Error(w, "file not found", http.StatusNotFound)
}

// findFile returns the stored tarball of a package, or nil if there is none.
func (p *NPMProtocol) findFile(repoID uint, pkgName, filename string) (*domain.PackageFile, error) {
	pkg, err := p.packageStore.GetByNormalizedNameAndRepository(pkgName, repoID)
	if err != nil || pkg == nil {
		return nil, err
	}
	return p.artifacts.Find(newFile(repoID, pkg.ID, pkgName, filename))
}

func (p *NPMProtocol) resolveUpstreamTarballURL(ctx context.Context, repo *domain.Repository, pkgName, filename string) (string, error) {
	meta, metaURL, err := p.fetchUpstreamMetadata(ctx, repo, pkgName)
	if err != nil {
		return "", err
	}

	versions, ok := meta["versions"].(map[string]interface{})
	if !ok {
		return "", errUpstreamTarballNotFound
	}

	for _, vInfoRaw := range versions {
		vInfo, ok := vInfoRaw.(map[string]interface{})
		if !ok {
			continue
		}
		dist, ok := vInfo["dist"].(map[string]interface{})
		if !ok {
			continue
		}
		tarballRaw, ok := dist["tarball"].(string)
		if !ok || tarballRaw == "" {
			continue
		}
		parsed, err := url.Parse(tarballRaw)
		if err != nil {
			continue
		}
		if path.Base(parsed.Path) == filename {
			return resolveUpstreamURL(metaURL, tarballRaw)
		}
	}

	return "", errUpstreamTarballNotFound
}

func (p *NPMProtocol) proxyDownload(w http.ResponseWriter, req *http.Request, repo *domain.Repository, filename string) {
	pkgName := getPackageName(req)
	if !isValidPackageName(pkgName) {
		http.Error(w, "invalid package name", http.StatusBadRequest)
		return
	}

	upstreamURL, err := p.resolveUpstreamTarballURL(req.Context(), repo, pkgName, filename)
	if err != nil {
		if errors.Is(err, errUpstreamTarballNotFound) || errors.Is(err, errNotFound) {
			http.Error(w, "file not found upstream", http.StatusNotFound)
			return
		}
		slog.Error("Failed to resolve upstream tarball URL", "error", err, "pkg", pkgName, "filename", filename)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}

	pkg, err := p.artifacts.EnsurePackage(repo.ID, pkgName, pkgName)
	if registry.HandleInternalError(w, err) {
		return
	}

	p.artifacts.FetchAndServe(w, req, newFile(repo.ID, pkg.ID, pkgName, filename), upstreamURL, downloadHeaders)
}
