package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewAuthenticatorDefaultsToLoopbackRedirect(t *testing.T) {
	var serverURL string
	oidcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/openid-configuration" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{
				"issuer": %q,
				"authorization_endpoint": "%s/auth",
				"token_endpoint": "%s/token",
				"jwks_uri": "%s/keys"
			}`, serverURL, serverURL, serverURL, serverURL)
			return
		}
		http.NotFound(w, r)
	}))
	defer oidcSrv.Close()
	serverURL = oidcSrv.URL

	authenticator, err := NewAuthenticator(context.Background(), OIDCConfig{
		IssuerURL: serverURL,
		ClientID:  "valisgo-cli",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator failed: %v", err)
	}

	want := "http://127.0.0.1:8585/callback"
	if authenticator.Config.RedirectURL != want {
		t.Fatalf("default RedirectURL = %q, want %q", authenticator.Config.RedirectURL, want)
	}
}
