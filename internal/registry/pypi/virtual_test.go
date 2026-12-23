package pypi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func TestPublicPackageCannotOverridePrivatePackage(t *testing.T) {
	const (
		privateWheel = "acme_lib-1.0.0-py3-none-any.whl"
		publicWheel  = "acme_lib-9.9.9-py3-none-any.whl"
		publicSdist  = "acme-lib-9.9.9.tar.gz"
	)

	// The public index has version 9.9.9 of every package and records what it
	// is asked for.
	public := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		name, isPage := strings.CutPrefix(r.URL.Path, "/simple/")
		if !isPage {
			w.Write([]byte("public"))
			return
		}
		name = strings.Trim(name, "/")
		wheel := strings.ReplaceAll(name, "-", "_") + "-9.9.9-py3-none-any.whl"
		sdist := name + "-9.9.9.tar.gz"
		fmt.Fprintf(w, `{"files":[{"filename":%q,"url":"http://%s/f/%s"},{"filename":%q,"url":"http://%s/f/%s"}]}`, wheel, r.Host, wheel, sdist, r.Host, sdist)
	})

	env, local, proxied := newEnv(t), registrytest.Local(), registrytest.Proxy(public.URL)
	// The proxy comes first: private packages must win whatever the priority.
	virtual := registrytest.Virtual(proxied, local)
	filenames := func(t *testing.T, name string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/simple/"+name+"/", nil)
		req.Header.Set("Accept", "application/vnd.pypi.simple.v1+json")
		rec := env.Do(virtual, req)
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
		registrytest.ExpectStatus(t, env.Get(proxied, "/packages/"+f+"?pkg=acme-lib"), http.StatusOK)
	}
	registrytest.ExpectStatus(t, env.Do(local, uploadRequest(t, "Acme.Lib", "1.0.0", privateWheel, "private")), http.StatusOK)

	for _, name := range []string{"acme-lib", "Acme.Lib", "acme_lib"} {
		t.Run("private page as "+name, func(t *testing.T) {
			public.TakeRequests()
			if got := filenames(t, name); !slices.Equal(got, []string{privateWheel}) {
				t.Errorf("got files %v, want only the private one", got)
			}
			if got := public.TakeRequests(); len(got) != 0 {
				t.Errorf("private package name was sent upstream: %v", got)
			}
		})
	}

	t.Run("private downloads", func(t *testing.T) {
		public.TakeRequests()
		if rec := env.Get(virtual, "/packages/"+privateWheel); rec.Code != http.StatusOK || rec.Body.String() != "private" {
			t.Errorf("private file: got %d %q", rec.Code, rec.Body.String())
		}
		for _, f := range []string{publicWheel, publicSdist, "acme_lib-8.0.0.tar.gz"} {
			for _, query := range []string{"", "?pkg=acme-lib", "?pkg=Acme.Lib", "?pkg=requests"} {
				if rec := env.Get(virtual, "/packages/"+f+query); rec.Code != http.StatusNotFound {
					t.Errorf("public file %s: expected 404, got %d %q", f+query, rec.Code, rec.Body.String())
				}
			}
		}
		if got := public.TakeRequests(); len(got) != 0 {
			t.Errorf("private package name was sent upstream: %v", got)
		}
	})

	t.Run("public package", func(t *testing.T) {
		if got := filenames(t, "acme"); len(got) != 2 {
			t.Errorf("got files %v, want both public files", got)
		}
		if rec := env.Get(virtual, "/packages/acme-9.9.9.tar.gz?pkg=acme"); rec.Code != http.StatusOK || rec.Body.String() != "public" {
			t.Errorf("download: got %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("package without files does not hide the public one", func(t *testing.T) {
		if err := env.Packages.Create(&domain.Package{Name: "requests", NormalizedName: "requests", RepositoryID: local.ID}); err != nil {
			t.Fatal(err)
		}
		if got := filenames(t, "requests"); len(got) != 2 {
			t.Errorf("got files %v, want both public files", got)
		}
	})

	t.Run("fails closed when the local lookup fails", func(t *testing.T) {
		dbErr := errors.New("database unavailable")
		for name, target := range map[string]*error{"package": &env.Packages.GetErr, "files": &env.Files.ListErr} {
			*target = dbErr
			public.TakeRequests()
			for _, path := range []string{"/simple/acme-lib/", "/packages/" + publicWheel, "/packages/" + publicSdist + "?pkg=acme-lib"} {
				if rec := env.Get(virtual, path); rec.Code != http.StatusInternalServerError {
					t.Errorf("%s lookup, GET %s: expected 500, got %d", name, path, rec.Code)
				}
			}
			if got := public.TakeRequests(); len(got) != 0 {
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
