package file_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil"
	"valisgo/internal/testutil/registrytest"
)

func newDBEnv(t *testing.T) *testutil.DBEnv {
	t.Helper()
	return testutil.NewDBEnv(t, domain.FormatFile, testutil.NewFileTestRouter)
}

func putRequest(path, content string) *http.Request {
	return httptest.NewRequest(http.MethodPut, path, strings.NewReader(content))
}

func TestUploadAndDownload(t *testing.T) {
	env := newDBEnv(t)
	registrytest.ExpectStatus(t, env.Do(env.Repo, putRequest("/my/folder/test.txt", "hello world")), http.StatusCreated)
	registrytest.ExpectResponse(t, env.Get(env.Repo, "/my/folder/test.txt"), http.StatusOK, "hello world")
}

func TestUploadMultipartPOST(t *testing.T) {
	env := newDBEnv(t)
	req := registrytest.MultipartRequest(t, "/my/folder/", nil, "file", "test2.txt", "multipart content")
	registrytest.ExpectStatus(t, env.Do(env.Repo, req), http.StatusCreated)
	registrytest.ExpectResponse(t, env.Get(env.Repo, "/my/folder/test2.txt"), http.StatusOK, "multipart content")
}

func TestUploadConflict(t *testing.T) {
	env := newDBEnv(t)
	registrytest.ExpectStatus(t, env.Do(env.Repo, putRequest("/my/folder/test.txt", "hello world")), http.StatusCreated)
	registrytest.ExpectStatus(t, env.Do(env.Repo, putRequest("/my/folder/test.txt", "hello world")), http.StatusConflict)
}

func TestDownloadNotFound(t *testing.T) {
	env := newDBEnv(t)
	registrytest.ExpectStatus(t, env.Get(env.Repo, "/nonexistent.txt"), http.StatusNotFound)
}
