package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedLogins stores a login (refresh token "ref-<server>") for each server
// and makes the first one the configured server.
func seedLogins(t *testing.T, servers ...string) {
	t.Helper()
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("JULIA_DEPOT_PATH", t.TempDir())
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	for _, s := range servers {
		if err := createJuliaAuthFile(s, &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "ref-" + s}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeConfigFile(servers[0]); err != nil {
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
	seedLogins(t, "mycompany.juliahub.com", "other.juliahub.com")

	// Without --server, the configured server's login; with it, the named
	// server's (in full or as a short name; the configured one also in other
	// letter case).
	for server, want := range map[string]string{
		"":                       "mycompany.juliahub.com",
		"mycompany.juliahub.com": "mycompany.juliahub.com",
		"MyCompany.JuliaHub.com": "mycompany.juliahub.com",
		"other":                  "other.juliahub.com",
	} {
		tok, err := tokenToRefresh(server, server != "")
		if err != nil {
			t.Errorf("tokenToRefresh(%q): %v", server, err)
			continue
		}
		if tok.Server != want || tok.RefreshToken != "ref-"+want {
			t.Errorf("tokenToRefresh(%q) = %+v, want the login for %s", server, tok, want)
		}
	}
	// --server does not change the configured server.
	if s, _ := readConfigFileServer(); s != "mycompany.juliahub.com" {
		t.Errorf("configured server = %q", s)
	}

	// An empty --server is refused rather than taken as no --server.
	for _, server := range []string{"", " "} {
		if _, err := tokenToRefresh(server, true); err == nil || !strings.Contains(err.Error(), "--server is empty") {
			t.Errorf("tokenToRefresh(%q, true): %v", server, err)
		}
	}

	// A server without a login, with how to log in to it.
	if _, err := tokenToRefresh("third", true); err == nil || !strings.Contains(err.Error(), "jh auth login -s third.juliahub.com") {
		t.Errorf("no login for the server: %v", err)
	}
}

func TestTokenToRefreshMigratesLegacyLogin(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JULIA_DEPOT_PATH", "")
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	config := "server=jh.example.com\naccess_token=" + idt + "\nrefresh_token=legacy\nid_token=" + idt + "\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, err := tokenToRefresh("jh.example.com", true)
	if err != nil || tok.RefreshToken != "legacy" {
		t.Fatalf("tokenToRefresh = %+v, %v; want the login from ~/.juliahub", tok, err)
	}
	if _, err := readServerToken("jh.example.com"); err != nil {
		t.Errorf("login was not moved to auth.toml: %v", err)
	}
}

func TestLoginWarnsAboutOtherDepot(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	login := func() string {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := os.Stderr
		os.Stderr = w
		err = writeTokenToConfig("jh.example.com", TokenResponse{AccessToken: idt, IDToken: idt})
		os.Stderr = stderr
		w.Close()
		out, _ := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	depot := t.TempDir() // clearTokenEnv's JULIA_DEPOT_PATH is not ~/.julia
	t.Setenv("JULIA_DEPOT_PATH", depot)
	if out := login(); !strings.Contains(out, "JULIA_DEPOT_PATH") || !strings.Contains(out, filepath.Join(depot, "servers", "jh.example.com", "auth.toml")) {
		t.Errorf("login into %s: stderr = %q; want a warning naming the auth.toml", depot, out)
	}

	t.Setenv("JULIA_DEPOT_PATH", "")
	if out := login(); out != "" {
		t.Errorf("login into ~/.julia: stderr = %q; want no warning", out)
	}
}

func TestTokenToRefreshUnrefreshable(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("JULIA_DEPOT_PATH", t.TempDir())
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err := writeTokenToConfig("juliahub.com", TokenResponse{AccessToken: idt, IDToken: idt}); err != nil {
		t.Fatal(err)
	}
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
}

func TestRefreshTokenAtRefreshURL(t *testing.T) {
	newIDT := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(2 * time.Hour).Unix(), Name: "New Name", Email: "n@e.w"})
	var auth []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// JuliaHub's renew endpoint; this one omits the (unrotated) refresh token.
		fmt.Fprintf(w, "access_token = %q\nid_token = %q\nexpires_in = 7200\nuser_email = \"n@e.w\"\nname = \"New Name\"\n", newIDT, newIDT)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })

	stored := &StoredToken{Server: "jh.example.com", RefreshToken: "good", RefreshURL: srv.URL + "/auth/renew/token.toml/device/"}
	got, err := refreshToken(stored)
	if err != nil {
		t.Fatal(err)
	}
	if want := "GET /auth/renew/token.toml/device/ Bearer good"; len(auth) != 1 || auth[0] != want {
		t.Errorf("requests = %q, want [%q]", auth, want)
	}
	if got.IDToken != newIDT || got.AccessToken != newIDT || got.RefreshToken != "good" || got.RefreshURL != stored.RefreshURL ||
		got.Server != "jh.example.com" || got.Name != "New Name" || got.Email != "n@e.w" || got.ExpiresIn != 7200 {
		t.Errorf("refreshed = %+v", got)
	}

	stored.RefreshToken = "revoked"
	if _, err := refreshToken(stored); !isNoValidToken(err) {
		t.Errorf("a refused refresh token: isNoValidToken(%v) = false", err)
	}

	stored.RefreshURL = strings.Replace(stored.RefreshURL, "https://", "http://", 1)
	n := len(auth)
	if _, err := refreshToken(stored); err == nil || !strings.Contains(err.Error(), "not an https URL") || len(auth) != n {
		t.Errorf("an http refresh_url: %v (%d requests)", err, len(auth)-n)
	}
}

func TestRefreshTokenFallsBackToDex(t *testing.T) {
	newIDT := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(2 * time.Hour).Unix(), Email: "n@e.w"})
	for name, renew := range map[string]http.HandlerFunc{
		"missing endpoint": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"login page":       func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html><body>Log in</body></html>")) },
		"unknown path refused": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var dexForms []string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/dex/token" {
					renew(w, r)
					return
				}
				r.ParseForm()
				dexForms = append(dexForms, r.PostForm.Encode())
				fmt.Fprintf(w, `{"access_token":%q,"id_token":%q,"refresh_token":"rotated"}`, newIDT, newIDT)
			}))
			defer srv.Close()
			old := refreshHTTPClient
			refreshHTTPClient = srv.Client()
			t.Cleanup(func() { refreshHTTPClient = old })
			host := strings.TrimPrefix(srv.URL, "https://")
			stubAuthDiscovery(t, func(server string) string { return server })

			got, err := refreshToken(&StoredToken{Server: host, RefreshToken: "ref", RefreshURL: deviceRenewURL(host)})
			if err != nil {
				t.Fatal(err)
			}
			if want := "client_id=device&grant_type=refresh_token&refresh_token=ref"; len(dexForms) != 1 || dexForms[0] != want {
				t.Errorf("dex requests = %q, want [%q]", dexForms, want)
			}
			if got.IDToken != newIDT || got.RefreshToken != "rotated" || got.RefreshURL != deviceRenewURL(host) || got.Email != "n@e.w" {
				t.Errorf("refreshed = %+v", got)
			}
		})
	}
}

func TestEnsureValidTokenRefreshesAuthFile(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	depot := t.TempDir()
	t.Setenv("JULIA_DEPOT_PATH", depot)
	newIDT := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "access_token = %q\nid_token = %q\nrefresh_token = \"rotated\"\n", newIDT, newIDT)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })

	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	if err := createJuliaAuthFile("jh.example.com", &StoredToken{
		AccessToken: expired, IDToken: expired, RefreshToken: "ref", RefreshURL: srv.URL + "/renew",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	tok, err := ensureActiveToken()
	if err != nil || tok.IDToken != newIDT || tok.RefreshToken != "rotated" {
		t.Fatalf("ensureActiveToken = %+v, %v", tok, err)
	}
	data, err := os.ReadFile(filepath.Join(depot, "servers", "jh.example.com", "auth.toml"))
	if err != nil || !strings.Contains(string(data), `refresh_token = "rotated"`) || !strings.Contains(string(data), `id_token = "`+newIDT+`"`) {
		t.Errorf("auth.toml after refresh (%v):\n%s", err, data)
	}
}

func TestRefreshRefusesHTTPRedirect(t *testing.T) {
	var plain []string
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plain = append(plain, r.URL.Path)
	}))
	defer httpSrv.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpSrv.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	host := strings.TrimPrefix(srv.URL, "https://")
	stubAuthDiscovery(t, func(server string) string { return server })

	for _, refreshURL := range []string{srv.URL + "/renew", srv.URL + "/dex/token"} {
		_, err := refreshToken(&StoredToken{Server: host, RefreshToken: "secret", RefreshURL: refreshURL})
		if err == nil || !strings.Contains(err.Error(), "not https") {
			t.Errorf("refresh at %s: %v", refreshURL, err)
		}
	}
	if len(plain) != 0 {
		t.Errorf("plain-http requests: %q", plain)
	}
}

func TestEnsureValidTokenUsesLoginRotatedMeanwhile(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	fresh := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	// The server refuses the old refresh token, and meanwhile Pkg has saved
	// the login it got with it.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := createJuliaAuthFile("jh.example.com", &StoredToken{AccessToken: fresh, IDToken: fresh, RefreshToken: "by-pkg"}); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	if err := createJuliaAuthFile("jh.example.com", &StoredToken{
		AccessToken: expired, IDToken: expired, RefreshToken: "old", RefreshURL: srv.URL + "/renew",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	tok, err := ensureActiveToken()
	if err != nil || tok.RefreshToken != "by-pkg" {
		t.Errorf("ensureActiveToken = %+v, %v; want Pkg's login", tok, err)
	}
}

// JuliaHub's renew endpoint answers a refused refresh token with a 500; dex
// then says it was refused, and the login Pkg rotated meanwhile is used.
func TestEnsureValidTokenRenewServerError(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	fresh := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	pkgRotates := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/renew":
			if pkgRotates {
				if err := createJuliaAuthFile("jh.example.com", &StoredToken{AccessToken: fresh, IDToken: fresh, RefreshToken: "by-pkg"}); err != nil {
					t.Error(err)
				}
			}
			w.WriteHeader(http.StatusInternalServerError)
		case "/dex/token":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	host := strings.TrimPrefix(srv.URL, "https://")
	stubAuthDiscovery(t, func(string) string { return host })
	stale := &StoredToken{Server: "jh.example.com", AccessToken: expired, IDToken: expired, RefreshToken: "old", RefreshURL: srv.URL + "/renew"}
	if err := createJuliaAuthFile("jh.example.com", stale); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	tok, err := ensureActiveToken()
	if err != nil || tok.RefreshToken != "by-pkg" {
		t.Errorf("ensureActiveToken = %+v, %v; want Pkg's login", tok, err)
	}

	// Not jh's own renew URL: no dex retry (dex may refuse another client's
	// token), and the 500 stays retryable.
	pkgRotates = false
	if _, err := refreshToken(stale); isNoValidToken(err) || !errors.Is(err, errTokenEndpointUnavailable) {
		t.Errorf("refreshToken after a renew 500 = %v; want the retryable 500", err)
	}
}

// For jh's own renew URL, a 5xx falls back to dex; a dex refusal then returns
// the retryable 5xx, as the renew endpoint may only be down for now.
func TestRefreshDeviceRenewServerError(t *testing.T) {
	fresh := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	dexRefuses := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/renew/token.toml/device/":
			w.WriteHeader(http.StatusBadGateway)
		case "/dex/token":
			if dexRefuses {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			fmt.Fprintf(w, `{"access_token":%q,"id_token":%q,"refresh_token":"rotated"}`, fresh, fresh)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	host := strings.TrimPrefix(srv.URL, "https://")
	stubAuthDiscovery(t, func(string) string { return host })
	stored := &StoredToken{Server: host, AccessToken: fresh, IDToken: fresh, RefreshToken: "old", RefreshURL: deviceRenewURL(host)}

	if _, err := refreshToken(stored); isNoValidToken(err) || !errors.Is(err, errTokenEndpointUnavailable) {
		t.Errorf("dex refused: %v; want the retryable 502", err)
	}
	dexRefuses = false
	if tok, err := refreshToken(stored); err != nil || tok.RefreshToken != "rotated" || tok.RefreshURL != deviceRenewURL(host) {
		t.Errorf("dex took it: %+v, %v", tok, err)
	}
}

// A refresh that couldn't be saved would spend the rotating refresh token:
// jh checks first, and doesn't send it.
func TestEnsureValidTokenChecksSavableFirst(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("refresh request %s; want none", r.URL.Path)
	}))
	defer srv.Close()
	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	if err := createJuliaAuthFile("jh.example.com", &StoredToken{
		AccessToken: expired, IDToken: expired, RefreshToken: "old", RefreshURL: srv.URL + "/renew",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	// A servers/<server> directory jh doesn't own: jh can't make it 0700.
	path, _ := juliaAuthFilePath("jh.example.com")
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	old := chmodFile
	chmodFile = func(string, os.FileMode) error { return os.ErrPermission }
	t.Cleanup(func() { chmodFile = old })
	if _, err := ensureActiveToken(); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("ensureActiveToken: %v; want an error naming %s", err, path)
	}

}

// A login jh can't save (the depot isn't writable) fails, naming the path.
func TestLoginFailsWhenDepotNotWritable(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	depot := t.TempDir()
	t.Setenv("JULIA_DEPOT_PATH", depot)
	if err := os.Chmod(depot, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(depot, 0o700) })
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	err := writeTokenToConfig("jh.example.com", TokenResponse{AccessToken: idt, IDToken: idt})
	if err == nil || !strings.Contains(err.Error(), depot) {
		t.Errorf("writeTokenToConfig: %v; want an error naming %s", err, depot)
	}
	if s, _ := readConfigFileServer(); s == "jh.example.com" {
		t.Error("~/.juliahub switched to a server without a saved login")
	}
}

// Migration doesn't undo a login to another server finished meanwhile.
func TestMigrationKeepsConcurrentServerSwitch(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JULIA_DEPOT_PATH", "")
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	config := "server=a.example.com\naccess_token=" + idt + "\nrefresh_token=ref-a\nid_token=" + idt + "\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy, err := readLegacyLogin()
	if err != nil || legacy == nil {
		t.Fatalf("readLegacyLogin = %+v, %v", legacy, err)
	}
	if err := writeConfigFile("b.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyLogin(legacy); err != nil {
		t.Fatal(err)
	}
	if s, _ := readConfigFileServer(); s != "b.example.com" {
		t.Errorf("active server = %s; want b.example.com", s)
	}

	// Nor does saving a refresh of the legacy login: it goes to ~/.julia.
	refreshed := &StoredToken{Server: "a.example.com", AccessToken: idt, IDToken: idt, RefreshToken: "rotated"}
	refreshed.keepOrigin(legacy)
	if err := saveLogin(refreshed); err != nil {
		t.Fatal(err)
	}
	if s, _ := readConfigFileServer(); s != "b.example.com" {
		t.Errorf("active server after saving = %s; want b.example.com", s)
	}
	if tok, err := readServerToken("a.example.com"); err != nil || tok.RefreshToken != "rotated" {
		t.Errorf("a.example.com in ~/.julia = %+v, %v; want the refresh", tok, err)
	}

	// A new login saved there meanwhile is kept.
	if err := createJuliaAuthFile("a.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "new-login"}); err != nil {
		t.Fatal(err)
	}
	again := &StoredToken{Server: "a.example.com", AccessToken: idt, IDToken: idt, RefreshToken: "rotated-again"}
	again.keepOrigin(legacy)
	if err := saveLogin(again); err != nil {
		t.Fatal(err)
	}
	if tok, err := readServerToken("a.example.com"); err != nil || tok.RefreshToken != "new-login" {
		t.Errorf("a.example.com in ~/.julia = %+v, %v; want the new login", tok, err)
	}
}

// While Pkg replaces auth.toml (delete, then move), a read waits for it.
func TestReadServerTokenWaitsForReplacement(t *testing.T) {
	clearTokenEnv(t)
	authFileRetryDelay = 20 * time.Millisecond
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	path, _ := juliaAuthFilePath("jh.example.com")
	done := make(chan error)
	go func() {
		time.Sleep(30 * time.Millisecond)
		done <- createJuliaAuthFile("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "new"})
	}()
	tok, err := readServerToken("jh.example.com")
	if werr := <-done; werr != nil {
		t.Fatal(werr)
	}
	if err != nil || tok.RefreshToken != "new" {
		t.Errorf("readServerToken = %+v, %v; want the login written to %s meanwhile", tok, err, path)
	}
}

// Logging in to another server first moves an older jh's login for the
// configured server into ~/.julia instead of dropping it.
func TestLoginKeepsLegacyLoginOfOtherServer(t *testing.T) {
	clearTokenEnv(t) // JULIA_DEPOT_PATH is a temp depot, not ~/.julia
	home := t.TempDir()
	t.Setenv("HOME", home)
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	legacy := "server=a.example.com\naccess_token=" + idt + "\nrefresh_token=ref-a\nid_token=" + idt + "\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeTokenToConfig("b.example.com", TokenResponse{AccessToken: idt, IDToken: idt, RefreshToken: "ref-b"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JULIA_DEPOT_PATH", "")
	if tok, err := readServerToken("a.example.com"); err != nil || tok.RefreshToken != "ref-a" {
		t.Errorf("a.example.com in ~/.julia = %+v, %v; want the legacy login", tok, err)
	}
	if data, _ := os.ReadFile(filepath.Join(home, ".juliahub")); string(data) != "server=b.example.com\n" {
		t.Errorf("~/.juliahub = %q", data)
	}
}

// A login re-read after a failed refresh is used only if it is for the same
// server: the active server may have changed meanwhile.
func TestEnsureValidTokenIgnoresOtherServerAfterFailure(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	fresh := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := createJuliaAuthFile("other.example.com", &StoredToken{AccessToken: fresh, IDToken: fresh, RefreshToken: "other"}); err != nil {
			t.Error(err)
		}
		if err := writeConfigFile("other.example.com"); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	if err := createJuliaAuthFile("jh.example.com", &StoredToken{
		AccessToken: expired, IDToken: expired, RefreshToken: "old", RefreshURL: srv.URL + "/renew",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	if tok, err := ensureActiveToken(); err == nil {
		t.Errorf("ensureActiveToken = %+v; want the refusal, not other.example.com's login", tok)
	}
}

// Logging in elsewhere doesn't write to ~/.julia when the legacy server
// already has a login there (the depot may be read-only).
func TestLoginKeepsExistingAuthFileOfLegacyServer(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	dir := filepath.Join(home, ".julia", "servers", "a.example.com")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := "access_token = \"" + idt + "\"\nrefresh_token = \"existing\"\n"
	if err := os.WriteFile(filepath.Join(dir, "auth.toml"), []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := "server=a.example.com\naccess_token=" + idt + "\nrefresh_token=ref-a\nid_token=" + idt + "\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeTokenToConfig("b.example.com", TokenResponse{AccessToken: idt, IDToken: idt}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("~/.julia server directory touched: %v, %v", fi.Mode().Perm(), err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "auth.toml")); string(data) != existing {
		t.Errorf("~/.julia auth.toml = %q", data)
	}
}
