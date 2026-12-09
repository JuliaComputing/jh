package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedLogin(t *testing.T, config string) {
	t.Helper()
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAuthRefreshServerFlag(t *testing.T) {
	f := authRefreshCmd.Flags().Lookup("server")
	if f == nil {
		t.Fatal("jh auth refresh has no --server flag")
	}
	login := authLoginCmd.Flags().Lookup("server")
	if f.Shorthand != login.Shorthand || f.DefValue != login.DefValue || f.Usage != login.Usage {
		t.Errorf("--server = -%s %q %q, want it like jh auth login's: -%s %q %q",
			f.Shorthand, f.DefValue, f.Usage, login.Shorthand, login.DefValue, login.Usage)
	}
}

func TestTokenToRefresh(t *testing.T) {
	seedLogin(t, "server=mycompany.juliahub.com\naccess_token=acc\nrefresh_token=ref\nid_token=idt\n")

	// Without --server, and with --server naming the stored login's server
	// in full, as a short name or in other letter case, the stored login is
	// refreshed.
	for _, server := range []string{"", "mycompany.juliahub.com", "mycompany", "MyCompany.JuliaHub.com"} {
		tok, err := tokenToRefresh(server, server != "")
		if err != nil {
			t.Errorf("tokenToRefresh(%q): %v", server, err)
			continue
		}
		if tok.Server != "mycompany.juliahub.com" || tok.RefreshToken != "ref" {
			t.Errorf("tokenToRefresh(%q) = %+v", server, tok)
		}
	}

	// An empty --server is refused rather than taken as no --server.
	for _, server := range []string{"", " "} {
		if _, err := tokenToRefresh(server, true); err == nil || !strings.Contains(err.Error(), "--server is empty") {
			t.Errorf("tokenToRefresh(%q, true): %v", server, err)
		}
	}

	// Another server is refused, with how to log in to it.
	_, err := tokenToRefresh("other", true)
	if err == nil {
		t.Fatal("a login for another server must not be refreshed")
	}
	for _, want := range []string{"mycompany.juliahub.com", "other.juliahub.com", "jh auth login -s other.juliahub.com"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestTokenToRefreshUnrefreshable(t *testing.T) {
	seedLogin(t, "server=juliahub.com\naccess_token=acc\nid_token=idt\n")
	if _, err := tokenToRefresh("juliahub", true); err == nil || !strings.Contains(err.Error(), "no refresh token") {
		t.Errorf("login without a refresh token: %v", err)
	}

	// A token from the environment is never refreshed, whatever --server says.
	t.Setenv(envToken, longTermJWT(t, "https://jh.example.com/dex", time.Now().Add(time.Hour)))
	for _, server := range []string{"", "jh.example.com"} {
		if _, err := tokenToRefresh(server, server != ""); err == nil || !strings.Contains(err.Error(), "long-term token") {
			t.Errorf("tokenToRefresh(%q) with an env token: %v", server, err)
		}
	}

	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	if _, err := tokenToRefresh("juliahub.com", true); err == nil || !strings.Contains(err.Error(), "failed to read stored token") {
		t.Errorf("no login: %v", err)
	}
}
