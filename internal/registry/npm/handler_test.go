package npm_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil"
	"valisgo/internal/testutil/registrytest"
)

func TestProxyMetadata(t *testing.T) {
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/is-odd" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"name":"is-odd","versions":{"0.1.0":{"name":"is-odd","version":"0.1.0","dist":{"tarball":"https://registry.npmjs.org/is-odd/-/is-odd-0.1.0.tgz"}}}}`))
			return
		}
		http.NotFound(w, r)
	})
	env := testutil.NewDBEnv(t, domain.FormatNPM, testutil.NewNPMTestRouter)
	env.Repo.Type = domain.RepositoryTypeProxy
	env.Repo.UpstreamURL = upstream.URL

	rec := env.Get(env.Repo, "/is-odd")
	registrytest.ExpectStatus(t, rec, http.StatusOK)

	var meta map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("failed to decode json: %v", err)
	}

	versions := meta["versions"].(map[string]interface{})
	v010 := versions["0.1.0"].(map[string]interface{})
	dist := v010["dist"].(map[string]interface{})
	tarball := dist["tarball"].(string)

	expectedTarball := "http://example.com/registries/test-npm/repositories/test-repo/is-odd/-/is-odd-0.1.0.tgz"
	if tarball != expectedTarball {
		t.Errorf("expected tarball to be %q, got %q", expectedTarball, tarball)
	}
}
