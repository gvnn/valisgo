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

func publishRequest(t *testing.T, urlPath, pkgName, filename string, content []byte) *http.Request {
	t.Helper()
	payload := PublishPayload{
		Name: pkgName,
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
	req1 := withCtx(publishRequest(t, "/victim", "victim", "victim-1.0.0.tgz", []byte("original-tarball")), reg, repo)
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
		req := withCtx(publishRequest(t, "/victim", "victim", "victim-1.0.0.tgz", []byte("tampered-tarball")), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		assertBlobUnchanged(t)
	})

	t.Run("different package reusing existing filename returns 409 and preserves victim blob", func(t *testing.T) {
		req := withCtx(publishRequest(t, "/evil", "evil", "victim-1.0.0.tgz", []byte("evil-tarball")), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		assertBlobUnchanged(t)
	})
}
