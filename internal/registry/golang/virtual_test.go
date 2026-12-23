package golang

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
)

// virtualPackageStore and virtualFileStore can fail the lookups that decide
// whether a module is local.
type virtualPackageStore struct {
	*memPackageStore
	err error
}

func (s *virtualPackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.memPackageStore.GetByNormalizedNameAndRepository(name, repoID)
}

type virtualFileStore struct {
	*memPackageFileStore
	err error
}

func (s *virtualFileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	if s.err != nil {
		return nil, s.err
	}
	var files []*domain.PackageFile
	for _, f := range s.files {
		if f.PackageID == packageID {
			files = append(files, f)
		}
	}
	return files, nil
}

func TestPublicPackageCannotOverridePrivatePackage(t *testing.T) {
	// The public proxy has version v9.9.9 of every module and records what it
	// is asked for.
	var mu sync.Mutex
	var requests []string
	takeRequests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		r := requests
		requests = nil
		return r
	}
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/list") {
			w.Write([]byte("v9.9.9\n"))
			return
		}
		w.Write([]byte("public"))
	}))
	defer public.Close()

	st := newUploadStorage(t)
	pkgs := &virtualPackageStore{memPackageStore: &memPackageStore{}}
	files := &virtualFileStore{memPackageFileStore: &memPackageFileStore{}}
	router := NewGoProtocol(pkgs, files, st, proxy.NewCacheService(st)).MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mygo", Format: domain.FormatGo}
	local := domain.Repository{ID: 10, Name: "go-local", Type: domain.RepositoryTypeLocal} // the one upload uses
	proxied := domain.Repository{ID: 11, Name: "go-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: public.URL}
	// The proxy comes first: private modules must win whatever the priority.
	virtual := &domain.Repository{ID: 12, Name: "go-virtual", Type: domain.RepositoryTypeVirtual, VirtualMembers: []domain.VirtualRepoMember{
		{MemberRepo: proxied, Priority: 1},
		{MemberRepo: local, Priority: 2},
	}}
	get := func(path string, repo *domain.Repository) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		ctx := context.WithValue(req.Context(), domain.RegistryCtxKey, reg)
		ctx = context.WithValue(ctx, domain.RepoCtxKey, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	expect := func(t *testing.T, path string, status int, body string) {
		t.Helper()
		rec := get(path, virtual)
		if rec.Code != status || (body != "" && strings.TrimSpace(rec.Body.String()) != body) {
			t.Errorf("GET %s: got %d %q, want %d %q", path, rec.Code, rec.Body.String(), status, body)
		}
	}
	expectNoRequests := func(t *testing.T) {
		t.Helper()
		if got := takeRequests(); len(got) != 0 {
			t.Errorf("private module path was sent upstream: %v", got)
		}
	}
	exts := []string{".info", ".mod", ".zip"}

	modules := []string{"/acme.com/lib", "/acme.com/!upper"}
	for _, mod := range modules {
		// Public files that were cached before the private module was published.
		for _, ext := range exts {
			if rec := get(mod+"/@v/v9.9.9"+ext, &proxied); rec.Code != http.StatusOK {
				t.Fatalf("caching %s%s: expected 200, got %d", mod, ext, rec.Code)
			}
		}
		for _, ext := range exts {
			if rec := upload(router, mod+"/@v/v1.0.0"+ext, "private"); rec.Code != http.StatusCreated {
				t.Fatalf("upload %s%s: expected 201, got %d: %s", mod, ext, rec.Code, rec.Body.String())
			}
		}

		t.Run("private "+mod, func(t *testing.T) {
			takeRequests()
			expect(t, mod+"/@v/list", http.StatusOK, "v1.0.0")
			expect(t, mod+"/@v/v1.0.0.info", http.StatusOK, "")
			expect(t, mod+"/@v/v1.0.0.mod", http.StatusOK, "private")
			expect(t, mod+"/@v/v1.0.0.zip", http.StatusOK, "private")
			for _, ext := range exts {
				expect(t, mod+"/@v/v9.9.9"+ext, http.StatusNotFound, "")
				expect(t, mod+"/@v/v8.0.0"+ext, http.StatusNotFound, "")
			}
			expectNoRequests(t)
		})
	}

	t.Run("other spellings of a private path are rejected", func(t *testing.T) {
		takeRequests()
		for _, mod := range []string{"/acme.com/./lib", "/acme.com//lib", "/acme.com/l%69b", "/acme.com%2flib", "/acme.com/Upper"} {
			for _, file := range []string{"list", "v9.9.9.info", "v9.9.9.mod", "v9.9.9.zip"} {
				expect(t, mod+"/@v/"+file, http.StatusBadRequest, "")
			}
		}
		expectNoRequests(t)
	})

	expectPublic := func(t *testing.T, mod string) {
		t.Helper()
		expect(t, mod+"/@v/list", http.StatusOK, "v9.9.9")
		for _, ext := range exts {
			expect(t, mod+"/@v/v9.9.9"+ext, http.StatusOK, "public")
		}
	}

	t.Run("public module", func(t *testing.T) {
		expectPublic(t, "/github.com/!burnt!sushi/toml")
	})

	t.Run("module without files does not hide the public one", func(t *testing.T) {
		if err := pkgs.Create(&domain.Package{Name: "example.com/empty", NormalizedName: "example.com/empty", RepositoryID: local.ID}); err != nil {
			t.Fatal(err)
		}
		expectPublic(t, "/example.com/empty")
	})

	t.Run("fails closed when the local lookup fails", func(t *testing.T) {
		dbErr := errors.New("database unavailable")
		for name, target := range map[string]*error{"package": &pkgs.err, "files": &files.err} {
			t.Run(name, func(t *testing.T) {
				*target = dbErr
				defer func() { *target = nil }()
				takeRequests()
				for _, file := range []string{"list", "v9.9.9.info", "v9.9.9.mod", "v9.9.9.zip"} {
					expect(t, "/acme.com/lib/@v/"+file, http.StatusInternalServerError, "")
				}
				expectNoRequests(t)
			})
		}
	})
}
