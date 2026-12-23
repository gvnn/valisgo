package npm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"gocloud.dev/blob/fileblob"
)

type repoScopedFileStore struct {
	mu    sync.Mutex
	files []*domain.PackageFile
	pkgs  *memPackageStore
}

func (s *repoScopedFileStore) Create(file *domain.PackageFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files = append(s.files, file)
	return nil
}

func (s *repoScopedFileStore) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		if f.Filename == filename && f.PackageID == packageID {
			return f, nil
		}
	}
	return nil, nil
}

func (s *repoScopedFileStore) GetByFilenameAndRepository(filename string, repositoryID uint) (*domain.PackageFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		if f.Filename != filename {
			continue
		}
		for _, p := range s.pkgs.pkgs {
			if p.ID == f.PackageID && p.RepositoryID == repositoryID {
				return f, nil
			}
		}
	}
	return nil, nil
}

func (s *repoScopedFileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	return nil, nil
}

func publishRequest(t *testing.T, urlPath, pkgName, version, filename string, content []byte) *http.Request {
	t.Helper()
	payload := PublishPayload{
		Name:     pkgName,
		Versions: map[string]json.RawMessage{version: json.RawMessage(`{}`)},
		Attachments: map[string]Attachment{
			filename: {
				ContentType: "application/octet-stream",
				Data:        base64.StdEncoding.EncodeToString(content),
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
	st := newMemStorage()
	pkgStore := newMemPackageStore()
	fileStore := &repoScopedFileStore{pkgs: pkgStore}

	proto := NewNPMProtocol(pkgStore, fileStore, st, proxy.NewCacheService(st))
	router := proto.MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM}
	repo := &domain.Repository{ID: 10, Name: "npm-local", Type: domain.RepositoryTypeLocal}

	// Initial publish succeeds
	req1 := withCtx(publishRequest(t, "/victim", "victim", "1.0.0", "victim-1.0.0.tgz", []byte("original-tarball")), reg, repo)
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("initial publish expected 201, got %d: %s", rec1.Code, rec1.Body.String())
	}

	assertBlobUnchanged := func(t *testing.T) {
		t.Helper()
		rc, err := st.Get(context.Background(), "10/victim-1.0.0.tgz")
		if err != nil {
			t.Fatalf("expected original blob in storage: %v", err)
		}
		defer rc.Close()
		got, _ := io.ReadAll(rc)
		if string(got) != "original-tarball" {
			t.Fatalf("published blob was overwritten: got %q, want %q", string(got), "original-tarball")
		}
	}

	t.Run("republishing same version returns 409 and preserves blob", func(t *testing.T) {
		req := withCtx(publishRequest(t, "/victim", "victim", "1.0.0", "victim-1.0.0.tgz", []byte("tampered-tarball")), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		assertBlobUnchanged(t)
	})

	t.Run("different package reusing existing filename returns 400 and preserves victim blob", func(t *testing.T) {
		req := withCtx(publishRequest(t, "/evil", "evil", "1.0.0", "victim-1.0.0.tgz", []byte("evil-tarball")), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
		assertBlobUnchanged(t)
	})
}

// "foo" at 1.0.0-2.0.0 and "foo-1.0.0" at 2.0.0 are both valid and share a
// filename, so the duplicate check has to cover the whole repository.
func TestHandleUploadRejectsFilenameSharedByTwoPackages(t *testing.T) {
	st := newMemStorage()
	pkgStore := newMemPackageStore()
	router := NewNPMProtocol(pkgStore, &repoScopedFileStore{pkgs: pkgStore}, st, proxy.NewCacheService(st)).MountRoutes()
	reg := &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM}
	repo := &domain.Repository{ID: 10, Name: "npm-local", Type: domain.RepositoryTypeLocal}

	for _, tc := range []struct {
		name, version string
		want          int
	}{
		{"foo", "1.0.0-2.0.0", http.StatusCreated},
		{"foo-1.0.0", "2.0.0", http.StatusConflict},
	} {
		req := withCtx(publishRequest(t, "/"+tc.name, tc.name, tc.version, "foo-1.0.0-2.0.0.tgz", []byte(tc.name)), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("publish %s@%s: expected %d, got %d: %s", tc.name, tc.version, tc.want, rec.Code, rec.Body.String())
		}
	}
}

// Uses real file storage because in-memory storage compares keys exactly and
// would hide names that the filesystem resolves to the same file.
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
			bucket, err := fileblob.OpenBucket(t.TempDir(), nil)
			if err != nil {
				t.Fatalf("failed to open bucket: %v", err)
			}
			defer bucket.Close()
			st := storage.NewBlobStorage(bucket)
			pkgStore := newMemPackageStore()
			router := NewNPMProtocol(pkgStore, &repoScopedFileStore{pkgs: pkgStore}, st, proxy.NewCacheService(st)).MountRoutes()
			reg := &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM}
			repo := &domain.Repository{ID: 10, Name: "npm-local", Type: domain.RepositoryTypeLocal}

			publish := func(urlPath, pkgName, version, filename, content string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, withCtx(publishRequest(t, urlPath, pkgName, version, filename, []byte(content)), reg, repo))
				return rec
			}

			if rec := publish("/victim", "victim", "1.0.0", victimFile, "original"); rec.Code != http.StatusCreated {
				t.Fatalf("initial publish expected 201, got %d: %s", rec.Code, rec.Body.String())
			}
			if rec := publish(tc.urlPath, tc.pkgName, tc.version, tc.filename, "second"); rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}

			rc, err := st.Get(context.Background(), "10/"+victimFile)
			if err != nil {
				t.Fatalf("expected original blob in storage: %v", err)
			}
			defer rc.Close()
			got, err := io.ReadAll(rc)
			if err != nil {
				t.Fatalf("failed to read blob: %v", err)
			}
			if string(got) != "original" {
				t.Fatalf("published blob was overwritten: got %q", got)
			}
		})
	}
}
