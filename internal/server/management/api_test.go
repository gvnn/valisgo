package management

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

func TestListRegistries(t *testing.T) {
	t.Run("empty store returns empty json array", func(t *testing.T) {
		api := newTestAPI(t)
		api.get("/registries").ExpectResponse(t, http.StatusOK, "[]\n")
	})

	t.Run("returns seeded registries", func(t *testing.T) {
		api := newTestAPI(t)
		api.addRegistry(t, "test-reg", domain.FormatPyPI)
		api.addRegistry(t, "go-reg", domain.FormatGo)

		regs := registrytest.DecodeJSON[[]domain.Registry](t, api.get("/registries"))
		if len(regs) != 2 {
			t.Fatalf("got %d registries, want 2", len(regs))
		}
		if !slices.ContainsFunc(regs, func(r domain.Registry) bool {
			return r.Name == "test-reg" && r.Format == domain.FormatPyPI
		}) {
			t.Errorf("expected to find 'test-reg' (pypi) in %+v", regs)
		}
	})

	t.Run("store error returns 500", func(t *testing.T) {
		api := newTestAPI(t)
		api.registries.AllErr = errors.New("database unavailable")

		api.get("/registries").ExpectStatus(t, http.StatusInternalServerError)
	})
}

func TestCreateRegistry(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		api := newTestAPI(t)
		rec := api.post(t, "/registries", map[string]string{"Name": "new-reg", "Format": "go"})
		rec.ExpectStatus(t, http.StatusCreated)

		var created domain.Registry
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatalf("failed to decode created registry: %v", err)
		}
		if created.ID == 0 || created.Name != "new-reg" || created.Format != domain.FormatGo {
			t.Errorf("unexpected created registry: %+v", created)
		}
		if stored, _ := api.registries.GetByName("new-reg"); stored == nil {
			t.Error("expected registry to be persisted in store")
		}
	})

	t.Run("conflict", func(t *testing.T) {
		api := newTestAPI(t)
		api.addRegistry(t, "existing-reg", domain.FormatPyPI)

		api.post(t, "/registries", map[string]string{"Name": "existing-reg", "Format": "go"}).
			ExpectStatus(t, http.StatusConflict)
	})

	t.Run("invalid json returns 400", func(t *testing.T) {
		api := newTestAPI(t)
		api.postRaw("/registries", "{bad-json").ExpectStatus(t, http.StatusBadRequest)
	})

	t.Run("store lookup error returns 500", func(t *testing.T) {
		api := newTestAPI(t)
		api.registries.GetErr = errors.New("database unavailable")

		api.post(t, "/registries", map[string]string{"Name": "new-reg", "Format": "go"}).
			ExpectStatus(t, http.StatusInternalServerError)
	})

	t.Run("store create error returns 500", func(t *testing.T) {
		api := newTestAPI(t)
		api.registries.CreateErr = errors.New("database unavailable")

		api.post(t, "/registries", map[string]string{"Name": "new-reg", "Format": "go"}).
			ExpectStatus(t, http.StatusInternalServerError)
	})
}

func TestListRepositories(t *testing.T) {
	t.Run("empty store returns empty json array", func(t *testing.T) {
		api := newTestAPI(t)
		api.get("/repositories").ExpectResponse(t, http.StatusOK, "[]\n")

		api.addRegistry(t, "empty-reg", domain.FormatPyPI)
		api.get("/repositories?registry=empty-reg").ExpectResponse(t, http.StatusOK, "[]\n")
	})

	t.Run("lists all repositories", func(t *testing.T) {
		api := newTestAPI(t)
		reg1 := api.addRegistry(t, "pypi-reg", domain.FormatPyPI)
		reg2 := api.addRegistry(t, "npm-reg", domain.FormatNPM)
		api.addRepository(t, "pypi-local", reg1.ID, domain.RepositoryTypeLocal)
		api.addRepository(t, "npm-local", reg2.ID, domain.RepositoryTypeLocal)

		repos := registrytest.DecodeJSON[[]domain.Repository](t, api.get("/repositories"))
		if len(repos) != 2 {
			t.Fatalf("got %d repositories, want 2", len(repos))
		}
		if !slices.ContainsFunc(repos, func(r domain.Repository) bool { return r.Name == "pypi-local" }) {
			t.Errorf("expected to find 'pypi-local' in %+v", repos)
		}
	})

	t.Run("filters by registry name", func(t *testing.T) {
		api := newTestAPI(t)
		reg1 := api.addRegistry(t, "pypi-reg", domain.FormatPyPI)
		reg2 := api.addRegistry(t, "npm-reg", domain.FormatNPM)
		api.addRepository(t, "pypi-local", reg1.ID, domain.RepositoryTypeLocal)
		api.addRepository(t, "npm-local", reg2.ID, domain.RepositoryTypeLocal)

		repos := registrytest.DecodeJSON[[]domain.Repository](t, api.get("/repositories?registry=pypi-reg"))
		if len(repos) != 1 || repos[0].Name != "pypi-local" {
			t.Fatalf("got %+v, want only pypi-local", repos)
		}
	})

	t.Run("unknown registry filter returns 404", func(t *testing.T) {
		api := newTestAPI(t)
		api.get("/repositories?registry=missing").ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("store errors return 500", func(t *testing.T) {
		t.Run("list all", func(t *testing.T) {
			api := newTestAPI(t)
			api.repositories.AllErr = errors.New("database unavailable")
			api.get("/repositories").ExpectStatus(t, http.StatusInternalServerError)
		})

		t.Run("lookup registry", func(t *testing.T) {
			api := newTestAPI(t)
			api.registries.GetErr = errors.New("database unavailable")
			api.get("/repositories?registry=pypi-reg").ExpectStatus(t, http.StatusInternalServerError)
		})

		t.Run("list by registry", func(t *testing.T) {
			api := newTestAPI(t)
			api.addRegistry(t, "pypi-reg", domain.FormatPyPI)
			api.repositories.ListErr = errors.New("database unavailable")
			api.get("/repositories?registry=pypi-reg").ExpectStatus(t, http.StatusInternalServerError)
		})
	})
}

func TestCreateRepository(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		api := newTestAPI(t)
		reg := api.addRegistry(t, "existing-reg", domain.FormatPyPI)

		rec := api.post(t, "/repositories", map[string]string{
			"Name":         "new-repo",
			"RegistryName": "existing-reg",
			"Type":         "local",
		})
		rec.ExpectStatus(t, http.StatusCreated)

		var created domain.Repository
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatalf("failed to decode created repository: %v", err)
		}
		if created.ID == 0 || created.Name != "new-repo" || created.RegistryID != reg.ID || created.Type != domain.RepositoryTypeLocal {
			t.Errorf("unexpected created repository: %+v", created)
		}
		if stored, _ := api.repositories.GetByNameAndRegistryID("new-repo", reg.ID); stored == nil {
			t.Error("expected repository to be persisted in store")
		}
	})

	t.Run("conflict in same registry", func(t *testing.T) {
		api := newTestAPI(t)
		reg := api.addRegistry(t, "existing-reg", domain.FormatPyPI)
		api.addRepository(t, "existing-repo", reg.ID, domain.RepositoryTypeLocal)

		api.post(t, "/repositories", map[string]string{
			"Name":         "existing-repo",
			"RegistryName": "existing-reg",
			"Type":         "local",
		}).ExpectStatus(t, http.StatusConflict)
	})

	t.Run("same name allowed in another registry", func(t *testing.T) {
		api := newTestAPI(t)
		reg1 := api.addRegistry(t, "reg-1", domain.FormatPyPI)
		api.addRegistry(t, "reg-2", domain.FormatNPM)
		api.addRepository(t, "shared", reg1.ID, domain.RepositoryTypeLocal)

		api.post(t, "/repositories", map[string]string{
			"Name":         "shared",
			"RegistryName": "reg-2",
			"Type":         "local",
		}).ExpectStatus(t, http.StatusCreated)
	})

	t.Run("registry not found", func(t *testing.T) {
		api := newTestAPI(t)

		api.post(t, "/repositories", map[string]string{
			"Name":         "new-repo",
			"RegistryName": "non-existent-reg",
			"Type":         "local",
		}).ExpectStatus(t, http.StatusNotFound)
	})

	t.Run("invalid json returns 400", func(t *testing.T) {
		api := newTestAPI(t)
		api.postRaw("/repositories", "{bad-json").ExpectStatus(t, http.StatusBadRequest)
	})

	t.Run("store errors return 500", func(t *testing.T) {
		body := map[string]string{"Name": "new-repo", "RegistryName": "existing-reg", "Type": "local"}

		t.Run("registry lookup", func(t *testing.T) {
			api := newTestAPI(t)
			api.registries.GetErr = errors.New("database unavailable")
			api.post(t, "/repositories", body).ExpectStatus(t, http.StatusInternalServerError)
		})

		t.Run("repository lookup", func(t *testing.T) {
			api := newTestAPI(t)
			api.addRegistry(t, "existing-reg", domain.FormatPyPI)
			api.repositories.GetErr = errors.New("database unavailable")
			api.post(t, "/repositories", body).ExpectStatus(t, http.StatusInternalServerError)
		})

		t.Run("repository create", func(t *testing.T) {
			api := newTestAPI(t)
			api.addRegistry(t, "existing-reg", domain.FormatPyPI)
			api.repositories.CreateErr = errors.New("database unavailable")
			api.post(t, "/repositories", body).ExpectStatus(t, http.StatusInternalServerError)
		})
	})
}
