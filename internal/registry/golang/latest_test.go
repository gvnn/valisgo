package golang

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

// expectVersion checks the version in a .info or @latest response.
func expectVersion(t *testing.T, rec *registrytest.Response, want string) {
	t.Helper()
	if info := registrytest.DecodeJSON[VersionInfo](t, rec); info.Version != want {
		t.Fatalf("%s, want version %q", rec, want)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
}

func TestLatestLocal(t *testing.T) {
	t.Run("missing module returns 404", func(t *testing.T) {
		env := newEnv(t)
		env.Get(registrytest.Local(), "/example.com/missing/@latest").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("module without .mod file returns 404", func(t *testing.T) {
		env := newEnv(t)
		upload(env, "/example.com/incomplete/@v/v1.0.0.zip", "zip").ExpectStatus(t, http.StatusCreated)
		env.Get(registrytest.Local(), "/example.com/incomplete/@latest").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("untagged module picks newest pseudo-version", func(t *testing.T) {
		env := newEnv(t)
		const (
			older = "v0.0.0-20230101000000-abcdefabcdef"
			newer = "v0.0.0-20240615120000-1234567890ab"
		)
		for _, v := range []string{older, newer} {
			upload(env, "/example.com/untagged/@v/"+v+".mod", "module example.com/untagged").ExpectStatus(t, http.StatusCreated)
		}

		expectVersion(t, env.Get(registrytest.Local(), "/example.com/untagged/@latest"), newer)
	})

	t.Run("prefers highest release over prereleases and pseudo-versions", func(t *testing.T) {
		env := newEnv(t)
		versions := []string{
			"v1.2.0",
			"v1.10.0",
			"v1.11.0-alpha.1",
			"v1.11.0-0.20240615120000-1234567890ab",
		}
		for _, v := range versions {
			upload(env, "/example.com/mod/@v/"+v+".mod", "module example.com/mod").ExpectStatus(t, http.StatusCreated)
		}
		// An incomplete v1.12.0 without .mod must not be chosen.
		upload(env, "/example.com/mod/@v/v1.12.0.zip", "zip").ExpectStatus(t, http.StatusCreated)

		expectVersion(t, env.Get(registrytest.Local(), "/example.com/mod/@latest"), "v1.10.0")
	})

	t.Run("escaped uppercase module path and prerelease version", func(t *testing.T) {
		env := newEnv(t)
		upload(env, "/example.com/!upper/@v/v0.1.0-!beta.1.mod", "module example.com/Upper").ExpectStatus(t, http.StatusCreated)

		expectVersion(t, env.Get(registrytest.Local(), "/example.com/!upper/@latest"), "v0.1.0-Beta.1")
	})

	t.Run("database error returns 500 without leaking raw error", func(t *testing.T) {
		env := newEnv(t)
		env.Packages.GetErr = errors.New("pq: secret connection detail")

		rec := env.Get(registrytest.Local(), "/example.com/mod/@latest")
		rec.ExpectStatus(t, http.StatusInternalServerError)
		if strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("500 response leaked internal error: %q", rec.Body.String())
		}
	})

	t.Run("uploading to @latest is rejected", func(t *testing.T) {
		env := newEnv(t)
		upload(env, "/example.com/mod/@latest", "{}").ExpectStatus(t, http.StatusBadRequest)
	})
}

func TestLatestProxy(t *testing.T) {
	const (
		untaggedJSON = `{"Version":"v0.0.0-20240615120000-1234567890ab","Time":"2024-06-15T12:00:00Z","Origin":{"VCS":"git"}}`
		upperJSON    = `{"Version":"v1.2.3","Time":"2024-01-01T00:00:00Z"}`
	)

	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/example.com/untagged/@latest":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(untaggedJSON))
		case "/example.com/!upper/@latest":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(upperJSON))
		case "/example.com/gone/@latest":
			http.Error(w, "gone", http.StatusGone)
		case "/example.com/broken/@latest":
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	})

	env := newEnv(t)
	repo := registrytest.Proxy(upstream.URL + "/")

	t.Run("proxies and caches upstream @latest", func(t *testing.T) {
		rec := env.Get(repo, "/example.com/untagged/@latest")
		rec.ExpectResponse(t, http.StatusOK, untaggedJSON)
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}

		// Cache entry was populated.
		if got := env.Blob(t, "metadata/11/golang/example.com/untagged/latest"); got != untaggedJSON {
			t.Fatalf("cached metadata = %q, want %q", got, untaggedJSON)
		}

		// Second request is served from cache.
		rec2 := env.Get(repo, "/example.com/untagged/@latest")
		rec2.ExpectResponse(t, http.StatusOK, untaggedJSON)
	})

	t.Run("forwards escaped uppercase module path", func(t *testing.T) {
		rec := env.Get(repo, "/example.com/!upper/@latest")
		rec.ExpectResponse(t, http.StatusOK, upperJSON)
	})

	t.Run("maps upstream 404 and 410 to 404", func(t *testing.T) {
		env.Get(repo, "/example.com/missing/@latest").ExpectStatus(t, http.StatusNotFound)
		env.Get(repo, "/example.com/gone/@latest").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("maps upstream 500 to 502", func(t *testing.T) {
		env.Get(repo, "/example.com/broken/@latest").ExpectStatus(t, http.StatusBadGateway)
	})
}

func TestLatestVirtual(t *testing.T) {
	t.Run("picks highest version across local members", func(t *testing.T) {
		env := newEnv(t)
		local1 := &domain.Repository{ID: 20, Name: "local-1", Type: domain.RepositoryTypeLocal}
		local2 := &domain.Repository{ID: 21, Name: "local-2", Type: domain.RepositoryTypeLocal}
		virtual := registrytest.Virtual(local1, local2)

		env.Put(local1, "/example.com/multi/@v/v1.0.0.mod", "module m").ExpectStatus(t, http.StatusCreated)
		env.Put(local2, "/example.com/multi/@v/v1.2.0.mod", "module m").ExpectStatus(t, http.StatusCreated)
		env.Put(local2, "/example.com/multi/@v/v1.3.0-alpha.1.mod", "module m").ExpectStatus(t, http.StatusCreated)

		expectVersion(t, env.Get(virtual, "/example.com/multi/@latest"), "v1.2.0")
	})

	t.Run("merges proxy members and keeps higher priority on tie", func(t *testing.T) {
		first := registrytest.StaticUpstream(t, map[string]string{
			"/example.com/tie/@latest":             `{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z","Origin":{"VCS":"first"}}`,
			"/example.com/newer-in-second/@latest": `{"Version":"v0.0.0-20230101000000-abcdefabcdef","Time":"2023-01-01T00:00:00Z"}`,
		})
		second := registrytest.StaticUpstream(t, map[string]string{
			"/example.com/tie/@latest":             `{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z","Origin":{"VCS":"second"}}`,
			"/example.com/second-only/@latest":     `{"Version":"v0.0.0-20240615120000-1234567890ab","Time":"2024-06-15T12:00:00Z"}`,
			"/example.com/newer-in-second/@latest": `{"Version":"v0.0.0-20240615120000-1234567890ab","Time":"2024-06-15T12:00:00Z"}`,
		})

		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: first.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: second.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		rec := env.Get(virtual, "/example.com/tie/@latest")
		rec.ExpectStatus(t, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"first"`) {
			t.Fatalf("expected higher-priority proxy response on tie, got %q", rec.Body.String())
		}

		expectVersion(t, env.Get(virtual, "/example.com/second-only/@latest"), "v0.0.0-20240615120000-1234567890ab")

		expectVersion(t, env.Get(virtual, "/example.com/newer-in-second/@latest"), "v0.0.0-20240615120000-1234567890ab")

		env.Get(virtual, "/example.com/nowhere/@latest").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("untagged upstream module returns 200 empty list so go falls back to @latest", func(t *testing.T) {
		const pseudo = "v0.0.0-20240615120000-1234567890ab"
		upstream := registrytest.StaticUpstream(t, map[string]string{
			"/example.com/untagged/@v/list": "",
			"/example.com/untagged/@latest": `{"Version":"` + pseudo + `","Time":"2024-06-15T12:00:00Z"}`,
		})

		env := newEnv(t)
		virtual := registrytest.Virtual(registrytest.Local(), registrytest.Proxy(upstream.URL))

		env.Get(virtual, "/example.com/untagged/@v/list").ExpectResponse(t, http.StatusOK, "")

		expectVersion(t, env.Get(virtual, "/example.com/untagged/@latest"), pseudo)

		// A module unknown to every member still gets 404 on both endpoints.
		env.Get(virtual, "/example.com/unknown/@v/list").ExpectStatus(t, http.StatusNotFound)
		env.Get(virtual, "/example.com/unknown/@latest").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("proxy outage or malformed response returns 502 instead of 404", func(t *testing.T) {
		broken := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/example.com/badjson/@latest" {
				w.Write([]byte(`not-json`))
				return
			}
			http.Error(w, "upstream down", http.StatusInternalServerError)
		})

		env := newEnv(t)
		virtual := registrytest.Virtual(registrytest.Local(), registrytest.Proxy(broken.URL))

		env.Get(virtual, "/example.com/down/@latest").ExpectStatus(t, http.StatusBadGateway)
		env.Get(virtual, "/example.com/badjson/@latest").ExpectStatus(t, http.StatusBadGateway)
	})
}
