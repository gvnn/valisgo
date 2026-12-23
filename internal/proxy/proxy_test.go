package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockStorage struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func newMockStorage() *mockStorage {
	return &mockStorage{data: make(map[string][]byte)}
}

func (m *mockStorage) Put(ctx context.Context, key string, data io.Reader) error {
	b, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = b
	return nil
}

type nopCloser struct {
	io.Reader
}

func (nopCloser) Close() error { return nil }

func (m *mockStorage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if b, ok := m.data[key]; ok {
		return nopCloser{bytes.NewReader(b)}, nil
	}
	return nil, fmt.Errorf("not found")
}

func (m *mockStorage) Delete(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return nil
}

func (m *mockStorage) content(key string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return string(m.data[key])
}

func TestFetchMetadata(t *testing.T) {
	st := newMockStorage()
	svc := NewCacheService(st)

	var upstreamCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Header.Get("Accept") == "application/json" {
			w.Write([]byte(`{"test":"upstream-content"}`))
		} else {
			w.Write([]byte("upstream-content"))
		}
	}))
	defer ts.Close()

	// First call: cache miss, fetches synchronously
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	
	content, err := svc.FetchMetadata(req.Context(), "test-key", ts.URL, map[string]string{"Accept": "application/json"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if string(content) != `{"test":"upstream-content"}` {
		t.Fatalf("expected '{\"test\":\"upstream-content\"}', got '%s'", string(content))
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("expected 1 upstream call, got %d", got)
	}
	
	// Ensure it was saved in storage
	if got := st.content("test-key"); got != `{"test":"upstream-content"}` {
		t.Fatalf("not correctly saved in storage: %q", got)
	}

	// Change upstream response to test background revalidation
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Write([]byte(`{"test":"new-upstream-content"}`))
	}))
	defer ts2.Close()

	// Second call: cache hit, serves from cache, revalidates asynchronously
	content2, err := svc.FetchMetadata(req.Context(), "test-key", ts2.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if string(content2) != `{"test":"upstream-content"}` { // Should still return old cached content
		t.Fatalf("expected cached '{\"test\":\"upstream-content\"}', got '%s'", string(content2))
	}

	// The background revalidation should update the cache
	const want = `{"test":"new-upstream-content"}`
	deadline := time.Now().Add(5 * time.Second)
	for st.content("test-key") != want {
		if time.Now().After(deadline) {
			t.Fatalf("cache was not updated by revalidation: %s", st.content("test-key"))
		}
		time.Sleep(5 * time.Millisecond)
	}

	if got := upstreamCalls.Load(); got != 2 {
		t.Fatalf("expected 2 upstream calls (1 sync, 1 async), got %d", got)
	}
}

func TestStreamAndSave(t *testing.T) {
	st := newMockStorage()
	svc := NewCacheService(st)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte("artifact-bytes"))
	}))
	defer ts.Close()

	w := httptest.NewRecorder()
	
	var savedBytes []byte
	saveFn := func(r io.Reader, contentLength int64) error {
		b, err := io.ReadAll(r)
		savedBytes = b
		return err
	}

	err := svc.StreamAndSave(context.Background(), w, ts.URL, saveFn)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if w.Body.String() != "artifact-bytes" {
		t.Fatalf("expected 'artifact-bytes', got '%s'", w.Body.String())
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("expected content type header")
	}
	if string(savedBytes) != "artifact-bytes" {
		t.Fatalf("expected 'artifact-bytes' saved, got '%s'", string(savedBytes))
	}
}

func TestStreamAndSaveUpstreamStatusError(t *testing.T) {
	st := newMockStorage()
	svc := NewCacheService(st)

	tests := []struct {
		name           string
		statusCode     int
		expectNotFound bool
	}{
		{name: "404 not found", statusCode: http.StatusNotFound, expectNotFound: true},
		{name: "410 gone", statusCode: http.StatusGone, expectNotFound: true},
		{name: "500 server error", statusCode: http.StatusInternalServerError, expectNotFound: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "upstream failure", tc.statusCode)
			}))
			defer ts.Close()

			w := httptest.NewRecorder()
			err := svc.StreamAndSave(context.Background(), w, ts.URL, func(r io.Reader, size int64) error {
				t.Fatal("saveFn should not be called on upstream error")
				return nil
			})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := IsUpstreamNotFound(err); got != tc.expectNotFound {
				t.Fatalf("IsUpstreamNotFound(%v) = %v, want %v", err, got, tc.expectNotFound)
			}
		})
	}
}
