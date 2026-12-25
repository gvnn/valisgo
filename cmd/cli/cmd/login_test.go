package cmd

import "testing"

func TestLoginDefaultCallbackFlags(t *testing.T) {
	tests := []struct {
		flag, want string
	}{
		{"bind-address", "127.0.0.1"},
		{"port", "8585"},
	}

	for _, tc := range tests {
		f := loginCmd.Flags().Lookup(tc.flag)
		if f == nil {
			t.Fatalf("%s flag not registered", tc.flag)
		}
		if f.DefValue != tc.want {
			t.Errorf("%s default = %q, want %q", tc.flag, f.DefValue, tc.want)
		}
	}
}

func TestLoginRedirectURL(t *testing.T) {
	tests := []struct {
		name           string
		bindAddr, port string
		want           string
	}{
		{"defaults", "127.0.0.1", "8585", "http://127.0.0.1:8585/callback"},
		{"custom host and port", "localhost", "9999", "http://localhost:9999/callback"},
		{"ipv6 loopback", "::1", "8585", "http://[::1]:8585/callback"},
		{"empty values fall back to defaults", "", "", "http://127.0.0.1:8585/callback"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := loginRedirectURL(tc.bindAddr, tc.port); got != tc.want {
				t.Errorf("loginRedirectURL(%q, %q) = %q, want %q", tc.bindAddr, tc.port, got, tc.want)
			}
		})
	}
}
