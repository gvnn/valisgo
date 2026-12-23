package testutil

import (
	"net/http"
	"testing"

	"valisgo/internal/proxy"
	"valisgo/internal/registry/golang"

	"gorm.io/gorm"
)

// NewGoTestRouter creates a fully configured Go protocol router for testing.
func NewGoTestRouter(t *testing.T, db *gorm.DB) http.Handler {
	t.Helper()
	packageStore, packageFileStore, st := SetupTestStoresAndStorage(t, db)
	p := golang.NewGoProtocol(packageStore, packageFileStore, st, proxy.NewCacheService(st))
	return p.MountRoutes()
}
