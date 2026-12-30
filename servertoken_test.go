package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Each server gets its own login, whichever server is active.
func TestEnsureValidTokenUsesTheServersOwnLogin(t *testing.T) {
	seedLogins(t, "a.example.com", "b.example.com")
	for _, server := range []string{"a.example.com", "A.Example.com", "b.example.com"} {
		tok, err := ensureValidToken(server)
		if err != nil || !strings.EqualFold(tok.RefreshToken, "ref-"+server) {
			t.Errorf("ensureValidToken(%q) = %+v, %v; want that server's login", server, tok, err)
		}
	}
	if s, err := readConfigFileServer(); err != nil || s != "a.example.com" {
		t.Errorf("active server = %q, %v; want it unchanged", s, err)
	}
}

func TestEnsureValidTokenNeverUsesAnotherServersLogin(t *testing.T) {
	seedLogins(t, "a.example.com")
	for name, get := range map[string]func(string) (*StoredToken, error){
		"ensureValidToken": ensureValidToken, "refreshRejectedToken": refreshRejectedToken,
	} {
		tok, err := get("b.example.com")
		if err == nil || !strings.Contains(err.Error(), "jh auth login -s b.example.com") {
			t.Errorf("%s = %+v, %v; want an error saying how to log in to b.example.com", name, tok, err)
		}
	}
}

// A login an older jh left in ~/.juliahub is for that server only.
func TestLegacyLoginNotUsedForAnotherServer(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JULIA_DEPOT_PATH", t.TempDir())
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	legacy := "server=a.example.com\naccess_token=" + idt + "\nid_token=" + idt + "\nrefresh_token=ref-a\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, err := ensureValidToken("a.example.com"); err != nil || tok.RefreshToken != "ref-a" {
		t.Errorf("own server: %+v, %v", tok, err)
	}
	if tok, err := ensureValidToken("b.example.com"); err == nil {
		t.Errorf("other server: %+v; want an error", tok)
	}
}

func TestEnvTokenOnlyForItsServer(t *testing.T) {
	seedLogins(t, "a.example.com", "b.example.com")
	jwt := longTermJWT(t, "https://a.example.com/dex", time.Now().Add(time.Hour))
	t.Setenv(envToken, jwt)

	if tok, err := ensureValidToken("a.example.com"); err != nil || tok.IDToken != jwt {
		t.Errorf("own server: %+v, %v", tok, err)
	}
	tok, err := ensureValidToken("b.example.com")
	if err == nil || !isNoValidToken(err) || !strings.Contains(err.Error(), "JULIAHUB_SERVER=b.example.com") {
		t.Errorf("other server: %+v, %v; want a final error naming JULIAHUB_SERVER", tok, err)
	}
	// The issuer isn't always the server: JULIAHUB_SERVER says which it is.
	t.Setenv(envServer, "b.example.com")
	if tok, err := ensureValidToken("b.example.com"); err != nil || tok.IDToken != jwt {
		t.Errorf("with JULIAHUB_SERVER: %+v, %v", tok, err)
	}
}

// After a 401 the job client refreshes and saves the login of the server it
// talks to, and leaves the active server's alone.
func TestJobClientRefreshesTheServersOwnLogin(t *testing.T) {
	seedLogins(t, "a.example.com", "b.example.com")
	fresh := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(2 * time.Hour).Unix(), Subject: "fresh"})
	var bearer string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer = r.Header.Get("Authorization")
		fmt.Fprintf(w, "access_token = %q\nid_token = %q\nrefresh_token = \"new-b\"\n", fresh, fresh)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err := createJuliaAuthFile("b.example.com", &StoredToken{
		AccessToken: idt, IDToken: idt, RefreshToken: "old-b", RefreshURL: srv.URL + "/renew",
	}); err != nil {
		t.Fatal(err)
	}

	c := newJobClient("b.example.com")
	c.noteRejection(&jobAPIError{Status: http.StatusUnauthorized})
	tok, err := c.token()
	if err != nil || tok != fresh {
		t.Fatalf("token = %q, %v; want the refreshed one", tok, err)
	}
	if bearer != "Bearer old-b" {
		t.Errorf("refreshed with %q; want b.example.com's refresh token", bearer)
	}
	if b, err := readServerToken("b.example.com"); err != nil || b.RefreshToken != "new-b" {
		t.Errorf("b.example.com's login = %+v, %v; want the refreshed one saved", b, err)
	}
	if a, err := readServerToken("a.example.com"); err != nil || a.RefreshToken != "ref-a.example.com" {
		t.Errorf("a.example.com's login = %+v, %v; want it untouched", a, err)
	}
}

func TestSearchTokenForServer(t *testing.T) {
	seedLogins(t, "a.example.com", "b.example.com")
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix(), Subject: "b"})
	if err := createJuliaAuthFile("b.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "ref-b"}); err != nil {
		t.Fatal(err)
	}
	if got := tokenForServer("b.example.com"); got != idt {
		t.Errorf("tokenForServer(b) = %q; want b's login", got)
	}
	var got string
	stderr := captureOutput(t, &os.Stderr, func() { got = tokenForServer("c.example.com") })
	if got != "" || !strings.Contains(stderr, "is for a.example.com, not c.example.com") {
		t.Errorf("tokenForServer(c) = %q, stderr %q; want no token and a note", got, stderr)
	}
}
