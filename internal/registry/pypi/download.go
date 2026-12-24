package pypi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"valisgo/internal/domain"
	"valisgo/internal/registry"

	"github.com/go-chi/chi/v5"
)

var errUpstreamFileNotFound = errors.New("file not found upstream")

func (p *PyPIProtocol) handleDownload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())
	filename := chi.URLParam(req, "filename")

	slog.Info("Handling PyPI file download", "repository", repo.Name, "filename", filename, "type", repo.Type)

	if repo.Type == domain.RepositoryTypeVirtual {
		members, err := p.downloadMembers(repo, filename, req.URL.Query().Get("pkg"))
		if err != nil {
			slog.Error("Failed to select virtual members", "error", err, "repository", repo.Name)
		}
		if registry.HandleInternalError(w, err) {
			return
		}
		registry.DispatchVirtualDownload(w, req, members, p.MountRoutes())
		return
	}

	pkgFile, err := p.packageFileStore.GetByFilenameAndRepository(filename, repo.ID)
	if err != nil {
		slog.Error("Database error checking for file", "error", err, "filename", filename)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if pkgFile != nil {
		p.artifacts.Serve(w, req, pkgFile, downloadHeaders(filename))
		return
	}

	if repo.Type == domain.RepositoryTypeProxy {
		slog.Info("File not in local DB, delegating to proxyDownload", "filename", filename)
		p.proxyDownload(w, req, repo, filename)
		return
	}

	slog.Warn("File not found in local repository", "filename", filename)
	http.Error(w, "file not found", http.StatusNotFound)
}

// downloadMembers returns the members of a virtual repository that may serve a
// file. The package is taken from the filename as well as from the link, because
// proxies serve cached files by filename alone, whatever package the link names.
func (p *PyPIProtocol) downloadMembers(repo *domain.Repository, filename, linkPackage string) ([]domain.VirtualRepoMember, error) {
	names := packagesFromFilename(filename)
	if linkPackage != "" {
		names = append(names, NormalizeName(linkPackage))
	}

	members := repo.VirtualMembers
	for _, name := range names {
		allowed, err := p.artifacts.MembersFor(repo, name)
		if err != nil {
			return nil, err
		}
		if len(allowed) < len(members) {
			members = allowed
		}
	}
	return members, nil
}

func (p *PyPIProtocol) resolveUpstreamFileURL(ctx context.Context, repo *domain.Repository, normalized, filename string) (string, error) {
	upstreamResp, metaURL, err := p.fetchUpstreamSimplePackage(ctx, repo, normalized)
	if err != nil {
		return "", err
	}

	for _, f := range upstreamResp.Files {
		if f.Filename == filename {
			return resolveUpstreamURL(metaURL, f.URL)
		}
	}

	return "", errUpstreamFileNotFound
}

func (p *PyPIProtocol) proxyDownload(w http.ResponseWriter, req *http.Request, repo *domain.Repository, filename string) {
	pkgName := req.URL.Query().Get("pkg")
	if !isValidPackageName(pkgName) {
		slog.Warn("Missing or invalid proxy package parameter", "pkg", pkgName)
		http.Error(w, "missing or invalid proxy parameter: pkg", http.StatusBadRequest)
		return
	}

	normalized := NormalizeName(pkgName)
	upstreamURL, err := p.resolveUpstreamFileURL(req.Context(), repo, normalized, filename)
	if err != nil {
		if errors.Is(err, errUpstreamFileNotFound) || errors.Is(err, errPackageNotFound) {
			http.Error(w, "file not found upstream", http.StatusNotFound)
			return
		}
		slog.Error("Failed to resolve upstream file URL", "error", err, "pkg", normalized, "filename", filename)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}

	slog.Info("Initiating proxy download", "filename", filename, "upstream", upstreamURL)

	pkg, err := p.artifacts.EnsurePackage(repo.ID, pkgName, normalized)
	if err != nil {
		slog.Error("Failed to get or create package for proxy download", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	file := newFile(repo.ID, pkg.ID, extractVersion(filename, pkgName), filename)
	p.artifacts.FetchAndServe(w, req, file, upstreamURL, downloadHeaders(filename))
}
