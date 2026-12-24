package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"valisgo/cmd/cli/proxy"
	"valisgo/internal/auth"
	"valisgo/internal/strutil"

	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"
	"golang.org/x/oauth2"
)

var (
	proxyPort     string
	proxyUpstream string
	proxyBindAddr string
)

var proxyCmd = &cobra.Command{
	Use:   "proxy",
	Short: "Start a local transparent proxy with credential injection",
	PreRun: func(cmd *cobra.Command, args []string) {
		if proxyUpstream == "" {
			proxyUpstream = address
		}
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()

		bindAddr := fmt.Sprintf("%s:%s", proxyBindAddr, proxyPort)

		var ts oauth2.TokenSource
		if valisgoToken != "" {
			ts = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: valisgoToken})
		} else {
			cfg := auth.OIDCConfig{
				IssuerURL: oidcIssuer,
				ClientID:  oidcClientID,
				Scopes:    strutil.ParseCommaSeparated(oidcScopes),
			}
			authenticator, err := auth.NewAuthenticator(ctx, cfg)
			if err != nil {
				return fmt.Errorf("failed to initialize OIDC provider: %w", err)
			}

			refreshToken, err := keyring.Get("valisgo", "refresh_token")
			if err != nil {
				return fmt.Errorf("no refresh token found. please run 'valisgo-cli login'")
			}
			ts = auth.PersistRefreshTokens(
				authenticator.GetTokenSource(ctx, refreshToken),
				refreshToken,
				persistRefreshToken(
					func() (string, error) { return keyring.Get("valisgo", "refresh_token") },
					func(token string) error { return keyring.Set("valisgo", "refresh_token", token) },
				),
			)
		}

		srv, err := proxy.NewServer(proxyUpstream, bindAddr, ts)
		if err != nil {
			return err
		}

		return srv.Start(ctx)
	},
}

// persistRefreshToken updates the keyring only if it still holds the previous
// refresh token, avoiding overwriting a logout or a newer login.
func persistRefreshToken(get func() (string, error), set func(string) error) func(previous, next string) error {
	return func(previous, next string) error {
		current, err := get()
		if errors.Is(err, keyring.ErrNotFound) {
			slog.Info("Skipping refresh token update: token was removed from keyring")
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to read refresh token from keyring: %w", err)
		}
		if current != previous {
			slog.Info("Skipping refresh token update: keyring holds a different token")
			return nil
		}
		if err := set(next); err != nil {
			return fmt.Errorf("failed to save refresh token to keyring: %w", err)
		}
		return nil
	}
}

func init() {
	defaultProxyPort := os.Getenv("VALISGO_PROXY_PORT")
	if defaultProxyPort == "" {
		defaultProxyPort = "9000"
	}

	defaultProxyBindAddr := os.Getenv("VALISGO_PROXY_BIND_ADDRESS")
	if defaultProxyBindAddr == "" {
		defaultProxyBindAddr = "127.0.0.1"
	}

	proxyCmd.Flags().StringVar(&proxyPort, "port", defaultProxyPort, "Port to bind the local proxy (env: VALISGO_PROXY_PORT)")
	proxyCmd.Flags().StringVar(&proxyBindAddr, "bind-address", defaultProxyBindAddr, "Address to bind the local proxy (env: VALISGO_PROXY_BIND_ADDRESS)")
	proxyCmd.Flags().StringVar(&proxyUpstream, "upstream", "", "Valisgo registry to proxy to (defaults to global --address)")

	rootCmd.AddCommand(proxyCmd)
}
