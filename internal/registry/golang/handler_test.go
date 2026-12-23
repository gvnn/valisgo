package golang_test

import (
	"net/http"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil"
	"valisgo/internal/testutil/registrytest"
)

func TestPathParsingAndListRouting(t *testing.T) {
	upstream := registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/github.com/gin-gonic/gin/@v/list" {
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("v1.2.3\nv1.2.4"))
			return
		}
		http.NotFound(w, r)
	})
	env := testutil.NewDBEnv(t, domain.FormatGo, testutil.NewGoTestRouter)
	env.Repo.Type = domain.RepositoryTypeProxy
	env.Repo.UpstreamURL = upstream.URL

	registrytest.ExpectResponse(t, env.Get(env.Repo, "/github.com/gin-gonic/gin/@v/list"), http.StatusOK, "v1.2.3\nv1.2.4")
}
