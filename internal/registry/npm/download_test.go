package npm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
)

type memStorage struct {
	mu    sync.RWMutex
	blobs map[string][]byte
}

func newMemStorage() *memStorage {
	return &memStorage{blobs: make(map[string][]byte)}
}

func (m *memStorage) Put(ctx context.Context, key string, data io.Reader) error {
	b, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.blobs[key] = b
	m.mu.Unlock()
	return nil
}

func (m *memStorage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	m.mu.RLock()
	b, ok := m.blobs[key]
	m.mu.RUnlock()
	if !ok {
		return nil, errors.New("not found")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStorage) Delete(ctx context.Context, key string) error {
	m.mu.Lock()
	delete(m.blobs, key)
	m.mu.Unlock()
	return nil
}

type memPackageStore struct {
	mu   sync.Mutex
	pkgs map[string]*domain.Package
	seq  uint
}

func newMemPackageStore() *memPackageStore {
	return &memPackageStore{pkgs: make(map[string]*domain.Package)}
}

func (s *memPackageStore) GetByNormalizedNameAndRepository(normalizedName string, repositoryID uint) (*domain.Package, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pkgs[fmt.Sprintf("%d/%s", repositoryID, normalizedName)], nil
}

func (s *memPackageStore) Create(pkg *domain.Package) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	pkg.ID = s.seq
	s.pkgs[fmt.Sprintf("%d/%s", pkg.RepositoryID, pkg.NormalizedName)] = pkg
	return nil
}

func (s *memPackageStore) ListByRepository(repositoryID uint) ([]*domain.Package, error) {
	return nil, nil
}

func (s *memPackageStore) ListDistinctByVirtualRepository(virtualRepoID uint) ([]*domain.Package, error) {
	return nil, nil
}

type memPackageFileStore struct {
	mu    sync.Mutex
	files map[string]*domain.PackageFile
}

func newMemPackageFileStore() *memPackageFileStore {
	return &memPackageFileStore{files: make(map[string]*domain.PackageFile)}
}

func (s *memPackageFileStore) Create(file *domain.PackageFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[file.Filename] = file
	return nil
}

func (s *memPackageFileStore) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files[filename], nil
}

func (s *memPackageFileStore) GetByFilenameAndRepository(filename string, repositoryID uint) (*domain.PackageFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files[filename], nil
}

func (s *memPackageFileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	return nil, nil
}

func withCtx(req *http.Request, reg *domain.Registry, repo *domain.Repository) *http.Request {
	ctx := context.WithValue(req.Context(), domain.RegistryCtxKey, reg)
	ctx = context.WithValue(ctx, domain.RepoCtxKey, repo)
	return req.WithContext(ctx)
}

func TestProxyDownloadResolvesFromUpstreamMetadataAndIgnoresQueryUpstream(t *testing.T) {
	evilCalled := false
	evilHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilCalled = true
		w.Write([]byte("secret-metadata"))
	}))
	defer evilHost.Close()

	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/is-odd":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"is-odd","versions":{"0.1.0":{"dist":{"tarball":"%s/is-odd/-/is-odd-0.1.0.tgz"}}}}`, upstreamURL)
		case "/is-odd/-/is-odd-0.1.0.tgz":
			w.Write([]byte("tgz-bytes"))
		case "/@types/node":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"@types/node","versions":{"20.0.0":{"dist":{"tarball":"%s/@types/node/-/node-20.0.0.tgz"}}}}`, upstreamURL)
		case "/@types/node/-/node-20.0.0.tgz":
			w.Write([]byte("scoped-tgz-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	st := newMemStorage()
	proto := NewNPMProtocol(newMemPackageStore(), newMemPackageFileStore(), st, proxy.NewCacheService(st))
	router := proto.MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM}
	repo := &domain.Repository{ID: 20, Name: "npm-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstream.URL}

	t.Run("unscoped package ignores forged upstream param", func(t *testing.T) {
		req := withCtx(
			httptest.NewRequest(http.MethodGet, "/is-odd/-/is-odd-0.1.0.tgz?pkg=is-odd&upstream="+evilHost.URL, nil),
			reg, repo,
		)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if evilCalled {
			t.Fatal("SSRF: evil host was contacted")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Body.String() != "tgz-bytes" {
			t.Fatalf("expected tgz-bytes, got %q", rec.Body.String())
		}
	})

	t.Run("scoped package resolves from metadata", func(t *testing.T) {
		req := withCtx(
			httptest.NewRequest(http.MethodGet, "/@types/node/-/node-20.0.0.tgz", nil),
			reg, repo,
		)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Body.String() != "scoped-tgz-bytes" {
			t.Fatalf("expected scoped-tgz-bytes, got %q", rec.Body.String())
		}
	})

	t.Run("unknown tarball returns 404", func(t *testing.T) {
		req := withCtx(
			httptest.NewRequest(http.MethodGet, "/is-odd/-/is-odd-9.9.9.tgz", nil),
			reg, repo,
		)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})
}

func TestProxyDownloadReturnsErrorStatusOnUpstreamFailure(t *testing.T) {
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/is-odd":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"is-odd","versions":{"0.1.0":{"dist":{"tarball":"%s/missing.tgz"}},"0.2.0":{"dist":{"tarball":"%s/broken.tgz"}}}}`, upstreamURL, upstreamURL)
		case "/missing.tgz":
			http.Error(w, "not found", http.StatusNotFound)
		case "/broken.tgz":
			http.Error(w, "upstream error", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	st := newMemStorage()
	proto := NewNPMProtocol(newMemPackageStore(), newMemPackageFileStore(), st, proxy.NewCacheService(st))
	router := proto.MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mynpm", Format: domain.FormatNPM}
	repo := &domain.Repository{ID: 21, Name: "npm-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstream.URL}

	t.Run("upstream 404 returns 404", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/is-odd/-/missing.tgz", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("upstream 500 returns 502", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/is-odd/-/broken.tgz", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", rec.Code)
		}
	})
}

func TestIsValidPackageName(t *testing.T) {
	valid := []string{"is-odd", "lodash", "@types/node", "@my-scope/pkg.js"}
	for _, name := range valid {
		if !isValidPackageName(name) {
			t.Errorf("expected %q to be valid", name)
		}
	}

	invalid := []string{"", ".", "..", "@scope/..", "../secret", "a/b", "@/pkg", "@scope/", "foo?bar=1"}
	for _, name := range invalid {
		if isValidPackageName(name) {
			t.Errorf("expected %q to be invalid", name)
		}
	}
}
