package npm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"valisgo/internal/domain"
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
	env.Do(repo, publishRequest(t, "/victim", "victim", "1.0.0", victimFile, "original")).ExpectStatus(t, http.StatusCreated)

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
			rec.ExpectStatus(t, tc.want)
			env.ExpectBlob(t, "10/victim/-/"+victimFile, "original")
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
		env.Do(repo, publishRequest(t, "/"+name, name, version, filename, name)).ExpectStatus(t, http.StatusCreated)
	}
	for name := range versions {
		env.Get(repo, "/"+name+"/-/"+filename).ExpectResponse(t, http.StatusOK, name)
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
			env.Do(repo, publishRequest(t, "/victim", "victim", "1.0.0", victimFile, "original")).ExpectStatus(t, http.StatusCreated)
			env.Do(repo, publishRequest(t, tc.urlPath, tc.pkgName, tc.version, tc.filename, "second")).ExpectStatus(t, tc.want)
			env.ExpectBlob(t, "10/victim/-/"+victimFile, "original")
		})
	}
}

func TestHandleUploadReturnsErrorsOnNoOpAndFailures(t *testing.T) {
	t.Run("deprecate-style request without attachments returns 400", func(t *testing.T) {
		for _, body := range []string{
			`{"name":"pkg","versions":{"1.0.0":{"deprecated":"use 2.0.0"}}}`,
			`{"name":"pkg","versions":{"1.0.0":{}},"_attachments":{}}`,
		} {
			env, repo := newEnv(t), registrytest.Local()
			env.Put(repo, "/pkg", body).ExpectStatus(t, http.StatusBadRequest)
			env.ExpectNothingStored(t)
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
		env.Put(repo, "/pkg", string(body)).ExpectStatus(t, http.StatusBadRequest)
		env.ExpectNothingStored(t)
	})

	t.Run("storage failure returns 500", func(t *testing.T) {
		env, repo := newEnv(t), registrytest.Local()
		env.Storage.PutErr = errors.New("disk full")

		rec := env.Do(repo, publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content"))
		rec.ExpectStatus(t, http.StatusInternalServerError)
		if got := env.Files.All(); len(got) != 0 {
			t.Fatalf("expected no file record on storage error, got %+v", got)
		}
	})

	t.Run("database failure returns 500", func(t *testing.T) {
		env, repo := newEnv(t), registrytest.Local()
		env.Files.CreateErr = errors.New("database unavailable")

		rec := env.Do(repo, publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content"))
		rec.ExpectStatus(t, http.StatusInternalServerError)
	})
}

func TestHandleUploadRejectsNonLocalRepositories(t *testing.T) {
	registrytest.CheckRejectsNonLocalUploads(t, newEnv, http.StatusCreated, func() *http.Request {
		return publishRequest(t, "/pkg", "pkg", "1.0.0", "pkg-1.0.0.tgz", "content")
	})
}
