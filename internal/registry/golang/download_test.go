package golang

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
)

func TestProxyDownloadCachesPerModule(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/example.com/a/@v/v1.0.0.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("zip of a"))
		case "/example.com/b/@v/v1.0.0.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("zip of b"))
		case "/example.com/a/@v/v1.0.0.mod":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte("module example.com/a"))
		case "/example.com/broken/@v/v1.0.0.zip":
			http.Error(w, "upstream error", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	st := newUploadStorage(t)
	files := &memPackageFileStore{}
	router := NewGoProtocol(&memPackageStore{}, files, st, proxy.NewCacheService(st)).MountRoutes()
	repo := &domain.Repository{ID: 10, Name: "go-proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstream.URL + "/"}

	// Each request runs twice: the first is fetched from upstream, the second
	// must come from the cache with the same response. Errors are not cached.
	tests := []struct {
		path, contentType, body string
		status, upstreamHits    int
	}{
		{"/example.com/a/@v/v1.0.0.zip", "application/zip", "zip of a", http.StatusOK, 1},
		{"/example.com/b/@v/v1.0.0.zip", "application/zip", "zip of b", http.StatusOK, 1},
		{"/example.com/a/@v/v1.0.0.mod", "text/plain; charset=utf-8", "module example.com/a", http.StatusOK, 1},
		{"/example.com/a/@v/v9.9.9.zip", "text/plain; charset=utf-8", "file not found upstream\n", http.StatusNotFound, 2},
		{"/example.com/broken/@v/v1.0.0.zip", "text/plain; charset=utf-8", "bad gateway\n", http.StatusBadGateway, 2},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			hits.Store(0)
			for _, attempt := range []string{"first", "second"} {
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), domain.RepoCtxKey, repo)))
				if rec.Code != tc.status || rec.Body.String() != tc.body {
					t.Errorf("%s request: got %d %q, want %d %q", attempt, rec.Code, rec.Body.String(), tc.status, tc.body)
				}
				if got := rec.Header().Get("Content-Type"); got != tc.contentType {
					t.Errorf("%s request: Content-Type %q, want %q", attempt, got, tc.contentType)
				}
			}
			if got := int(hits.Load()); got != tc.upstreamHits {
				t.Errorf("upstream was called %d times, want %d", got, tc.upstreamHits)
			}
		})
	}

	assertBlob(t, st, "10/example.com/a/v1.0.0.zip", "zip of a")
	assertBlob(t, st, "10/example.com/b/v1.0.0.zip", "zip of b")
	if len(files.files) != 3 {
		t.Fatalf("expected 3 cached files, got %d", len(files.files))
	}
	if f := files.files[0]; f.Version != "v1.0.0" || f.Filename != "v1.0.0.zip" || f.Size != int64(len("zip of a")) || len(f.Hash) != 64 {
		t.Errorf("unexpected file record: %+v", f)
	}
}
