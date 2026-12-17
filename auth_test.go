package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseJWTClaims(t *testing.T) {
	// Test with malformed token
	_, err := decodeJWT("invalid.token")
	if err == nil {
		t.Error("decodeJWT should fail with malformed token")
	}

	// Test with empty token
	_, err = decodeJWT("")
	if err == nil {
		t.Error("decodeJWT should fail with empty token")
	}
}

// makeJWT builds a syntactically valid (unsigned) JWT carrying the given claims.
func makeJWT(t *testing.T, claims JWTClaims) string {
	t.Helper()
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	header := enc(map[string]string{"alg": "none", "typ": "JWT"})
	return header + "." + enc(claims) + ".sig"
}

func TestDecodeJWTValid(t *testing.T) {
	want := JWTClaims{Subject: "user-1", Email: "a@b.com", PreferredUsername: "ab", ExpiresAt: 1893456000}
	got, err := decodeJWT(makeJWT(t, want))
	if err != nil {
		t.Fatalf("decodeJWT: %v", err)
	}
	if got.Subject != want.Subject || got.Email != want.Email || got.ExpiresAt != want.ExpiresAt {
		t.Errorf("decodeJWT = %+v, want subject/email/exp from %+v", got, want)
	}
}

func TestIsTokenExpired(t *testing.T) {
	past := time.Now().Add(-time.Hour).Unix()
	future := time.Now().Add(time.Hour).Unix()

	expired, err := isTokenExpired(makeJWT(t, JWTClaims{ExpiresAt: past}), 0)
	if err != nil {
		t.Fatalf("isTokenExpired(past): %v", err)
	}
	if !expired {
		t.Error("token with past exp should be expired")
	}

	expired, err = isTokenExpired(makeJWT(t, JWTClaims{ExpiresAt: future}), 0)
	if err != nil {
		t.Fatalf("isTokenExpired(future): %v", err)
	}
	if expired {
		t.Error("token with future exp should not be expired")
	}

	// A malformed token is treated as expired (fail-safe) and returns an error.
	if expired, err := isTokenExpired("garbage", 0); err == nil || !expired {
		t.Errorf("isTokenExpired(garbage) = (%v, %v), want (true, error)", expired, err)
	}

	// A token expiring within the refresh margin is due for refreshing.
	soon := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(30 * time.Second).Unix()})
	if expired, _ := isTokenExpired(soon, 0); expired {
		t.Error("token expiring in 30s should not be expired yet")
	}
	if due, err := isTokenExpiringWithin(soon, 0, tokenRefreshMargin); err != nil || !due {
		t.Errorf("isTokenExpiringWithin(30s, %s) = (%v, %v), want true", tokenRefreshMargin, due, err)
	}
	if due, _ := isTokenExpiringWithin(makeJWT(t, JWTClaims{ExpiresAt: future}), 0, tokenRefreshMargin); due {
		t.Error("token expiring in an hour should not be due")
	}
}

func TestFormatTokenInfo(t *testing.T) {
	tok := &StoredToken{
		AccessToken:  makeJWT(t, JWTClaims{Subject: "sub-1", Issuer: "https://s/dex", Audience: "device", ExpiresAt: 1893456000}),
		TokenType:    "Bearer",
		RefreshToken: "r",
		Server:       "nightly.juliahub.dev",
		Name:         "A B",
		Email:        "a@b.com",
	}
	out := formatTokenInfo(tok)
	for _, want := range []string{
		"Server: nightly.juliahub.dev",
		"Token Status: Valid", // future exp
		"Subject: sub-1",
		"Issuer: https://s/dex",
		"Audience: device",
		"Token Type: Bearer",
		"Has Refresh Token: true",
		"Email: a@b.com",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("formatTokenInfo missing %q\n---\n%s", want, out)
		}
	}

	// A bad access token yields an error string rather than panicking.
	if got := formatTokenInfo(&StoredToken{AccessToken: "bad"}); !strings.Contains(got, "Error decoding token") {
		t.Errorf("expected decode-error string, got %q", got)
	}
}

func TestReadStoredTokenMigratesLegacyLogin(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JULIA_DEPOT_PATH", "") // migration is into ~/.julia only
	depot := filepath.Join(home, ".julia")
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix(), Name: "A B", Email: "a@b.com"})
	config := strings.Join([]string{
		"server=nightly.juliahub.dev",
		"access_token=" + idt,
		"refresh_token=ref",
		"token_type=Bearer",
		"id_token=" + idt,
		"name=A B",
		"email=a@b.com",
		"",
	}, "\n")
	configPath := filepath.Join(home, ".juliahub")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	for range 2 { // the second read is from auth.toml
		tok, err := readStoredToken()
		if err != nil {
			t.Fatalf("readStoredToken: %v", err)
		}
		if tok.Server != "nightly.juliahub.dev" || tok.AccessToken != idt || tok.IDToken != idt ||
			tok.RefreshToken != "ref" || tok.Email != "a@b.com" || tok.Name != "A B" ||
			tok.RefreshURL != "https://nightly.juliahub.dev/auth/renew/token.toml/device/" {
			t.Errorf("parsed token mismatch: %+v", tok)
		}
	}
	if data, _ := os.ReadFile(configPath); string(data) != "server=nightly.juliahub.dev\n" {
		t.Errorf("~/.juliahub after migration:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(depot, "servers", "nightly.juliahub.dev", "auth.toml")); err != nil {
		t.Errorf("auth.toml not written: %v", err)
	}
}

func TestReadStoredTokenKeepsExistingAuthFile(t *testing.T) {
	older := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	newer := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	for _, depot := range []string{"default", "other"} {
		t.Run(depot, func(t *testing.T) {
			clearTokenEnv(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			if depot == "default" {
				t.Setenv("JULIA_DEPOT_PATH", "")
			}
			// A refreshable login refreshed more recently than ~/.juliahub's
			// (e.g. by Pkg, or by jh in this depot).
			if err := createJuliaAuthFile("jh.example.com", &StoredToken{AccessToken: newer, IDToken: newer, RefreshToken: "from-auth-toml"}); err != nil {
				t.Fatal(err)
			}
			path, _ := juliaAuthFilePath("jh.example.com")
			before, _ := os.ReadFile(path)
			config := "server=jh.example.com\naccess_token=" + older + "\nrefresh_token=from-juliahub\nid_token=" + older + "\n"
			if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if tok, err := readStoredToken(); err != nil || tok.RefreshToken != "from-auth-toml" || tok.legacy {
					t.Errorf("readStoredToken = %+v, %v; want auth.toml's login", tok, err)
				}
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("auth.toml was rewritten:\n%s", after)
			}
			data, _ := os.ReadFile(filepath.Join(home, ".juliahub"))
			if moved := string(data) == "server=jh.example.com\n"; moved != (depot == "default") {
				t.Errorf("~/.juliahub (%s depot):\n%s", depot, data)
			}
		})
	}
}

// ~/.juliahub's login wins over an auth.toml that is worse: one without a
// refresh token (such as a long-term token an older 'jh run' copied from
// JULIAHUB_TOKEN, possibly another account's), or an older refreshable one
// whose refresh token may have been rotated away since.
func TestReadStoredTokenPrefersBetterLegacyLogin(t *testing.T) {
	older := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	newer := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	for name, existing := range map[string]*StoredToken{
		"env token copy":    {AccessToken: newer, IDToken: newer},
		"older refreshable": {AccessToken: older, IDToken: older, RefreshToken: "stale"},
	} {
		for _, depot := range []string{"default", "other"} {
			t.Run(name+"/"+depot, func(t *testing.T) {
				clearTokenEnv(t)
				home := t.TempDir()
				t.Setenv("HOME", home)
				if depot == "default" {
					t.Setenv("JULIA_DEPOT_PATH", "")
				}
				legacyToken := newer
				if existing.RefreshToken == "" {
					legacyToken = older // refreshable beats unrefreshable, even if older
				}
				if err := createJuliaAuthFile("jh.example.com", existing); err != nil {
					t.Fatal(err)
				}
				config := "server=jh.example.com\naccess_token=" + legacyToken + "\nrefresh_token=from-juliahub\nid_token=" + legacyToken + "\n"
				if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if tok, err := readStoredToken(); err != nil || tok.RefreshToken != "from-juliahub" {
						t.Errorf("readStoredToken = %+v, %v; want ~/.juliahub's login", tok, err)
					}
				}
				if depot == "default" {
					if tok, err := readServerToken("jh.example.com"); err != nil || tok.RefreshToken != "from-juliahub" {
						t.Errorf("auth.toml after migration = %+v, %v", tok, err)
					}
				} else if data, _ := os.ReadFile(filepath.Join(home, ".juliahub")); !strings.Contains(string(data), "refresh_token=from-juliahub") {
					t.Errorf("~/.juliahub lost its login:\n%s", data)
				}
			})
		}
	}
}

// An auth.toml that exists but can't be read leaves ~/.juliahub's login in
// place and in use, instead of dropping the only readable copy.
func TestReadStoredTokenUnreadableAuthFileKeepsLegacyLogin(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JULIA_DEPOT_PATH", "")
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err := createJuliaAuthFile("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "root-owned"}); err != nil {
		t.Fatal(err)
	}
	path, _ := juliaAuthFilePath("jh.example.com")
	if err := os.Chmod(path, 0); err != nil { // as after 'sudo julia'
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	config := "server=jh.example.com\naccess_token=" + idt + "\nrefresh_token=from-juliahub\nid_token=" + idt + "\n"
	configPath := filepath.Join(home, ".juliahub")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var tok *StoredToken
	var err error
	r, w, _ := os.Pipe()
	stderr := os.Stderr
	os.Stderr = w
	tok, err = readStoredToken()
	os.Stderr = stderr
	w.Close()
	io.ReadAll(r)
	if err != nil || tok.RefreshToken != "from-juliahub" || !tok.legacy {
		t.Errorf("readStoredToken = %+v, %v; want ~/.juliahub's login", tok, err)
	}
	if data, _ := os.ReadFile(configPath); string(data) != config {
		t.Errorf("~/.juliahub changed:\n%s", data)
	}
}

// An auth.toml jh can't use (unparsable, or expired without a refresh
// token) is replaced by a working login from an older jh's ~/.juliahub.
func TestReadStoredTokenReplacesUnusableAuthFile(t *testing.T) {
	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	valid := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	for name, content := range map[string]string{
		"unparsable":          "not toml",
		"expired, no refresh": "access_token = \"" + expired + "\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			clearTokenEnv(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("JULIA_DEPOT_PATH", "")
			path, _ := juliaAuthFilePath("jh.example.com")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			config := "server=jh.example.com\naccess_token=" + valid + "\nrefresh_token=from-juliahub\nid_token=" + valid + "\n"
			if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			if tok, err := readStoredToken(); err != nil || tok.RefreshToken != "from-juliahub" {
				t.Errorf("readStoredToken = %+v, %v; want the ~/.juliahub login", tok, err)
			}
			if tok, err := readServerToken("jh.example.com"); err != nil || tok.RefreshToken != "from-juliahub" {
				t.Errorf("auth.toml = %+v, %v; want the ~/.juliahub login", tok, err)
			}
		})
	}
}

func TestReadStoredTokenNotLoggedIn(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("JULIA_DEPOT_PATH", t.TempDir())
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := readStoredToken(); err == nil || !strings.Contains(err.Error(), "jh auth login -s jh.example.com") {
		t.Errorf("got %v", err)
	}
}

func TestParseAuthTOML(t *testing.T) {
	// As JuliaHub's renew endpoint (TOML.print) writes it.
	got, err := parseAuthTOML(`# a comment
access_token = "a\"b\\c\u00e9"
expires_at = 1893456000 # trailing
refresh_url = 'https://jh.example.com/auth/renew/token.toml/device/'
"user_email" = "x@y.z"
`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"access_token": `a"b\cé`,
		"expires_at":   "1893456000",
		"refresh_url":  "https://jh.example.com/auth/renew/token.toml/device/",
		"user_email":   "x@y.z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := parseAuthTOML(`id_token = "open`); err == nil {
		t.Error("unterminated string should fail")
	}
}

// stubAuthDiscovery replaces the network probe behind authServerFor for the
// duration of a test and clears the per-process cache around it.
func stubAuthDiscovery(t *testing.T, fn func(server string) string) {
	t.Helper()
	old := discoverAuthServer
	reset := func() {
		authServerMu.Lock()
		authServerCache = map[string]string{}
		authServerMu.Unlock()
	}
	discoverAuthServer = fn
	reset()
	t.Cleanup(func() {
		discoverAuthServer = old
		reset()
	})
}

func TestAuthServerFor(t *testing.T) {
	calls := 0
	stubAuthDiscovery(t, func(server string) string { calls++; return "auth." + server })
	if got := authServerFor("juliahub.com"); got != "auth.juliahub.com" {
		t.Errorf("juliahub.com -> %q", got)
	}
	if calls != 0 {
		t.Errorf("juliahub.com must not be probed")
	}
	for i := 0; i < 2; i++ {
		if got := authServerFor("nightly-juliahub.juliahub.dev"); got != "auth.nightly-juliahub.juliahub.dev" {
			t.Errorf("got %q", got)
		}
	}
	if calls != 1 {
		t.Errorf("discovery should be cached per server, probed %d times", calls)
	}
}

func TestProbeAuthServer(t *testing.T) {
	only := func(hosts ...string) func(string) bool {
		return func(h string) bool {
			for _, x := range hosts {
				if h == x {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		server string
		up     func(string) bool
		want   string
		wantOK bool
	}{
		{"nightly.juliahub.dev", only("nightly.juliahub.dev"), "nightly.juliahub.dev", true},
		{"nightly-juliahub.juliahub.dev", only("auth.nightly-juliahub.juliahub.dev"), "auth.nightly-juliahub.juliahub.dev", true},
		{"both.dev", only("both.dev", "auth.both.dev"), "auth.both.dev", true},
		{"auth.x.dev", only("auth.x.dev"), "auth.x.dev", true},
		{"offline.dev", only(), "offline.dev", false},
	}
	for _, c := range cases {
		got, ok := probeAuthServer(c.server, c.up)
		if got != c.want || ok != c.wantOK {
			t.Errorf("probeAuthServer(%q) = %q, %v, want %q, %v", c.server, got, ok, c.want, c.wantOK)
		}
	}
}

func TestDexDiscoverable(t *testing.T) {
	mux := http.NewServeMux()
	var base string
	mux.HandleFunc("/ok/dex/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"issuer":"` + base + `/ok/dex/"}`))
	})
	// A host serving some other host's document (e.g. a wildcard ingress).
	mux.HandleFunc("/relay/dex/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"issuer":"https://elsewhere.example/dex"}`))
	})
	mux.HandleFunc("/html/dex/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<html>bad gateway</html>`))
	})
	mux.HandleFunc("/noissuer/dex/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base = srv.URL
	for path, want := range map[string]bool{"/ok": true, "/relay": false, "/html": false, "/noissuer": false, "/missing": false} {
		if got := dexDiscoverable(srv.Client(), srv.URL+path); got != want {
			t.Errorf("dexDiscoverable(%s) = %v, want %v", path, got, want)
		}
	}
}

func TestRememberAuthServerFromToken(t *testing.T) {
	stubAuthDiscovery(t, func(server string) string {
		t.Errorf("discovery should not run for %s: the token names its issuer", server)
		return server
	})
	tok := makeJWT(t, JWTClaims{Issuer: "https://auth.nightly-juliahub.juliahub.dev/dex"})
	rememberAuthServerFromToken("nightly-juliahub.juliahub.dev", tok)
	if got := authServerFor("nightly-juliahub.juliahub.dev"); got != "auth.nightly-juliahub.juliahub.dev" {
		t.Errorf("got %q", got)
	}

	// An issuer on an unrelated host is ignored.
	stubAuthDiscovery(t, func(server string) string { return server })
	rememberAuthServerFromToken("a.juliahub.dev", makeJWT(t, JWTClaims{Issuer: "https://evil.example/dex"}))
	if got := authServerFor("a.juliahub.dev"); got != "a.juliahub.dev" {
		t.Errorf("untrusted issuer was used: %q", got)
	}
}

type fakeClock struct {
	now   time.Time
	slept []time.Duration
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Sleep(d time.Duration) {
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
}

// tokenEndpoint answers successive polls with the given bodies (the last one
// repeats) and records the posted forms.
func tokenEndpoint(t *testing.T, bodies ...string) (*httptest.Server, *[]url.Values) {
	t.Helper()
	var forms []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		forms = append(forms, r.PostForm)
		i := min(len(forms)-1, len(bodies)-1)
		w.Write([]byte(bodies[i]))
	}))
	t.Cleanup(srv.Close)
	return srv, &forms
}

func TestPollDeviceTokenHonoursIntervalAndSlowDown(t *testing.T) {
	srv, forms := tokenEndpoint(t,
		`{"error":"authorization_pending"}`,
		`{"error":"slow_down"}`,
		`{"error":"authorization_pending"}`,
		`{"access_token":"a","refresh_token":"r","id_token":"i"}`,
	)
	clock := &fakeClock{now: time.Unix(1000, 0)}
	tok, err := pollDeviceToken(srv.Client(), srv.URL, DeviceCodeResponse{DeviceCode: "dc", Interval: 5, ExpiresIn: 300}, clock)
	if err != nil {
		t.Fatalf("pollDeviceToken: %v", err)
	}
	if tok.AccessToken != "a" || tok.RefreshToken != "r" {
		t.Errorf("token = %+v", tok)
	}
	want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}
	if !reflect.DeepEqual(clock.slept, want) {
		t.Errorf("slept %v, want %v (interval, then +5s after slow_down)", clock.slept, want)
	}
	if got := (*forms)[0]; got.Get("device_code") != "dc" || got.Get("scope") != "openid email profile offline_access" {
		t.Errorf("poll form = %v", got)
	}
}

func TestPollDeviceTokenDefaultsInterval(t *testing.T) {
	srv, _ := tokenEndpoint(t, `{"access_token":"a"}`)
	clock := &fakeClock{now: time.Unix(0, 0)}
	if _, err := pollDeviceToken(srv.Client(), srv.URL, DeviceCodeResponse{}, clock); err != nil {
		t.Fatal(err)
	}
	if len(clock.slept) != 1 || clock.slept[0] != defaultDevicePollInterval {
		t.Errorf("slept %v, want one default interval", clock.slept)
	}
}

func TestPollDeviceTokenStops(t *testing.T) {
	cases := map[string]struct {
		bodies  []string
		expires int
		want    string
	}{
		"denied":           {[]string{`{"error":"access_denied"}`}, 300, "denied"},
		"expired_token":    {[]string{`{"error":"expired_token"}`}, 300, "expired"},
		"deadline passes":  {[]string{`{"error":"authorization_pending"}`}, 12, "expired"},
		"unknown error":    {[]string{`{"error":"invalid_client"}`}, 300, "invalid_client"},
		"no access token":  {[]string{`{}`}, 300, "no access token"},
		"non-JSON gateway": {[]string{`<html>502</html>`}, 300, "parse"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := tokenEndpoint(t, c.bodies...)
			clock := &fakeClock{now: time.Unix(0, 0)}
			_, err := pollDeviceToken(srv.Client(), srv.URL, DeviceCodeResponse{Interval: 5, ExpiresIn: c.expires}, clock)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}

func TestDexAuthHost(t *testing.T) {
	cases := []struct {
		status   int
		location string
		want     string
	}{
		{http.StatusFound, "https://auth.example.com/dex/auth?client_id=x&redirect_uri=y", "auth.example.com"},
		{http.StatusSeeOther, "https://login.example.org/dex/auth/", "login.example.org"},
		{http.StatusOK, "https://auth.example.com/dex/auth", ""},
		{http.StatusFound, "", ""},
		{http.StatusFound, "http://auth.example.com/dex/auth", ""},
		{http.StatusFound, "https://example.com/ui/Home", ""},
		{http.StatusFound, "/dex/auth?x=1", ""},
		{http.StatusFound, "https://example.com/dex/auth/github", ""},
	}
	for _, c := range cases {
		if got := dexAuthHost(c.status, c.location); got != c.want {
			t.Errorf("dexAuthHost(%d, %q) = %q, want %q", c.status, c.location, got, c.want)
		}
	}
}

func TestLoginRedirectAuthServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "https://auth.shared.example/dex/auth?client_id=web", http.StatusFound)
	}))
	defer srv.Close()
	client := srv.Client() // follows redirects: loginRedirectAuthServer must not
	host := strings.TrimPrefix(srv.URL, "https://")
	if got := loginRedirectAuthServer(client, host); got != "auth.shared.example" {
		t.Errorf("got %q, want auth.shared.example", got)
	}
	if got := loginRedirectAuthServer(client, "127.0.0.1:1"); got != "" {
		t.Errorf("unreachable server: got %q, want empty", got)
	}
}

func TestPollDeviceTokenRetriesTransientFailures(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls++
		switch polls {
		case 1, 2:
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`<html>502 Bad Gateway</html>`))
		default:
			w.Write([]byte(`{"access_token":"a"}`))
		}
	}))
	defer srv.Close()
	clock := &fakeClock{now: time.Unix(0, 0)}
	tok, err := pollDeviceToken(srv.Client(), srv.URL, DeviceCodeResponse{Interval: 5, ExpiresIn: 300}, clock)
	if err != nil {
		t.Fatalf("pollDeviceToken: %v", err)
	}
	if tok.AccessToken != "a" {
		t.Errorf("token = %+v", tok)
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}
	if !reflect.DeepEqual(clock.slept, want) {
		t.Errorf("slept %v, want %v (interval doubled after each gateway error)", clock.slept, want)
	}
}

func TestPollDeviceTokenBacksOffUntilExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tokenURL := srv.URL
	srv.Close()
	clock := &fakeClock{now: time.Unix(0, 0)}
	_, err := pollDeviceToken(http.DefaultClient, tokenURL, DeviceCodeResponse{Interval: 5, ExpiresIn: 200}, clock)
	if err == nil || !strings.Contains(err.Error(), "expired") || !errors.Is(err, errTokenEndpointUnavailable) {
		t.Fatalf("err = %v, want expiry wrapping the last unavailable poll", err)
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute, time.Minute}
	if !reflect.DeepEqual(clock.slept, want) {
		t.Errorf("slept %v, want %v (doubling, capped at a minute)", clock.slept, want)
	}
}

func TestPollDeviceTokenNonJSONClientErrorIsFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	clock := &fakeClock{now: time.Unix(0, 0)}
	_, err := pollDeviceToken(srv.Client(), srv.URL, DeviceCodeResponse{Interval: 5, ExpiresIn: 300}, clock)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || len(clock.slept) != 1 {
		t.Errorf("err = %v after %d polls, want an immediate HTTP 404 parse error", err, len(clock.slept))
	}
}

func TestPollDeviceTokenDefaultsLifetime(t *testing.T) {
	srv, forms := tokenEndpoint(t, `{"error":"authorization_pending"}`)
	clock := &fakeClock{now: time.Unix(0, 0)}
	_, err := pollDeviceToken(srv.Client(), srv.URL, DeviceCodeResponse{}, clock)
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("err = %v, want expiry", err)
	}
	if want := int(defaultDeviceCodeLifetime / defaultDevicePollInterval); len(*forms) != want {
		t.Errorf("polled %d times, want %d (default lifetime / default interval)", len(*forms), want)
	}
}

func TestRequestDeviceCode(t *testing.T) {
	cases := map[string]struct {
		status  int
		body    string
		wantErr string
	}{
		"ok":            {200, `{"device_code":"dc","user_code":"ABCD","verification_uri":"https://a/device","interval":5,"expires_in":300}`, ""},
		"oauth error":   {400, `{"error":"invalid_client"}`, "invalid_client"},
		"html error":    {502, `<html>bad gateway</html>`, "HTTP 502"},
		"no code":       {200, `{}`, "no device_code"},
		"not json (ok)": {200, `<html></html>`, "parse"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var form url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.ParseForm()
				form = r.PostForm
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			dc, err := requestDeviceCode(srv.Client(), srv.URL)
			if c.wantErr == "" {
				if err != nil || dc.DeviceCode != "dc" || dc.Interval != 5 || dc.ExpiresIn != 300 {
					t.Fatalf("got %+v, %v", dc, err)
				}
				if form.Get("client_id") != "device" || form.Get("scope") != "openid email profile offline_access" {
					t.Errorf("form = %v", form)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want it to mention %q", err, c.wantErr)
			}
		})
	}
}

func TestDeviceCodePrompt(t *testing.T) {
	full := deviceCodePrompt(DeviceCodeResponse{VerificationURI: "https://a/device", UserCode: "ABCD", VerificationURIComplete: "https://a/device?user_code=ABCD"})
	if !strings.Contains(full, "https://a/device?user_code=ABCD") {
		t.Errorf("prompt = %q", full)
	}
	bare := deviceCodePrompt(DeviceCodeResponse{VerificationURI: "https://a/device", UserCode: "ABCD"})
	if !strings.Contains(bare, "https://a/device") || !strings.Contains(bare, "ABCD") {
		t.Errorf("prompt without verification_uri_complete = %q", bare)
	}
}

func TestRequestDeviceCodeWithRetryRidesOutGatewayErrors(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`<html>502 Bad Gateway</html>`))
			return
		}
		w.Write([]byte(`{"device_code":"dc","user_code":"ABCD","verification_uri":"https://a/device"}`))
	}))
	defer srv.Close()
	clock := &fakeClock{now: time.Unix(0, 0)}
	var out strings.Builder
	dc, err := requestDeviceCodeWithRetry(srv.Client(), srv.URL, clock, &out)
	if err != nil || dc.DeviceCode != "dc" {
		t.Fatalf("got %+v, %v", dc, err)
	}
	if want := deviceCodeRetryDelays[:2]; !reflect.DeepEqual(clock.slept, want) {
		t.Errorf("slept %v, want %v", clock.slept, want)
	}
	if got := strings.Count(out.String(), "retrying in"); got != 2 || !strings.Contains(out.String(), "HTTP 502") {
		t.Errorf("retry notices = %q, want two mentioning HTTP 502", out.String())
	}
}

func TestRequestDeviceCodeWithRetryGivesUp(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	clock := &fakeClock{now: time.Unix(0, 0)}
	_, err := requestDeviceCodeWithRetry(srv.Client(), srv.URL, clock, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") || !errors.Is(err, errDeviceCodeUnavailable) {
		t.Fatalf("err = %v, want the last HTTP 503", err)
	}
	if attempts != len(deviceCodeRetryDelays)+1 || !reflect.DeepEqual(clock.slept, deviceCodeRetryDelays) {
		t.Errorf("%d attempts, slept %v; want %d attempts and every delay once", attempts, clock.slept, len(deviceCodeRetryDelays)+1)
	}
}

func TestRequestDeviceCodeWithRetryRetriesUnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deviceCodeURL := srv.URL
	srv.Close()
	clock := &fakeClock{now: time.Unix(0, 0)}
	_, err := requestDeviceCodeWithRetry(http.DefaultClient, deviceCodeURL, clock, io.Discard)
	if !errors.Is(err, errDeviceCodeUnavailable) || len(clock.slept) != len(deviceCodeRetryDelays) {
		t.Errorf("err = %v after %d sleeps, want every retry used on a refused connection", err, len(clock.slept))
	}
}

func TestRequestDeviceCodeWithRetryDoesNotRetryRequestErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"oauth error":        {400, `{"error":"invalid_client"}`},
		"not found":          {404, `404 page not found`},
		"server oauth error": {500, `{"error":"server_error"}`},
		"ok without a code":  {200, `{}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			attempts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			clock := &fakeClock{now: time.Unix(0, 0)}
			_, err := requestDeviceCodeWithRetry(srv.Client(), srv.URL, clock, io.Discard)
			if err == nil || attempts != 1 || len(clock.slept) != 0 {
				t.Errorf("err = %v after %d attempts, want one attempt and an error", err, attempts)
			}
		})
	}
}

func TestLegacyLoginOutsideDefaultDepot(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	depot := t.TempDir()
	t.Setenv("JULIA_DEPOT_PATH", depot)
	expired := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()})
	config := "server=jh.example.com\naccess_token=" + expired + "\nrefresh_token=old\nid_token=" + expired + "\n"
	if err := os.WriteFile(filepath.Join(home, ".juliahub"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	newIDT := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"access_token":%q,"id_token":%q,"refresh_token":"rotated"}`, newIDT, newIDT)
	}))
	defer srv.Close()
	old := refreshHTTPClient
	refreshHTTPClient = srv.Client()
	t.Cleanup(func() { refreshHTTPClient = old })
	host := strings.TrimPrefix(srv.URL, "https://")
	stubAuthDiscovery(t, func(string) string { return host })

	// A login is not moved into a depot other than ~/.julia: it stays in
	// ~/.juliahub, its refresh is saved there and Julia gets a copy.
	if err := setupJuliaCredentials(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(home, ".juliahub"))
	if !strings.Contains(string(data), "refresh_token=rotated") || !strings.Contains(string(data), "id_token="+newIDT) {
		t.Errorf("~/.juliahub after refresh:\n%s", data)
	}
	tok, err := readServerToken("jh.example.com")
	if err != nil || tok.RefreshToken != "rotated" {
		t.Errorf("Julia's copy: %+v, %v", tok, err)
	}

	// From then on jh uses that copy too.
	if tok, err := readStoredTokenFile(); err != nil || tok.legacy || tok.RefreshToken != "rotated" {
		t.Errorf("readStoredTokenFile = %+v, %v; want Julia's copy", tok, err)
	}
}
