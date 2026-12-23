package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"
)

type scopedFixture struct {
	router  http.Handler
	storage storage.Storage
	reg     *domain.Registry
	pkgs    *memPackageStore
	files   *repoScopedFileStore
}

func newScopedFixture(t *testing.T) *scopedFixture {
	t.Helper()
	st := newUploadStorage(t)
	pkgs := newMemPackageStore()
	files := &repoScopedFileStore{pkgs: pkgs}
	return &scopedFixture{
		storage: st,
		router:  NewNPMProtocol(pkgs, files, st, proxy.NewCacheService(st)).MountRoutes(),
		reg:     &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM},
		pkgs:    pkgs,
		files:   files,
	}
}

func (f *scopedFixture) do(req *http.Request, repo *domain.Repository) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, withCtx(req, f.reg, repo))
	return rec
}

// install does what npm does: request metadata with an encoded slash, then
// download the tarball from the URL in that metadata.
func (f *scopedFixture) install(t *testing.T, repo *domain.Repository, name, version string) string {
	t.Helper()
	rec := f.do(httptest.NewRequest(http.MethodGet, "/"+strings.Replace(name, "/", "%2f", 1), nil), repo)
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata for %s: expected 200, got %d: %s", name, rec.Code, rec.Body.String())
	}
	var meta PackageMetadata
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("metadata for %s: %v", name, err)
	}
	v, ok := meta.Versions[version]
	if !ok {
		t.Fatalf("metadata for %s has no version %s: %s", name, version, rec.Body.String())
	}
	u, err := url.Parse(v.Dist.Tarball)
	if err != nil {
		t.Fatal(err)
	}
	// The link may point to a member of a virtual repository.
	parts := strings.SplitN(u.Path, "/", 6) // "", registries, name, repositories, name, rest
	for _, m := range repo.VirtualMembers {
		if m.MemberRepo.Name == parts[4] {
			repo = &m.MemberRepo
		}
	}
	rec = f.do(httptest.NewRequest(http.MethodGet, "/"+parts[5], nil), repo)
	if rec.Code != http.StatusOK {
		t.Fatalf("tarball %s: expected 200, got %d: %s", u.Path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func newScopedUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, _, isTarball := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/-/")
		if isTarball {
			fmt.Fprintf(w, "tarball of %s", name)
			return
		}
		fmt.Fprintf(w, `{"name":%q,"versions":{"7.0.0":{"dist":{"tarball":"%s/%s/-/core-7.0.0.tgz"}}}}`, name, srv.URL, name)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestScopedPackages(t *testing.T) {
	f := newScopedFixture(t)
	local := &domain.Repository{ID: 10, Name: "npm-local", Type: domain.RepositoryTypeLocal}
	proxied := &domain.Repository{ID: 11, Name: "npm-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: newScopedUpstream(t).URL}
	virtual := &domain.Repository{ID: 12, Name: "npm-virtual", Type: domain.RepositoryTypeVirtual, VirtualMembers: []domain.VirtualRepoMember{
		{MemberRepo: *local, Priority: 1}, {MemberRepo: *proxied, Priority: 2},
	}}

	publish := func(content string) int {
		return f.do(publishRequest(t, "/@acme%2flib", "@acme/lib", "1.0.0", "@acme/lib-1.0.0.tgz", []byte(content)), local).Code
	}
	if got := publish("original"); got != http.StatusCreated {
		t.Fatalf("publish: expected 201, got %d", got)
	}
	if got := publish("replaced"); got != http.StatusConflict {
		t.Errorf("republish: expected 409, got %d", got)
	}
	if got := f.install(t, local, "@acme/lib", "1.0.0"); got != "original" {
		t.Errorf("install from local: got %q", got)
	}
	if got := f.install(t, virtual, "@acme/lib", "1.0.0"); got != "original" {
		t.Errorf("install from virtual: got %q", got)
	}

	// All three packages have a tarball called core-7.0.0.tgz. The second pass
	// is served from the cache.
	for _, pass := range []string{"upstream", "cache"} {
		for _, name := range []string{"@a/core", "@b/core", "core"} {
			if got, want := f.install(t, proxied, name, "7.0.0"), "tarball of "+name; got != want {
				t.Errorf("install %s from %s: got %q, want %q", name, pass, got, want)
			}
		}
	}

	rec := f.do(httptest.NewRequest(http.MethodGet, "/@acme/lib/-/lib-1.0.0.tgz", nil), virtual)
	if rec.Code != http.StatusOK || rec.Body.String() != "original" {
		t.Errorf("tarball through virtual: got %d %q", rec.Code, rec.Body.String())
	}
}

// Files stored before scoped packages worked must stay usable.
func TestScopedPackagesStoredByOlderVersions(t *testing.T) {
	f := newScopedFixture(t)
	repo := &domain.Repository{ID: 10, Name: "npm-local", Type: domain.RepositoryTypeLocal}
	proxied := &domain.Repository{ID: 11, Name: "npm-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: newScopedUpstream(t).URL}

	store := func(repoID uint, name, version, filename, content string) {
		t.Helper()
		pkg := &domain.Package{Name: name, NormalizedName: name, RepositoryID: repoID}
		if err := f.pkgs.Create(pkg); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%d/%s", repoID, filename)
		if err := f.storage.Put(context.Background(), key, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		if err := f.files.Create(&domain.PackageFile{PackageID: pkg.ID, Version: version, Filename: filename, BlobKey: key, Hash: "00"}); err != nil {
			t.Fatal(err)
		}
	}

	// Published locally: the version was recorded as "unknown".
	store(repo.ID, "@acme/lib", "unknown", "@acme/lib-1.0.0.tgz", "old publish")
	if got := f.install(t, repo, "@acme/lib", "1.0.0"); got != "old publish" {
		t.Errorf("got %q", got)
	}

	// Cached by a proxy: the scope was missing, so the unscoped package of the
	// same name was served this file.
	store(proxied.ID, "@a/core", "7.0.0", "core-7.0.0.tgz", "tarball of @a/core")
	for _, name := range []string{"core", "@a/core"} {
		if got, want := f.install(t, proxied, name, "7.0.0"), "tarball of "+name; got != want {
			t.Errorf("install %s: got %q, want %q", name, got, want)
		}
	}
}
