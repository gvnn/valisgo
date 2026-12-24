package golang

import (
	"context"
	"fmt"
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

func TestHandleUploadRejectsNonLocalRepositories(t *testing.T) {
	// Confirm the upload request itself is valid on a local repository.
	env := newEnv(t)
	registrytest.ExpectStatus(t, upload(env, "/example.com/pkg/@v/v1.0.0.zip", "content"), http.StatusCreated)

	repos := []*domain.Repository{
		registrytest.Proxy("http://upstream.example"),
		registrytest.Virtual(registrytest.Local()),
		{ID: 13, Name: "other", Type: "hosted"},
	}

	for _, repo := range repos {
		t.Run(string(repo.Type), func(t *testing.T) {
			env := newEnv(t)
			req := httptest.NewRequest(http.MethodPut, "/example.com/pkg/@v/v1.0.0.zip", strings.NewReader("content"))
			rec := env.Do(repo, req)
			registrytest.ExpectStatus(t, rec, http.StatusBadRequest)
			wantMsg := fmt.Sprintf("cannot upload to %s repository", repo.Type)
			if got := strings.TrimSpace(rec.Body.String()); got != wantMsg {
				t.Fatalf("body = %q, want %q", got, wantMsg)
			}
			if pkg, _ := env.Packages.GetByNormalizedNameAndRepository("example.com/pkg", repo.ID); pkg != nil {
				t.Fatalf("expected no package record, got %+v", pkg)
			}
			if files := env.Files.All(); len(files) != 0 {
				t.Fatalf("expected no file records, got %+v", files)
			}
			if rc, err := env.Storage.Get(context.Background(), fmt.Sprintf("%d/example.com/pkg/v1.0.0.zip", repo.ID)); err == nil {
				rc.Close()
				t.Fatal("expected no blob to be stored")
			}
		})
	}
}
