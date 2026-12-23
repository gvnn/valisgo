package registries

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"valisgo/internal/domain"

	"github.com/go-chi/chi/v5"
)

type stubRegistryStore struct {
	reg *domain.Registry
	err error
}

func (s *stubRegistryStore) All() ([]*domain.Registry, error) { return nil, nil }
func (s *stubRegistryStore) GetByName(name string) (*domain.Registry, error) {
	return s.reg, s.err
}
func (s *stubRegistryStore) Create(registry *domain.Registry) error { return nil }

type stubRepositoryStore struct {
	repo *domain.Repository
	err  error
}

func (s *stubRepositoryStore) All() ([]*domain.Repository, error) { return nil, nil }
func (s *stubRepositoryStore) GetByNameAndRegistryID(name string, registryID uint) (*domain.Repository, error) {
	return s.repo, s.err
}
func (s *stubRepositoryStore) ListByRegistryID(registryID uint) ([]*domain.Repository, error) {
	return nil, nil
}
func (s *stubRepositoryStore) Create(repository *domain.Repository) error { return nil }

type stubProtocol struct {
	called bool
	gotReg *domain.Registry
	gotRep *domain.Repository
}

func (p *stubProtocol) MountRoutes() chi.Router {
	r := chi.NewRouter()
	r.Get("/*", func(w http.ResponseWriter, req *http.Request) {
		p.called = true
		p.gotReg = domain.RegistryFromContext(req.Context())
		p.gotRep = domain.RepositoryFromContext(req.Context())
		w.WriteHeader(http.StatusOK)
	})
	return r
}

func TestDatabaseValidationMiddleware(t *testing.T) {
	validReg := &domain.Registry{ID: 1, Name: "mypypi", Format: domain.FormatPyPI}
	validRepo := &domain.Repository{ID: 2, Name: "myrepo", RegistryID: 1}

	tests := []struct {
		name           string
		regStore       domain.RegistryStore
		repoStore      domain.RepositoryStore
		expectedStatus int
		expectDispatch bool
	}{
		{
			name:           "registry not found returns 404",
			regStore:       &stubRegistryStore{reg: nil, err: nil},
			repoStore:      &stubRepositoryStore{},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "registry store error returns 500",
			regStore:       &stubRegistryStore{err: errors.New("db down")},
			repoStore:      &stubRepositoryStore{},
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name:           "repository not found returns 404",
			regStore:       &stubRegistryStore{reg: validReg},
			repoStore:      &stubRepositoryStore{repo: nil, err: nil},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "repository store error returns 500",
			regStore:       &stubRegistryStore{reg: validReg},
			repoStore:      &stubRepositoryStore{err: errors.New("db down")},
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name:           "valid registry and repository dispatches to protocol",
			regStore:       &stubRegistryStore{reg: validReg},
			repoStore:      &stubRepositoryStore{repo: validRepo},
			expectedStatus: http.StatusOK,
			expectDispatch: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proto := &stubProtocol{}
			api := &API{
				registryStore:    tc.regStore,
				repositoryStore:  tc.repoStore,
				protocolHandlers: make(map[domain.RegistryFormat]chi.Router),
			}
			api.RegisterProtocolHandler(domain.FormatPyPI, proto)

			req := httptest.NewRequest(http.MethodGet, "/mypypi/repositories/myrepo/simple/", nil)
			rr := httptest.NewRecorder()
			api.MountRoutes().ServeHTTP(rr, req)

			if rr.Code != tc.expectedStatus {
				t.Fatalf("expected status %d, got %d (body: %q)", tc.expectedStatus, rr.Code, rr.Body.String())
			}

			if proto.called != tc.expectDispatch {
				t.Fatalf("expected protocol dispatch=%v, got %v", tc.expectDispatch, proto.called)
			}

			if tc.expectDispatch {
				if proto.gotReg == nil || proto.gotReg.ID != validReg.ID {
					t.Fatalf("expected registry %+v in context, got %+v", validReg, proto.gotReg)
				}
				if proto.gotRep == nil || proto.gotRep.ID != validRepo.ID {
					t.Fatalf("expected repository %+v in context, got %+v", validRepo, proto.gotRep)
				}
			}
		})
	}
}
