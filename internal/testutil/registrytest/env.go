// Package registrytest sets up registry protocols for tests, without a
// database. It must not import the protocol packages, so that their own tests
// can use it.
//
// A test sends requests to a repository and checks the responses:
//
//	env, local := newEnv(t), registrytest.Local()
//	env.Put(local, "/app.bin", "content").ExpectStatus(t, http.StatusCreated)
//	env.Get(local, "/app.bin").ExpectResponse(t, http.StatusOK, "content")
//	env.ExpectBlob(t, "10/app.bin", "content")
//
// To make a dependency fail, set the error it should return, such as
// env.Storage.PutErr or env.Files.CreateErr.
package registrytest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
	"valisgo/internal/storage"

	"gocloud.dev/blob/fileblob"
)

// IDs of the repositories made by Local, Proxy and Virtual. Blob keys start
// with them.
const (
	LocalID   = 10
	ProxyID   = 11
	VirtualID = 12
)

// Client sends requests to a protocol router the way the server does, with the
// registry and repository in the request context.
type Client struct {
	Router   http.Handler
	Registry *domain.Registry
}

func (c *Client) Do(repo *domain.Repository, req *http.Request) *Response {
	ctx := context.WithValue(req.Context(), domain.RegistryCtxKey, c.Registry)
	ctx = context.WithValue(ctx, domain.RepoCtxKey, repo)
	rec := httptest.NewRecorder()
	c.Router.ServeHTTP(rec, req.WithContext(ctx))
	uri := req.RequestURI
	if uri == "" { // only httptest.NewRequest sets it
		uri = req.URL.RequestURI()
	}
	return &Response{
		ResponseRecorder: rec,
		request:          fmt.Sprintf("%s %s (%s repository)", req.Method, uri, repo.Type),
	}
}

func (c *Client) Get(repo *domain.Repository, path string) *Response {
	return c.Do(repo, httptest.NewRequest(http.MethodGet, path, nil))
}

func (c *Client) Put(repo *domain.Repository, path, body string) *Response {
	return c.Do(repo, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
}

// Env holds the dependencies of a protocol. The caller sets Router:
//
//	env := registrytest.New(t, domain.FormatNPM)
//	env.Router = NewNPMProtocol(env.Packages, env.Files, env.Storage, env.Cache).MountRoutes()
//	rec := env.Get(registrytest.Local(), "/is-odd")
type Env struct {
	Client
	Packages *PackageStore
	Files    *FileStore
	Storage  *Storage
	Cache    *proxy.CacheService
}

// New uses real file storage because in-memory storage compares keys exactly
// and would hide names that resolve to the same file.
func New(t *testing.T, format domain.RegistryFormat) *Env {
	t.Helper()
	bucket, err := fileblob.OpenBucket(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("failed to open bucket: %v", err)
	}
	t.Cleanup(func() { bucket.Close() })

	st := &Storage{Storage: storage.NewBlobStorage(bucket), bucket: bucket}
	packages := &PackageStore{}
	return &Env{
		Client:   Client{Registry: &domain.Registry{ID: 1, Name: "test-" + string(format), Format: format}},
		Packages: packages,
		Files:    &FileStore{packages: packages},
		Storage:  st,
		Cache:    proxy.NewCacheService(st),
	}
}

// Blob returns the content stored under key.
func (e *Env) Blob(t testing.TB, key string) string {
	t.Helper()
	rc, err := e.Storage.Get(context.Background(), key)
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

// ExpectBlob stops the test unless content is stored under key.
func (e *Env) ExpectBlob(t testing.TB, key, content string) {
	t.Helper()
	if got := e.Blob(t, key); got != content {
		t.Fatalf("blob %q: got %q, want %q", key, got, content)
	}
}

// ExpectNothingStored checks that there are no packages, file records or blobs,
// including cached metadata.
func (e *Env) ExpectNothingStored(t testing.TB) {
	t.Helper()
	for _, p := range e.Packages.All() {
		t.Errorf("unexpected package record: %+v", *p)
	}
	for _, f := range e.Files.All() {
		t.Errorf("unexpected file record: %+v", *f)
	}
	for _, key := range e.Storage.keys(t) {
		t.Errorf("unexpected blob: %q", key)
	}
}

func Local() *domain.Repository {
	return &domain.Repository{ID: LocalID, Name: "local", Type: domain.RepositoryTypeLocal}
}

func Proxy(upstreamURL string) *domain.Repository {
	return &domain.Repository{ID: ProxyID, Name: "proxy", Type: domain.RepositoryTypeProxy, UpstreamURL: upstreamURL}
}

// Virtual returns a virtual repository with members in order of priority.
func Virtual(members ...*domain.Repository) *domain.Repository {
	repo := &domain.Repository{ID: VirtualID, Name: "virtual", Type: domain.RepositoryTypeVirtual}
	for i, m := range members {
		repo.VirtualMembers = append(repo.VirtualMembers, domain.VirtualRepoMember{MemberRepo: *m, Priority: i + 1})
	}
	return repo
}

// MultipartRequest builds a POST request that uploads one file.
func MultipartRequest(t *testing.T, path string, fields map[string]string, fileField, filename, content string) *http.Request {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := w.CreateFormFile(fileField, filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(fw, content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}
