package npm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/storage"
	"valisgo/internal/testutil/registrytest"
)

func newEnv(t *testing.T) *registrytest.Env {
	t.Helper()
	env := registrytest.New(t, domain.FormatNPM)
	env.Router = NewNPMProtocol(env.Packages, env.Files, env.Storage, env.Cache).MountRoutes()
	return env
}

func publishRequest(t *testing.T, urlPath, pkgName, version, filename, content string) *http.Request {
	t.Helper()
	payload := PublishPayload{
		Name:     pkgName,
		Versions: map[string]json.RawMessage{version: json.RawMessage(`{}`)},
		Attachments: map[string]Attachment{
			filename: {
				ContentType: "application/octet-stream",
				Data:        base64.StdEncoding.EncodeToString([]byte(content)),
				Length:      len(content),
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("failed to marshal payload: %v", err)
	}
	return httptest.NewRequest(http.MethodPut, urlPath, bytes.NewReader(body))
}

func TestHandleUploadPreventsOverwritingPublishedFiles(t *testing.T) {
	const victimFile = "victim-1.0.0.tgz"
	env, repo := newEnv(t), registrytest.Local()
	registrytest.ExpectStatus(t, env.Do(repo, publishRequest(t, "/victim", "victim", "1.0.0", victimFile, "original")), http.StatusCreated)

	tests := []struct {
		name, pkgName string
		want          int
	}{
		{"republishing same version returns 409 and preserves blob", "victim", http.StatusConflict},
		{"different package reusing existing filename returns 400 and preserves victim blob", "evil", http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.Do(repo, publishRequest(t, "/"+tc.pkgName, tc.pkgName, "1.0.0", victimFile, "tampered"))
			registrytest.ExpectStatus(t, rec, tc.want)
			if got := env.Blob(t, "10/victim/-/"+victimFile); got != "original" {
				t.Fatalf("published blob was overwritten: got %q", got)
			}
		})
	}
}

// "foo" at 1.0.0-2.0.0 and "foo-1.0.0" at 2.0.0 are both valid and share a
// filename, so each package must keep its own file.
func TestPackagesSharingFilenameDoNotCollide(t *testing.T) {
	env, repo := newEnv(t), registrytest.Local()

	const filename = "foo-1.0.0-2.0.0.tgz"
	versions := map[string]string{"foo": "1.0.0-2.0.0", "foo-1.0.0": "2.0.0"}
	for name, version := range versions {
		registrytest.ExpectStatus(t, env.Do(repo, publishRequest(t, "/"+name, name, version, filename, name)), http.StatusCreated)
	}
	for name := range versions {
		registrytest.ExpectResponse(t, env.Get(repo, "/"+name+"/-/"+filename), http.StatusOK, name)
	}
}

func TestHandleUploadValidatesTargetOnFileStorage(t *testing.T) {
	const victimFile = "victim-1.0.0.tgz"

	tests := []struct {
		name, urlPath, pkgName, version, filename string
		want                                      int
	}{
		{"dot segment in filename", "/evil", "evil", "1.0.0", "./" + victimFile, http.StatusBadRequest},
		{"parent segment in filename", "/evil", "evil", "1.0.0", "x/../" + victimFile, http.StatusBadRequest},
		{"uppercase filename", "/evil", "evil", "1.0.0", "Victim-1.0.0.tgz", http.StatusBadRequest},
		{"uppercase package name", "/Victim", "Victim", "1.0.0", "Victim-1.0.0.tgz", http.StatusBadRequest},
		{"payload name differs from URL", "/evil", "victim", "2.0.0", "victim-2.0.0.tgz", http.StatusBadRequest},
		{"filename version not in payload", "/evil", "evil", "1.0.0", "evil-2.0.0.tgz", http.StatusBadRequest},
		{"path in version", "/evil", "evil", "1/../victim-1.0.0", "evil-1/../" + victimFile, http.StatusBadRequest},
		{"valid package", "/other", "other", "1.0.0-Beta.1", "other-1.0.0-Beta.1.tgz", http.StatusCreated},
		{"valid scoped package with encoded slash", "/@scope%2fother", "@scope/other", "1.0.0", "@scope/other-1.0.0.tgz", http.StatusCreated},
		{"valid scoped package with plain slash", "/@scope/other", "@scope/other", "1.0.0", "@scope/other-1.0.0.tgz", http.StatusCreated},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, repo := newEnv(t), registrytest.Local()
			registrytest.ExpectStatus(t, env.Do(repo, publishRequest(t, "/victim", "victim", "1.0.0", victimFile, "original")), http.StatusCreated)
			registrytest.ExpectStatus(t, env.Do(repo, publishRequest(t, tc.urlPath, tc.pkgName, tc.version, tc.filename, "second")), tc.want)
			if got := env.Blob(t, "10/victim/-/"+victimFile); got != "original" {
				t.Fatalf("published blob was overwritten: got %q", got)
			}
		})
	}
}

type failingStorage struct {
	storage.Storage
	putErr error
}

func (s failingStorage) Put(ctx context.Context, key string, data io.Reader) error {
	if s.putErr != nil {
		return s.putErr
	}
	return s.Storage.Put(ctx, key, data)
}

func TestHandleUploadReturnsErrorsOnNoOpAndFailures(t *testing.T) {
	t.Run("deprecate-style request without attachments returns 400", func(t *testing.T) {
		for _, body := range []string{
			`{"name":"pkg","versions":{"1.0.0":{"deprecated":"use 2.0.0"}}}`,
			`{"name":"pkg","versions":{"1.0.0":{}},"_attachments":{}}`,
		} {
			env, repo := newEnv(t), registrytest.Local()
			req := httptest.NewRequest(http.MethodPut, "/pkg", strings.NewReader(body))
			registrytest.ExpectStatus(t, env.Do(repo, req), http.StatusBadRequest)
			if pkg, _ := env.Packages.GetByNormalizedNameAndRepository("pkg", repo.ID); pkg != nil {
				t.Fatalf("expected no package record to be created, got %+v", pkg)
			}
		}
	})

	t.Run("invalid base64 attachment returns 400 and stores nothing", func(t *testing.T) {
		env, repo := newEnv(t), registrytest.Local()
		payload := PublishPayload{
			Name: "pkg",
			Versions: map[string]json.RawMessage{
				"1.0.0": json.RawMessage(`{}`),
				"2.0.0": json.RawMessage(`{}`),
			},
			Attachments: map[string]Attachment{
				"pkg-1.0.0.tgz": {Data: base64.StdEncoding.EncodeToString([]byte("good"))},
				"pkg-2.0.0.tgz": {Data: "!!!not-base64!!!"},
			},
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/pkg", bytes.NewReader(body))
		registrytest.ExpectStatus(t, env.Do(repo, req), http.StatusBadRequest)
		if got := env.Files.All(); len(got) != 0 {
			t.Fatalf("expected no files to be stored, got %+v", got)
		}
	})

	t.Run("storage failure returns 500", func(t *testing.T) {
		env, repo := registrytest.New(t, domain.FormatNPM), registrytest.Local()
		st := failingStorage{Storage: env.Storage, putErr: errors.New("disk full")}
		env.Router = NewNPMProtocol(env.Packages, env.Files, st, env.Cache).MountRoutes()

		rec := env.Do(repo, publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content"))
		registrytest.ExpectStatus(t, rec, http.StatusInternalServerError)
		if got := env.Files.All(); len(got) != 0 {
			t.Fatalf("expected no file record on storage error, got %+v", got)
		}
	})

	t.Run("database failure returns 500", func(t *testing.T) {
		env, repo := newEnv(t), registrytest.Local()
		env.Files.CreateErr = errors.New("database unavailable")

		rec := env.Do(repo, publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content"))
		registrytest.ExpectStatus(t, rec, http.StatusInternalServerError)
	})
}

func TestHandleUploadRejectsNonLocalRepositories(t *testing.T) {
	// Confirm the publish request itself is valid on a local repository.
	env := newEnv(t)
	registrytest.ExpectStatus(t, env.Do(registrytest.Local(), publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content")), http.StatusCreated)

	repos := []*domain.Repository{
		registrytest.Proxy("http://upstream.example"),
		registrytest.Virtual(registrytest.Local()),
		{ID: 13, Name: "other", Type: "hosted"},
	}

	for _, repo := range repos {
		t.Run(string(repo.Type), func(t *testing.T) {
			env := newEnv(t)
			rec := env.Do(repo, publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content"))
			registrytest.ExpectStatus(t, rec, http.StatusBadRequest)
			wantMsg := fmt.Sprintf("cannot upload to %s repository", repo.Type)
			if got := strings.TrimSpace(rec.Body.String()); got != wantMsg {
				t.Fatalf("body = %q, want %q", got, wantMsg)
			}
			if pkg, _ := env.Packages.GetByNormalizedNameAndRepository("pkg", repo.ID); pkg != nil {
				t.Fatalf("expected no package record, got %+v", pkg)
			}
			if files := env.Files.All(); len(files) != 0 {
				t.Fatalf("expected no file records, got %+v", files)
			}
			if rc, err := env.Storage.Get(context.Background(), fmt.Sprintf("%d/pkg/-/pkg-1.0.0.tgz", repo.ID)); err == nil {
				rc.Close()
				t.Fatal("expected no blob to be stored")
			}
		})
	}
}
