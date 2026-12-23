package registry

import (
	"context"
	"net/http"

	"valisgo/internal/domain"

	"github.com/go-chi/chi/v5"
)

// fallbackResponseWriter passes a member's response on to the client unless it
// is a 404, in which case the whole response is discarded so that the next
// member can answer. Headers are kept separate until then, because they would
// otherwise leak from the discarded response into the next one.
type fallbackResponseWriter struct {
	w      http.ResponseWriter
	header http.Header
	status int // 0 until the member has started its response
}

func (fw *fallbackResponseWriter) Header() http.Header {
	return fw.header
}

func (fw *fallbackResponseWriter) WriteHeader(statusCode int) {
	if fw.status != 0 {
		return
	}
	fw.status = statusCode
	if statusCode == http.StatusNotFound {
		return
	}
	for k, v := range fw.header {
		fw.w.Header()[k] = v
	}
	fw.w.WriteHeader(statusCode)
}

func (fw *fallbackResponseWriter) Write(p []byte) (int, error) {
	fw.WriteHeader(http.StatusOK)
	if fw.status == http.StatusNotFound {
		return len(p), nil
	}
	return fw.w.Write(p)
}

// DispatchVirtualDownload offers the request to each member in order and sends
// the first response that is not a 404.
func DispatchVirtualDownload(w http.ResponseWriter, req *http.Request, repo *domain.Repository, protoRouter chi.Router) {
	for _, member := range repo.VirtualMembers {
		ctx := context.WithValue(req.Context(), domain.RepoCtxKey, &member.MemberRepo)
		fw := &fallbackResponseWriter{w: w, header: make(http.Header)}
		protoRouter.ServeHTTP(fw, req.WithContext(ctx))

		if fw.status != http.StatusNotFound {
			// A handler that wrote nothing still means 200, with its headers.
			fw.WriteHeader(http.StatusOK)
			return
		}
	}

	http.Error(w, "not found in any virtual member", http.StatusNotFound)
}
