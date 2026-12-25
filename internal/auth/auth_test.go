package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"valisgo/internal/testutil/authtest"

	"golang.org/x/oauth2"
)

func TestNewAuthenticatorDefaultsToLoopbackRedirect(t *testing.T) {
	oidcSrv := authtest.NewServer(t)

	authenticator, err := NewAuthenticator(context.Background(), OIDCConfig{
		IssuerURL: oidcSrv.URL,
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

type funcTokenSource func() (*oauth2.Token, error)

func (f funcTokenSource) Token() (*oauth2.Token, error) { return f() }

type savedTransition struct {
	previous, next string
}

func TestPersistRefreshTokensSavesRotatedTokenOnce(t *testing.T) {
	tokens := []*oauth2.Token{
		{AccessToken: "a1", RefreshToken: "r0"}, // unchanged
		{AccessToken: "a2", RefreshToken: ""},   // empty
		{AccessToken: "a3", RefreshToken: "r1"}, // first rotation
		{AccessToken: "a3", RefreshToken: "r1"}, // cached repeat
		{AccessToken: "a4", RefreshToken: "r2"}, // second rotation
	}
	i := 0
	var saved []savedTransition
	ts := PersistRefreshTokens(funcTokenSource(func() (*oauth2.Token, error) {
		tok := tokens[i]
		i++
		return tok, nil
	}), "r0", func(previous, next string) error {
		saved = append(saved, savedTransition{previous, next})
		return nil
	})

	for idx, wantTok := range tokens {
		got, err := ts.Token()
		if err != nil {
			t.Fatalf("call %d: unexpected error: %v", idx, err)
		}
		if got.AccessToken != wantTok.AccessToken {
			t.Fatalf("call %d: AccessToken = %q, want %q", idx, got.AccessToken, wantTok.AccessToken)
		}
	}

	want := []savedTransition{
		{previous: "r0", next: "r1"},
		{previous: "r1", next: "r2"},
	}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved transitions = %+v, want %+v", saved, want)
	}
}

func TestPersistRefreshTokensRateLimitsRetriesOnSaveError(t *testing.T) {
	currentTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	currentTok := &oauth2.Token{AccessToken: "a1", RefreshToken: "r1"}

	saveErr := errors.New("keyring locked")
	var saved []savedTransition

	pts := &persistingTokenSource{
		base:          funcTokenSource(func() (*oauth2.Token, error) { return currentTok, nil }),
		lastToken:     "r0",
		retryInterval: 30 * time.Second,
		now:           func() time.Time { return currentTime },
		save: func(previous, next string) error {
			saved = append(saved, savedTransition{previous, next})
			return saveErr
		},
	}

	// First failure logs/records backoff but still returns the token.
	tok, err := pts.Token()
	if err != nil || tok.AccessToken != "a1" {
		t.Fatalf("first call: got (%+v, %v), want token a1", tok, err)
	}
	if len(saved) != 1 {
		t.Fatalf("expected 1 save attempt, got %d", len(saved))
	}

	// Calls before retryInterval elapses must not retry save.
	currentTime = currentTime.Add(10 * time.Second)
	if _, err := pts.Token(); err != nil {
		t.Fatalf("second call failed: %v", err)
	}
	if len(saved) != 1 {
		t.Fatalf("expected retry to be rate-limited, got %d save attempts", len(saved))
	}

	// Even if rotated again while keyring is recovering, previous stays the
	// last successfully persisted token ("r0").
	currentTok = &oauth2.Token{AccessToken: "a2", RefreshToken: "r2"}
	saveErr = nil
	currentTime = currentTime.Add(20 * time.Second) // total 30s elapsed
	if _, err := pts.Token(); err != nil {
		t.Fatalf("retry call failed: %v", err)
	}

	want := []savedTransition{
		{previous: "r0", next: "r1"},
		{previous: "r0", next: "r2"},
	}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved transitions = %+v, want %+v", saved, want)
	}

	// Subsequent call with r2 should not call save again.
	if _, err := pts.Token(); err != nil {
		t.Fatalf("post-recovery call failed: %v", err)
	}
	if len(saved) != 2 {
		t.Fatalf("expected no further save after recovery, got %d", len(saved))
	}
}

// Verifies that Token holds its lock across base.Token() and save so a slower
// first refresh cannot finish after a second refresh and overwrite the newer
// token with a stale one.
func TestPersistRefreshTokensSerializesFetchAndSave(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	var saved []savedTransition
	var inBase atomic.Bool

	ts := PersistRefreshTokens(funcTokenSource(func() (*oauth2.Token, error) {
		if !inBase.CompareAndSwap(false, true) {
			t.Error("concurrent base.Token() call detected; lock is not held across fetch")
		}
		defer inBase.Store(false)

		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return &oauth2.Token{AccessToken: "a1", RefreshToken: "r1"}, nil
		}
		return &oauth2.Token{AccessToken: "a2", RefreshToken: "r2"}, nil
	}), "r0", func(previous, next string) error {
		saved = append(saved, savedTransition{previous, next})
		return nil
	})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := ts.Token(); err != nil {
			t.Errorf("goroutine 1: %v", err)
		}
	}()

	<-firstStarted
	go func() {
		defer wg.Done()
		if _, err := ts.Token(); err != nil {
			t.Errorf("goroutine 2: %v", err)
		}
	}()

	// Give goroutine 2 time to block on the mutex if locking is working, or to
	// race ahead if base.Token() were outside the mutex.
	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)
	wg.Wait()

	want := []savedTransition{
		{previous: "r0", next: "r1"},
		{previous: "r1", next: "r2"},
	}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved transitions = %+v, want %+v", saved, want)
	}
}

func TestPersistRefreshTokensWithOIDCTokenRefresh(t *testing.T) {
	oidcSrv := authtest.NewServer(t)
	oidcSrv.TokenHandler = func(w http.ResponseWriter, r *http.Request) {
		if got := r.FormValue("refresh_token"); got != "initial-refresh" {
			http.Error(w, "unexpected refresh token: "+got, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"access_token": "new-access",
			"token_type": "Bearer",
			"expires_in": 3600,
			"refresh_token": "rotated-refresh"
		}`)
	}

	authenticator, err := NewAuthenticator(context.Background(), OIDCConfig{
		IssuerURL: oidcSrv.URL,
		ClientID:  "valisgo-cli",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator failed: %v", err)
	}

	var saved []savedTransition
	base := authenticator.GetTokenSource(context.Background(), "initial-refresh")
	ts := PersistRefreshTokens(base, "initial-refresh", func(previous, next string) error {
		saved = append(saved, savedTransition{previous, next})
		return nil
	})

	tok, err := ts.Token()
	if err != nil {
		t.Fatalf("Token() failed: %v", err)
	}
	if tok.AccessToken != "new-access" || tok.RefreshToken != "rotated-refresh" {
		t.Fatalf("unexpected token: %+v", tok)
	}

	// Second call hits oauth2's reuse cache and must not re-save.
	if _, err := ts.Token(); err != nil {
		t.Fatalf("second Token() failed: %v", err)
	}

	want := []savedTransition{{previous: "initial-refresh", next: "rotated-refresh"}}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved transitions = %+v, want %+v", saved, want)
	}
}

func TestOIDCMiddleware(t *testing.T) {
	oidcSrv := authtest.NewServer(t)
	authenticator, err := NewAuthenticator(context.Background(), OIDCConfig{
		IssuerURL: oidcSrv.URL,
		ClientID:  "valisgo-cli",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator failed: %v", err)
	}
	middleware := OIDCMiddleware(authenticator.Verifier())

	valid := oidcSrv.SignIDToken(t, nil)
	expired := oidcSrv.SignIDToken(t, authtest.Claims{"exp": time.Now().Add(-time.Hour).Unix()})
	wrongIssuer := oidcSrv.SignIDToken(t, authtest.Claims{"iss": "https://other-issuer.example"})
	untrusted := oidcSrv.SignWithUntrustedKey(t, nil)

	// The signature is well-formed and from the right key, but for other claims.
	other := oidcSrv.SignIDToken(t, authtest.Claims{"sub": "other-user"})
	tampered := valid[:strings.LastIndex(valid, ".")] + other[strings.LastIndex(other, "."):]

	tests := []struct {
		name          string
		authorization string
		cookie        string
		wantErr       string // part of the 401 body; empty if the request is allowed
	}{
		{name: "valid bearer token", authorization: "Bearer " + valid},
		{name: "valid cookie", cookie: valid},
		{name: "no token", wantErr: "missing token"},
		{name: "other scheme", authorization: "Basic " + valid, wantErr: "missing token"},
		{name: "no scheme", authorization: valid, wantErr: "missing token"},
		{name: "empty bearer token", authorization: "Bearer ", wantErr: "missing token"},
		{name: "expired bearer token", authorization: "Bearer " + expired, wantErr: "token is expired"},
		{name: "expired cookie", cookie: expired, wantErr: "token is expired"},
		{name: "untrusted key", authorization: "Bearer " + untrusted, wantErr: "failed to verify signature"},
		{name: "tampered signature", authorization: "Bearer " + tampered, wantErr: "failed to verify signature"},
		{name: "not a JWT", authorization: "Bearer garbage", wantErr: "malformed jwt"},
		{name: "wrong issuer", authorization: "Bearer " + wrongIssuer, wantErr: "issued by a different provider"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}))

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.authorization != "" {
				req.Header.Set("Authorization", tc.authorization)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "access_token", Value: tc.cookie})
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if tc.wantErr == "" {
				if !called || rec.Code != http.StatusNoContent {
					t.Fatalf("got %d %q (handler called: %v), want the request to be allowed", rec.Code, rec.Body, called)
				}
				return
			}
			if called {
				t.Error("handler was called for a rejected request")
			}
			if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), tc.wantErr) {
				t.Errorf("got %d %q, want 401 containing %q", rec.Code, rec.Body, tc.wantErr)
			}
		})
	}
}
