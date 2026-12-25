package cmd

import "testing"

func TestLoginCallbackFlagsRegistered(t *testing.T) {
	for _, name := range []string{"bind-address", "port"} {
		if loginCmd.Flags().Lookup(name) == nil {
			t.Fatalf("%s flag not registered", name)
		}
	}
}

func TestLoginDefaults(t *testing.T) {
	t.Run("falls back to loopback and 8585 when unset", func(t *testing.T) {
		t.Setenv("VALISGO_LOGIN_BIND_ADDRESS", "")
		t.Setenv("VALISGO_LOGIN_PORT", "")

		bindAddr, port := loginDefaults()
		if bindAddr != "127.0.0.1" || port != "8585" {
			t.Fatalf("loginDefaults() = (%q, %q), want (%q, %q)", bindAddr, port, "127.0.0.1", "8585")
		}
	})

	t.Run("reads env overrides", func(t *testing.T) {
		t.Setenv("VALISGO_LOGIN_BIND_ADDRESS", "localhost")
		t.Setenv("VALISGO_LOGIN_PORT", "9999")

		bindAddr, port := loginDefaults()
		if bindAddr != "localhost" || port != "9999" {
			t.Fatalf("loginDefaults() = (%q, %q), want (%q, %q)", bindAddr, port, "localhost", "9999")
		}
	})
}

func TestLoginRedirectURL(t *testing.T) {
	tests := []struct {
		name           string
		bindAddr, port string
		want           string
		wantErr        bool
	}{
		{name: "defaults", bindAddr: "127.0.0.1", port: "8585", want: "http://127.0.0.1:8585/callback"},
		{name: "custom host and port", bindAddr: "localhost", port: "9999", want: "http://localhost:9999/callback"},
		{name: "ipv6 loopback", bindAddr: "::1", port: "8585", want: "http://[::1]:8585/callback"},
		{name: "empty values fall back to defaults", bindAddr: "", port: "", want: "http://127.0.0.1:8585/callback"},
		{name: "ipv4 wildcard rejected", bindAddr: "0.0.0.0", port: "8585", wantErr: true},
		{name: "ipv6 wildcard rejected", bindAddr: "::", port: "8585", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := loginRedirectURL(tc.bindAddr, tc.port)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("loginRedirectURL(%q, %q) = %q, want error", tc.bindAddr, tc.port, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("loginRedirectURL(%q, %q) unexpected error: %v", tc.bindAddr, tc.port, err)
			}
			if got != tc.want {
				t.Errorf("loginRedirectURL(%q, %q) = %q, want %q", tc.bindAddr, tc.port, got, tc.want)
			}
		})
	}
}
