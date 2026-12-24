package registry

import (
	"fmt"
	"net/http"

	"valisgo/internal/domain"
	"valisgo/internal/proxy"
)

// RejectNonLocalUpload writes a 400 response and returns true if repo is not a
// local repository.
func RejectNonLocalUpload(w http.ResponseWriter, repo *domain.Repository) bool {
	if repo.Type == domain.RepositoryTypeLocal {
		return false
	}
	msg := "cannot upload to non-local repository"
	if repo.Type != "" {
		msg = fmt.Sprintf("cannot upload to %s repository", repo.Type)
	}
	http.Error(w, msg, http.StatusBadRequest)
	return true
}

// HandleInternalError checks if the error is not nil, writes a 500 response, and returns true.
// It simplifies repetitive error checking in protocol handlers.
func HandleInternalError(w http.ResponseWriter, err error) bool {
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return true
	}
	return false
}

// WriteProxyDownloadError writes an HTTP error response for a failed proxy
// download if nothing has been written to the response yet.
func WriteProxyDownloadError(w http.ResponseWriter, written bool, err error) {
	if written {
		return
	}
	if proxy.IsUpstreamNotFound(err) {
		http.Error(w, "file not found upstream", http.StatusNotFound)
		return
	}
	http.Error(w, "bad gateway", http.StatusBadGateway)
}
