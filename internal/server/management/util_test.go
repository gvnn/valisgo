package management

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

type testAPI struct {
	router       http.Handler
	registries   *registrytest.RegistryStore
	repositories *registrytest.RepositoryStore
}

func newTestAPI(t *testing.T) *testAPI {
	t.Helper()
	regs := &registrytest.RegistryStore{}
	repos := &registrytest.RepositoryStore{}
	return &testAPI{
		router:       NewAPIWithStores(regs, repos).MountRoutes(),
		registries:   regs,
		repositories: repos,
	}
}

func (a *testAPI) get(path string) *registrytest.Response {
	return registrytest.Do(a.router, httptest.NewRequest(http.MethodGet, path, nil))
}

func (a *testAPI) post(t *testing.T, path string, body any) *registrytest.Response {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("failed to marshal request body: %v", err)
	}
	return registrytest.Do(a.router, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw)))
}

func (a *testAPI) postRaw(path, body string) *registrytest.Response {
	return registrytest.Do(a.router, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
}

func (a *testAPI) addRegistry(t *testing.T, name string, format domain.RegistryFormat) *domain.Registry {
	t.Helper()
	reg := &domain.Registry{Name: name, Format: format}
	if err := a.registries.Create(reg); err != nil {
		t.Fatalf("failed to seed registry %q: %v", name, err)
	}
	return reg
}

func (a *testAPI) addRepository(t *testing.T, name string, registryID uint, typ domain.RepositoryType) *domain.Repository {
	t.Helper()
	repo := &domain.Repository{Name: name, RegistryID: registryID, Type: typ}
	if err := a.repositories.Create(repo); err != nil {
		t.Fatalf("failed to seed repository %q: %v", name, err)
	}
	return repo
}
