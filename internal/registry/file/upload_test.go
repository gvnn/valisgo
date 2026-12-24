package file

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func newEnv(t *testing.T) *registrytest.Env {
	t.Helper()
	env := registrytest.New(t, domain.FormatFile)
	env.Router = NewFileProtocol(env.Packages, env.Files, env.Storage).MountRoutes()
	return env
}

func TestHandleUploadPreventsOverwritingPublishedFiles(t *testing.T) {
	tests := []struct {
		name, path string
		want       int
	}{
		{"same path", "/dir/app.bin", http.StatusConflict},
		{"leading dot segment", "/./dir/app.bin", http.StatusBadRequest},
		{"inner dot segment", "/dir/./app.bin", http.StatusBadRequest},
		{"parent segment", "/dir/x/../app.bin", http.StatusBadRequest},
		{"leading parent segment", "/../dir/app.bin", http.StatusBadRequest},
		{"double slash", "/dir//app.bin", http.StatusBadRequest},
		{"trailing slash", "/dir/app.bin/", http.StatusBadRequest},
		{"different file", "/dir/app-2.bin", http.StatusCreated},
		{"hidden file", "/dir/.config", http.StatusCreated},
		{"dots in name", "/dir/app..bin", http.StatusCreated},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, local := newEnv(t), registrytest.Local()

			env.Put(local, "/dir/app.bin", "original").ExpectStatus(t, http.StatusCreated)
			if rec := env.Put(local, tc.path, "second"); rec.Code != tc.want {
				t.Errorf("%s, want %d", rec, tc.want)
			}
			env.ExpectBlob(t, "10/dir/app.bin", "original")
		})
	}
}

func TestHandleUploadKeepsBlobWhenMetadataInsertFails(t *testing.T) {
	env, local := newEnv(t), registrytest.Local()

	env.Put(local, "/app.bin", "content").ExpectStatus(t, http.StatusCreated)
	env.Files.HideExisting = true
	env.Put(local, "/app.bin", "content").ExpectStatus(t, http.StatusInternalServerError)
	env.ExpectBlob(t, "10/app.bin", "content")
}

func TestHandleUploadRejectsNonLocalRepositories(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			registrytest.CheckRejectsNonLocalUploads(t, newEnv, http.StatusCreated, func() *http.Request {
				return httptest.NewRequest(method, "/dir/app.bin", strings.NewReader("content"))
			})
		})
	}
}
