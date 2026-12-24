package golang

import (
	"context"
	"log/slog"
	"net/http"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/registry"
	"valisgo/internal/storage"

	"github.com/go-chi/chi/v5"
	"golang.org/x/mod/module"
)

func NewGoProtocol(packageStore domain.PackageStore, packageFileStore domain.PackageFileStore, storage storage.Storage, cacheService *proxy.CacheService) *GoProtocol {
	return &GoProtocol{
		packageStore:     packageStore,
		packageFileStore: packageFileStore,
		cacheService:     cacheService,
		artifacts:        artifact.NewService(packageStore, packageFileStore, storage, cacheService),
	}
}

func (p *GoProtocol) MountRoutes() chi.Router {
	r := chi.NewRouter()

	// Catch-all route for Go module paths since they can contain slashes
	r.Get("/*", p.handleCatchAll)
	r.Put("/*", p.handleUpload)

	return r
}

func (p *GoProtocol) handleCatchAll(w http.ResponseWriter, r *http.Request) {
	path := chi.URLParam(r, "*")

	modulePath, version, ext, err := ParsePath(path)
	if err != nil {
		if err == ErrInvalidPath {
			http.Error(w, "invalid goproxy path", http.StatusBadRequest)
		} else {
			http.Error(w, "unknown action", http.StatusNotFound)
		}
		return
	}

	if repo := domain.RepositoryFromContext(r.Context()); repo.Type == domain.RepositoryTypeVirtual {
		// Uploads only accept valid paths, so any other spelling would miss the
		// local module and could still reach it by name upstream.
		if _, err := module.UnescapePath(modulePath); err != nil {
			http.Error(w, "invalid module path", http.StatusBadRequest)
			return
		}
		members, err := p.artifacts.MembersFor(repo, modulePath)
		if err != nil {
			slog.Error("Failed to select virtual members", "error", err, "repository", repo.Name)
		}
		// Not a 404, which would send the go command to the next GOPROXY entry.
		if registry.HandleInternalError(w, err) {
			return
		}
		// Every handler below sees only the members that may answer.
		allowed := *repo
		allowed.VirtualMembers = members
		r = r.WithContext(context.WithValue(r.Context(), domain.RepoCtxKey, &allowed))
	}

	switch ext {
	case "list":
		p.handleListVersions(w, r, modulePath)
	case "latest":
		p.handleLatest(w, r, modulePath)
	case ".info":
		p.handleVersionInfo(w, r, modulePath, version)
	case ".mod", ".zip":
		p.handleDownload(w, r, modulePath, version, ext)
	}
}
