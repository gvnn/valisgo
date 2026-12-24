package registrytest

import (
	"fmt"
	"net/http"
	"testing"

	"valisgo/internal/domain"
)

// CheckRejectsNonLocalUploads checks that only local repositories accept an
// upload, and that a rejected one stores nothing. newRequest must return a new,
// valid upload each time, which a local repository answers with accepted.
func CheckRejectsNonLocalUploads(t *testing.T, newEnv func(*testing.T) *Env, accepted int, newRequest func() *http.Request) {
	t.Helper()

	// Otherwise an invalid request would be rejected for the wrong reason.
	newEnv(t).Do(Local(), newRequest()).ExpectStatus(t, accepted)

	for _, repo := range []*domain.Repository{
		Proxy("http://upstream.invalid"),
		Virtual(Local()),
		{ID: 13, Name: "other", Type: "hosted"},
	} {
		t.Run(string(repo.Type), func(t *testing.T) {
			env := newEnv(t)
			env.Do(repo, newRequest()).ExpectResponse(t, http.StatusBadRequest, fmt.Sprintf("cannot upload to %s repository\n", repo.Type))
			env.ExpectNothingStored(t)
		})
	}
}
