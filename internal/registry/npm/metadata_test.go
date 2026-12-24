package npm

import (
	"fmt"
	"net/http"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func TestProxyMetadataErrors(t *testing.T) {
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gone":
			http.Error(w, "gone", http.StatusGone)
		case "/broken":
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		case "/badjson":
			w.Write([]byte("not-json"))
		case "/nulljson":
			w.Write([]byte("null"))
		default:
			http.NotFound(w, r)
		}
	})

	env, repo := newEnv(t), registrytest.Proxy(upstream.URL)

	t.Run("upstream 404 returns 404", func(t *testing.T) {
		env.Get(repo, "/missing").ExpectStatus(t, http.StatusNotFound)
		env.Get(repo, "/@scope%2fmissing").ExpectStatus(t, http.StatusNotFound)
		env.Get(repo, "/missing/-/missing-1.0.0.tgz").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("upstream 410 returns 404", func(t *testing.T) {
		env.Get(repo, "/gone").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("upstream 500 or bad JSON returns 502", func(t *testing.T) {
		env.Get(repo, "/broken").ExpectStatus(t, http.StatusBadGateway)
		env.Get(repo, "/badjson").ExpectStatus(t, http.StatusBadGateway)
		env.Get(repo, "/nulljson").ExpectStatus(t, http.StatusBadGateway)
	})
}

func TestVirtualMetadataProxyErrors(t *testing.T) {
	healthy := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/partial":
			fmt.Fprintf(w, `{"name":"partial","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{"name":"partial","version":"1.0.0","dist":{"tarball":"http://%s/partial/-/partial-1.0.0.tgz"}}}}`, r.Host)
		case "/only-second":
			fmt.Fprintf(w, `{"name":"only-second","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{"name":"only-second","version":"1.0.0","dist":{"tarball":"http://%s/only-second/-/only-second-1.0.0.tgz"}}}}`, r.Host)
		case "/only-second/-/only-second-1.0.0.tgz":
			w.Write([]byte("tgz"))
		default:
			http.NotFound(w, r)
		}
	})
	down := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	})
	notFound := registrytest.StaticUpstream(t, nil)

	t.Run("proxy outage alone returns 502 instead of 404", func(t *testing.T) {
		env := newEnv(t)
		virtual := registrytest.Virtual(registrytest.Local(), registrytest.Proxy(down.URL))

		env.Get(virtual, "/pkg").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("proxy outage does not silently omit versions", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: down.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		env.Get(virtual, "/partial").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("proxy 404 still falls through to next member", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: notFound.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		meta := registrytest.DecodeJSON[PackageMetadata](t, env.Get(virtual, "/only-second"))
		if _, ok := meta.Versions["1.0.0"]; !ok {
			t.Fatalf("expected version 1.0.0, got %+v", meta.Versions)
		}
		env.Get(virtual, "/only-second/-/only-second-1.0.0.tgz").ExpectResponse(t, http.StatusOK, "tgz")
		env.Get(virtual, "/nowhere").ExpectStatus(t, http.StatusNotFound)
		env.Get(virtual, "/nowhere/-/nowhere-1.0.0.tgz").ExpectStatus(t, http.StatusNotFound)
	})
}
