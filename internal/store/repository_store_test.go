package store_test

import (
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/store"
	"valisgo/internal/testutil"

	"gorm.io/gorm"
)

func TestRepositoryStore_All(t *testing.T) {
	testutil.RunInTransaction(t, func(tx *gorm.DB) {
		registry := &domain.Registry{Name: "test-registry", Format: domain.FormatPyPI}
		tx.Create(registry)

		repo := &domain.Repository{Name: "test-repo", RegistryID: registry.ID}
		tx.Create(repo)

		s := store.NewRepositoryStore(tx)

		repos, _ := s.All()

		found := false
		for _, r := range repos {
			if r.Name == repo.Name {
				found = true
				break
			}
		}

		if !found {
			t.Errorf("expected to find repo %q in results", repo.Name)
		}
	})
}

func TestRepositoryStore_GetByNameAndRegistryID(t *testing.T) {
	testutil.RunInTransaction(t, func(tx *gorm.DB) {
		registry := &domain.Registry{Name: "test-registry-get", Format: domain.FormatPyPI}
		tx.Create(registry)

		repo := &domain.Repository{Name: "test-repo-get", RegistryID: registry.ID}
		tx.Create(repo)

		s := store.NewRepositoryStore(tx)

		foundRepo, _ := s.GetByNameAndRegistryID(repo.Name, registry.ID)

		if foundRepo.ID != repo.ID {
			t.Errorf("expected repo ID %d, got %d", repo.ID, foundRepo.ID)
		}
	})
}

func TestRepositoryStore_VirtualMembersPriorityOrder(t *testing.T) {
	testutil.RunInTransaction(t, func(tx *gorm.DB) {
		registry := &domain.Registry{Name: "test-registry-virt", Format: domain.FormatPyPI}
		tx.Create(registry)

		localRepo := &domain.Repository{Name: "local", RegistryID: registry.ID, Type: domain.RepositoryTypeLocal}
		proxyRepo := &domain.Repository{Name: "proxy", RegistryID: registry.ID, Type: domain.RepositoryTypeProxy, UpstreamURL: "https://pypi.org"}
		virtualRepo := &domain.Repository{Name: "virtual", RegistryID: registry.ID, Type: domain.RepositoryTypeVirtual}
		tx.Create(localRepo)
		tx.Create(proxyRepo)
		tx.Create(virtualRepo)

		tx.Create(&domain.VirtualRepoMember{VirtualRepoID: virtualRepo.ID, MemberRepoID: proxyRepo.ID, Priority: 2})
		tx.Create(&domain.VirtualRepoMember{VirtualRepoID: virtualRepo.ID, MemberRepoID: localRepo.ID, Priority: 1})

		s := store.NewRepositoryStore(tx)
		got, err := s.GetByNameAndRegistryID("virtual", registry.ID)
		if err != nil {
			t.Fatalf("GetByNameAndRegistryID failed: %v", err)
		}
		if len(got.VirtualMembers) != 2 {
			t.Fatalf("expected 2 virtual members, got %d", len(got.VirtualMembers))
		}
		if got.VirtualMembers[0].MemberRepoID != localRepo.ID || got.VirtualMembers[1].MemberRepoID != proxyRepo.ID {
			t.Fatalf("expected priority 1 (local) before priority 2 (proxy), got %+v", got.VirtualMembers)
		}
	})
}
