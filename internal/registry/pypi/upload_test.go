package pypi

import (
	"errors"
	"net/http"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func newEnv(t *testing.T) *registrytest.Env {
	t.Helper()
	env := registrytest.New(t, domain.FormatPyPI)
	env.Router = NewPyPIProtocol(env.Packages, env.Files, env.Storage, env.Cache).MountRoutes()
	return env
}

func uploadRequest(t *testing.T, name, version, filename, content string) *http.Request {
	t.Helper()
	fields := map[string]string{":action": "file_upload", "name": name, "version": version}
	return registrytest.MultipartRequest(t, "/", fields, "content", filename, content)
}

func TestHandleUploadPreventsOverwritingPublishedFiles(t *testing.T) {
	const wheel = "victim-1.0-py3-none-any.whl"

	tests := []struct {
		label, first, firstVersion, published string
		name, version, filename               string
		want                                  int
	}{
		{"same file", "victim", "1.0", wheel, "victim", "1.0", wheel, http.StatusConflict},
		{"same file in different case", "victim", "1.0", wheel, "victim", "1.0", "Victim-1.0-py3-none-any.whl", http.StatusConflict},
		{"filename of another package", "victim", "1.0", wheel, "evil", "1.0", wheel, http.StatusBadRequest},
		{"filename valid for two packages", "foo", "1.0-2", "foo-1.0-2.tar.gz", "foo-1.0", "2", "foo-1.0-2.tar.gz", http.StatusConflict},
		{"another file of the same version", "victim", "1.0", wheel, "victim", "1.0", "victim-1.0.tar.gz", http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.label, func(t *testing.T) {
			env, local := newEnv(t), registrytest.Local()

			env.Do(local, uploadRequest(t, tc.first, tc.firstVersion, tc.published, "original")).ExpectStatus(t, http.StatusOK)
			if rec := env.Do(local, uploadRequest(t, tc.name, tc.version, tc.filename, "second")); rec.Code != tc.want {
				t.Errorf("%s, want %d", rec, tc.want)
			}
			env.ExpectBlob(t, "10/"+tc.published, "original")
		})
	}
}

func TestHandleUploadKeepsBlobWhenMetadataInsertFails(t *testing.T) {
	env, local := newEnv(t), registrytest.Local()

	env.Do(local, uploadRequest(t, "victim", "1.0", "victim-1.0.tar.gz", "content")).ExpectStatus(t, http.StatusOK)
	env.Files.HideExisting = true
	env.Do(local, uploadRequest(t, "victim", "1.0", "victim-1.0.tar.gz", "content")).ExpectStatus(t, http.StatusInternalServerError)
	env.ExpectBlob(t, "10/victim-1.0.tar.gz", "content")
}

func TestValidateFilename(t *testing.T) {
	tests := []struct {
		filename, name, version string
		want                    error
	}{
		{"requests-2.31.0-py3-none-any.whl", "requests", "2.31.0", nil},
		{"my_package-1.0-py3-none-any.whl", "My.Package", "1.0", nil},
		{"My.Package-1.0.tar.gz", "My.Package", "1.0", nil},
		{"my-package-1.0.zip", "my_package", "1.0", nil},
		{"numpy-2.0.0-1-cp312-cp312-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", "numpy", "2.0.0", nil},
		{"pkg-1.0.0-py2.py3-none-any.whl", "pkg", "1.0", nil},
		{"pkg-1.0rc1.tar.gz", "pkg", "1.0-RC.1", nil},
		{"pkg-1.0.post2.tar.gz", "pkg", "1.0-2", nil},
		{"pkg-1.0.dev0.tar.gz", "pkg", "1.0.dev", nil},
		{"pkg-1.0+ubuntu.1-py3-none-any.whl", "pkg", "1.0+ubuntu-1", nil},
		{"pkg-1!2.0.tar.gz", "pkg", "1!2.0", nil},
		{"pkg-2024.01.05.tar.gz", "pkg", "2024.1.5", nil},
		{"pkg-1.0-py3.8.egg", "pkg", "1.0", nil},

		{"victim-1.0-py3-none-any.whl", "evil", "1.0", errFilenameTarget},
		{"pkg-2.0.tar.gz", "pkg", "1.0", errFilenameTarget},
		{"pkg-10.tar.gz", "pkg", "1", errFilenameTarget},
		{"pkg-1.0a1.tar.gz", "pkg", "1.0", errFilenameTarget},
		{"pkg-1.0+local.tar.gz", "pkg", "1.0", errFilenameTarget},
		{"pkg.tar.gz", "pkg", "1.0", errFilenameTarget},
		{"pkg-1.0.whl", "pkg", "1.0", errInvalidFilename},
		{"pkg-1.0.exe", "pkg", "1.0", errInvalidFilename},
		{"./pkg-1.0.tar.gz", "pkg", "1.0", errInvalidFilename},
		{"x/pkg-1.0.tar.gz", "pkg", "1.0", errInvalidFilename},
		{"pkg-1.0\".tar.gz", "pkg", "1.0", errInvalidFilename},
		{"pkg-latest.tar.gz", "pkg", "latest", errInvalidVersion},
	}
	for _, tc := range tests {
		t.Run(tc.filename, func(t *testing.T) {
			if got := validateFilename(tc.filename, NormalizeName(tc.name), tc.version); !errors.Is(got, tc.want) {
				t.Errorf("validateFilename(%q, %q, %q) = %v, want %v", tc.filename, tc.name, tc.version, got, tc.want)
			}
		})
	}
}

func TestHandleUploadRejectsNonLocalRepositories(t *testing.T) {
	registrytest.CheckRejectsNonLocalUploads(t, newEnv, http.StatusOK, func() *http.Request {
		return uploadRequest(t, "pkg", "1.0.0", "pkg-1.0.0.tar.gz", "content")
	})
}
