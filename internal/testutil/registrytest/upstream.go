package registrytest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Upstream is a fake public registry that records the paths it is asked for.
type Upstream struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

// NewUpstream starts a server that is closed when the test ends. The handler
// can link to the server itself with "http://" + r.Host.
func NewUpstream(t *testing.T, handler http.HandlerFunc) *Upstream {
	t.Helper()
	u := &Upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.requests = append(u.requests, r.URL.Path)
		u.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

// StaticUpstream serves a fixed body for each path and 404 for any other. Use
// NewUpstream for other statuses, headers or logic.
func StaticUpstream(t *testing.T, bodies map[string]string) *Upstream {
	t.Helper()
	return NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	})
}

// TakeRequests returns the paths requested since the last call.
func (u *Upstream) TakeRequests() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.requests
	u.requests = nil
	return r
}
