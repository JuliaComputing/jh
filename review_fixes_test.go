package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// captureOutput returns what fn writes to the given *os.File variable.
func captureOutput(t *testing.T, f **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := *f
	*f = w
	defer func() { *f = saved }()
	fn()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// A login without a refresh token or a known lifetime is written so Pkg does
// not take it as expired at once, nor try to refresh it with an empty bearer.
func TestAuthFileContentOmitsUnknownFields(t *testing.T) {
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	content, err := authFileContent("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"refresh_token", "refresh_url", "expires_in"} {
		if strings.Contains(content, key+" =") {
			t.Errorf("auth.toml without a refresh token or lifetime has %s:\n%s", key, content)
		}
	}
	if fields, err := parseAuthTOML(content); err != nil || fields["access_token"] != idt {
		t.Errorf("parseAuthTOML = %v, %v", fields, err)
	}

	content, err = authFileContent("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "r", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`refresh_token = "r"`, `refresh_url = "https://jh.example.com/auth/renew/token.toml/device/"`, "expires_in = 3600"} {
		if !strings.Contains(content, want) {
			t.Errorf("auth.toml lacks %s:\n%s", want, content)
		}
	}
}

// A login to another server is saved even when an older jh's login for the
// configured server cannot be kept.
func TestLoginSavedWhenLegacyLoginCannotBeKept(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	legacy := "server=a.example.com\naccess_token=not-a-jwt\nrefresh_token=ref-a\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	var err error
	stderr := captureOutput(t, &os.Stderr, func() {
		err = writeTokenToConfig("b.example.com", TokenResponse{AccessToken: idt, IDToken: idt, RefreshToken: "ref-b"})
	})
	if err != nil {
		t.Fatalf("writeTokenToConfig = %v", err)
	}
	if !strings.Contains(stderr, "a.example.com") {
		t.Errorf("stderr = %q; want a warning naming the login not kept", stderr)
	}
	if tok, err := readStoredToken(); err != nil || tok.Server != "b.example.com" || tok.RefreshToken != "ref-b" {
		t.Errorf("readStoredToken = %+v, %v; want the new login", tok, err)
	}
}

// 'jh run setup' with a token in the environment says nothing was set up.
func TestRunSetupWithEnvTokenReportsNothingSetUp(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envToken, longTermJWT(t, "https://jh.example.com/dex", time.Now().Add(time.Hour)))
	var stdout string
	captureOutput(t, &os.Stderr, func() {
		stdout = captureOutput(t, &os.Stdout, func() { runSetupCmd.Run(runSetupCmd, nil) })
	})
	if strings.Contains(stdout, "setup complete") || !strings.Contains(stdout, "No Julia credentials were set up") {
		t.Errorf("stdout = %q", stdout)
	}
}
