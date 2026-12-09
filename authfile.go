package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A login is stored where Julia's Pkg keeps it, <depot>/servers/<server>/auth.toml,
// so that jh, Pkg and JuliaHub's Julia tooling share one copy of the
// (rotating) refresh token. ~/.juliahub only records the active server.

// serverDirUnsafe matches the characters Pkg replaces in a server's directory
// name (Pkg's get_server_dir).
var serverDirUnsafe = regexp.MustCompile(`[:/<>"\\|?*]`)

// juliaAuthFilePath returns the path of server's auth.toml in the Julia depot.
func juliaAuthFilePath(server string) (string, error) {
	depot, err := getJuliaDepotPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(depot, "servers", serverDirUnsafe.ReplaceAllString(server, "_"), "auth.toml"), nil
}

// deviceRenewURL is the JuliaHub endpoint that renews a device-flow login, in
// the form Pkg expects of an auth.toml refresh_url: a GET with the refresh
// token as bearer, answered with a new auth.toml.
func deviceRenewURL(server string) string {
	return "https://" + server + "/auth/renew/token.toml/device/"
}

// isDexTokenURL reports a refresh_url pointing at a dex token endpoint (as
// written by older jh versions), which takes a refresh_token form POST.
func isDexTokenURL(refreshURL string) bool {
	u, err := url.Parse(refreshURL)
	return err == nil && strings.HasSuffix(strings.TrimSuffix(u.Path, "/"), "/dex/token")
}

// readServerToken reads the login for server from its auth.toml.
func readServerToken(server string) (*StoredToken, error) {
	path, err := juliaAuthFilePath(server)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("not logged in to %s (no %s); run 'jh auth login -s %s'", server, path, server)
	}
	if err != nil {
		return nil, err
	}
	return parseServerToken(server, path, string(data))
}

func parseServerToken(server, path, data string) (*StoredToken, error) {
	fields, err := parseAuthTOML(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	t := &StoredToken{
		Server:       server,
		AccessToken:  fields["access_token"],
		IDToken:      fields["id_token"],
		RefreshToken: fields["refresh_token"],
		RefreshURL:   fields["refresh_url"],
		TokenType:    "Bearer",
		Email:        fields["user_email"],
		Name:         fields["name"],
	}
	if t.Name == "" {
		t.Name = fields["user_name"]
	}
	t.ExpiresIn, _ = strconv.Atoi(fields["expires_in"])
	if t.AccessToken == "" {
		t.AccessToken = t.IDToken
	}
	if t.IDToken == "" {
		t.IDToken = t.AccessToken
	}
	if t.AccessToken == "" {
		return nil, fmt.Errorf("no access token found in %s", path)
	}
	return t, nil
}

// parseAuthTOML reads the top-level key = value pairs of an auth.toml: the
// only shape Pkg and JuliaHub write. Strings are unquoted; other values are
// kept as written.
func parseAuthTOML(data string) (map[string]string, error) {
	fields := map[string]string{}
	for n, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '[' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: no '='", n+1)
		}
		key = strings.Trim(strings.TrimSpace(key), `"`)
		value = strings.TrimSpace(value)
		switch {
		case strings.HasPrefix(value, `"`):
			end := closingQuote(value)
			if end < 0 {
				return nil, fmt.Errorf("line %d: unterminated string", n+1)
			}
			s, err := strconv.Unquote(value[:end+1])
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n+1, err)
			}
			value = s
		case strings.HasPrefix(value, "'"):
			end := strings.IndexByte(value[1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("line %d: unterminated string", n+1)
			}
			value = value[1 : end+1]
		default:
			value, _, _ = strings.Cut(value, "#")
			value = strings.TrimSpace(value)
		}
		fields[key] = value
	}
	return fields, nil
}

// closingQuote returns the index of the quote closing the basic string that
// s starts with, or -1.
func closingQuote(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// tomlString quotes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// storedFromTokenResponse is the login for server that a device-flow or
// --with-token login, or a dex refresh, returned.
func storedFromTokenResponse(server string, resp TokenResponse) *StoredToken {
	t := &StoredToken{
		AccessToken:  resp.AccessToken,
		RefreshToken: resp.RefreshToken,
		TokenType:    resp.TokenType,
		ExpiresIn:    resp.ExpiresIn,
		IDToken:      resp.IDToken,
		Server:       server,
		RefreshURL:   deviceRenewURL(server),
	}
	if t.IDToken == "" {
		t.IDToken = t.AccessToken
	}
	if claims, err := decodeJWT(t.IDToken); err == nil {
		t.Name = claims.Name
		t.Email = claims.Email
	}
	return t
}

// readLegacyLogin reads a login that jh versions before auth.toml stored in
// ~/.juliahub. It returns nil when ~/.juliahub holds no token.
func readLegacyLogin() (*StoredToken, error) {
	file, err := os.Open(getConfigFilePath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to open config file: %w", err)
	}
	defer file.Close()

	token := &StoredToken{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		key, value, _ := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		switch key {
		case "server":
			token.Server = value
		case "access_token":
			token.AccessToken = value
		case "refresh_token":
			token.RefreshToken = value
		case "token_type":
			token.TokenType = value
		case "id_token":
			token.IDToken = value
		case "expires_in":
			token.ExpiresIn, _ = strconv.Atoi(value)
		case "name":
			token.Name = value
		case "email":
			token.Email = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	if token.AccessToken == "" {
		return nil, nil
	}
	token.legacy = true
	if token.Server == "" {
		token.Server = "juliahub.com"
	}
	if token.IDToken == "" {
		token.IDToken = token.AccessToken
	}
	return token, nil
}

// migrateLegacyLogin moves a login in ~/.juliahub into the server's auth.toml
// and leaves only the server in ~/.juliahub. When auth.toml already holds a
// login, the one whose ID token expires later (the more recent one) is kept.
func migrateLegacyLogin(legacy *StoredToken) error {
	// Decided at the moment of writing, so a concurrent migration or refresh
	// is not overwritten with the older login.
	err := writeJuliaAuthFile(legacy.Server, legacy, func(current *StoredToken) bool {
		return tokenExpiry(current) == tokenExpiry(legacy) || supersedes(current, legacy)
	})
	if err != nil {
		return err
	}
	return writeConfigFile(legacy.Server)
}

// usesDefaultDepot reports that logins go to ~/.julia: JULIA_DEPOT_PATH is
// unset or starts there.
func usesDefaultDepot() bool {
	depot, err := getJuliaDepotPath()
	home, herr := os.UserHomeDir()
	return err == nil && herr == nil && filepath.Clean(depot) == filepath.Join(home, ".julia")
}

// saveLogin stores a (refreshed) login where it was read from: the server's
// auth.toml, or ~/.juliahub for a login not moved from there.
func saveLogin(t *StoredToken) error {
	if !t.legacy {
		return createJuliaAuthFile(t.Server, t)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "server=%s\n", t.Server)
	for _, kv := range [][2]string{
		{"access_token", t.AccessToken}, {"token_type", t.TokenType}, {"refresh_token", t.RefreshToken},
		{"id_token", t.IDToken}, {"name", t.Name}, {"email", t.Email},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, "%s=%s\n", kv[0], kv[1])
		}
	}
	if t.ExpiresIn != 0 {
		fmt.Fprintf(&b, "expires_in=%d\n", t.ExpiresIn)
	}
	path := getConfigFilePath()
	f, err := os.CreateTemp(filepath.Dir(path), ".juliahub.tmp.*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	// Julia's copy (setupJuliaCredentials) holds the refresh token just used.
	if julia, err := juliaAuthFilePath(t.Server); err == nil {
		if _, err := os.Stat(julia); err == nil {
			return createJuliaAuthFile(t.Server, t)
		}
	}
	return nil
}

// supersedes reports whether the depot's login current replaces legacy: it
// expires later and, unless legacy cannot be refreshed either, can be
// refreshed (so a copied environment token never does).
func supersedes(current, legacy *StoredToken) bool {
	return tokenExpiry(current) > tokenExpiry(legacy) &&
		(current.RefreshToken != "" || legacy.RefreshToken == "")
}

// tokenExpiry is the exp claim of t's ID token, or 0 if it has none.
func tokenExpiry(t *StoredToken) int64 {
	if claims, err := decodeJWT(t.IDToken); err == nil {
		return claims.ExpiresAt
	}
	return 0
}

// refreshHTTPClient makes token refresh requests.
var refreshHTTPClient = &http.Client{Timeout: 30 * time.Second}

// refreshClient is refreshHTTPClient following only https redirects, so a
// refresh token is never resent in clear (Go keeps the Authorization header,
// and a 307/308 resends a POST body, on a redirect to the same host).
func refreshClient() *http.Client {
	client := *refreshHTTPClient
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" {
			return fmt.Errorf("refusing to follow a redirect to %s: not https", r.URL.Redacted())
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &client
}

// errRenewUnsupported is returned by renewToken when the server has no renew
// endpoint at the refresh_url: it is missing, or answers with something
// other than an auth.toml (such as a login page).
var errRenewUnsupported = errors.New("no token renew endpoint")

// renewToken refreshes stored the way Pkg does: a GET of its refresh_url with
// the refresh token as bearer, answered with a new auth.toml.
func renewToken(stored *StoredToken) (*StoredToken, error) {
	u, err := url.Parse(stored.RefreshURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, &noValidTokenError{fmt.Errorf("refusing to send the refresh token to %q: not an https URL", stored.RefreshURL)}
	}
	req, err := http.NewRequest(http.MethodGet, stored.RefreshURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+stored.RefreshToken)
	resp, err := refreshClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errTokenEndpointUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: reading the response: %w", errTokenEndpointUnavailable, err)
	}
	// A server older than the renew endpoint may answer its path with
	// 400/401/403 from its auth middleware; dex then still takes the token.
	refusedUnknownPath := stored.RefreshURL == deviceRenewURL(stored.Server) &&
		(resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized ||
			resp.StatusCode == http.StatusForbidden)
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed ||
		resp.StatusCode == http.StatusNotImplemented || refusedUnknownPath:
		return nil, fmt.Errorf("%w at %s (HTTP %d)", errRenewUnsupported, stored.RefreshURL, resp.StatusCode)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, &noValidTokenError{fmt.Errorf("failed to refresh token: %s refused it (HTTP %d)", u.Host, resp.StatusCode)}
	case resp.StatusCode >= 500:
		return nil, fmt.Errorf("%w: HTTP %d", errTokenEndpointUnavailable, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("failed to refresh token: HTTP %d from %s", resp.StatusCode, u.Host)
	}
	t, err := parseServerToken(stored.Server, stored.RefreshURL, string(body))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRenewUnsupported, err)
	}
	if t.RefreshToken == "" {
		t.RefreshToken = stored.RefreshToken
	}
	if t.RefreshURL == "" {
		t.RefreshURL = stored.RefreshURL
	}
	if t.Name == "" {
		t.Name = stored.Name
	}
	if t.Email == "" {
		t.Email = stored.Email
	}
	return t, nil
}

// errNotRefreshable is returned for a login without a refresh token.
var errNotRefreshable = errors.New(
	"no refresh token found (a token stored with 'jh auth login --with-token' cannot be refreshed)",
)
