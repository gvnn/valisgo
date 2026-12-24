package pypi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func getSimpleJSON(env *registrytest.Env, repo *domain.Repository, pkg string) *registrytest.Response {
	req := httptest.NewRequest(http.MethodGet, "/simple/"+pkg+"/", nil)
	req.Header.Set("Accept", "application/vnd.pypi.simple.v1+json")
	return env.Do(repo, req)
}

func TestProxyMetadataErrors(t *testing.T) {
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/simple/gone/":
			http.Error(w, "gone", http.StatusGone)
		case "/simple/broken/":
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		case "/simple/badjson/":
			w.Write([]byte("not-json"))
		default:
			http.NotFound(w, r)
		}
	})

	env, repo := newEnv(t), registrytest.Proxy(upstream.URL)

	t.Run("upstream 404 returns 404", func(t *testing.T) {
		getSimpleJSON(env, repo, "missing").ExpectStatus(t, http.StatusNotFound)
		env.Get(repo, "/packages/missing-1.0.0.tar.gz?pkg=missing").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("upstream 410 returns 404", func(t *testing.T) {
		getSimpleJSON(env, repo, "gone").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("upstream 500 or bad JSON returns 502", func(t *testing.T) {
		getSimpleJSON(env, repo, "broken").ExpectStatus(t, http.StatusBadGateway)
		getSimpleJSON(env, repo, "badjson").ExpectStatus(t, http.StatusBadGateway)
	})
}

func TestVirtualMetadataProxyErrors(t *testing.T) {
	healthy := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/simple/partial/":
			fmt.Fprintf(w, `{"files":[{"filename":"partial-1.0.0.tar.gz","url":"http://%s/files/partial-1.0.0.tar.gz"}]}`, r.Host)
		case "/simple/only-second/":
			fmt.Fprintf(w, `{"files":[{"filename":"only_second-1.0.0-py3-none-any.whl","url":"http://%s/files/only_second-1.0.0-py3-none-any.whl"}]}`, r.Host)
		case "/files/only_second-1.0.0-py3-none-any.whl":
			w.Write([]byte("wheel"))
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

		getSimpleJSON(env, virtual, "pkg").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("proxy outage does not silently omit versions", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: down.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		getSimpleJSON(env, virtual, "partial").ExpectStatus(t, http.StatusBadGateway)
	})

	t.Run("proxy 404 falls through to next member for metadata and downloads", func(t *testing.T) {
		env := newEnv(t)
		proxy1 := &domain.Repository{ID: 30, Name: "proxy-1", Type: domain.RepositoryTypeProxy, UpstreamURL: notFound.URL}
		proxy2 := &domain.Repository{ID: 31, Name: "proxy-2", Type: domain.RepositoryTypeProxy, UpstreamURL: healthy.URL}
		virtual := registrytest.Virtual(proxy1, proxy2)

		page := registrytest.DecodeJSON[SimplePackageResponse](t, getSimpleJSON(env, virtual, "only-second"))
		if len(page.Files) != 1 || page.Files[0].Filename != "only_second-1.0.0-py3-none-any.whl" {
			t.Fatalf("unexpected files: %+v", page.Files)
		}
		env.Get(virtual, "/packages/only_second-1.0.0-py3-none-any.whl?pkg=only-second").ExpectResponse(t, http.StatusOK, "wheel")
		getSimpleJSON(env, virtual, "nowhere").ExpectStatus(t, http.StatusNotFound)
		env.Get(virtual, "/packages/nowhere-1.0.0.tar.gz?pkg=nowhere").ExpectStatus(t, http.StatusNotFound)
	})
}
