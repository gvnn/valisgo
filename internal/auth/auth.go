package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type OIDCConfig struct {
	IssuerURL         string
	ClientID          string
	ClientSecret      string
	Scopes            []string
	RedirectURL       string
	WorkloadTokenFile string
	WorkloadTokenEnv  string
}

type Authenticator struct {
	Provider *oidc.Provider
	Config   OIDCConfig
}

func NewAuthenticator(ctx context.Context, cfg OIDCConfig) (*Authenticator, error) {
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("failed to discover OIDC provider: %w", err)
	}

	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{oidc.ScopeOpenID, "profile", "email", "offline_access"}
	}

	if cfg.RedirectURL == "" {
		cfg.RedirectURL = "http://127.0.0.1:8585/callback"
	}

	return &Authenticator{
		Provider: provider,
		Config:   cfg,
	}, nil
}

// OAuth2Config builds the oauth2.Config for this authenticator.
func (a *Authenticator) OAuth2Config() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     a.Config.ClientID,
		ClientSecret: a.Config.ClientSecret,
		Endpoint:     a.Provider.Endpoint(),
		Scopes:       a.Config.Scopes,
		RedirectURL:  a.Config.RedirectURL,
	}
}

// Verifier returns an OIDC ID token verifier backed by this authenticator's provider.
func (a *Authenticator) Verifier() *oidc.IDTokenVerifier {
	return a.Provider.Verifier(&oidc.Config{SkipClientIDCheck: true})
}

// LoginBrowser spins up a local server, invokes the provided openBrowser func, and returns the Refresh Token
func (a *Authenticator) LoginBrowser(ctx context.Context, openBrowser func(url string)) (string, error) {
	oauthConf := a.OAuth2Config()

	u, err := url.Parse(a.Config.RedirectURL)
	if err != nil {
		return "", fmt.Errorf("invalid redirect URL: %w", err)
	}

	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate state: %w", err)
	}
	state := base64.URLEncoding.EncodeToString(b)
	authURL := oauthConf.AuthCodeURL(state, oauth2.AccessTypeOffline)

	codeChan := make(chan string)
	errChan := make(chan error)

	mux := http.NewServeMux()
	mux.HandleFunc(u.Path, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "State mismatch", http.StatusBadRequest)
			errChan <- fmt.Errorf("state mismatch")
			return
		}
		if err := r.URL.Query().Get("error"); err != "" {
			http.Error(w, "OAuth Error", http.StatusBadRequest)
			errChan <- fmt.Errorf("oauth error: %s", err)
			return
		}

		code := r.URL.Query().Get("code")
		fmt.Fprintln(w, "Login successful! You can close this window and return to your terminal.")
		codeChan <- code
	})
	server := &http.Server{Addr: u.Host, Handler: mux}

	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errChan <- err
		}
	}()
	defer server.Shutdown(context.Background())

	// Call the injected browser opening function
	slog.Info("Opening browser for authentication...")
	openBrowser(authURL)

	select {
	case err := <-errChan:
		return "", err
	case code := <-codeChan:
		token, err := oauthConf.Exchange(ctx, code)
		if err != nil {
			return "", fmt.Errorf("failed to exchange code: %w", err)
		}
		if token.RefreshToken == "" {
			return "", fmt.Errorf("OIDC provider did not return a refresh token")
		}
		return token.RefreshToken, nil
	}
}

// GetTokenSource creates an oauth2.TokenSource from a refresh token
func (a *Authenticator) GetTokenSource(ctx context.Context, refreshToken string) oauth2.TokenSource {
	token := &oauth2.Token{
		RefreshToken: refreshToken,
	}
	return a.OAuth2Config().TokenSource(ctx, token)
}

const defaultPersistRetryInterval = 30 * time.Second

// PersistRefreshTokens wraps base so that whenever a refreshed token carries a
// new refresh token, save is called with the previously persisted token and the
// new one. Callers can compare previous against stored state to avoid
// overwriting a logout or newer login.
func PersistRefreshTokens(base oauth2.TokenSource, initialRefreshToken string, save func(previous, next string) error) oauth2.TokenSource {
	return &persistingTokenSource{
		base:          base,
		lastToken:     initialRefreshToken,
		save:          save,
		retryInterval: defaultPersistRetryInterval,
		now:           time.Now,
	}
}

type persistingTokenSource struct {
	mu            sync.Mutex
	base          oauth2.TokenSource
	lastToken     string
	save          func(previous, next string) error
	retryInterval time.Duration
	retryAfter    time.Time
	now           func() time.Time
}

func (s *persistingTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tok, err := s.base.Token()
	if err != nil {
		return nil, err
	}

	if tok.RefreshToken == "" || tok.RefreshToken == s.lastToken {
		return tok, nil
	}

	now := s.now()
	if !s.retryAfter.IsZero() && now.Before(s.retryAfter) {
		return tok, nil
	}

	if err := s.save(s.lastToken, tok.RefreshToken); err != nil {
		slog.Warn("Failed to persist rotated refresh token", "error", err)
		s.retryAfter = now.Add(s.retryInterval)
		return tok, nil
	}

	s.lastToken = tok.RefreshToken
	s.retryAfter = time.Time{}
	return tok, nil
}

// OIDCMiddleware creates a middleware that verifies Bearer tokens or cookies
func OIDCMiddleware(verifier *oidc.IDTokenVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rawToken string

			authHeader := r.Header.Get("Authorization")
			if len(authHeader) > 7 && strings.HasPrefix(authHeader, "Bearer ") {
				rawToken = authHeader[7:]
			} else {
				cookie, err := r.Cookie("access_token")
				if err == nil {
					rawToken = cookie.Value
				}
			}

			if rawToken == "" {
				http.Error(w, "Unauthorized: missing token", http.StatusUnauthorized)
				return
			}

			_, err := verifier.Verify(r.Context(), rawToken)
			if err != nil {
				var expired *oidc.TokenExpiredError
				if errors.As(err, &expired) {
					slog.InfoContext(r.Context(), "Rejected expired OIDC token", "error", err)
					http.Error(w, "Unauthorized: token expired", http.StatusUnauthorized)
					return
				}
				slog.WarnContext(r.Context(), "Failed to verify OIDC token", "error", err)
				http.Error(w, "Unauthorized: invalid token", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
