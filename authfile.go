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
	return authFilePathIn(depot, server), nil
}

func authFilePathIn(depot, server string) string {
	return filepath.Join(depot, "servers", serverDirUnsafe.ReplaceAllString(server, "_"), "auth.toml")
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

// authFileReadRetries and authFileRetryDelay bound the retries of an
// auth.toml read that finds no file or one that doesn't parse: Pkg's
// mv(..., force=true) on Julia 1.10/1.11, or across filesystems, deletes
// auth.toml before the new one lands.
var (
	authFileReadRetries = 5
	authFileRetryDelay  = 50 * time.Millisecond
)

// readServerToken reads the login for server from its auth.toml.
func readServerToken(server string) (*StoredToken, error) {
	path, err := juliaAuthFilePath(server)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		t, retry, err := readAuthFile(server, path)
		if !retry || attempt >= authFileReadRetries {
			return t, err
		}
		time.Sleep(authFileRetryDelay)
	}
}

// readAuthFile reads the login for server from the auth.toml at path, and
// says whether a failure may be Pkg replacing the file.
func readAuthFile(server, path string) (*StoredToken, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, true, fmt.Errorf("not logged in to %s (no %s); run 'jh auth login -s %s'", server, path, server)
	}
	if err != nil {
		return nil, false, err
	}
	t, err := parseServerToken(server, path, string(data))
	return t, err != nil, err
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
	data, err := os.ReadFile(getConfigFilePath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	token := &StoredToken{legacyConfig: string(data)}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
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
// (see storeLegacyLogin) and leaves only the server in ~/.juliahub, unless
// ~/.juliahub changed meanwhile (such as a login to another server).
func migrateLegacyLogin(legacy *StoredToken) error {
	path, err := juliaAuthFilePath(legacy.Server)
	if err != nil {
		return err
	}
	if err := storeLegacyLogin(path, legacy); err != nil {
		return err
	}
	_, err = replaceFileIf(getConfigFilePath(), "server="+legacy.Server+"\n", &legacy.legacyConfig)
	return err
}

// storeLegacyLogin writes legacy to the auth.toml at path, unless an existing
// one holds a login at least as good (see betterLogin), such as one written
// meanwhile by a concurrent migration or Pkg. An existing one that is worse
// (unparsable, without a refresh token where legacy has one, or older) is
// replaced. One that can't be read is an error, so that ~/.juliahub, the
// only other copy, is left as it is.
func storeLegacyLogin(path string, legacy *StoredToken) error {
	data, existing, exists, err := readAuthFileLogin(path, legacy.Server)
	switch {
	case err != nil:
		return err
	case !exists:
		return writeAuthFileAt(path, legacy.Server, legacy, false)
	case existing != nil && !betterLogin(legacy, existing):
		return nil
	default:
		// Not over a login saved meanwhile.
		_, err := replaceAuthFileIf(path, legacy.Server, legacy, data)
		return err
	}
}

// readAuthFileLogin reads the auth.toml at path once: its content, its login
// (nil when it does not parse), and whether it exists. err is set only when
// it exists but cannot be read.
func readAuthFileLogin(path, server string) (data string, t *StoredToken, exists bool, err error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, true, err
	}
	t, perr := parseServerToken(server, path, string(b))
	if perr != nil {
		t = nil
	}
	return string(b), t, true, nil
}

// authFileState reads the auth.toml at path and reports whether it exists,
// and whether it holds a login jh can use or refresh. A file that can't be
// read is taken as usable, so it is left alone.
func authFileState(path, server string) (data string, exists, usable bool) {
	data, t, exists, err := readAuthFileLogin(path, server)
	if err != nil {
		return "", true, true
	}
	return data, exists, t != nil && loginUsable(t)
}

// betterLogin reports whether login a should be kept over b: a usable login
// over an unusable one, a refreshable one over one without a refresh token
// (such as a long-term token an older jh run copied from JULIAHUB_TOKEN, which
// may not even be the user's), and otherwise the one whose token expires
// later, i.e. was issued or refreshed more recently, so that its refresh
// token is the one not yet rotated away.
func betterLogin(a, b *StoredToken) bool {
	if ua, ub := loginUsable(a), loginUsable(b); ua != ub {
		return ua
	}
	if ra, rb := a.RefreshToken != "", b.RefreshToken != ""; ra != rb {
		return ra
	}
	return tokenExpiry(a) > tokenExpiry(b)
}

// tokenExpiry is the exp claim of t's access token, or 0.
func tokenExpiry(t *StoredToken) int64 {
	claims, err := decodeJWT(t.AccessToken)
	if err != nil {
		return 0
	}
	return claims.ExpiresAt
}

// loginUsable reports a login that is unexpired or can be refreshed.
func loginUsable(t *StoredToken) bool {
	if t.RefreshToken != "" {
		return true
	}
	expired, err := isTokenExpired(t.AccessToken, t.ExpiresIn)
	return err == nil && !expired
}

// keepLegacyLogin moves a login an older jh stored in ~/.juliahub for a server
// other than server into ~/.julia (see storeLegacyLogin), before ~/.juliahub
// is rewritten for server.
func keepLegacyLogin(server string) error {
	legacy, err := readLegacyLogin()
	if err != nil || legacy == nil || strings.EqualFold(legacy.Server, server) {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := authFilePathIn(filepath.Join(home, ".julia"), legacy.Server)
	if err := storeLegacyLogin(path, legacy); err != nil {
		return fmt.Errorf("failed to keep the login for %s from %s: %w", legacy.Server, getConfigFilePath(), err)
	}
	return nil
}

// usesDefaultDepot reports that logins go to ~/.julia: JULIA_DEPOT_PATH is
// unset or starts there.
func usesDefaultDepot() bool {
	depot, err := getJuliaDepotPath()
	home, herr := os.UserHomeDir()
	return err == nil && herr == nil && filepath.Clean(depot) == filepath.Join(home, ".julia")
}

// checkLoginSavable makes sure that a refresh of t can be saved before its
// refresh token is spent: the refresh token rotates, so a refresh that can't
// be saved loses the login, for Pkg too.
func checkLoginSavable(t *StoredToken) error {
	dir := filepath.Dir(getConfigFilePath())
	if !t.legacy {
		path, err := juliaAuthFilePath(t.Server)
		if err != nil {
			return err
		}
		dir = filepath.Dir(path)
		if err := prepareAuthDir(dir); err != nil {
			return fmt.Errorf("a refreshed login could not be saved to %s: %w", path, err)
		}
	}
	f, err := os.CreateTemp(dir, ".jh-write-check.*")
	if err != nil {
		return fmt.Errorf("a refreshed login could not be saved in %s: %w", dir, err)
	}
	f.Close()
	return os.Remove(f.Name())
}

// saveLogin stores a (refreshed) login where it was read from: the server's
// auth.toml, or ~/.juliahub for a login not moved from there.
func saveLogin(t *StoredToken) error {
	if !t.legacy {
		path, err := juliaAuthFilePath(t.Server)
		if err != nil {
			return err
		}
		if err := writeAuthFileAt(path, t.Server, t, true); err != nil {
			return fmt.Errorf("could not save the login to %s: %w", path, err)
		}
		return nil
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
	configPath := getConfigFilePath()
	written, err := replaceFileIf(configPath, b.String(), &t.legacyConfig)
	if err != nil {
		return fmt.Errorf("could not save the login to %s: %w", configPath, err)
	}
	if written {
		t.legacyConfig = b.String()
		return nil
	}
	// ~/.juliahub changed meanwhile: a migration or a login to another server
	// moved this login into ~/.julia, where this refresh replaces it. A login
	// saved there since (not the one refreshed) is kept.
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := authFilePathIn(filepath.Join(home, ".julia"), t.Server)
	t.legacy, t.legacyConfig = false, ""
	data, exists, usable := authFileState(path, t.Server)
	if !exists {
		err = writeAuthFileAt(path, t.Server, t, false)
	} else if cur, perr := parseServerToken(t.Server, path, data); !usable || (perr == nil && cur.RefreshToken == t.refreshedFrom) {
		_, err = replaceAuthFileIf(path, t.Server, t, data)
	}
	if err != nil {
		return fmt.Errorf("could not save the login to %s: %w", path, err)
	}
	return nil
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
