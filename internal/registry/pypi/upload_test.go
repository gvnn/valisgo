package pypi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"gocloud.dev/blob/fileblob"
)

type uploadPackageStore struct {
	domain.PackageStore
	pkgs []*domain.Package
}

func (s *uploadPackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	for _, p := range s.pkgs {
		if p.NormalizedName == name && p.RepositoryID == repoID {
			return p, nil
		}
	}
	return nil, nil
}

func (s *uploadPackageStore) Create(pkg *domain.Package) error {
	pkg.ID = uint(len(s.pkgs) + 1)
	s.pkgs = append(s.pkgs, pkg)
	return nil
}

// uploadFileStore holds the files of a single repository. With hideExisting
// set, lookups miss but Create still hits the unique index, as happens when
// another upload commits between the check and the insert.
type uploadFileStore struct {
	domain.PackageFileStore
	files        []*domain.PackageFile
	hideExisting bool
}

func (s *uploadFileStore) find(match func(*domain.PackageFile) bool) *domain.PackageFile {
	for _, f := range s.files {
		if match(f) {
			return f
		}
	}
	return nil
}

func (s *uploadFileStore) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	if s.hideExisting {
		return nil, nil
	}
	return s.find(func(f *domain.PackageFile) bool { return f.Filename == filename && f.PackageID == packageID }), nil
}

func (s *uploadFileStore) GetByFilenameAndRepository(filename string, _ uint) (*domain.PackageFile, error) {
	if s.hideExisting {
		return nil, nil
	}
	return s.find(func(f *domain.PackageFile) bool { return f.Filename == filename }), nil
}

func (s *uploadFileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	var files []*domain.PackageFile
	for _, f := range s.files {
		if f.PackageID == packageID && !s.hideExisting {
			files = append(files, f)
		}
	}
	return files, nil
}

func (s *uploadFileStore) Create(file *domain.PackageFile) error {
	if s.find(func(f *domain.PackageFile) bool {
		return f.Filename == file.Filename && f.PackageID == file.PackageID
	}) != nil {
		return errors.New("duplicate key value violates unique constraint")
	}
	s.files = append(s.files, file)
	return nil
}

// newUploadStorage uses real file storage because in-memory storage compares
// keys exactly and would hide names that resolve to the same file.
func newUploadStorage(t *testing.T) storage.Storage {
	t.Helper()
	bucket, err := fileblob.OpenBucket(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("failed to open bucket: %v", err)
	}
	t.Cleanup(func() { bucket.Close() })
	return storage.NewBlobStorage(bucket)
}

func readBlob(t *testing.T, st storage.Storage, key string) string {
	t.Helper()
	rc, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("failed to read blob %q: %v", key, err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("failed to read blob %q: %v", key, err)
	}
	return string(got)
}

func send(router http.Handler, req *http.Request) *httptest.ResponseRecorder {
	repo := &domain.Repository{ID: 10, Name: "local", Type: domain.RepositoryTypeLocal}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), domain.RepoCtxKey, repo)))
	return rec
}

func uploadRequest(t *testing.T, name, version, filename, content string) *http.Request {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for k, v := range map[string]string{":action": "file_upload", "name": name, "version": version} {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := w.CreateFormFile("content", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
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
			st := newUploadStorage(t)
			router := NewPyPIProtocol(&uploadPackageStore{}, &uploadFileStore{}, st, proxy.NewCacheService(st)).MountRoutes()

			if rec := send(router, uploadRequest(t, tc.first, tc.firstVersion, tc.published, "original")); rec.Code != http.StatusOK {
				t.Fatalf("initial upload: expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if rec := send(router, uploadRequest(t, tc.name, tc.version, tc.filename, "second")); rec.Code != tc.want {
				t.Errorf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if got := readBlob(t, st, "10/"+tc.published); got != "original" {
				t.Errorf("published blob was overwritten: got %q", got)
			}
		})
	}
}

func TestHandleUploadKeepsBlobWhenMetadataInsertFails(t *testing.T) {
	st := newUploadStorage(t)
	files := &uploadFileStore{}
	router := NewPyPIProtocol(&uploadPackageStore{}, files, st, proxy.NewCacheService(st)).MountRoutes()

	if rec := send(router, uploadRequest(t, "victim", "1.0", "victim-1.0.tar.gz", "content")); rec.Code != http.StatusOK {
		t.Fatalf("initial upload: expected 200, got %d", rec.Code)
	}
	files.hideExisting = true
	if rec := send(router, uploadRequest(t, "victim", "1.0", "victim-1.0.tar.gz", "content")); rec.Code != http.StatusInternalServerError {
		t.Fatalf("racing upload: expected 500, got %d", rec.Code)
	}
	if got := readBlob(t, st, "10/victim-1.0.tar.gz"); got != "content" {
		t.Errorf("unexpected blob content %q", got)
	}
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
