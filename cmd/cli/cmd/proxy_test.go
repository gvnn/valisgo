package cmd

import "testing"

func TestProxyDefaultBindAddressIsLoopback(t *testing.T) {
	flag := proxyCmd.Flags().Lookup("bind-address")
	if flag == nil {
		t.Fatal("bind-address flag not registered")
	}
	if flag.DefValue != "127.0.0.1" {
		t.Fatalf("bind-address default = %q, want %q", flag.DefValue, "127.0.0.1")
	}
}
