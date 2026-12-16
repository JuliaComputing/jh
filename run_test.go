package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGetJuliaDepotPath(t *testing.T) {
	t.Run("uses first entry of JULIA_DEPOT_PATH", func(t *testing.T) {
		first := filepath.Join(t.TempDir(), "depotA")
		second := filepath.Join(t.TempDir(), "depotB")
		t.Setenv("JULIA_DEPOT_PATH", first+string(os.PathListSeparator)+second)
		got, err := getJuliaDepotPath()
		if err != nil {
			t.Fatalf("getJuliaDepotPath: %v", err)
		}
		if got != first {
			t.Errorf("got %q, want first entry %q", got, first)
		}
	})

	t.Run("falls back to ~/.julia", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("JULIA_DEPOT_PATH", "")
		t.Setenv("HOME", home)
		got, err := getJuliaDepotPath()
		if err != nil {
			t.Fatalf("getJuliaDepotPath: %v", err)
		}
		if want := filepath.Join(home, ".julia"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestCreateJuliaAuthFile(t *testing.T) {
	depot := t.TempDir()
	t.Setenv("JULIA_DEPOT_PATH", depot)

	token := &StoredToken{
		IDToken:      makeJWT(t, JWTClaims{ExpiresAt: 1893456000, PreferredUsername: "ab"}),
		AccessToken:  "access-xyz",
		RefreshToken: "refresh-xyz",
		Email:        "a@b.com",
		Name:         "A B",
		ExpiresIn:    3600,
	}

	t.Run("writes auth.toml for a custom server", func(t *testing.T) {
		if err := createJuliaAuthFile("nightly.juliahub.dev", token); err != nil {
			t.Fatalf("createJuliaAuthFile: %v", err)
		}
		path := filepath.Join(depot, "servers", "nightly.juliahub.dev", "auth.toml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("expected auth.toml at %s: %v", path, err)
		}
		content := string(data)
		for _, want := range []string{
			`id_token = "` + token.IDToken + `"`,
			`access_token = "access-xyz"`,
			`refresh_token = "refresh-xyz"`,
			`refresh_url = "https://nightly.juliahub.dev/auth/renew/token.toml/device/"`,
			`expires_at = 1893456000`,
			`user_name = "ab"`,
		} {
			if !strings.Contains(content, want) {
				t.Errorf("auth.toml missing %q\n---\n%s", want, content)
			}
		}
	})

	t.Run("keeps the token's refresh_url and quotes strings", func(t *testing.T) {
		withURL := *token
		withURL.RefreshURL = "https://other.example.com/renew"
		withURL.Name = `A "B" \ C`
		if err := createJuliaAuthFile("localhost:8443", &withURL); err != nil {
			t.Fatalf("createJuliaAuthFile: %v", err)
		}
		// Pkg's directory name for a server with a port.
		path := filepath.Join(depot, "servers", "localhost_8443", "auth.toml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseServerToken("localhost:8443", path, string(data))
		if err != nil {
			t.Fatal(err)
		}
		if got.RefreshURL != withURL.RefreshURL || got.Name != withURL.Name || got.RefreshToken != "refresh-xyz" ||
			got.AccessToken != "access-xyz" || got.Email != "a@b.com" || got.ExpiresIn != 3600 {
			t.Errorf("round trip: %+v", got)
		}
	})

	t.Run("rejects an unparseable id token", func(t *testing.T) {
		bad := &StoredToken{IDToken: "not-a-jwt"}
		if err := createJuliaAuthFile("x.example.com", bad); err == nil {
			t.Error("expected error for invalid id token")
		}
	})
}

func TestSetupJuliaCredentialsKeepsStoredLogin(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	depot := t.TempDir()
	t.Setenv("JULIA_DEPOT_PATH", depot)
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	path := filepath.Join(depot, "servers", "jh.example.com", "auth.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// As Pkg might have written it.
	content := "# written by Pkg\nid_token = \"" + idt + "\"\naccess_token = \"" + idt + "\"\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := setupJuliaCredentials(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != content {
		t.Errorf("auth.toml was rewritten:\n%s", data)
	}
}

func TestSetupJuliaCredentialsEnvTokenKeepsStoredLogin(t *testing.T) {
	clearTokenEnv(t)
	t.Setenv("HOME", t.TempDir())
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err := writeTokenToConfig("jh.example.com", TokenResponse{AccessToken: idt, IDToken: idt, RefreshToken: "keep"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envToken, longTermJWT(t, "https://jh.example.com/dex", time.Now().Add(time.Hour)))
	if err := setupJuliaCredentials(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envToken, "")
	if tok, err := readStoredToken(); err != nil || tok.RefreshToken != "keep" {
		t.Errorf("stored login after jh run with an env token: %+v, %v", tok, err)
	}
}

// A token from the environment is only for jh: it is never written.
func TestSetupJuliaCredentialsNeverWritesEnvToken(t *testing.T) {
	clearTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := writeConfigFile("jh.example.com"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envToken, longTermJWT(t, "https://jh.example.com/dex", time.Now().Add(time.Hour)))
	if err := setupJuliaCredentials(); err != nil {
		t.Fatal(err)
	}
	path, _ := juliaAuthFilePath("jh.example.com")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s written from the env token (%v)", path, err)
	}
	if data, _ := os.ReadFile(filepath.Join(home, ".juliahub")); string(data) != "server=jh.example.com\n" {
		t.Errorf("~/.juliahub = %q", data)
	}
}

func TestJuliaDepotPathExpandsTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for env, want := range map[string]string{
		"~": home,
		"~" + string(filepath.Separator) + "depot" + string(filepath.ListSeparator) + "/other": filepath.Join(home, "depot"),
		"~user/depot": "~user/depot",
	} {
		t.Setenv("JULIA_DEPOT_PATH", env)
		if got, err := getJuliaDepotPath(); err != nil || got != want {
			t.Errorf("JULIA_DEPOT_PATH=%q: depot = %q, %v; want %q", env, got, err, want)
		}
	}
}

func TestAuthFileDirectoryIsPrivate(t *testing.T) {
	depot := t.TempDir()
	t.Setenv("JULIA_DEPOT_PATH", depot)
	dir := filepath.Join(depot, "servers", "jh.example.com")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err := createJuliaAuthFile("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("server directory mode = %v, %v; want 0700", fi.Mode().Perm(), err)
	}
}

// Without hard links, an existing auth.toml is still never replaced.
func TestCreateAuthFileIfMissingWithoutHardLinks(t *testing.T) {
	t.Setenv("JULIA_DEPOT_PATH", t.TempDir())
	old := linkFile
	linkFile = func(string, string) error { return &os.LinkError{Op: "link", Err: os.ErrPermission} }
	t.Cleanup(func() { linkFile = old })
	idt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err := createJuliaAuthFileIfMissing("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := createJuliaAuthFileIfMissing("jh.example.com", &StoredToken{AccessToken: idt, IDToken: idt, RefreshToken: "second"}); err != nil {
		t.Fatal(err)
	}
	if tok, err := readServerToken("jh.example.com"); err != nil || tok.RefreshToken != "first" {
		t.Errorf("auth.toml = %+v, %v; want the first login kept", tok, err)
	}
	path, _ := juliaAuthFilePath("jh.example.com")
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("server directory has %d entries; want only auth.toml", len(entries))
	}
}
