package authapi

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"valisgo/internal/auth"
	"valisgo/internal/testutil/authtest"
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

// newTestAuthAPI returns an API whose provider accepts any code. Replace the
// provider's TokenHandler to make the exchange fail.
func newTestAuthAPI(t *testing.T) (*API, *authtest.Server) {
	t.Helper()

	oidcSrv := authtest.NewServer(t)
	idToken := oidcSrv.SignIDToken(t, nil)
	oidcSrv.TokenHandler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"test-access","id_token":%q,"token_type":"Bearer","expires_in":3600}`, idToken)
	}

	authenticator, err := auth.NewAuthenticator(context.Background(), auth.OIDCConfig{
		IssuerURL:    oidcSrv.URL,
		ClientID:     "valisgo-web",
		ClientSecret: "secret",
		RedirectURL:  "http://localhost:8080/callback",
	})
	if err != nil {
		t.Fatalf("failed to create test authenticator: %v", err)
	}

	return NewAPI(authenticator), oidcSrv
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
	api, _ := newTestAuthAPI(t)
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
	api, _ := newTestAuthAPI(t)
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
	api, _ := newTestAuthAPI(t)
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

func TestHandleCallbackRejectsFailedTokenExchange(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantBody  string
		wantLevel string
		wantLog   string
	}{
		{
			name:      "code rejected",
			status:    http.StatusBadRequest,
			body:      `{"error":"invalid_grant","error_description":"provider secret detail"}`,
			wantBody:  "Failed to exchange token\n",
			wantLevel: "level=WARN",
			wantLog:   "provider secret detail",
		},
		{
			name:      "provider error",
			status:    http.StatusInternalServerError,
			body:      `{"error":"server_error","error_description":"internal upstream detail"}`,
			wantBody:  "Failed to exchange token\n",
			wantLevel: "level=ERROR",
			wantLog:   "internal upstream detail",
		},
		{
			name:     "already-expired token",
			status:   http.StatusOK,
			body:     `{"access_token":"test-access","token_type":"Bearer","expires_in":-60}`,
			wantBody: "Received an already-expired token\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			origLogger := slog.Default()
			origWriter, origFlags := log.Writer(), log.Flags()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
			t.Cleanup(func() {
				slog.SetDefault(origLogger)
				log.SetOutput(origWriter)
				log.SetFlags(origFlags)
			})

			api, oidcSrv := newTestAuthAPI(t)
			oidcSrv.TokenHandler = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}

			req := httptest.NewRequest(http.MethodGet, "/callback?state=test-state&code=test-code", nil)
			req.AddCookie(&http.Cookie{Name: "oauth_state", Value: "test-state"})
			rec := httptest.NewRecorder()
			api.MountRoutes().ServeHTTP(rec, req)

			if rec.Code != http.StatusInternalServerError || rec.Body.String() != tc.wantBody {
				t.Errorf("got %d %q, want 500 %q", rec.Code, rec.Body, tc.wantBody)
			}
			if tc.wantLevel != "" && !strings.Contains(logBuf.String(), tc.wantLevel) {
				t.Errorf("log = %q, want %q", logBuf.String(), tc.wantLevel)
			}
			if !strings.Contains(logBuf.String(), tc.wantLog) {
				t.Errorf("log = %q, want it to contain %q", logBuf.String(), tc.wantLog)
			}
			if c := findCookie(rec.Result().Cookies(), "access_token"); c != nil {
				t.Errorf("access_token cookie was set to %q", c.Value)
			}
		})
	}
}

func TestHandleCallbackRejectsInvalidStateOrMissingCode(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		addCookie bool
		cookieVal string
		wantBody  string
	}{
		{
			name:      "missing state cookie",
			query:     "?state=test-state&code=test-code",
			addCookie: false,
			wantBody:  "State cookie missing\n",
		},
		{
			name:      "empty state cookie with missing state query",
			query:     "?code=test-code",
			addCookie: true,
			cookieVal: "",
			wantBody:  "State cookie missing\n",
		},
		{
			name:      "missing state query",
			query:     "?code=test-code",
			addCookie: true,
			cookieVal: "test-state",
			wantBody:  "State mismatch\n",
		},
		{
			name:      "empty state query",
			query:     "?state=&code=test-code",
			addCookie: true,
			cookieVal: "test-state",
			wantBody:  "State mismatch\n",
		},
		{
			name:      "mismatched state",
			query:     "?state=wrong-state&code=test-code",
			addCookie: true,
			cookieVal: "test-state",
			wantBody:  "State mismatch\n",
		},
		{
			name:      "missing code",
			query:     "?state=test-state",
			addCookie: true,
			cookieVal: "test-state",
			wantBody:  "Code missing\n",
		},
		{
			name:      "empty code",
			query:     "?state=test-state&code=",
			addCookie: true,
			cookieVal: "test-state",
			wantBody:  "Code missing\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api, oidcSrv := newTestAuthAPI(t)
			tokenCalled := false
			oidcSrv.TokenHandler = func(w http.ResponseWriter, r *http.Request) {
				tokenCalled = true
				http.Error(w, "unexpected token exchange", http.StatusInternalServerError)
			}

			req := httptest.NewRequest(http.MethodGet, "/callback"+tc.query, nil)
			if tc.addCookie {
				req.AddCookie(&http.Cookie{Name: "oauth_state", Value: tc.cookieVal})
			}
			rec := httptest.NewRecorder()
			api.MountRoutes().ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest || rec.Body.String() != tc.wantBody {
				t.Errorf("got %d %q, want 400 %q", rec.Code, rec.Body, tc.wantBody)
			}
			if tokenCalled {
				t.Error("token endpoint was called despite invalid callback parameters")
			}
			if c := findCookie(rec.Result().Cookies(), "access_token"); c != nil {
				t.Errorf("access_token cookie was set to %q", c.Value)
			}
		})
	}
}

func TestHandleCallbackHandlesProviderError(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		wantBody  string
		wantLog   []string
		wantNoLog bool
	}{
		{
			name:     "matching state logs error and returns generic 400",
			query:    "?state=test-state&error=access_denied&error_description=user+cancelled",
			wantBody: "Login failed\n",
			wantLog:  []string{"level=WARN", "access_denied", "user cancelled"},
		},
		{
			name:      "mismatched state still rejects with state mismatch",
			query:     "?state=wrong-state&error=access_denied&error_description=user+cancelled",
			wantBody:  "State mismatch\n",
			wantNoLog: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			origLogger := slog.Default()
			origWriter, origFlags := log.Writer(), log.Flags()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
			t.Cleanup(func() {
				slog.SetDefault(origLogger)
				log.SetOutput(origWriter)
				log.SetFlags(origFlags)
			})

			api, oidcSrv := newTestAuthAPI(t)
			tokenCalled := false
			oidcSrv.TokenHandler = func(w http.ResponseWriter, r *http.Request) {
				tokenCalled = true
				http.Error(w, "unexpected token exchange", http.StatusInternalServerError)
			}

			req := httptest.NewRequest(http.MethodGet, "/callback"+tc.query, nil)
			req.AddCookie(&http.Cookie{Name: "oauth_state", Value: "test-state"})
			rec := httptest.NewRecorder()
			api.MountRoutes().ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest || rec.Body.String() != tc.wantBody {
				t.Errorf("got %d %q, want 400 %q", rec.Code, rec.Body, tc.wantBody)
			}
			if tokenCalled {
				t.Error("token endpoint was called despite provider error")
			}
			if c := findCookie(rec.Result().Cookies(), "access_token"); c != nil {
				t.Errorf("access_token cookie was set to %q", c.Value)
			}
			if tc.wantNoLog && logBuf.Len() != 0 {
				t.Errorf("unexpected log output: %q", logBuf.String())
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(logBuf.String(), want) {
					t.Errorf("log = %q, want it to contain %q", logBuf.String(), want)
				}
			}
		})
	}
}
