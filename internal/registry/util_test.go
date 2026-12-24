package registry

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/domain"
)

func TestRejectNonLocalUpload(t *testing.T) {
	t.Run("allows local repository", func(t *testing.T) {
		rec := httptest.NewRecorder()
		if RejectNonLocalUpload(rec, &domain.Repository{Type: domain.RepositoryTypeLocal}) {
			t.Fatal("expected local repository upload to be allowed")
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("expected empty response body, got %q", rec.Body.String())
		}
	})

	tests := []struct {
		name     string
		repoType domain.RepositoryType
		wantBody string
	}{
		{"proxy", domain.RepositoryTypeProxy, "cannot upload to proxy repository"},
		{"virtual", domain.RepositoryTypeVirtual, "cannot upload to virtual repository"},
		{"unknown", domain.RepositoryType("hosted"), "cannot upload to hosted repository"},
		{"empty", domain.RepositoryType(""), "cannot upload to non-local repository"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if !RejectNonLocalUpload(rec, &domain.Repository{Type: tc.repoType}) {
				t.Fatalf("expected %q repository upload to be rejected", tc.repoType)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tc.wantBody {
				t.Fatalf("body = %q, want %q", got, tc.wantBody)
			}
		})
	}
}
