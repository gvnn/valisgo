package authapi

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"valisgo/internal/auth"

	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

const defaultReturnTo = "/browse"

// sanitizeReturnTo returns raw if it is a path on this host, or else
// defaultReturnTo.
func sanitizeReturnTo(raw string) string {
	switch {
	case !strings.HasPrefix(raw, "/"),
		strings.HasPrefix(raw, "//"), // browsers read this as an external host
		strings.HasPrefix(raw, `/\`), // same; covered below, but CodeQL looks for it
		strings.Contains(raw, `\`),
		strings.ContainsFunc(raw, unicode.IsControl):
		return defaultReturnTo
	}
	return raw
}

// isSecure reports whether the request arrived over HTTPS, accounting for a
// TLS-terminating proxy that forwards plaintext HTTP with X-Forwarded-Proto.
func isSecure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

type API struct {
	authenticator *auth.Authenticator
}

func NewAPI(authenticator *auth.Authenticator) *API {
	return &API{
		authenticator: authenticator,
	}
}

func (a *API) MountRoutes() chi.Router {
	r := chi.NewRouter()
	r.Get("/login", a.handleLogin)
	r.Get("/callback", a.handleCallback)
	return r
}

func (a *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "Failed to generate state", http.StatusInternalServerError)
		return
	}
	state := base64.URLEncoding.EncodeToString(b)

	// Set state cookie to prevent CSRF
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		MaxAge:   300, // 5 minutes
		Secure:   isSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	returnTo := sanitizeReturnTo(r.URL.Query().Get("return_to"))
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_return_to",
		Value:    returnTo,
		Path:     "/",
		HttpOnly: true,
		MaxAge:   300,
		Secure:   isSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	authURL := a.authenticator.OAuth2Config().AuthCodeURL(state)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (a *API) handleCallback(w http.ResponseWriter, r *http.Request) {
	stateCookie, err := r.Cookie("oauth_state")
	if err != nil || stateCookie.Value == "" {
		http.Error(w, "State cookie missing", http.StatusBadRequest)
		return
	}

	if r.URL.Query().Get("state") != stateCookie.Value {
		http.Error(w, "State mismatch", http.StatusBadRequest)
		return
	}

	if e := r.URL.Query().Get("error"); e != "" {
		slog.WarnContext(r.Context(), "OAuth provider returned an error",
			"error", e,
			"description", r.URL.Query().Get("error_description"))
		http.Error(w, "Login failed", http.StatusBadRequest)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "Code missing", http.StatusBadRequest)
		return
	}

	token, err := a.authenticator.OAuth2Config().Exchange(r.Context(), code)
	if err != nil {
		level := slog.LevelError
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
			level = slog.LevelWarn
		}
		slog.Log(r.Context(), level, "Failed to exchange OAuth token", "error", err)
		http.Error(w, "Failed to exchange token", http.StatusInternalServerError)
		return
	}

	// We prefer the id_token since it's meant for the client to verify identity,
	// but we fallback to access_token if needed.
	rawToken, ok := token.Extra("id_token").(string)
	if !ok {
		rawToken = token.AccessToken
	}

	maxAge := 3600 // 1 hour default
	if !token.Expiry.IsZero() {
		maxAge = int(time.Until(token.Expiry).Seconds())
	}
	if maxAge <= 0 {
		http.Error(w, "Received an already-expired token", http.StatusInternalServerError)
		return
	}

	// Set access_token cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "access_token",
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		MaxAge:   maxAge,
		Secure:   isSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	// Clear state cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
		Secure:   isSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	returnTo := defaultReturnTo
	if cookie, err := r.Cookie("oauth_return_to"); err == nil {
		returnTo = sanitizeReturnTo(cookie.Value)
	}

	// Clear return_to cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_return_to",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
		Secure:   isSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, returnTo, http.StatusFound)
}
