// Package authtest runs an OpenID Connect provider for tests. It must not
// import internal/auth, so that that package's tests can use it.
//
// Tokens are valid unless a test overrides a claim:
//
//	srv := authtest.NewServer(t)
//	valid := srv.SignIDToken(t, nil)
//	expired := srv.SignIDToken(t, authtest.Claims{"exp": time.Now().Add(-time.Hour).Unix()})
package authtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

const keyID = "test-key"

// Claims are ID token claims that replace or extend the default ones.
type Claims map[string]any

// Server is a fake OpenID Connect provider. Its URL is the issuer.
type Server struct {
	*httptest.Server
	// TokenHandler answers /token, which returns 404 if it is nil. Set it
	// before sending a request that uses it.
	TokenHandler http.HandlerFunc

	key *ecdsa.PrivateKey
}

// NewServer starts a provider that is closed when the test ends.
func NewServer(t testing.TB) *Server {
	t.Helper()
	s := &Server{key: newKey(t)}
	provider := &oidctest.Server{
		PublicKeys: []oidctest.PublicKey{{PublicKey: s.key.Public(), KeyID: keyID, Algorithm: oidc.ES256}},
		Algorithms: []string{oidc.ES256},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" && s.TokenHandler != nil {
			s.TokenHandler(w, r)
			return
		}
		provider.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	provider.SetIssuer(s.URL)
	return s
}

// SignIDToken returns a token signed with the provider's key. Without
// overrides it is valid for an hour.
func (s *Server) SignIDToken(t testing.TB, overrides Claims) string {
	t.Helper()
	return s.sign(t, s.key, overrides)
}

// SignWithUntrustedKey is like SignIDToken, but uses a key that the provider
// does not publish. The token still names the provider's key ID.
func (s *Server) SignWithUntrustedKey(t testing.TB, overrides Claims) string {
	t.Helper()
	return s.sign(t, newKey(t), overrides)
}

func (s *Server) sign(t testing.TB, key *ecdsa.PrivateKey, overrides Claims) string {
	t.Helper()
	now := time.Now()
	claims := Claims{
		"iss": s.URL,
		"aud": "valisgo-test",
		"sub": "test-user",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	maps.Copy(claims, overrides)
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("failed to encode claims: %v", err)
	}
	return oidctest.SignIDToken(key, keyID, oidc.ES256, string(payload))
}

func newKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	return key
}
