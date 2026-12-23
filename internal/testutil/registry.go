package testutil

import (
	"context"
	"net/http"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/storage"
	"valisgo/internal/store"
	"valisgo/internal/testutil/registrytest"

	"gocloud.dev/blob"
	_ "gocloud.dev/blob/memblob"
	"gorm.io/gorm"
)

// SetupTestRegistry creates a dummy registry and repository.
func SetupTestRegistry(db *gorm.DB, name string, format domain.RegistryFormat, repoName string) (*domain.Registry, *domain.Repository) {
	registry := &domain.Registry{Name: name, Format: format}
	db.Where("name = ?", registry.Name).FirstOrCreate(registry)

	repo := &domain.Repository{Name: repoName, RegistryID: registry.ID}
	db.Where("name = ? AND registry_id = ?", repo.Name, registry.ID).FirstOrCreate(repo)

	return registry, repo
}

// DBEnv is a protocol router that uses the test database.
type DBEnv struct {
	registrytest.Client
	DB   *gorm.DB
	Repo *domain.Repository
}

// NewDBEnv creates a registry "test-<format>" with a repository "test-repo", in
// a transaction that is rolled back when the test ends.
func NewDBEnv(t *testing.T, format domain.RegistryFormat, newRouter func(*testing.T, *gorm.DB) http.Handler) *DBEnv {
	t.Helper()
	tx := begin(t)
	t.Cleanup(func() { tx.Rollback() })

	reg, repo := SetupTestRegistry(tx, "test-"+string(format), format, "test-repo")
	return &DBEnv{
		Client: registrytest.Client{Router: newRouter(t, tx), Registry: reg},
		DB:     tx,
		Repo:   repo,
	}
}

// SetupTestStoresAndStorage creates in-memory storage and db stores for testing protocols.
func SetupTestStoresAndStorage(t *testing.T, db *gorm.DB) (domain.PackageStore, domain.PackageFileStore, storage.Storage) {
	t.Helper()
	packageStore := store.NewPackageStore(db)
	packageFileStore := store.NewPackageFileStore(db)

	bucket, err := blob.OpenBucket(context.Background(), "mem://")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bucket.Close() })

	st := storage.NewBlobStorage(bucket)
	return packageStore, packageFileStore, st
}
