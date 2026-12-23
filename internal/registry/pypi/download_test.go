package pypi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/testutil/registrytest"
)

const isOddWheel = "is_odd-1.0.0-py3-none-any.whl"

// newIndex serves the simple page of the package is-odd.
func newIndex(t *testing.T, files ...SimpleFile) *registrytest.Upstream {
	t.Helper()
	return registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/simple/is-odd/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
		json.NewEncoder(w).Encode(SimplePackageResponse{Meta: SimpleMeta{APIVersion: "1.1"}, Name: "is-odd", Files: files})
	})
}

func TestProxyDownloadResolvesFromUpstreamMetadataAndIgnoresQueryUpstream(t *testing.T) {
	// Separate host simulating files.pythonhosted.org vs pypi.org
	fileHost := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/packages/"+isOddWheel {
			w.Write([]byte("wheel-bytes"))
			return
		}
		http.NotFound(w, r)
	})
	evil := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("secret-metadata"))
	})
	index := newIndex(t, SimpleFile{Filename: isOddWheel, URL: fileHost.URL + "/packages/" + isOddWheel})
	env, repo := newEnv(t), registrytest.Proxy(index.URL)

	// Verify metadata link does not include upstream query parameter
	req := httptest.NewRequest(http.MethodGet, "/simple/is_odd/", nil)
	req.Header.Set("Accept", "application/vnd.pypi.simple.v1+json")
	meta := env.Do(repo, req)
	registrytest.ExpectStatus(t, meta, http.StatusOK)
	if strings.Contains(meta.Body.String(), "upstream=") {
		t.Fatalf("metadata response should not expose upstream query param: %s", meta.Body.String())
	}

	// Attempt SSRF by injecting ?upstream=<evil>
	rec := env.Get(repo, "/packages/"+isOddWheel+"?pkg=is-odd&upstream="+evil.URL)
	if got := evil.TakeRequests(); len(got) != 0 {
		t.Fatalf("SSRF: evil host was contacted: %v", got)
	}
	registrytest.ExpectResponse(t, rec, http.StatusOK, "wheel-bytes")
}

func TestProxyDownloadRejectsInvalidPkgAndUnknownFilename(t *testing.T) {
	index := newIndex(t, SimpleFile{Filename: isOddWheel, URL: "https://files.pythonhosted.org/" + isOddWheel})
	env, repo := newEnv(t), registrytest.Proxy(index.URL)

	tests := []struct {
		name, path string
		want       int
	}{
		{"missing pkg returns 400", "/packages/" + isOddWheel, http.StatusBadRequest},
		{"path traversal pkg returns 400", "/packages/foo.whl?pkg=../../etc/passwd", http.StatusBadRequest},
		{"unknown filename returns 404", "/packages/not-listed.whl?pkg=is-odd", http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			registrytest.ExpectStatus(t, env.Get(repo, tc.path), tc.want)
		})
	}
}

func TestProxyDownloadReturnsErrorStatusOnUpstreamFailure(t *testing.T) {
	fileHost := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken.whl" {
			http.Error(w, "upstream error", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	})
	index := newIndex(t,
		SimpleFile{Filename: "missing.whl", URL: fileHost.URL + "/missing.whl"},
		SimpleFile{Filename: "broken.whl", URL: fileHost.URL + "/broken.whl"},
	)
	env, repo := newEnv(t), registrytest.Proxy(index.URL)

	t.Run("upstream 404 returns 404", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/packages/missing.whl?pkg=is-odd"), http.StatusNotFound)
	})

	t.Run("upstream 500 returns 502", func(t *testing.T) {
		registrytest.ExpectStatus(t, env.Get(repo, "/packages/broken.whl?pkg=is-odd"), http.StatusBadGateway)
	})
}
