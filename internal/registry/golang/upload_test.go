package golang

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
	env := registrytest.New(t, domain.FormatGo)
	env.Router = NewGoProtocol(env.Packages, env.Files, env.Storage, env.Cache).MountRoutes()
	return env
}

func upload(env *registrytest.Env, path, content string) *httptest.ResponseRecorder {
	return env.Do(registrytest.Local(), httptest.NewRequest(http.MethodPut, path, strings.NewReader(content)))
}

func assertBlob(t *testing.T, env *registrytest.Env, key, want string) {
	t.Helper()
	if got := env.Blob(t, key); got != want {
		t.Fatalf("blob %q: got %q, want %q", key, got, want)
	}
}

func TestHandleUploadPreventsOverwritingPublishedFiles(t *testing.T) {
	for _, ext := range []string{".info", ".mod", ".zip"} {
		t.Run(ext, func(t *testing.T) {
			env := newEnv(t)
			path := "/example.com/victim/@v/v1.0.0" + ext

			registrytest.ExpectStatus(t, upload(env, path, "original"), http.StatusCreated)
			if rec := upload(env, path, "tampered"); rec.Code != http.StatusConflict {
				t.Errorf("re-upload: expected 409, got %d: %s", rec.Code, rec.Body.String())
			}
			assertBlob(t, env, "10/example.com/victim/v1.0.0"+ext, "original")
		})
	}
}

func TestHandleUploadValidatesTarget(t *testing.T) {
	tests := []struct {
		name, path string
		want       int
	}{
		{"dot segment in module path", "/example.com/./victim/@v/v1.0.0.zip", http.StatusBadRequest},
		{"parent segment in module path", "/example.com/x/../victim/@v/v1.0.0.zip", http.StatusBadRequest},
		{"double slash in module path", "/example.com//victim/@v/v1.0.0.zip", http.StatusBadRequest},
		{"unescaped uppercase module path", "/example.com/Victim/@v/v1.0.0.zip", http.StatusBadRequest},
		{"dot segment in version", "/example.com/victim/@v/./v1.0.0.zip", http.StatusBadRequest},
		{"unescaped uppercase version", "/example.com/victim/@v/V1.0.0.zip", http.StatusBadRequest},
		{"version that is not semver", "/example.com/victim/@v/main.zip", http.StatusBadRequest},
		{"version that is not canonical", "/example.com/victim/@v/v1.0.zip", http.StatusBadRequest},
		{"major version without path suffix", "/example.com/victim/@v/v2.0.0.zip", http.StatusBadRequest},

		{"new version", "/example.com/victim/@v/v1.0.1.zip", http.StatusCreated},
		{"escaped uppercase module path", "/example.com/!victim/@v/v1.0.0.zip", http.StatusCreated},
		{"escaped uppercase pre-release", "/example.com/victim/@v/v1.0.0-!beta.1.zip", http.StatusCreated},
		{"major version suffix", "/example.com/victim/v2/@v/v2.0.0.zip", http.StatusCreated},
		{"incompatible version", "/example.com/victim/@v/v2.0.0+incompatible.zip", http.StatusCreated},
		{"pseudo-version", "/example.com/victim/@v/v0.0.0-20230101000000-abcdefabcdef.zip", http.StatusCreated},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t)
			registrytest.ExpectStatus(t, upload(env, "/example.com/victim/@v/v1.0.0.zip", "original"), http.StatusCreated)
			if rec := upload(env, tc.path, "second"); rec.Code != tc.want {
				t.Errorf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			assertBlob(t, env, "10/example.com/victim/v1.0.0.zip", "original")
		})
	}
}
