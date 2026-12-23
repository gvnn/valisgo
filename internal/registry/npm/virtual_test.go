package npm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
)

// failingPackageStore and failingFileStore can fail the lookups that decide
// whether a package is local.
type failingPackageStore struct {
	*memPackageStore
	err error
}

func (s *failingPackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.memPackageStore.GetByNormalizedNameAndRepository(name, repoID)
}

type failingFileStore struct {
	*repoScopedFileStore
	err error
}

func (s *failingFileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.repoScopedFileStore.ListByPackage(packageID)
}

// publicRegistry has version 9.9.9 of every package and records what it is
// asked for.
type publicRegistry struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

func newPublicRegistry(t *testing.T) *publicRegistry {
	t.Helper()
	p := &publicRegistry{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.requests = append(p.requests, r.URL.Path)
		p.mu.Unlock()
		name, _, isTarball := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/-/")
		if isTarball {
			w.Write([]byte("public"))
			return
		}
		base := name[strings.LastIndex(name, "/")+1:]
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"9.9.9"},"versions":{"9.9.9":{"dist":{"tarball":"%s/%s/-/%s-9.9.9.tgz"}}}}`, name, p.URL, name, base)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *publicRegistry) takeRequests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.requests
	p.requests = nil
	return r
}

func TestPublicPackageCannotOverridePrivatePackage(t *testing.T) {
	public := newPublicRegistry(t)
	st := newUploadStorage(t)
	pkgs := &failingPackageStore{memPackageStore: newMemPackageStore()}
	files := &failingFileStore{repoScopedFileStore: &repoScopedFileStore{pkgs: pkgs.memPackageStore}}
	router := NewNPMProtocol(pkgs, files, st, proxy.NewCacheService(st)).MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM}
	local := domain.Repository{ID: 10, Name: "npm-local", Type: domain.RepositoryTypeLocal}
	proxied := domain.Repository{ID: 11, Name: "npm-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: public.URL}
	// The proxy comes first: private packages must win whatever the priority.
	virtual := &domain.Repository{ID: 12, Name: "npm-virtual", Type: domain.RepositoryTypeVirtual, VirtualMembers: []domain.VirtualRepoMember{
		{MemberRepo: proxied, Priority: 1},
		{MemberRepo: local, Priority: 2},
	}}
	do := func(req *http.Request, repo *domain.Repository) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, withCtx(req, reg, repo))
		return rec
	}
	get := func(path string) *httptest.ResponseRecorder {
		return do(httptest.NewRequest(http.MethodGet, path, nil), virtual)
	}
	versions := func(t *testing.T, path string) (all []string, latest string) {
		t.Helper()
		rec := get(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d: %s", path, rec.Code, rec.Body.String())
		}
		var meta PackageMetadata
		if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
			t.Fatal(err)
		}
		for v := range meta.Versions {
			all = append(all, v)
		}
		return all, meta.DistTags["latest"]
	}
	for _, name := range []string{"@acme/lib", "acme-lib"} {
		base := name[strings.LastIndex(name, "/")+1:]
		rec := do(publishRequest(t, "/"+name, name, "1.0.0", name+"-1.0.0.tgz", []byte("private")), &local)
		if rec.Code != http.StatusCreated {
			t.Fatalf("publish %s: expected 201, got %d: %s", name, rec.Code, rec.Body.String())
		}

		t.Run("private "+name, func(t *testing.T) {
			public.takeRequests()
			all, latest := versions(t, "/"+strings.Replace(name, "/", "%2f", 1))
			if !slices.Equal(all, []string{"1.0.0"}) || latest != "1.0.0" {
				t.Errorf("got versions %v, latest %q, want only the private 1.0.0", all, latest)
			}
			if rec := get("/" + name + "/-/" + base + "-1.0.0.tgz"); rec.Code != http.StatusOK || rec.Body.String() != "private" {
				t.Errorf("private tarball: got %d %q", rec.Code, rec.Body.String())
			}
			if rec := get("/" + name + "/-/" + base + "-9.9.9.tgz"); rec.Code != http.StatusNotFound {
				t.Errorf("public tarball: expected 404, got %d %q", rec.Code, rec.Body.String())
			}
			if got := public.takeRequests(); len(got) != 0 {
				t.Errorf("private package name was sent upstream: %v", got)
			}
		})
	}

	t.Run("public package", func(t *testing.T) {
		if all, _ := versions(t, "/lodash"); !slices.Equal(all, []string{"9.9.9"}) {
			t.Errorf("got versions %v, want 9.9.9", all)
		}
		if rec := get("/lodash/-/lodash-9.9.9.tgz"); rec.Code != http.StatusOK || rec.Body.String() != "public" {
			t.Errorf("tarball: got %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("package without files does not hide the public one", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/express", strings.NewReader(`{"name":"express"}`))
		if rec := do(req, &local); rec.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d", rec.Code)
		}
		if pkg, _ := pkgs.GetByNormalizedNameAndRepository("express", local.ID); pkg == nil {
			t.Fatal("expected an empty package record")
		}
		if all, _ := versions(t, "/express"); !slices.Equal(all, []string{"9.9.9"}) {
			t.Errorf("got versions %v, want 9.9.9", all)
		}
	})

	t.Run("fails closed when the local lookup fails", func(t *testing.T) {
		dbErr := errors.New("database unavailable")
		for name, target := range map[string]*error{"package": &pkgs.err, "files": &files.err} {
			*target = dbErr
			public.takeRequests()
			for _, path := range []string{"/@acme%2flib", "/@acme/lib/-/lib-9.9.9.tgz"} {
				if rec := get(path); rec.Code != http.StatusInternalServerError {
					t.Errorf("%s lookup, GET %s: expected 500, got %d", name, path, rec.Code)
				}
			}
			if got := public.takeRequests(); len(got) != 0 {
				t.Errorf("%s lookup: private package name was sent upstream: %v", name, got)
			}
			*target = nil
		}
	})
}
