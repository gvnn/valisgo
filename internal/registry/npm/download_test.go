package npm

import (
	"fmt"
	"net/http"
	"testing"

	"valisgo/internal/testutil/registrytest"
)

func TestProxyDownloadResolvesFromUpstreamMetadataAndIgnoresQueryUpstream(t *testing.T) {
	evil := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("secret-metadata"))
	})
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/is-odd":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"is-odd","versions":{"0.1.0":{"dist":{"tarball":"http://%s/is-odd/-/is-odd-0.1.0.tgz"}}}}`, r.Host)
		case "/is-odd/-/is-odd-0.1.0.tgz":
			w.Write([]byte("tgz-bytes"))
		case "/@types/node":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"@types/node","versions":{"20.0.0":{"dist":{"tarball":"http://%s/@types/node/-/node-20.0.0.tgz"}}}}`, r.Host)
		case "/@types/node/-/node-20.0.0.tgz":
			w.Write([]byte("scoped-tgz-bytes"))
		default:
			http.NotFound(w, r)
		}
	})
	env, repo := newEnv(t), registrytest.Proxy(upstream.URL)

	t.Run("unscoped package ignores forged upstream param", func(t *testing.T) {
		rec := env.Get(repo, "/is-odd/-/is-odd-0.1.0.tgz?pkg=is-odd&upstream="+evil.URL)
		if got := evil.TakeRequests(); len(got) != 0 {
			t.Fatalf("SSRF: evil host was contacted: %v", got)
		}
		registrytest.ExpectResponse(t, rec, http.StatusOK, "tgz-bytes")
	})

	t.Run("scoped package resolves from metadata", func(t *testing.T) {
		registrytest.ExpectResponse(t, env.Get(repo, "/@types/node/-/node-20.0.0.tgz"), http.StatusOK, "scoped-tgz-bytes")
	})

	t.Run("unknown tarball returns 404", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/is-odd/-/is-odd-9.9.9.tgz"), http.StatusNotFound)
	})
}

func TestProxyDownloadReturnsErrorStatusOnUpstreamFailure(t *testing.T) {
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/is-odd":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"is-odd","versions":{"0.1.0":{"dist":{"tarball":"http://%[1]s/missing.tgz"}},"0.2.0":{"dist":{"tarball":"http://%[1]s/broken.tgz"}}}}`, r.Host)
		case "/broken.tgz":
			http.Error(w, "upstream error", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	})
	env, repo := newEnv(t), registrytest.Proxy(upstream.URL)

	t.Run("upstream 404 returns 404", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/is-odd/-/missing.tgz"), http.StatusNotFound)
	})

	t.Run("upstream 500 returns 502", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/is-odd/-/broken.tgz"), http.StatusBadGateway)
	})
}

func TestIsValidPackageName(t *testing.T) {
	valid := []string{"is-odd", "lodash", "@types/node", "@my-scope/pkg.js"}
	for _, name := range valid {
		if !isValidPackageName(name) {
			t.Errorf("expected %q to be valid", name)
		}
	}

	invalid := []string{"", ".", "..", "@scope/..", "../secret", "a/b", "@/pkg", "@scope/", "foo?bar=1"}
	for _, name := range invalid {
		if isValidPackageName(name) {
			t.Errorf("expected %q to be invalid", name)
		}
	}
}
