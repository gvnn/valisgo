package file_test

import (
	"net/http"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil"
	"valisgo/internal/testutil/registrytest"
)

func newDBEnv(t *testing.T) *testutil.DBEnv {
	t.Helper()
	return testutil.NewDBEnv(t, domain.FormatFile, testutil.NewFileTestRouter)
}

func TestUploadAndDownload(t *testing.T) {
	env := newDBEnv(t)
	env.Put(env.Repo, "/my/folder/test.txt", "hello world").ExpectStatus(t, http.StatusCreated)
	env.Get(env.Repo, "/my/folder/test.txt").ExpectResponse(t, http.StatusOK, "hello world")
}

func TestUploadMultipartPOST(t *testing.T) {
	env := newDBEnv(t)
	req := registrytest.MultipartRequest(t, "/my/folder/", nil, "file", "test2.txt", "multipart content")
	env.Do(env.Repo, req).ExpectStatus(t, http.StatusCreated)
	env.Get(env.Repo, "/my/folder/test2.txt").ExpectResponse(t, http.StatusOK, "multipart content")
}

func TestUploadConflict(t *testing.T) {
	env := newDBEnv(t)
	env.Put(env.Repo, "/my/folder/test.txt", "hello world").ExpectStatus(t, http.StatusCreated)
	env.Put(env.Repo, "/my/folder/test.txt", "hello world").ExpectStatus(t, http.StatusConflict)
}

func TestDownloadNotFound(t *testing.T) {
	env := newDBEnv(t)
	env.Get(env.Repo, "/nonexistent.txt").ExpectStatus(t, http.StatusNotFound)
}
