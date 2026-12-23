package file

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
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
			st := newUploadStorage(t)
			router := NewFileProtocol(&uploadPackageStore{}, &uploadFileStore{}, st).MountRoutes()

			if rec := send(router, putRequest("/dir/app.bin", "original")); rec.Code != http.StatusCreated {
				t.Fatalf("initial upload: expected 201, got %d: %s", rec.Code, rec.Body.String())
			}
			if rec := send(router, putRequest(tc.path, "second")); rec.Code != tc.want {
				t.Errorf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if got := readBlob(t, st, "10/dir/app.bin"); got != "original" {
				t.Errorf("published blob was overwritten: got %q", got)
			}
		})
	}
}

func TestHandleUploadKeepsBlobWhenMetadataInsertFails(t *testing.T) {
	st := newUploadStorage(t)
	files := &uploadFileStore{}
	router := NewFileProtocol(&uploadPackageStore{}, files, st).MountRoutes()

	if rec := send(router, putRequest("/app.bin", "content")); rec.Code != http.StatusCreated {
		t.Fatalf("initial upload: expected 201, got %d", rec.Code)
	}
	files.hideExisting = true
	if rec := send(router, putRequest("/app.bin", "content")); rec.Code != http.StatusInternalServerError {
		t.Fatalf("racing upload: expected 500, got %d", rec.Code)
	}
	if got := readBlob(t, st, "10/app.bin"); got != "content" {
		t.Errorf("unexpected blob content %q", got)
	}
}
