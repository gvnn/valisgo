package pypi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
	return s.pkgs[normalizedName], nil
}

func (s *memPackageStore) Create(pkg *domain.Package) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	pkg.ID = s.seq
	s.pkgs[pkg.NormalizedName] = pkg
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
	// Separate host simulating files.pythonhosted.org vs pypi.org
	fileHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/packages/is_odd-1.0.0-py3-none-any.whl" {
			w.Write([]byte("wheel-bytes"))
			return
		}
		http.NotFound(w, r)
	}))
	defer fileHost.Close()

	evilCalled := false
	evilHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilCalled = true
		w.Write([]byte("secret-metadata"))
	}))
	defer evilHost.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/simple/is-odd/" {
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			json.NewEncoder(w).Encode(SimplePackageResponse{
				Meta: SimpleMeta{APIVersion: "1.1"},
				Name: "is-odd",
				Files: []SimpleFile{
					{
						Filename: "is_odd-1.0.0-py3-none-any.whl",
						URL:      fileHost.URL + "/packages/is_odd-1.0.0-py3-none-any.whl",
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	st := newMemStorage()
	proto := NewPyPIProtocol(newMemPackageStore(), newMemPackageFileStore(), st, proxy.NewCacheService(st))
	router := proto.MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mypypi", Format: domain.FormatPyPI}
	repo := &domain.Repository{ID: 10, Name: "pypi-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstream.URL}

	// Verify metadata link does not include upstream query parameter
	metaReq := withCtx(httptest.NewRequest(http.MethodGet, "/simple/is_odd/", nil), reg, repo)
	metaReq.Header.Set("Accept", "application/vnd.pypi.simple.v1+json")
	metaRec := httptest.NewRecorder()
	router.ServeHTTP(metaRec, metaReq)

	if metaRec.Code != http.StatusOK {
		t.Fatalf("metadata expected 200, got %d: %s", metaRec.Code, metaRec.Body.String())
	}
	if strings.Contains(metaRec.Body.String(), "upstream=") {
		t.Fatalf("metadata response should not expose upstream query param: %s", metaRec.Body.String())
	}

	// Attempt SSRF by injecting ?upstream=<evilHost>
	dlReq := withCtx(
		httptest.NewRequest(http.MethodGet, "/packages/is_odd-1.0.0-py3-none-any.whl?pkg=is-odd&upstream="+evilHost.URL, nil),
		reg, repo,
	)
	dlRec := httptest.NewRecorder()
	router.ServeHTTP(dlRec, dlReq)

	if evilCalled {
		t.Fatal("SSRF: evil host was contacted")
	}
	if dlRec.Code != http.StatusOK {
		t.Fatalf("download expected 200, got %d: %s", dlRec.Code, dlRec.Body.String())
	}
	if dlRec.Body.String() != "wheel-bytes" {
		t.Fatalf("expected wheel-bytes, got %q", dlRec.Body.String())
	}
}

func TestProxyDownloadRejectsInvalidPkgAndUnknownFilename(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/simple/is-odd/" {
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			json.NewEncoder(w).Encode(SimplePackageResponse{
				Meta: SimpleMeta{APIVersion: "1.1"},
				Name: "is-odd",
				Files: []SimpleFile{
					{Filename: "is_odd-1.0.0-py3-none-any.whl", URL: "https://files.pythonhosted.org/is_odd-1.0.0-py3-none-any.whl"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	st := newMemStorage()
	proto := NewPyPIProtocol(newMemPackageStore(), newMemPackageFileStore(), st, proxy.NewCacheService(st))
	router := proto.MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mypypi", Format: domain.FormatPyPI}
	repo := &domain.Repository{ID: 10, Name: "pypi-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstream.URL}

	t.Run("missing pkg returns 400", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/packages/is_odd-1.0.0-py3-none-any.whl", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("path traversal pkg returns 400", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/packages/foo.whl?pkg=../../etc/passwd", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("unknown filename returns 404", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/packages/not-listed.whl?pkg=is-odd", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})
}

func TestProxyDownloadReturnsErrorStatusOnUpstreamFailure(t *testing.T) {
	fileHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing.whl":
			http.Error(w, "not found", http.StatusNotFound)
		case "/broken.whl":
			http.Error(w, "upstream error", http.StatusInternalServerError)
		}
	}))
	defer fileHost.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/simple/is-odd/" {
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			json.NewEncoder(w).Encode(SimplePackageResponse{
				Meta: SimpleMeta{APIVersion: "1.1"},
				Name: "is-odd",
				Files: []SimpleFile{
					{Filename: "missing.whl", URL: fileHost.URL + "/missing.whl"},
					{Filename: "broken.whl", URL: fileHost.URL + "/broken.whl"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	st := newMemStorage()
	proto := NewPyPIProtocol(newMemPackageStore(), newMemPackageFileStore(), st, proxy.NewCacheService(st))
	router := proto.MountRoutes()

	reg := &domain.Registry{ID: 1, Name: "mypypi", Format: domain.FormatPyPI}
	repo := &domain.Repository{ID: 11, Name: "pypi-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstream.URL}

	t.Run("upstream 404 returns 404", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/packages/missing.whl?pkg=is-odd", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("upstream 500 returns 502", func(t *testing.T) {
		req := withCtx(httptest.NewRequest(http.MethodGet, "/packages/broken.whl?pkg=is-odd", nil), reg, repo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", rec.Code)
		}
	})
}
