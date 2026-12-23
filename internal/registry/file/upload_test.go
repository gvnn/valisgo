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

func putRequest(path, content string) *http.Request {
	return httptest.NewRequest(http.MethodPut, path, strings.NewReader(content))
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

			registrytest.ExpectStatus(t, env.Do(local, putRequest("/dir/app.bin", "original")), http.StatusCreated)
			if rec := env.Do(local, putRequest(tc.path, "second")); rec.Code != tc.want {
				t.Errorf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if got := env.Blob(t, "10/dir/app.bin"); got != "original" {
				t.Errorf("published blob was overwritten: got %q", got)
			}
		})
	}
}

func TestHandleUploadKeepsBlobWhenMetadataInsertFails(t *testing.T) {
	env, local := newEnv(t), registrytest.Local()

	registrytest.ExpectStatus(t, env.Do(local, putRequest("/app.bin", "content")), http.StatusCreated)
	env.Files.HideExisting = true
	registrytest.ExpectStatus(t, env.Do(local, putRequest("/app.bin", "content")), http.StatusInternalServerError)
	if got := env.Blob(t, "10/app.bin"); got != "content" {
		t.Errorf("unexpected blob content %q", got)
	}
}
