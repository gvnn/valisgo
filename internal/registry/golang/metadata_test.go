package golang

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func TestProxyMetadataErrors(t *testing.T) {
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/example.com/gone/"):
			http.Error(w, "gone", http.StatusGone)
		case strings.HasPrefix(r.URL.Path, "/example.com/broken/"):
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	})

	env, repo := newEnv(t), registrytest.Proxy(upstream.URL)

	for _, suffix := range []string{"/@v/list", "/@v/v1.0.0.info"} {
		t.Run("404 upstream "+suffix, func(t *testing.T) {
			env.Get(repo, "/example.com/missing"+suffix).ExpectStatus(t, http.StatusNotFound)
		})
		t.Run("410 upstream "+suffix, func(t *testing.T) {
			env.Get(repo, "/example.com/gone"+suffix).ExpectStatus(t, http.StatusNotFound)
		})
		t.Run("500 upstream "+suffix, func(t *testing.T) {
			env.Get(repo, "/example.com/broken"+suffix).ExpectStatus(t, http.StatusBadGateway)
		})
	}
}

func TestLocalMetadataErrorsDoNotLeakRawErrors(t *testing.T) {
	for _, suffix := range []string{"/@v/list", "/@v/v1.0.0.info"} {
		t.Run("package store error "+suffix, func(t *testing.T) {
			env := newEnv(t)
			env.Packages.GetErr = errors.New("pq: secret connection detail")

			rec := env.Get(registrytest.Local(), "/example.com/mod"+suffix)
			rec.ExpectResponse(t, http.StatusInternalServerError, "internal error\n")
		})

		t.Run("file store error "+suffix, func(t *testing.T) {
			env := newEnv(t)
			upload(env, "/example.com/mod/@v/v1.0.0.mod", "module example.com/mod").ExpectStatus(t, http.StatusCreated)
			env.Files.ListErr = errors.New("pq: secret query detail")

			rec := env.Get(registrytest.Local(), "/example.com/mod"+suffix)
			rec.ExpectResponse(t, http.StatusInternalServerError, "internal error\n")
		})
	}
}

func TestVirtualMetadataProxyErrors(t *testing.T) {
	healthy := registrytest.StaticUpstream(t, map[string]string{
		"/example.com/partial/@v/list":            "v1.0.0\n",
		"/example.com/partial/@v/v1.0.0.info":     `{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z"}`,
		"/example.com/only-second/@v/list":        "v1.0.0\n",
		"/example.com/only-second/@v/v1.0.0.info": `{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z"}`,
	})
	down := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	})
	notFound := registrytest.StaticUpstream(t, nil)

	t.Run("proxy outage alone returns 502 instead of 404", func(t *testing.T) {
		env := newEnv(t)
		virtual := registrytest.Virtual(registrytest.Local(), registrytest.Proxy(down.URL))

		env.Get(virtual, "/example.com/mod/@v/list").ExpectStatus(t, http.StatusBadGateway)
		env.Get(virtual, "/example.com/mod/@v/v1.0.0.info").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("proxy outage does not silently omit versions from list", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: down.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		env.Get(virtual, "/example.com/partial/@v/list").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("higher-priority proxy outage fails info lookup instead of skipping", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: down.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		env.Get(virtual, "/example.com/partial/@v/v1.0.0.info").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("proxy 404 still falls through to next member", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: notFound.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		env.Get(virtual, "/example.com/only-second/@v/list").ExpectResponse(t, http.StatusOK, "v1.0.0")
		expectVersion(t, env.Get(virtual, "/example.com/only-second/@v/v1.0.0.info"), "v1.0.0")
		env.Get(virtual, "/example.com/nowhere/@v/list").ExpectStatus(t, http.StatusNotFound)
		env.Get(virtual, "/example.com/nowhere/@v/v1.0.0.info").ExpectStatus(t, http.StatusNotFound)
	})
}
