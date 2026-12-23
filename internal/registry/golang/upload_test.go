package golang

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"github.com/go-chi/chi/v5"
	"gocloud.dev/blob/fileblob"
)

type memPackageStore struct {
	domain.PackageStore
	pkgs []*domain.Package
}

func (s *memPackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	for _, p := range s.pkgs {
		if p.NormalizedName == name && p.RepositoryID == repoID {
			return p, nil
		}
	}
	return nil, nil
}

func (s *memPackageStore) Create(pkg *domain.Package) error {
	pkg.ID = uint(len(s.pkgs) + 1)
	s.pkgs = append(s.pkgs, pkg)
	return nil
}

type memPackageFileStore struct {
	domain.PackageFileStore
	files []*domain.PackageFile
}

func (s *memPackageFileStore) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	for _, f := range s.files {
		if f.Filename == filename && f.PackageID == packageID {
			return f, nil
		}
	}
	return nil, nil
}

// Create enforces the (package_id, filename) unique index of the real table.
func (s *memPackageFileStore) Create(file *domain.PackageFile) error {
	if existing, _ := s.GetByFilenameAndPackage(file.Filename, file.PackageID); existing != nil {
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

func newUploadRouter(t *testing.T) (chi.Router, storage.Storage) {
	t.Helper()
	st := newUploadStorage(t)
	return NewGoProtocol(&memPackageStore{}, &memPackageFileStore{}, st, proxy.NewCacheService(st)).MountRoutes(), st
}

func upload(router chi.Router, path, content string) *httptest.ResponseRecorder {
	reg := &domain.Registry{ID: 1, Name: "mygo", Format: domain.FormatGo}
	repo := &domain.Repository{ID: 10, Name: "go-local", Type: domain.RepositoryTypeLocal}
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(content))
	ctx := context.WithValue(req.Context(), domain.RegistryCtxKey, reg)
	ctx = context.WithValue(ctx, domain.RepoCtxKey, repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func assertBlob(t *testing.T, st storage.Storage, key, want string) {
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
	if string(got) != want {
		t.Fatalf("blob %q: got %q, want %q", key, got, want)
	}
}

func TestHandleUploadPreventsOverwritingPublishedFiles(t *testing.T) {
	for _, ext := range []string{".info", ".mod", ".zip"} {
		t.Run(ext, func(t *testing.T) {
			router, st := newUploadRouter(t)
			path := "/example.com/victim/@v/v1.0.0" + ext

			if rec := upload(router, path, "original"); rec.Code != http.StatusCreated {
				t.Fatalf("initial upload: expected 201, got %d: %s", rec.Code, rec.Body.String())
			}
			if rec := upload(router, path, "tampered"); rec.Code != http.StatusConflict {
				t.Errorf("re-upload: expected 409, got %d: %s", rec.Code, rec.Body.String())
			}
			assertBlob(t, st, "10/example.com/victim/v1.0.0"+ext, "original")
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
			router, st := newUploadRouter(t)
			if rec := upload(router, "/example.com/victim/@v/v1.0.0.zip", "original"); rec.Code != http.StatusCreated {
				t.Fatalf("initial upload: expected 201, got %d: %s", rec.Code, rec.Body.String())
			}
			if rec := upload(router, tc.path, "second"); rec.Code != tc.want {
				t.Errorf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			assertBlob(t, st, "10/example.com/victim/v1.0.0.zip", "original")
		})
	}
}
