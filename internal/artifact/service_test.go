package artifact

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"gocloud.dev/blob/memblob"
)

type memPackages struct {
	domain.PackageStore
	pkgs      []*domain.Package
	createErr error
}

func (s *memPackages) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	for _, p := range s.pkgs {
		if p.NormalizedName == name && p.RepositoryID == repoID {
			return p, nil
		}
	}
	return nil, nil
}

func (s *memPackages) Create(pkg *domain.Package) error {
	if s.createErr != nil {
		return s.createErr
	}
	pkg.ID = uint(len(s.pkgs) + 1)
	s.pkgs = append(s.pkgs, pkg)
	return nil
}

// memFiles holds the files of a single repository.
type memFiles struct {
	domain.PackageFileStore
	mu        sync.Mutex
	files     []*domain.PackageFile
	createErr error
}

func (s *memFiles) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		if f.Filename == filename && f.PackageID == packageID {
			return f, nil
		}
	}
	return nil, nil
}

func (s *memFiles) GetByFilenameAndRepository(filename string, _ uint) (*domain.PackageFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		if f.Filename == filename {
			return f, nil
		}
	}
	return nil, nil
}

func (s *memFiles) Create(file *domain.PackageFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.createErr != nil {
		return s.createErr
	}
	s.files = append(s.files, file)
	return nil
}

func newService(t *testing.T) (*Service, *memFiles, storage.Storage) {
	t.Helper()
	bucket := memblob.OpenBucket(nil)
	t.Cleanup(func() { bucket.Close() })
	st := storage.NewBlobStorage(bucket)
	files := &memFiles{}
	return NewService(&memPackages{}, files, st, proxy.NewCacheService(st)), files, st
}

func readBlob(t *testing.T, st storage.Storage, key string) string {
	t.Helper()
	rc, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("failed to read blob %q: %v", key, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("failed to read blob %q: %v", key, err)
	}
	return string(b)
}

func TestPublish(t *testing.T) {
	const abcSHA256 = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	s, files, st := newService(t)
	f := File{RepositoryID: 1, PackageID: 1, Version: "1.0", Filename: "a.bin", BlobKey: "1/a.bin"}

	if err := s.Publish(context.Background(), f, strings.NewReader("abc")); err != nil {
		t.Fatalf("publish failed: %v", err)
	}
	want := domain.PackageFile{PackageID: 1, Version: "1.0", Filename: "a.bin", BlobKey: "1/a.bin", Size: 3, Hash: abcSHA256}
	if got := *files.files[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("stored record %+v, want %+v", got, want)
	}

	if err := s.Publish(context.Background(), f, strings.NewReader("replaced")); !errors.Is(err, ErrExists) {
		t.Errorf("republish: got %v, want ErrExists", err)
	}
	if got := readBlob(t, st, "1/a.bin"); got != "abc" {
		t.Errorf("blob was overwritten: %q", got)
	}
}

func TestPublishUniqueness(t *testing.T) {
	for _, tc := range []struct {
		name               string
		uniqueInRepository bool
		want               error
	}{
		{"per package", false, nil},
		{"per repository", true, ErrExists},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newService(t)
			first := File{RepositoryID: 1, PackageID: 1, Filename: "v1.zip", BlobKey: "1/a/v1.zip", UniqueInRepository: tc.uniqueInRepository}
			second := first
			second.PackageID, second.BlobKey = 2, "1/b/v1.zip"
			if err := s.Publish(context.Background(), first, strings.NewReader("a")); err != nil {
				t.Fatal(err)
			}
			if err := s.Publish(context.Background(), second, strings.NewReader("b")); !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestPublishKeepsBlobWhenRecordFails(t *testing.T) {
	s, files, st := newService(t)
	files.createErr = errors.New("database unavailable")
	err := s.Publish(context.Background(), File{PackageID: 1, Filename: "a", BlobKey: "1/a"}, strings.NewReader("abc"))
	if !errors.Is(err, files.createErr) {
		t.Fatalf("got %v, want the database error", err)
	}
	if got := readBlob(t, st, "1/a"); got != "abc" {
		t.Errorf("unexpected blob %q", got)
	}
}

func TestEnsurePackage(t *testing.T) {
	packages := &memPackages{}
	s := NewService(packages, &memFiles{}, nil, nil)
	first, err := s.EnsurePackage(1, "My.Pkg", "my-pkg")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.EnsurePackage(1, "my_pkg", "my-pkg")
	if err != nil || again != first {
		t.Errorf("expected the existing package, got %+v, %v", again, err)
	}
	if other, err := s.EnsurePackage(2, "My.Pkg", "my-pkg"); err != nil || other == first {
		t.Errorf("expected a separate package per repository, got %+v, %v", other, err)
	}
	packages.createErr = errors.New("database unavailable")
	if _, err := s.EnsurePackage(1, "new", "new"); !errors.Is(err, packages.createErr) {
		t.Errorf("got %v, want the database error", err)
	}
}

func TestServeMissingBlobDoesNotSendFileHeaders(t *testing.T) {
	s, _, _ := newService(t)
	rec := httptest.NewRecorder()
	s.Serve(rec, httptest.NewRequest(http.MethodGet, "/", nil), &domain.PackageFile{BlobKey: "gone"}, map[string]string{"Content-Disposition": "attachment"})
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Disposition"); got != "" {
		t.Errorf("unexpected Content-Disposition %q", got)
	}
}

func TestFetchAndServeSharesOneDownload(t *testing.T) {
	const clients = 5
	var hits atomic.Int32
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		w.(http.Flusher).Flush() // Send without a Content-Length.
		w.Write([]byte("content"))
	}))
	defer upstream.Close()

	s, files, _ := newService(t)
	f := File{RepositoryID: 1, PackageID: 1, Filename: "a", BlobKey: "1/a"}
	recs := make([]*httptest.ResponseRecorder, clients)
	var wg sync.WaitGroup
	for i := range recs {
		recs[i] = httptest.NewRecorder()
		wg.Go(func() {
			s.FetchAndServe(recs[i], httptest.NewRequest(http.MethodGet, "/", nil), f, upstream.URL, nil)
		})
	}
	// Late clients are served from storage, so the result does not depend on
	// all of them arriving before the release.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	for i, rec := range recs {
		if rec.Code != http.StatusOK || rec.Body.String() != "content" {
			t.Errorf("client %d: got %d %q", i, rec.Code, rec.Body.String())
		}
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream was called %d times, want 1", got)
	}
	if len(files.files) != 1 || files.files[0].Size != int64(len("content")) {
		t.Errorf("expected one record with the real size, got %+v", files.files)
	}
}
