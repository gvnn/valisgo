package golang

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func decodeVersionInfo(t *testing.T, rec *httptest.ResponseRecorder) VersionInfo {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want %q", got, "application/json")
	}
	var info VersionInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("failed to decode VersionInfo %q: %v", rec.Body.String(), err)
	}
	return info
}

func TestLatestLocal(t *testing.T) {
	t.Run("missing module returns 404", func(t *testing.T) {
		env := newEnv(t)
		registrytest.ExpectStatus(t, env.Get(registrytest.Local(), "/example.com/missing/@latest"), http.StatusNotFound)
	})

	t.Run("module without .mod file returns 404", func(t *testing.T) {
		env := newEnv(t)
		registrytest.ExpectStatus(t, upload(env, "/example.com/incomplete/@v/v1.0.0.zip", "zip"), http.StatusCreated)
		registrytest.ExpectStatus(t, env.Get(registrytest.Local(), "/example.com/incomplete/@latest"), http.StatusNotFound)
	})

	t.Run("untagged module picks newest pseudo-version", func(t *testing.T) {
		env := newEnv(t)
		const (
			older = "v0.0.0-20230101000000-abcdefabcdef"
			newer = "v0.0.0-20240615120000-1234567890ab"
		)
		for _, v := range []string{older, newer} {
			registrytest.ExpectStatus(t, upload(env, "/example.com/untagged/@v/"+v+".mod", "module example.com/untagged"), http.StatusCreated)
		}

		rec := env.Get(registrytest.Local(), "/example.com/untagged/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if info := decodeVersionInfo(t, rec); info.Version != newer {
			t.Fatalf("Version = %q, want %q", info.Version, newer)
		}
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
			registrytest.ExpectStatus(t, upload(env, "/example.com/mod/@v/"+v+".mod", "module example.com/mod"), http.StatusCreated)
		}
		// An incomplete v1.12.0 without .mod must not be chosen.
		registrytest.ExpectStatus(t, upload(env, "/example.com/mod/@v/v1.12.0.zip", "zip"), http.StatusCreated)

		rec := env.Get(registrytest.Local(), "/example.com/mod/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if info := decodeVersionInfo(t, rec); info.Version != "v1.10.0" {
			t.Fatalf("Version = %q, want %q", info.Version, "v1.10.0")
		}
	})

	t.Run("escaped uppercase module path and prerelease version", func(t *testing.T) {
		env := newEnv(t)
		registrytest.ExpectStatus(t, upload(env, "/example.com/!upper/@v/v0.1.0-!beta.1.mod", "module example.com/Upper"), http.StatusCreated)

		rec := env.Get(registrytest.Local(), "/example.com/!upper/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if info := decodeVersionInfo(t, rec); info.Version != "v0.1.0-Beta.1" {
			t.Fatalf("Version = %q, want %q", info.Version, "v0.1.0-Beta.1")
		}
	})

	t.Run("database error returns 500 without leaking raw error", func(t *testing.T) {
		env := newEnv(t)
		env.Packages.GetErr = errors.New("pq: secret connection detail")

		rec := env.Get(registrytest.Local(), "/example.com/mod/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusInternalServerError)
		if strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("500 response leaked internal error: %q", rec.Body.String())
		}
	})

	t.Run("uploading to @latest is rejected", func(t *testing.T) {
		env := newEnv(t)
		registrytest.ExpectStatus(t, upload(env, "/example.com/mod/@latest", "{}"), http.StatusBadRequest)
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
		registrytest.ExpectResponse(t, rec, http.StatusOK, untaggedJSON)
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}

		// Cache entry was populated.
		if got := env.Blob(t, "metadata/11/golang/example.com/untagged/latest"); got != untaggedJSON {
			t.Fatalf("cached metadata = %q, want %q", got, untaggedJSON)
		}

		// Second request is served from cache.
		rec2 := env.Get(repo, "/example.com/untagged/@latest")
		registrytest.ExpectResponse(t, rec2, http.StatusOK, untaggedJSON)
	})

	t.Run("forwards escaped uppercase module path", func(t *testing.T) {
		rec := env.Get(repo, "/example.com/!upper/@latest")
		registrytest.ExpectResponse(t, rec, http.StatusOK, upperJSON)
	})

	t.Run("maps upstream 404 and 410 to 404", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/example.com/missing/@latest"), http.StatusNotFound)
		registrytest.ExpectStatus(t, env.Get(repo, "/example.com/gone/@latest"), http.StatusNotFound)
	})

	t.Run("maps upstream 500 to 502", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/example.com/broken/@latest"), http.StatusBadGateway)
	})
}

func TestLatestVirtual(t *testing.T) {
	t.Run("picks highest version across local members", func(t *testing.T) {
		env := newEnv(t)
		local1 := &domain.Repository{ID: 20, Name: "local-1", Type: domain.RepositoryTypeLocal}
		local2 := &domain.Repository{ID: 21, Name: "local-2", Type: domain.RepositoryTypeLocal}
		virtual := registrytest.Virtual(local1, local2)

		put := func(repo *domain.Repository, path string) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPut, path, strings.NewReader("module m"))
			registrytest.ExpectStatus(t, env.Do(repo, req), http.StatusCreated)
		}

		put(local1, "/example.com/multi/@v/v1.0.0.mod")
		put(local2, "/example.com/multi/@v/v1.2.0.mod")
		put(local2, "/example.com/multi/@v/v1.3.0-alpha.1.mod")

		rec := env.Get(virtual, "/example.com/multi/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if info := decodeVersionInfo(t, rec); info.Version != "v1.2.0" {
			t.Fatalf("Version = %q, want %q", info.Version, "v1.2.0")
		}
	})

	t.Run("merges proxy members and keeps higher priority on tie", func(t *testing.T) {
		first := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/example.com/tie/@latest":
				w.Write([]byte(`{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z","Origin":{"VCS":"first"}}`))
			case "/example.com/second-only/@latest":
				http.NotFound(w, r)
			case "/example.com/newer-in-second/@latest":
				w.Write([]byte(`{"Version":"v0.0.0-20230101000000-abcdefabcdef","Time":"2023-01-01T00:00:00Z"}`))
			default:
				http.NotFound(w, r)
			}
		})
		second := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/example.com/tie/@latest":
				w.Write([]byte(`{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z","Origin":{"VCS":"second"}}`))
			case "/example.com/second-only/@latest":
				w.Write([]byte(`{"Version":"v0.0.0-20240615120000-1234567890ab","Time":"2024-06-15T12:00:00Z"}`))
			case "/example.com/newer-in-second/@latest":
				w.Write([]byte(`{"Version":"v0.0.0-20240615120000-1234567890ab","Time":"2024-06-15T12:00:00Z"}`))
			default:
				http.NotFound(w, r)
			}
		})

		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: first.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: second.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		rec := env.Get(virtual, "/example.com/tie/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"first"`) {
			t.Fatalf("expected higher-priority proxy response on tie, got %q", rec.Body.String())
		}

		rec = env.Get(virtual, "/example.com/second-only/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if info := decodeVersionInfo(t, rec); info.Version != "v0.0.0-20240615120000-1234567890ab" {
			t.Fatalf("Version = %q", info.Version)
		}

		rec = env.Get(virtual, "/example.com/newer-in-second/@latest")
		registrytest.ExpectStatus(t, rec, http.StatusOK)
		if info := decodeVersionInfo(t, rec); info.Version != "v0.0.0-20240615120000-1234567890ab" {
			t.Fatalf("Version = %q", info.Version)
		}

		registrytest.ExpectStatus(t, env.Get(virtual, "/example.com/nowhere/@latest"), http.StatusNotFound)
	})

	t.Run("untagged upstream module returns 200 empty list so go falls back to @latest", func(t *testing.T) {
		const pseudo = "v0.0.0-20240615120000-1234567890ab"
		upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/example.com/untagged/@v/list":
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusOK)
			case "/example.com/untagged/@latest":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"Version":"` + pseudo + `","Time":"2024-06-15T12:00:00Z"}`))
			default:
				http.NotFound(w, r)
			}
		})

		env := newEnv(t)
		virtual := registrytest.Virtual(registrytest.Local(), registrytest.Proxy(upstream.URL))

		registrytest.ExpectResponse(t, env.Get(virtual, "/example.com/untagged/@v/list"), http.StatusOK, "")

		latestRec := env.Get(virtual, "/example.com/untagged/@latest")
		registrytest.ExpectStatus(t, latestRec, http.StatusOK)
		if info := decodeVersionInfo(t, latestRec); info.Version != pseudo {
			t.Fatalf("Version = %q, want %q", info.Version, pseudo)
		}

		// A module unknown to every member still gets 404 on both endpoints.
		registrytest.ExpectStatus(t, env.Get(virtual, "/example.com/unknown/@v/list"), http.StatusNotFound)
		registrytest.ExpectStatus(t, env.Get(virtual, "/example.com/unknown/@latest"), http.StatusNotFound)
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

		registrytest.ExpectStatus(t, env.Get(virtual, "/example.com/down/@latest"), http.StatusBadGateway)
		registrytest.ExpectStatus(t, env.Get(virtual, "/example.com/badjson/@latest"), http.StatusBadGateway)
	})
}
