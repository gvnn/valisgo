package authapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"valisgo/internal/auth"
)

func TestSanitizeReturnTo(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty defaults to browse", in: "", want: "/browse"},
		{name: "simple local path", in: "/browse/mypypi/myrepo", want: "/browse/mypypi/myrepo"},
		{name: "local path with query", in: "/browse/mypypi?page=2", want: "/browse/mypypi?page=2"},
		{name: "local path with fragment", in: "/browse/mypypi#files", want: "/browse/mypypi#files"},
		{name: "https external url", in: "https://evil.example/phish", want: "/browse"},
		{name: "http external url", in: "http://evil.example", want: "/browse"},
		{name: "protocol relative", in: "//evil.example/path", want: "/browse"},
		{name: "triple slash", in: "///evil.example", want: "/browse"},
		{name: "backslash bypass", in: `/\evil.example`, want: "/browse"},
		{name: "embedded backslash", in: `/browse\evil`, want: "/browse"},
		{name: "javascript scheme", in: "javascript:alert(1)", want: "/browse"},
		{name: "bare hostname", in: "evil.example/browse", want: "/browse"},
		{name: "leading space", in: " /browse", want: "/browse"},
		{name: "root", in: "/", want: "/"},
		{name: "url in query", in: "/browse?next=https://a.example//b", want: "/browse?next=https://a.example//b"},
		{name: "control character in fragment", in: "/browse#a\x7fb", want: "/browse"},
		{name: "crlf injection", in: "/browse\r\nLocation: https://evil.example", want: "/browse"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeReturnTo(tc.in); got != tc.want {
				t.Errorf("sanitizeReturnTo(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func newTestAuthAPI(t *testing.T) (*API, func()) {
	t.Helper()

	var serverURL string
	oidcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{
				"issuer": %q,
				"authorization_endpoint": "%s/auth",
				"token_endpoint": "%s/token",
				"jwks_uri": "%s/keys"
			}`, serverURL, serverURL, serverURL, serverURL)
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"test-access","id_token":"test-id","token_type":"Bearer","expires_in":3600}`))
		default:
			http.NotFound(w, r)
		}
	}))
	serverURL = oidcSrv.URL

	authenticator, err := auth.NewAuthenticator(context.Background(), auth.OIDCConfig{
		IssuerURL:    serverURL,
		ClientID:     "valisgo-web",
		ClientSecret: "secret",
		RedirectURL:  "http://localhost:8080/callback",
	})
	if err != nil {
		oidcSrv.Close()
		t.Fatalf("failed to create test authenticator: %v", err)
	}

	return NewAPI(authenticator), oidcSrv.Close
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestHandleLoginSanitizesReturnTo(t *testing.T) {
	api, cleanup := newTestAuthAPI(t)
	defer cleanup()
	router := api.MountRoutes()

	tests := []struct {
		name           string
		query          string
		expectedCookie string
	}{
		{name: "valid relative path", query: "?return_to=%2Fbrowse%2Fmypypi", expectedCookie: "/browse/mypypi"},
		{name: "external url falls back", query: "?return_to=https%3A%2F%2Fevil.example", expectedCookie: "/browse"},
		{name: "protocol relative falls back", query: "?return_to=%2F%2Fevil.example", expectedCookie: "/browse"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/login"+tc.query, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("expected 302, got %d", rec.Code)
			}

			c := findCookie(rec.Result().Cookies(), "oauth_return_to")
			if c == nil {
				t.Fatal("missing oauth_return_to cookie")
			}
			if c.Value != tc.expectedCookie {
				t.Fatalf("oauth_return_to = %q, want %q", c.Value, tc.expectedCookie)
			}
		})
	}
}

func TestHandleCallbackSanitizesReturnToCookie(t *testing.T) {
	api, cleanup := newTestAuthAPI(t)
	defer cleanup()
	router := api.MountRoutes()

	tests := []struct {
		name             string
		cookieValue      string
		expectedLocation string
	}{
		{name: "valid relative cookie", cookieValue: "/browse/mypypi/myrepo", expectedLocation: "/browse/mypypi/myrepo"},
		{name: "tampered external cookie falls back", cookieValue: "https://evil.example", expectedLocation: "/browse"},
		{name: "tampered protocol-relative cookie falls back", cookieValue: "//evil.example", expectedLocation: "/browse"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/callback?state=test-state&code=test-code", nil)
			req.AddCookie(&http.Cookie{Name: "oauth_state", Value: "test-state"})
			req.AddCookie(&http.Cookie{Name: "oauth_return_to", Value: tc.cookieValue})

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("expected 302, got %d: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Location"); got != tc.expectedLocation {
				t.Fatalf("Location = %q, want %q", got, tc.expectedLocation)
			}
		})
	}
}

func TestHandleCallbackSetsSecureOnAllCookiesOverHTTPS(t *testing.T) {
	api, cleanup := newTestAuthAPI(t)
	defer cleanup()
	router := api.MountRoutes()

	req := httptest.NewRequest(http.MethodGet, "/callback?state=test-state&code=test-code", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: "oauth_state", Value: "test-state"})
	req.AddCookie(&http.Cookie{Name: "oauth_return_to", Value: "/browse"})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d: %s", rec.Code, rec.Body.String())
	}

	for _, name := range []string{"access_token", "oauth_state", "oauth_return_to"} {
		c := findCookie(rec.Result().Cookies(), name)
		if c == nil {
			t.Fatalf("missing cookie %q", name)
		}
		if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("cookie %q: Secure=%v HttpOnly=%v SameSite=%v, want Secure=true HttpOnly=true SameSite=Lax",
				name, c.Secure, c.HttpOnly, c.SameSite)
		}
	}
}
