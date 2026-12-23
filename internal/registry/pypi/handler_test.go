package pypi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/registry/pypi"
	"valisgo/internal/testutil"
	"valisgo/internal/testutil/registrytest"
)

func newDBEnv(t *testing.T) *testutil.DBEnv {
	t.Helper()
	return testutil.NewDBEnv(t, domain.FormatPyPI, testutil.NewPyPITestRouter)
}

func upload(t *testing.T, env *testutil.DBEnv, name, version, filename string) {
	t.Helper()
	fields := map[string]string{":action": "file_upload", "name": name, "version": version}
	req := registrytest.MultipartRequest(t, "/", fields, "content", filename, "dummy content")
	registrytest.ExpectStatus(t, env.Do(env.Repo, req), http.StatusOK)
}

// expectJSON requests path as JSON and checks that the body has every fragment.
func expectJSON(t *testing.T, env *testutil.DBEnv, path, accept string, fragments ...string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept", accept)
	rec := env.Do(env.Repo, req)
	registrytest.ExpectStatus(t, rec, http.StatusOK)
	for _, want := range fragments {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("missing %s in json response: %s", want, rec.Body.String())
		}
	}
}

func TestSimplePackageMetadata(t *testing.T) {
	env := newDBEnv(t)
	rec := env.Get(env.Repo, "/simple/")
	registrytest.ExpectStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "test-repo index") {
		t.Errorf("unexpected body: %q", rec.Body.String())
	}
}

func TestUploadAndDownload(t *testing.T) {
	env := newDBEnv(t)
	upload(t, env, "requests", "2.31.0", "requests-2.31.0-py3-none-any.whl")
	registrytest.ExpectResponse(t, env.Get(env.Repo, "/packages/requests-2.31.0-py3-none-any.whl"), http.StatusOK, "dummy content")
}

func TestUnknownRouteReturns404(t *testing.T) {
	env := registrytest.New(t, domain.FormatPyPI)
	env.Router = pypi.NewPyPIProtocol(env.Packages, env.Files, env.Storage, env.Cache).MountRoutes()
	registrytest.ExpectStatus(t, env.Get(registrytest.Local(), "/nonexistent"), http.StatusNotFound)
}

func TestSimpleIndexJSON(t *testing.T) {
	env := newDBEnv(t)
	// Create a package so it shows up in the index
	pkg := &domain.Package{Name: "json-test", NormalizedName: "json-test", RepositoryID: env.Repo.ID}
	if err := env.DB.Create(pkg).Error; err != nil {
		t.Fatal(err)
	}
	expectJSON(t, env, "/simple/", "application/vnd.pypi.simple.v1+json",
		`"api-version":"1.1"`, `"name":"json-test"`)
}

func TestSimplePackageJSON(t *testing.T) {
	env := newDBEnv(t)
	upload(t, env, "jsontest", "1.0.0", "jsontest-1.0.0-py3-none-any.whl")
	expectJSON(t, env, "/simple/jsontest/", "application/vnd.pypi.simple.latest+json",
		`"api-version":"1.1"`, `"name":"jsontest"`, `"versions":["1.0.0"]`,
		`"size":13`, // len("dummy content")
		`"upload-time":`)
}
