package registrytest

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"valisgo/internal/domain"
)

// recorder collects failures instead of failing the test.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

// failures returns what check reports.
func failures(check func(t testing.TB)) string {
	r := &recorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		check(r)
	}()
	<-done
	return strings.Join(r.failures, "\n")
}

func newEchoEnv(t *testing.T) *Env {
	env := New(t, domain.FormatFile)
	env.Router = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("body"))
	})
	return env
}

func TestResponseChecks(t *testing.T) {
	rec := newEchoEnv(t).Get(Local(), "/a%2fb?q=1")
	const got = `GET /a%2fb?q=1 (local repository): got 418 "body"`

	tests := []struct {
		name  string
		check func(t testing.TB)
		want  string
	}{
		{"same status", func(t testing.TB) { rec.ExpectStatus(t, 418) }, ""},
		{"other status", func(t testing.TB) { rec.ExpectStatus(t, 200) }, got + ", want 200"},
		{"same response", func(t testing.TB) { rec.ExpectResponse(t, 418, "body") }, ""},
		{"other body", func(t testing.TB) { rec.ExpectResponse(t, 418, "other") }, got + `, want 418 "other"`},
		{"JSON with another status", func(t testing.TB) { DecodeJSON[any](t, rec) }, got + ", want 200"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := failures(tc.check); got != tc.want {
				t.Errorf("got failure %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDecodeJSON(t *testing.T) {
	env := New(t, domain.FormatFile)
	env.Router = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.URL.Query().Get("body")))
	})

	if got := DecodeJSON[map[string]int](t, env.Get(Local(), "/?body={%22a%22:1}")); got["a"] != 1 {
		t.Errorf("got %v, want a = 1", got)
	}
	for _, body := range []string{"not-json", `["wrong-type"]`, ""} {
		rec := env.Get(Local(), "/?body="+url.QueryEscape(body))
		got := failures(func(t testing.TB) { DecodeJSON[map[string]int](t, rec) })
		if want := rec.String() + ", want valid JSON: "; !strings.HasPrefix(got, want) {
			t.Errorf("body %q: got failure %q, want prefix %q", body, got, want)
		}
	}
}

// http.NewRequest leaves RequestURI empty, unlike httptest.NewRequest.
func TestResponseNamesClientRequest(t *testing.T) {
	req, err := http.NewRequest(http.MethodPut, "http://example.com/a%2fb?q=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	const want = `PUT /a%2fb?q=1 (local repository): got 418 "body"`
	if got := newEchoEnv(t).Do(Local(), req).String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExpectNothingStored(t *testing.T) {
	tests := []struct {
		name  string
		store func(env *Env) error
		want  string
	}{
		{"nothing", func(env *Env) error { return nil }, ""},
		{"package", func(env *Env) error { return env.Packages.Create(&domain.Package{Name: "pkg"}) }, "unexpected package record"},
		{"file", func(env *Env) error { return env.Files.Create(&domain.PackageFile{Filename: "f"}) }, "unexpected file record"},
		{"blob", func(env *Env) error { return env.Storage.Put(t.Context(), "10/dir/f", strings.NewReader("x")) }, `unexpected blob: "10/dir/f"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newEchoEnv(t)
			if err := tc.store(env); err != nil {
				t.Fatal(err)
			}
			got := failures(func(t testing.TB) { env.ExpectNothingStored(t) })
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("got failure %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStoragePutErr(t *testing.T) {
	env := newEchoEnv(t)
	env.Storage.PutErr = errors.New("disk full")
	if err := env.Storage.Put(t.Context(), "key", strings.NewReader("x")); !errors.Is(err, env.Storage.PutErr) {
		t.Errorf("got %v, want %v", err, env.Storage.PutErr)
	}
	env.ExpectNothingStored(t)
}

func TestDoNamesRequest(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("body"))
	})
	rec := Do(handler, httptest.NewRequest(http.MethodPost, "/registries", nil))
	if got, want := rec.String(), `POST /registries: got 418 "body"`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRegistryStore(t *testing.T) {
	s := &RegistryStore{}
	if got, err := s.All(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty All() = (%#v, %v), want non-nil empty slice", got, err)
	}

	reg := &domain.Registry{Name: "r1"}
	if err := s.Create(reg); err != nil {
		t.Fatal(err)
	}
	if reg.ID != 1 || reg.Format != domain.FormatFile {
		t.Fatalf("unexpected defaults: %+v", reg)
	}
	if err := s.Create(&domain.Registry{Name: "r1"}); !errors.Is(err, errDuplicateKey) {
		t.Errorf("duplicate Create: got %v, want errDuplicateKey", err)
	}

	explicit := &domain.Registry{ID: 99, Name: "r99"}
	if err := s.Create(explicit); err != nil {
		t.Fatalf("explicit ID Create failed: %v", err)
	}
	if explicit.ID != 99 {
		t.Errorf("explicit ID was overwritten: got %d, want 99", explicit.ID)
	}
	if err := s.Create(&domain.Registry{ID: 99, Name: "other"}); !errors.Is(err, errDuplicateKey) {
		t.Errorf("duplicate ID Create: got %v, want errDuplicateKey", err)
	}
	auto := &domain.Registry{Name: "r100"}
	if err := s.Create(auto); err != nil || auto.ID != 100 {
		t.Errorf("auto ID after explicit 99: got (%d, %v), want 100", auto.ID, err)
	}

	if got, err := s.GetByName("r1"); err != nil || got != reg {
		t.Errorf("GetByName(r1) = (%+v, %v), want %+v", got, err, reg)
	}
	if got, err := s.GetByName("missing"); err != nil || got != nil {
		t.Errorf("GetByName(missing) = (%+v, %v), want nil", got, err)
	}

	dbErr := errors.New("db down")
	s.AllErr, s.GetErr, s.CreateErr = dbErr, dbErr, dbErr
	if _, err := s.All(); !errors.Is(err, dbErr) {
		t.Errorf("All: got %v, want %v", err, dbErr)
	}
	if _, err := s.GetByName("r1"); !errors.Is(err, dbErr) {
		t.Errorf("GetByName: got %v, want %v", err, dbErr)
	}
	if err := s.Create(&domain.Registry{Name: "r2"}); !errors.Is(err, dbErr) {
		t.Errorf("Create: got %v, want %v", err, dbErr)
	}
}

func TestRepositoryStore(t *testing.T) {
	s := &RepositoryStore{}
	if got, err := s.All(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty All() = (%#v, %v), want non-nil empty slice", got, err)
	}
	if got, err := s.ListByRegistryID(1); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty ListByRegistryID(1) = (%#v, %v), want non-nil empty slice", got, err)
	}

	repo1 := &domain.Repository{Name: "local", RegistryID: 1}
	repo2 := &domain.Repository{Name: "local", RegistryID: 2, Type: domain.RepositoryTypeProxy}
	if err := s.Create(repo1); err != nil {
		t.Fatal(err)
	}
	if repo1.ID != 1 || repo1.Type != domain.RepositoryTypeLocal {
		t.Fatalf("unexpected defaults: %+v", repo1)
	}
	if err := s.Create(repo2); err != nil {
		t.Fatalf("same name in another registry should succeed: %v", err)
	}
	if err := s.Create(&domain.Repository{Name: "local", RegistryID: 1}); !errors.Is(err, errDuplicateKey) {
		t.Errorf("duplicate Create: got %v, want errDuplicateKey", err)
	}

	explicit := &domain.Repository{ID: 50, Name: "custom", RegistryID: 1}
	if err := s.Create(explicit); err != nil {
		t.Fatalf("explicit ID Create failed: %v", err)
	}
	if explicit.ID != 50 {
		t.Errorf("explicit ID was overwritten: got %d, want 50", explicit.ID)
	}
	if err := s.Create(&domain.Repository{ID: 50, Name: "other", RegistryID: 2}); !errors.Is(err, errDuplicateKey) {
		t.Errorf("duplicate ID Create: got %v, want errDuplicateKey", err)
	}

	if got, err := s.ListByRegistryID(1); err != nil || len(got) != 2 || got[0] != repo1 || got[1] != explicit {
		t.Errorf("ListByRegistryID(1) = (%+v, %v), want [%+v, %+v]", got, err, repo1, explicit)
	}

	dbErr := errors.New("db down")
	s.AllErr, s.GetErr, s.ListErr, s.CreateErr = dbErr, dbErr, dbErr, dbErr
	if _, err := s.All(); !errors.Is(err, dbErr) {
		t.Errorf("All: got %v, want %v", err, dbErr)
	}
	if _, err := s.GetByNameAndRegistryID("local", 1); !errors.Is(err, dbErr) {
		t.Errorf("GetByNameAndRegistryID: got %v, want %v", err, dbErr)
	}
	if _, err := s.ListByRegistryID(1); !errors.Is(err, dbErr) {
		t.Errorf("ListByRegistryID: got %v, want %v", err, dbErr)
	}
	if err := s.Create(&domain.Repository{Name: "other", RegistryID: 1}); !errors.Is(err, dbErr) {
		t.Errorf("Create: got %v, want %v", err, dbErr)
	}
}
