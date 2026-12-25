package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"

	"valisgo/cmd/cli/browser"
	"valisgo/internal/auth"
	"valisgo/internal/strutil"

	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"
)

const (
	defaultLoginBindAddr = "127.0.0.1"
	defaultLoginPort     = "8585"
)

var (
	loginPort     string
	loginBindAddr string
)

func loginDefaults() (bindAddr, port string) {
	bindAddr = os.Getenv("VALISGO_LOGIN_BIND_ADDRESS")
	if bindAddr == "" {
		bindAddr = defaultLoginBindAddr
	}
	port = os.Getenv("VALISGO_LOGIN_PORT")
	if port == "" {
		port = defaultLoginPort
	}
	return bindAddr, port
}

func loginRedirectURL(bindAddr, port string) (string, error) {
	if bindAddr == "" {
		bindAddr = defaultLoginBindAddr
	}
	if port == "" {
		port = defaultLoginPort
	}
	if ip := net.ParseIP(bindAddr); ip != nil && ip.IsUnspecified() {
		return "", fmt.Errorf("--bind-address %s can't be used as a callback URL; use a loopback address such as 127.0.0.1", bindAddr)
	}
	return fmt.Sprintf("http://%s/callback", net.JoinHostPort(bindAddr, port)), nil
}

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Authenticate via OIDC to get a refresh token",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()

		redirectURL, err := loginRedirectURL(loginBindAddr, loginPort)
		if err != nil {
			return err
		}

		cfg := auth.OIDCConfig{
			IssuerURL:   oidcIssuer,
			ClientID:    oidcClientID,
			Scopes:      strutil.ParseCommaSeparated(oidcScopes),
			RedirectURL: redirectURL,
		}

		authenticator, err := auth.NewAuthenticator(ctx, cfg)
		if err != nil {
			return err
		}

		// Run the browser login flow
		refreshToken, err := authenticator.LoginBrowser(ctx, browser.Open)
		if err != nil {
			return err
		}

		err = keyring.Set("valisgo", "refresh_token", refreshToken)
		if err != nil {
			return fmt.Errorf("failed to save token to system keyring: %w", err)
		}

		slog.Info("Refresh token saved securely to system keyring.")
		slog.Info("You can now run 'valisgo-cli proxy' or standard CLI commands!")
		return nil
	},
}

func init() {
	bindAddr, port := loginDefaults()

	loginCmd.Flags().StringVar(&loginPort, "port", port, "Port to bind the local OAuth callback server (env: VALISGO_LOGIN_PORT)")
	loginCmd.Flags().StringVar(&loginBindAddr, "bind-address", bindAddr, "Address to bind the local OAuth callback server (env: VALISGO_LOGIN_BIND_ADDRESS)")

	rootCmd.AddCommand(loginCmd)
}
