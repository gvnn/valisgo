package registry

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"valisgo/internal/domain"

	"github.com/go-chi/chi/v5"
)

func TestDispatchVirtualDownload(t *testing.T) {
	// Each handler answers for the member repository of the same name.
	handlers := map[string]http.HandlerFunc{
		"missing": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Member", "missing")
			w.Header().Set("Content-Length", "999")
			http.Error(w, "file not found", http.StatusNotFound)
		},
		"file": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("file "))
			w.Write([]byte("content"))
		},
		"empty": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/zip")
		},
		"broken": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},
	}
	zip := http.Header{"Content-Type": {"application/zip"}}
	plainError := http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "X-Content-Type-Options": {"nosniff"}}

	tests := []struct {
		name    string
		members []string
		status  int
		header  http.Header
		body    string
	}{
		{"first member answers", []string{"file", "broken"}, http.StatusOK, zip, "file content"},
		{"falls back without the headers of the 404", []string{"missing", "file"}, http.StatusOK, zip, "file content"},
		{"empty response is a success", []string{"missing", "empty", "broken"}, http.StatusOK, zip, ""},
		{"errors other than 404 stop the search", []string{"missing", "broken", "file"}, http.StatusBadGateway, plainError, "bad gateway\n"},
		{"no member has the file", []string{"missing", "missing"}, http.StatusNotFound, plainError, "not found in any virtual member\n"},
		{"no members", nil, http.StatusNotFound, plainError, "not found in any virtual member\n"},
	}

	router := chi.NewRouter()
	router.Get("/*", func(w http.ResponseWriter, r *http.Request) {
		handlers[domain.RepositoryFromContext(r.Context()).Name](w, r)
	})

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &domain.Repository{Type: domain.RepositoryTypeVirtual}
			for _, name := range tc.members {
				repo.VirtualMembers = append(repo.VirtualMembers, domain.VirtualRepoMember{MemberRepo: domain.Repository{Name: name}})
			}

			rec := httptest.NewRecorder()
			DispatchVirtualDownload(rec, httptest.NewRequest(http.MethodGet, "/a.zip", nil), repo, router)

			if rec.Code != tc.status || rec.Body.String() != tc.body {
				t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body.String(), tc.status, tc.body)
			}
			if got := rec.Result().Header; !reflect.DeepEqual(got, tc.header) {
				t.Errorf("got headers %v, want %v", got, tc.header)
			}
		})
	}
}
