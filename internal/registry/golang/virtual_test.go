package golang

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func TestPublicPackageCannotOverridePrivatePackage(t *testing.T) {
	// The public proxy has version v9.9.9 of every module and records what it
	// is asked for.
	public := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/list") {
			w.Write([]byte("v9.9.9\n"))
			return
		}
		w.Write([]byte("public"))
	})

	env := newEnv(t)
	proxied := registrytest.Proxy(public.URL)
	// The proxy comes first: private modules must win whatever the priority.
	virtual := registrytest.Virtual(proxied, registrytest.Local())
	expect := func(t *testing.T, path string, status int, body string) {
		t.Helper()
		rec := env.Get(virtual, path)
		if rec.Code != status || (body != "" && strings.TrimSpace(rec.Body.String()) != body) {
			t.Errorf("GET %s: got %d %q, want %d %q", path, rec.Code, rec.Body.String(), status, body)
		}
	}
	expectNoRequests := func(t *testing.T) {
		t.Helper()
		if got := public.TakeRequests(); len(got) != 0 {
			t.Errorf("private module path was sent upstream: %v", got)
		}
	}
	exts := []string{".info", ".mod", ".zip"}

	modules := []string{"/acme.com/lib", "/acme.com/!upper"}
	for _, mod := range modules {
		// Public files that were cached before the private module was published.
		for _, ext := range exts {
			registrytest.ExpectStatus(t, env.Get(proxied, mod+"/@v/v9.9.9"+ext), http.StatusOK)
		}
		for _, ext := range exts {
			registrytest.ExpectStatus(t, upload(env, mod+"/@v/v1.0.0"+ext, "private"), http.StatusCreated)
		}

		t.Run("private "+mod, func(t *testing.T) {
			public.TakeRequests()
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
		public.TakeRequests()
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
		if err := env.Packages.Create(&domain.Package{Name: "example.com/empty", NormalizedName: "example.com/empty", RepositoryID: registrytest.LocalID}); err != nil {
			t.Fatal(err)
		}
		expectPublic(t, "/example.com/empty")
	})

	t.Run("fails closed when the local lookup fails", func(t *testing.T) {
		dbErr := errors.New("database unavailable")
		for name, target := range map[string]*error{"package": &env.Packages.GetErr, "files": &env.Files.ListErr} {
			t.Run(name, func(t *testing.T) {
				*target = dbErr
				defer func() { *target = nil }()
				public.TakeRequests()
				for _, file := range []string{"list", "v9.9.9.info", "v9.9.9.mod", "v9.9.9.zip"} {
					expect(t, "/acme.com/lib/@v/"+file, http.StatusInternalServerError, "")
				}
				expectNoRequests(t)
			})
		}
	})
}
