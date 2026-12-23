package npm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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
