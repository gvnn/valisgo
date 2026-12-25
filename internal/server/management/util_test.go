package management

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/testutil"

	"gorm.io/gorm"
)

func runAPITest(t *testing.T, testFunc func(t *testing.T, tx *gorm.DB, router http.Handler)) {
	t.Helper()
	testutil.RunInTransaction(t, func(tx *gorm.DB) {
		api := NewAPI(tx)
		testFunc(t, tx, api.MountRoutes())
	})
}

func serve(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rr
}

// create inserts value, which must be a pointer to a model.
func create(t *testing.T, tx *gorm.DB, value any) {
	t.Helper()
	if err := tx.Create(value).Error; err != nil {
		t.Fatalf("failed to create %T: %v", value, err)
	}
}
