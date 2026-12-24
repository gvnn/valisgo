package cmd

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestProxyDefaultBindAddressIsLoopback(t *testing.T) {
	flag := proxyCmd.Flags().Lookup("bind-address")
	if flag == nil {
		t.Fatal("bind-address flag not registered")
	}
	if flag.DefValue != "127.0.0.1" {
		t.Fatalf("bind-address default = %q, want %q", flag.DefValue, "127.0.0.1")
	}
}

func TestPersistRefreshToken(t *testing.T) {
	t.Run("updates keyring when current matches previous", func(t *testing.T) {
		stored := "r0"
		save := persistRefreshToken(
			func() (string, error) { return stored, nil },
			func(tok string) error { stored = tok; return nil },
		)
		if err := save("r0", "r1"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if stored != "r1" {
			t.Fatalf("stored token = %q, want %q", stored, "r1")
		}
	})

	t.Run("skips write after logout", func(t *testing.T) {
		called := false
		save := persistRefreshToken(
			func() (string, error) { return "", keyring.ErrNotFound },
			func(tok string) error { called = true; return nil },
		)
		if err := save("r0", "r1"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called {
			t.Fatal("expected keyring write to be skipped after logout")
		}
	})

	t.Run("skips write after newer login", func(t *testing.T) {
		stored := "newer-login"
		called := false
		save := persistRefreshToken(
			func() (string, error) { return stored, nil },
			func(tok string) error { called = true; stored = tok; return nil },
		)
		if err := save("r0", "r1"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called || stored != "newer-login" {
			t.Fatalf("expected keyring to keep %q, got %q (called=%v)", "newer-login", stored, called)
		}
	})

	t.Run("returns error when keyring read fails", func(t *testing.T) {
		readErr := errors.New("keyring locked")
		called := false
		save := persistRefreshToken(
			func() (string, error) { return "", readErr },
			func(tok string) error { called = true; return nil },
		)
		if err := save("r0", "r1"); !errors.Is(err, readErr) {
			t.Fatalf("got error %v, want %v", err, readErr)
		}
		if called {
			t.Fatal("expected set not to be called when get fails")
		}
	})

	t.Run("returns error when keyring write fails", func(t *testing.T) {
		writeErr := errors.New("keyring write denied")
		save := persistRefreshToken(
			func() (string, error) { return "r0", nil },
			func(tok string) error { return writeErr },
		)
		if err := save("r0", "r1"); !errors.Is(err, writeErr) {
			t.Fatalf("got error %v, want %v", err, writeErr)
		}
	})
}
