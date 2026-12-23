package npm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"valisgo/internal/testutil/registrytest"
)

func TestPublicPackageCannotOverridePrivatePackage(t *testing.T) {
	// The public registry has version 9.9.9 of every package and records what
	// it is asked for.
	public := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		name, _, isTarball := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/-/")
		if isTarball {
			w.Write([]byte("public"))
			return
		}
		base := name[strings.LastIndex(name, "/")+1:]
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"9.9.9"},"versions":{"9.9.9":{"dist":{"tarball":"http://%s/%s/-/%s-9.9.9.tgz"}}}}`, name, r.Host, name, base)
	})

	env, local := newEnv(t), registrytest.Local()
	// The proxy comes first: private packages must win whatever the priority.
	virtual := registrytest.Virtual(registrytest.Proxy(public.URL), local)
	get := func(path string) *httptest.ResponseRecorder { return env.Get(virtual, path) }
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
		registrytest.ExpectStatus(t, env.Do(local, publishRequest(t, "/"+name, name, "1.0.0", name+"-1.0.0.tgz", "private")), http.StatusCreated)

		t.Run("private "+name, func(t *testing.T) {
			public.TakeRequests()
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
			if got := public.TakeRequests(); len(got) != 0 {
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
		registrytest.ExpectStatus(t, env.Do(local, req), http.StatusCreated)
		if pkg, _ := env.Packages.GetByNormalizedNameAndRepository("express", local.ID); pkg == nil {
			t.Fatal("expected an empty package record")
		}
		if all, _ := versions(t, "/express"); !slices.Equal(all, []string{"9.9.9"}) {
			t.Errorf("got versions %v, want 9.9.9", all)
		}
	})

	t.Run("fails closed when the local lookup fails", func(t *testing.T) {
		dbErr := errors.New("database unavailable")
		for name, target := range map[string]*error{"package": &env.Packages.GetErr, "files": &env.Files.ListErr} {
			*target = dbErr
			public.TakeRequests()
			for _, path := range []string{"/@acme%2flib", "/@acme/lib/-/lib-9.9.9.tgz"} {
				if rec := get(path); rec.Code != http.StatusInternalServerError {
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
