package pypi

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

// virtualPackageStore and virtualFileStore support several repositories and can
// fail the lookups that decide whether a package is local.
type virtualPackageStore struct {
	*uploadPackageStore
	err error
}

func (s *virtualPackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.uploadPackageStore.GetByNormalizedNameAndRepository(name, repoID)
}

type virtualFileStore struct {
	*uploadFileStore
	pkgs *uploadPackageStore
	err  error
}

func (s *virtualFileStore) GetByFilenameAndRepository(filename string, repoID uint) (*domain.PackageFile, error) {
	for _, pkg := range s.pkgs.pkgs {
		if pkg.RepositoryID == repoID {
			if f, err := s.GetByFilenameAndPackage(filename, pkg.ID); f != nil || err != nil {
				return f, err
			}
		}
	}
	return nil, nil
}

func (s *virtualFileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.uploadFileStore.ListByPackage(packageID)
}

func TestPublicPackageCannotOverridePrivatePackage(t *testing.T) {
	const (
		privateWheel = "acme_lib-1.0.0-py3-none-any.whl"
		publicWheel  = "acme_lib-9.9.9-py3-none-any.whl"
		publicSdist  = "acme-lib-9.9.9.tar.gz"
	)

	// The public index has version 9.9.9 of every package and records what it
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
	var public *httptest.Server
	public = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		name, isPage := strings.CutPrefix(r.URL.Path, "/simple/")
		if !isPage {
			w.Write([]byte("public"))
			return
		}
		name = strings.Trim(name, "/")
		wheel := strings.ReplaceAll(name, "-", "_") + "-9.9.9-py3-none-any.whl"
		sdist := name + "-9.9.9.tar.gz"
		fmt.Fprintf(w, `{"files":[{"filename":%q,"url":"%s/f/%s"},{"filename":%q,"url":"%s/f/%s"}]}`, wheel, public.URL, wheel, sdist, public.URL, sdist)
	}))
	defer public.Close()

	st := newUploadStorage(t)
	pkgs := &virtualPackageStore{uploadPackageStore: &uploadPackageStore{}}
	files := &virtualFileStore{uploadFileStore: &uploadFileStore{}, pkgs: pkgs.uploadPackageStore}
	router := NewPyPIProtocol(pkgs, files, st, proxy.NewCacheService(st)).MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mypypi", Format: domain.FormatPyPI}
	local := domain.Repository{ID: 10, Name: "pypi-local", Type: domain.RepositoryTypeLocal}
	proxied := domain.Repository{ID: 11, Name: "pypi-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: public.URL}
	// The proxy comes first: private packages must win whatever the priority.
	virtual := &domain.Repository{ID: 12, Name: "pypi-virtual", Type: domain.RepositoryTypeVirtual, VirtualMembers: []domain.VirtualRepoMember{
		{MemberRepo: proxied, Priority: 1},
		{MemberRepo: local, Priority: 2},
	}}
	do := func(req *http.Request, repo *domain.Repository) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, withCtx(req, reg, repo))
		return rec
	}
	get := func(path string, repo *domain.Repository) *httptest.ResponseRecorder {
		return do(httptest.NewRequest(http.MethodGet, path, nil), repo)
	}
	filenames := func(t *testing.T, name string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/simple/"+name+"/", nil)
		req.Header.Set("Accept", "application/vnd.pypi.simple.v1+json")
		rec := do(req, virtual)
		if rec.Code != http.StatusOK {
			t.Fatalf("page for %s: expected 200, got %d: %s", name, rec.Code, rec.Body.String())
		}
		var page SimplePackageResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range page.Files {
			names = append(names, f.Filename)
		}
		return names
	}

	// Public files that were cached before the private package was published.
	for _, f := range []string{publicWheel, publicSdist} {
		if rec := get("/packages/"+f+"?pkg=acme-lib", &proxied); rec.Code != http.StatusOK {
			t.Fatalf("caching %s: expected 200, got %d", f, rec.Code)
		}
	}
	if rec := do(uploadRequest(t, "Acme.Lib", "1.0.0", privateWheel, "private"), &local); rec.Code != http.StatusOK {
		t.Fatalf("upload: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	for _, name := range []string{"acme-lib", "Acme.Lib", "acme_lib"} {
		t.Run("private page as "+name, func(t *testing.T) {
			takeRequests()
			if got := filenames(t, name); !slices.Equal(got, []string{privateWheel}) {
				t.Errorf("got files %v, want only the private one", got)
			}
			if got := takeRequests(); len(got) != 0 {
				t.Errorf("private package name was sent upstream: %v", got)
			}
		})
	}

	t.Run("private downloads", func(t *testing.T) {
		takeRequests()
		if rec := get("/packages/"+privateWheel, virtual); rec.Code != http.StatusOK || rec.Body.String() != "private" {
			t.Errorf("private file: got %d %q", rec.Code, rec.Body.String())
		}
		for _, f := range []string{publicWheel, publicSdist, "acme_lib-8.0.0.tar.gz"} {
			for _, query := range []string{"", "?pkg=acme-lib", "?pkg=Acme.Lib", "?pkg=requests"} {
				if rec := get("/packages/"+f+query, virtual); rec.Code != http.StatusNotFound {
					t.Errorf("public file %s: expected 404, got %d %q", f+query, rec.Code, rec.Body.String())
				}
			}
		}
		if got := takeRequests(); len(got) != 0 {
			t.Errorf("private package name was sent upstream: %v", got)
		}
	})

	t.Run("public package", func(t *testing.T) {
		if got := filenames(t, "acme"); len(got) != 2 {
			t.Errorf("got files %v, want both public files", got)
		}
		if rec := get("/packages/acme-9.9.9.tar.gz?pkg=acme", virtual); rec.Code != http.StatusOK || rec.Body.String() != "public" {
			t.Errorf("download: got %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("package without files does not hide the public one", func(t *testing.T) {
		if err := pkgs.Create(&domain.Package{Name: "requests", NormalizedName: "requests", RepositoryID: local.ID}); err != nil {
			t.Fatal(err)
		}
		if got := filenames(t, "requests"); len(got) != 2 {
			t.Errorf("got files %v, want both public files", got)
		}
	})

	t.Run("fails closed when the local lookup fails", func(t *testing.T) {
		dbErr := errors.New("database unavailable")
		for name, target := range map[string]*error{"package": &pkgs.err, "files": &files.err} {
			*target = dbErr
			takeRequests()
			for _, path := range []string{"/simple/acme-lib/", "/packages/" + publicWheel, "/packages/" + publicSdist + "?pkg=acme-lib"} {
				if rec := get(path, virtual); rec.Code != http.StatusInternalServerError {
					t.Errorf("%s lookup, GET %s: expected 500, got %d", name, path, rec.Code)
				}
			}
			if got := takeRequests(); len(got) != 0 {
				t.Errorf("%s lookup: private package name was sent upstream: %v", name, got)
			}
			*target = nil
		}
	})
}

func TestPackagesFromFilename(t *testing.T) {
	for filename, want := range map[string][]string{
		"acme_lib-1.0-py3-none-any.whl": {"acme-lib"},
		"Acme.Lib-1.0-py3.8.egg":        {"acme-lib"},
		"acme-lib-1.0.tar.gz":           {"acme-lib"},
		"acme-lib-1.0rc1.zip":           {"acme-lib"},
		"foo-1.0-2.tar.gz":              {"foo", "foo-1-0"},
		"acme.tar.gz":                   nil,
		"acme-1.0.exe":                  nil,
	} {
		if got := packagesFromFilename(filename); !slices.Equal(got, want) {
			t.Errorf("packagesFromFilename(%q) = %v, want %v", filename, got, want)
		}
	}
}
