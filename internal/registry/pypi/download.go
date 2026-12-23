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
		registry.DispatchVirtualDownload(w, req, repo.VirtualMembers, p.MountRoutes())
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
		if errors.Is(err, errUpstreamFileNotFound) {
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
