package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type DeviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	IDToken      string `json:"id_token"`
	Error        string `json:"error"`
}

type JWTClaims struct {
	IssuedAt          int64  `json:"iat"`
	ExpiresAt         int64  `json:"exp"`
	Subject           string `json:"sub"`
	Issuer            string `json:"iss"`
	Audience          string `json:"aud"`
	Name              string `json:"name"`
	Email             string `json:"email"`
	PreferredUsername string `json:"preferred_username"`
}

type StoredToken struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	ExpiresIn    int
	IDToken      string
	Server       string
	Name         string
	Email        string
	// RefreshURL is the auth.toml refresh_url the login is refreshed at.
	RefreshURL string
	// Source says where a token that is not a stored login came from (e.g.
	// "JULIAHUB_TOKEN environment variable"); "" for a stored login.
	Source string
	// legacy marks a login still kept in ~/.juliahub as older jh versions
	// did (not moved to auth.toml); saveLogin writes it back there.
	legacy bool
	// legacyConfig is the content of ~/.juliahub a legacy login was read
	// from: it is rewritten only while it still holds that.
	legacyConfig string
	// refreshedFrom is the refresh token this login was refreshed with.
	refreshedFrom string
}

// keepOrigin makes t, a refresh of from, be saved where from was read from.
func (t *StoredToken) keepOrigin(from *StoredToken) {
	t.legacy, t.legacyConfig, t.refreshedFrom = from.legacy, from.legacyConfig, from.RefreshToken
}

func decodeJWT(tokenString string) (*JWTClaims, error) {
	parts := strings.Split(tokenString, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid JWT format")
	}

	payload := parts[1]

	// Add padding if needed
	switch len(payload) % 4 {
	case 2:
		payload += "=="
	case 3:
		payload += "="
	}

	decoded, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to decode JWT payload: %w", err)
	}

	var claims JWTClaims
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return nil, fmt.Errorf("failed to parse JWT claims: %w", err)
	}

	return &claims, nil
}

func isTokenExpired(accessToken string, expiresIn int) (bool, error) {
	return isTokenExpiringWithin(accessToken, expiresIn, 0)
}

// isTokenExpiringWithin reports whether the token has expired or will within
// margin.
func isTokenExpiringWithin(accessToken string, expiresIn int, margin time.Duration) (bool, error) {
	claims, err := decodeJWT(accessToken)
	if err != nil {
		return true, err
	}
	deadline := time.Now().Add(margin).Unix()

	// Check if token has expired based on JWT exp claim
	if claims.ExpiresAt > 0 {
		return deadline >= claims.ExpiresAt, nil
	}

	// Fallback: use issued at + expires_in if exp claim is not present
	if claims.IssuedAt > 0 && expiresIn > 0 {
		expiryTime := claims.IssuedAt + int64(expiresIn)
		return deadline >= expiryTime, nil
	}

	// If we can't determine expiry, assume it's expired for safety
	return true, fmt.Errorf("unable to determine token expiry")
}

// tokenRefreshMargin is how long before its expiry a refreshable token is
// refreshed, so that request latency or clock skew does not get a token the
// server already considers expired.
const tokenRefreshMargin = time.Minute

// readStoredToken returns the token jh authenticates with: one set in the
// environment (JULIAHUB_TOKEN / JULIAHUB_TOKEN_FILE) if any, else the stored
// login for the server in ~/.juliahub.
func readStoredToken() (*StoredToken, error) {
	if t, ok, err := storedTokenFromEnv(); ok {
		return t, err
	}
	return readStoredTokenFile()
}

// readStoredTokenFor returns the token to send to server: the one set in the
// environment if any, else the stored login for server. A token for another
// server is an error, never returned: server must not receive it.
func readStoredTokenFor(server string) (*StoredToken, error) {
	if t, ok, err := storedTokenFromEnv(); ok {
		if err != nil {
			return nil, err
		}
		if !loginMatchesServer(t.Server, server) {
			return nil, &noValidTokenError{fmt.Errorf("the token from %s is for %s, not %s; if it is for %s, set %s=%s", t.Source, t.Server, server, server, envServer, server)}
		}
		return t, nil
	}
	configured, err := readConfigFileServer()
	if err != nil {
		return nil, err
	}
	if loginMatchesServer(configured, server) {
		// Reads the login as it was saved (and migrates one from an older jh).
		t, err := readStoredTokenFile()
		if err != nil {
			return nil, err
		}
		// ~/.juliahub may have changed since it was read above.
		if loginMatchesServer(t.Server, server) {
			return t, nil
		}
	}
	return readServerToken(server)
}

// readStoredTokenFile reads the stored login for the server in ~/.juliahub,
// from that server's auth.toml in the Julia depot. A login that an older jh
// stored in ~/.juliahub itself is first moved there.
func readStoredTokenFile() (*StoredToken, error) {
	legacy, err := readLegacyLogin()
	if err != nil {
		return nil, err
	}
	// Moved only into ~/.julia, so a one-off JULIA_DEPOT_PATH (e.g. a temporary
	// depot) cannot take the login with it. A usable existing auth.toml wins.
	if legacy != nil {
		moved := false
		if usesDefaultDepot() {
			if err := migrateLegacyLogin(legacy); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not move the login in %s to Julia's auth.toml: %v\n", getConfigFilePath(), err)
			} else {
				moved = true
			}
		}
		if !moved {
			if path, err := juliaAuthFilePath(legacy.Server); err == nil {
				// Julia's copy (written by jh run, then refreshed in place) is
				// the login unless ~/.juliahub's is better, or it can't be read.
				if _, cur, _, err := readAuthFileLogin(path, legacy.Server); err == nil && cur != nil && !betterLogin(legacy, cur) {
					return readServerToken(legacy.Server)
				}
			}
			return legacy, nil
		}
	}
	server, err := readConfigFileServer()
	if err != nil {
		return nil, err
	}
	return readServerToken(server)
}

// authServerCache remembers discovered auth (dex) hosts for this process.
var (
	authServerMu    sync.Mutex
	authServerCache = map[string]string{}
)

// authServerFor returns the host that serves the dex OIDC endpoints for a
// JuliaHub server. Enterprise installs serve dex at <server>/dex; JuliaHub.com
// style installs (juliahub.com included) serve it from auth.<server>/dex.
// juliahub.com is known; for any other server both candidates are probed via
// the OIDC discovery document, falling back to the server itself.
func authServerFor(server string) string {
	if server == "juliahub.com" {
		return "auth.juliahub.com"
	}
	authServerMu.Lock()
	defer authServerMu.Unlock()
	if host, ok := authServerCache[server]; ok {
		return host
	}
	host := discoverAuthServer(server)
	authServerCache[server] = host
	return host
}

// discoverAuthServer is a variable so tests can avoid the network.
var discoverAuthServer = func(server string) string {
	client := &http.Client{Timeout: 10 * time.Second}
	discoverable := func(host string) bool {
		return dexDiscoverable(client, "https://"+host)
	}
	// Read the login redirect alongside the probes: it is needed only when
	// neither usual candidate answers, and the <server>/dex probe can take
	// seconds to fail.
	redirect := make(chan string, 1)
	go func() { redirect <- loginRedirectAuthServer(client, server) }()
	if host, ok := probeAuthServer(server, discoverable); ok {
		return host
	}
	// A redirect to a candidate that just failed discovery is not re-probed.
	if host := <-redirect; host != "" && host != server && host != "auth."+server && discoverable(host) {
		return host
	}
	return server
}

// loginRedirectAuthServer returns the host the server's web login redirects
// to for dex authorization (<host>/dex/auth), or "" if it does not redirect
// there. This finds the dex of installs whose auth host is shared with
// another install, so it is neither the server itself nor auth.<server>.
// The redirect is read, not followed, whatever the client's own redirect policy.
func loginRedirectAuthServer(client *http.Client, server string) string {
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get("https://" + server + "/login")
	if err != nil {
		return ""
	}
	resp.Body.Close()
	return dexAuthHost(resp.StatusCode, resp.Header.Get("Location"))
}

// dexAuthHost is the pure part of loginRedirectAuthServer: the host of an
// https redirect to a dex authorization endpoint, else "".
func dexAuthHost(status int, location string) string {
	if status < 300 || status > 399 || location == "" {
		return ""
	}
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.TrimSuffix(u.Path, "/") != "/dex/auth" {
		return ""
	}
	return u.Host
}

// probeAuthServer returns the first of auth.<server>, server whose dex
// answers discovery and true, else server and false (the fallback is a
// guess). auth.<server> goes first because it is the cheap probe either way:
// on JuliaHub.com-style installs it answers at once while <server>/dex is slow
// to fail (a gateway error after several seconds), and on enterprise installs
// the auth. name normally does not resolve at all.
func probeAuthServer(server string, discoverable func(host string) bool) (string, bool) {
	var candidates []string
	if !strings.HasPrefix(server, "auth.") {
		candidates = append(candidates, "auth."+server)
	}
	candidates = append(candidates, server)
	// Probe concurrently (a failing probe can take seconds), pick in order.
	up := make([]bool, len(candidates))
	var wg sync.WaitGroup
	for i, host := range candidates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			up[i] = discoverable(host)
		}()
	}
	wg.Wait()
	for i, host := range candidates {
		if up[i] {
			return host, true
		}
	}
	return server, false
}

// rememberAuthServerFromToken records the auth host named by a stored token's
// issuer (https://<host>/dex), so refreshing it needs no discovery probe. Only
// an issuer on server itself or on auth.<server> is trusted.
func rememberAuthServerFromToken(server, accessToken string) {
	claims, err := decodeJWT(accessToken)
	if err != nil {
		return
	}
	u, err := url.Parse(claims.Issuer)
	if err != nil || u.Scheme != "https" || strings.TrimSuffix(u.Path, "/") != "/dex" {
		return
	}
	if host := u.Host; host == server || host == "auth."+server {
		authServerMu.Lock()
		authServerCache[server] = host
		authServerMu.Unlock()
	}
}

// dexDiscoverable reports whether baseURL serves its own dex: an OIDC
// discovery document (HTTP 200) whose issuer is baseURL/dex, as OIDC requires.
// A host that merely relays another host's document (a wildcard ingress, say)
// does not count.
func dexDiscoverable(client *http.Client, baseURL string) bool {
	resp, err := client.Get(baseURL + "/dex/.well-known/openid-configuration")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var doc struct {
		Issuer string `json:"issuer"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc) != nil {
		return false
	}
	return strings.TrimSuffix(doc.Issuer, "/") == baseURL+"/dex"
}

func deviceFlow(server string) (*TokenResponse, error) {
	authServer := authServerFor(server)
	client := &http.Client{Timeout: 30 * time.Second}

	dc, err := requestDeviceCodeWithRetry(client, fmt.Sprintf("https://%s/dex/device/code", authServer), realClock{}, os.Stderr)
	if err != nil {
		return nil, err
	}

	fmt.Fprintln(os.Stderr, deviceCodePrompt(dc))
	fmt.Fprintln(os.Stderr, "Waiting for authorization...")

	token, err := pollDeviceToken(client, fmt.Sprintf("https://%s/dex/token", authServer), dc, realClock{})
	if err != nil {
		return nil, err
	}
	if token.RefreshToken == "" {
		fmt.Fprintln(os.Stderr, "Warning: No refresh token received. This may indicate an issue with the authentication provider.")
		fmt.Fprintln(os.Stderr, "Consider trying the GitHub connector instead for better token management.")
	}
	return token, nil
}

// deviceCodeRetryDelays are the waits between device code attempts after the
// endpoint is unavailable. They add up to about half a minute: long enough to
// ride out a dex pod being rescheduled (a single-replica dex evicted by a node
// drain is unreachable for ~30s), short enough that a dead server still fails
// promptly.
var deviceCodeRetryDelays = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

// errDeviceCodeUnavailable wraps requestDeviceCode failures that say nothing
// about the request itself: no answer, or a server error without an OAuth
// error body (a gateway's 502, say).
var errDeviceCodeUnavailable = errors.New("device code endpoint unavailable")

// requestDeviceCodeWithRetry is requestDeviceCode, retried with
// deviceCodeRetryDelays while the endpoint is unavailable. Each retry is
// announced on w.
func requestDeviceCodeWithRetry(client *http.Client, deviceCodeURL string, clock pollClock, w io.Writer) (DeviceCodeResponse, error) {
	for attempt := 0; ; attempt++ {
		dc, err := requestDeviceCode(client, deviceCodeURL)
		if err == nil || !errors.Is(err, errDeviceCodeUnavailable) || attempt == len(deviceCodeRetryDelays) {
			return dc, err
		}
		delay := deviceCodeRetryDelays[attempt]
		fmt.Fprintf(w, "%v; retrying in %s...\n", err, delay)
		clock.Sleep(delay)
	}
}

// requestDeviceCode starts a device authorization (RFC 8628 section 3.1) and
// returns the server's answer, which must carry a device code. Failures worth
// retrying wrap errDeviceCodeUnavailable.
func requestDeviceCode(client *http.Client, deviceCodeURL string) (DeviceCodeResponse, error) {
	var dc DeviceCodeResponse
	resp, err := client.PostForm(deviceCodeURL, url.Values{
		"client_id":  {"device"},
		"scope":      {"openid email profile offline_access"},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
	})
	if err != nil {
		return dc, fmt.Errorf("failed to request device code: %w: %w", errDeviceCodeUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return dc, fmt.Errorf("failed to read device code response: %w: %w", errDeviceCodeUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		var oauthErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &oauthErr) == nil && oauthErr.Error != "" {
			return dc, fmt.Errorf("device code request failed: %s", oauthErr.Error)
		}
		if resp.StatusCode >= 500 {
			return dc, fmt.Errorf("device code request failed: %w: HTTP %d", errDeviceCodeUnavailable, resp.StatusCode)
		}
		return dc, fmt.Errorf("device code request failed: HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &dc); err != nil {
		return dc, fmt.Errorf("failed to parse device code response: %w", err)
	}
	if dc.DeviceCode == "" {
		return dc, fmt.Errorf("device code response has no device_code")
	}
	return dc, nil
}

// deviceCodePrompt tells the user where to approve the device. The complete
// URI embeds the user code; RFC 8628 makes it optional, so without it the
// code is shown next to verification_uri.
func deviceCodePrompt(dc DeviceCodeResponse) string {
	if dc.VerificationURIComplete != "" {
		return fmt.Sprintf("Go to %s and authorize this device", dc.VerificationURIComplete)
	}
	return fmt.Sprintf("Go to %s and enter the code %s to authorize this device", dc.VerificationURI, dc.UserCode)
}

// pollClock lets tests drive pollDeviceToken without waiting.
type pollClock interface {
	Now() time.Time
	Sleep(time.Duration)
}

type realClock struct{}

func (realClock) Now() time.Time        { return time.Now() }
func (realClock) Sleep(d time.Duration) { time.Sleep(d) }

// defaultDevicePollInterval is RFC 8628's default when the server sends none.
const defaultDevicePollInterval = 5 * time.Second

// defaultDeviceCodeLifetime bounds polling when the server sends no
// expires_in.
const defaultDeviceCodeLifetime = 15 * time.Minute

// maxDevicePollBackoff caps the interval doubling after transient failures.
const maxDevicePollBackoff = time.Minute

// pollDeviceToken polls the token endpoint until the user approves the device,
// following RFC 8628 section 3.5: wait the server's interval between polls,
// add 5 seconds to it on slow_down, keep going on authorization_pending, and
// stop on access_denied, expired_token or once the device code has expired.
// A poll that gets no answer, or a server error without an OAuth error body,
// doubles the interval (up to maxDevicePollBackoff) and is retried.
func pollDeviceToken(client *http.Client, tokenURL string, dc DeviceCodeResponse, clock pollClock) (*TokenResponse, error) {
	interval := time.Duration(dc.Interval) * time.Second
	if interval <= 0 {
		interval = defaultDevicePollInterval
	}
	lifetime := time.Duration(dc.ExpiresIn) * time.Second
	if lifetime <= 0 {
		lifetime = defaultDeviceCodeLifetime
	}
	deadline := clock.Now().Add(lifetime)
	expired := errors.New("the login request expired before it was approved; run 'jh auth login' again")

	var lastErr error
	for {
		clock.Sleep(interval)
		if clock.Now().After(deadline) {
			if lastErr != nil {
				return nil, fmt.Errorf("%w (last poll: %w)", expired, lastErr)
			}
			return nil, expired
		}

		token, err := postTokenForm(client, tokenURL, url.Values{
			"client_id":   {"device"},
			"device_code": {dc.DeviceCode},
			"scope":       {"openid email profile offline_access"},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		})
		if errors.Is(err, errTokenEndpointUnavailable) {
			lastErr = err
			if interval < maxDevicePollBackoff {
				interval = min(2*interval, maxDevicePollBackoff)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		lastErr = nil

		switch token.Error {
		case "":
			if token.AccessToken == "" {
				return nil, fmt.Errorf("no access token in token response")
			}
			return token, nil
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		case "access_denied":
			return nil, fmt.Errorf("authorization was denied")
		case "expired_token":
			return nil, expired
		default:
			return nil, fmt.Errorf("authorization failed: %s", token.Error)
		}
	}
}

// errTokenEndpointUnavailable wraps postTokenForm failures that say nothing
// about the request itself: no answer, or a server error without a JSON body.
var errTokenEndpointUnavailable = errors.New("token endpoint unavailable")

// postTokenForm posts form to a dex token endpoint and decodes the reply. An
// OAuth error answer is returned in TokenResponse.Error, not as an error.
func postTokenForm(client *http.Client, tokenURL string, form url.Values) (*TokenResponse, error) {
	resp, err := client.PostForm(tokenURL, form)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errTokenEndpointUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: reading the response: %w", errTokenEndpointUnavailable, err)
	}
	var token TokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		if resp.StatusCode >= 500 {
			return nil, fmt.Errorf("%w: HTTP %d", errTokenEndpointUnavailable, resp.StatusCode)
		}
		return nil, fmt.Errorf("failed to parse token response (HTTP %d): %w", resp.StatusCode, err)
	}
	return &token, nil
}

// refreshToken exchanges stored's refresh token for a new login: at its
// refresh_url as Pkg does, or, for a login without one, with a dex
// refresh_url (older jh versions) or when that endpoint is missing or fails, at
// the dex host named by its access token's issuer (falling back to
// discovery).
func refreshToken(stored *StoredToken) (*StoredToken, error) {
	if stored.RefreshURL != "" && !isDexTokenURL(stored.RefreshURL) {
		t, err := renewToken(stored)
		// JuliaHub's renew endpoint answers a refused token with a 500 too:
		// dex then says whether the token was refused. Only for jh's own
		// device logins: dex refuses a refresh token issued to another client
		// (PkgAuthentication, the VS Code extension), which says nothing.
		unavailable := errors.Is(err, errTokenEndpointUnavailable) && stored.RefreshURL == deviceRenewURL(stored.Server)
		if !errors.Is(err, errRenewUnsupported) && !unavailable {
			return t, err
		}
		renewErr := err
		t, err = refreshAtDex(stored)
		if unavailable && isNoValidToken(err) {
			return nil, renewErr // maybe only a short outage: retryable
		}
		if err != nil {
			return nil, err
		}
		// Keep the refresh_url Pkg uses: a dex URL would stop Pkg from
		// refreshing, and the endpoint may be missing only for now (a deploy,
		// a maintenance page).
		t.RefreshURL = stored.RefreshURL
		return t, nil
	}
	return refreshAtDex(stored)
}

// refreshAtDex exchanges stored's refresh token at its server's dex token
// endpoint.
func refreshAtDex(stored *StoredToken) (*StoredToken, error) {
	rememberAuthServerFromToken(stored.Server, stored.AccessToken)
	tokenURL := fmt.Sprintf("https://%s/dex/token", authServerFor(stored.Server))

	token, err := postTokenForm(refreshClient(), tokenURL, url.Values{
		"client_id":     {"device"},
		"grant_type":    {"refresh_token"},
		"refresh_token": {stored.RefreshToken},
	})
	if err != nil {
		return nil, err
	}

	if token.Error != "" {
		// The auth server refused the refresh token: retrying will not help.
		return nil, &noValidTokenError{fmt.Errorf("failed to refresh token: %s", token.Error)}
	}

	if token.AccessToken == "" {
		return nil, fmt.Errorf("no access token in refresh response")
	}

	t := storedFromTokenResponse(stored.Server, *token)
	if t.RefreshToken == "" {
		t.RefreshToken = stored.RefreshToken
	}
	if t.Name == "" {
		t.Name = stored.Name
	}
	if t.Email == "" {
		t.Email = stored.Email
	}
	return t, nil
}

// noValidTokenError marks a failure to get a token that trying again cannot
// fix: no login, an unreadable or expired token without a refresh token, or a
// refresh the auth server refused. Its message is the wrapped error's.
type noValidTokenError struct{ err error }

func (e *noValidTokenError) Error() string { return e.err.Error() }
func (e *noValidTokenError) Unwrap() error { return e.err }

// isNoValidToken reports an error from getting a token that retrying cannot fix.
func isNoValidToken(err error) bool {
	var e *noValidTokenError
	return errors.As(err, &e)
}

// ensureValidToken returns the token to send to server (see
// readStoredTokenFor), refreshed when it has expired or expires within
// tokenRefreshMargin.
func ensureValidToken(server string) (*StoredToken, error) {
	return validToken(func() (*StoredToken, error) { return readStoredTokenFor(server) }, false)
}

// ensureActiveToken is ensureValidToken for the active server, whichever that
// is. Only for commands about the active login itself: a request to a server
// takes its token from ensureValidToken.
func ensureActiveToken() (*StoredToken, error) {
	return validToken(readStoredToken, false)
}

// refreshRejectedToken returns a newly refreshed token for server, whatever the stored
// token's expiry says: the server has rejected the stored one (a 401), as it
// does when its clock is ahead of ours. A token without a refresh token
// cannot be replaced.
func refreshRejectedToken(server string) (*StoredToken, error) {
	return validToken(func() (*StoredToken, error) { return readStoredTokenFor(server) }, true)
}

// validToken returns the token that read gives, refreshed if needed (or, with
// force, in any case).
func validToken(read func() (*StoredToken, error), force bool) (*StoredToken, error) {
	storedToken, err := read()
	if err != nil {
		if _, ok, _ := storedTokenFromEnv(); ok {
			return nil, &noValidTokenError{fmt.Errorf("failed to read the token: %w", err)}
		}
		// Not final: Pkg may be replacing auth.toml.
		return nil, fmt.Errorf("failed to read stored token: %w", err)
	}

	// Check if token is expired
	expired, err := isTokenExpired(storedToken.AccessToken, storedToken.ExpiresIn)
	if err != nil {
		return nil, &noValidTokenError{fmt.Errorf("failed to check token expiry: %w", err)}
	}

	if force && storedToken.RefreshToken == "" {
		if storedToken.Source != "" {
			return nil, &noValidTokenError{fmt.Errorf("the server rejected the token from %s; ask a JuliaHub administrator for a new long-term token", storedToken.Source)}
		}
		return nil, &noValidTokenError{errors.New("the server rejected the stored token, which has no refresh token; run 'jh auth login'")}
	}

	if !expired && !force {
		// Refresh a refreshable token shortly before it expires.
		if storedToken.RefreshToken == "" {
			return storedToken, nil
		}
		if soon, _ := isTokenExpiringWithin(storedToken.AccessToken, storedToken.ExpiresIn, tokenRefreshMargin); !soon {
			return storedToken, nil
		}
	}

	// Token is expired or about to, try to refresh
	if storedToken.RefreshToken == "" {
		return nil, &noValidTokenError{errExpiredUnrefreshable(storedToken)}
	}

	if err := checkLoginSavable(storedToken); err != nil {
		if !expired && !force {
			return storedToken, nil // still valid for a little while
		}
		return nil, fmt.Errorf("cannot refresh the token: %w", err)
	}
	refreshedToken, err := refreshToken(storedToken)
	if err != nil {
		// Pkg or another jh may have rotated the shared refresh token first:
		// use the login it saved.
		if current, rerr := read(); rerr == nil && current.Source == "" &&
			strings.EqualFold(current.Server, storedToken.Server) &&
			current.RefreshToken != storedToken.RefreshToken {
			if exp, _ := isTokenExpired(current.AccessToken, current.ExpiresIn); !exp {
				return current, nil
			}
			storedToken = current
			refreshedToken, err = refreshToken(current)
		}
	}
	if err != nil {
		if !expired && !force {
			return storedToken, nil // still valid for a little while
		}
		return nil, fmt.Errorf("failed to refresh token: %w", err)
	}
	refreshedToken.keepOrigin(storedToken)
	if err := saveLogin(refreshedToken); err != nil {
		return nil, fmt.Errorf("failed to save refreshed token: %w", err)
	}
	return refreshedToken, nil
}

func formatTokenInfo(token *StoredToken) string {
	claims, err := decodeJWT(token.AccessToken)
	if err != nil {
		return fmt.Sprintf("Error decoding token: %v", err)
	}

	expired, _ := isTokenExpired(token.AccessToken, token.ExpiresIn)
	status := "Valid"
	if expired {
		status = "Expired"
	}
	var result strings.Builder
	result.WriteString(fmt.Sprintf("Server: %s\n", token.Server))
	if token.Source != "" {
		result.WriteString(fmt.Sprintf("Token Source: %s\n", token.Source))
	}
	result.WriteString(fmt.Sprintf("Token Status: %s\n", status))
	result.WriteString(fmt.Sprintf("Subject: %s\n", claims.Subject))
	result.WriteString(fmt.Sprintf("Issuer: %s\n", claims.Issuer))
	if claims.Audience != "" {
		result.WriteString(fmt.Sprintf("Audience: %s\n", claims.Audience))
	}
	if claims.IssuedAt > 0 {
		issuedTime := time.Unix(claims.IssuedAt, 0)
		result.WriteString(fmt.Sprintf("Issued At: %s\n", issuedTime.Format(time.RFC3339)))
	}
	if claims.ExpiresAt > 0 {
		expireTime := time.Unix(claims.ExpiresAt, 0)
		result.WriteString(fmt.Sprintf("Expires At: %s\n", expireTime.Format(time.RFC3339)))
	}
	if token.TokenType != "" {
		result.WriteString(fmt.Sprintf("Token Type: %s\n", token.TokenType))
	}
	result.WriteString(fmt.Sprintf("Has Refresh Token: %t\n", token.RefreshToken != ""))
	if token.Name != "" {
		result.WriteString(fmt.Sprintf("Name: %s\n", token.Name))
	}
	if token.Email != "" {
		result.WriteString(fmt.Sprintf("Email: %s\n", token.Email))
	}

	return result.String()
}

func authEnvCommand() error {
	// Ensure we have a valid token (login if needed, refresh if possible)
	token, err := ensureActiveToken()
	if err != nil {
		return fmt.Errorf("failed to ensure valid token: %w", err)
	}

	// Parse the ID token to get expiration time
	claims, err := decodeJWT(token.IDToken)
	if err != nil {
		return fmt.Errorf("failed to decode ID token: %w", err)
	}

	// Print environment variables to stdout
	fmt.Printf("JULIAHUB_HOST=%s\n", token.Server)
	fmt.Printf("JULIAHUB_PORT=443\n")
	fmt.Printf("JULIAHUB_ID_TOKEN=%s\n", token.IDToken)
	fmt.Printf("JULIAHUB_ID_TOKEN_EXPIRES=%d\n", claims.ExpiresAt)
	fmt.Printf("\n")
	fmt.Printf("INVOCATION_HOST=%s\n", token.Server)
	fmt.Printf("INVOCATION_PORT=443\n")
	fmt.Printf("INVOCATION_USER_EMAIL=%s\n", token.Email)

	return nil
}
