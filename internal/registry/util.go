package registry

import (
	"net/http"

	"valisgo/internal/proxy"
)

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
