package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// JuliaHub's search service is reachable at POST /search/v1/{code,sym,docs}
// (JSON body, `{"results": [...], "truncated": bool, "unavailable": [names]}`
// on 200; `unavailable` is optional, and a structured
// `{"code","message","details"}` on any failure). Older installs only have the
// legacy routes POST /search/{code,sym,docs}, which answer 200 for every outcome
// with `{"success": bool, "data": <results or error string>}`. The client calls
// v1 first and falls back to the legacy route when v1 is absent (404/405).
const (
	searchV1Prefix     = "/search/v1/"
	searchLegacyPrefix = "/search/"
)

// searchKind selects the search endpoint.
type searchKind string

const (
	searchCode searchKind = "code"
	searchSym  searchKind = "sym"
	searchDocs searchKind = "docs"
)

// Valid values for the symbol search `types` and `usages` filters.
var (
	symbolTypes  = []string{"function", "type", "macro", "module"}
	symbolUsages = []string{"define", "use"}
)

// codeSearchRequest is the body of POST /search/v1/code.
type codeSearchRequest struct {
	Pattern    string   `json:"pattern"`
	Package    []string `json:"package,omitempty"`
	Registry   []string `json:"registry,omitempty"`
	MaxResults int      `json:"maxresults,omitempty"`
	PathFilter string   `json:"pathfilter,omitempty"`
	IgnoreCase bool     `json:"ignorecase,omitempty"`
}

// symbolSearchRequest is the body of POST /search/v1/sym.
type symbolSearchRequest struct {
	Pattern    string   `json:"pattern"`
	Package    []string `json:"package,omitempty"`
	Registry   []string `json:"registry,omitempty"`
	MaxResults int      `json:"maxresults,omitempty"`
	Types      []string `json:"types,omitempty"`
	Usages     []string `json:"usages,omitempty"`
}

// docsSearchRequest is the body of POST /search/v1/docs.
type docsSearchRequest struct {
	Pattern      string   `json:"pattern"`
	Package      []string `json:"package,omitempty"`
	Registry     []string `json:"registry,omitempty"`
	MaxResults   int      `json:"maxresults,omitempty"`
	Threshold    *float64 `json:"threshold,omitempty"`
	StrictPhrase *bool    `json:"strictphrase,omitempty"` // nil: the server's default
}

// searchResponse is the 200 body of the v1 endpoints.
type searchResponse struct {
	Results     json.RawMessage `json:"results"`
	Truncated   bool            `json:"truncated"`
	Unavailable []string        `json:"unavailable,omitempty"`
}

// searchErrorResponse is the non-2xx body of the v1 endpoints.
type searchErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// legacySearchResponse is the envelope returned by the pre-v1 routes.
type legacySearchResponse struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
}

// searchError is a failed search call. Code is the server's stable error id
// (e.g. invalid_pattern, invalid_registry), or "legacy_error" for a
// `success:false` legacy envelope, "search_unavailable" when the route is
// missing or a gateway answered 502/503 for the search backend, or
// "search_timeout" when it answered 504; it is empty when the body could not
// be decoded, in which case Message holds the raw body text.
type searchError struct {
	Status  int
	Code    string
	Message string
	Details any
	// LoginHint, when set, tells the user how to authenticate (an
	// unauthenticated request was refused).
	LoginHint string
}

func (e *searchError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Hint returns a follow-up line for the user when the error details carry
// something actionable — the `known` registry list the server sends with
// invalid_registry, or how to log in when an unauthenticated request was refused. Empty when there is nothing to add.
func (e *searchError) Hint() string {
	if e.LoginHint != "" {
		return e.LoginHint
	}
	details, ok := e.Details.(map[string]any)
	if !ok {
		return ""
	}
	known, ok := details["known"].([]any)
	if !ok || len(known) == 0 {
		return ""
	}
	names := make([]string, 0, len(known))
	for _, k := range known {
		names = append(names, fmt.Sprint(k))
	}
	return "known registries: " + strings.Join(names, ", ")
}

// printSearchError writes err (and its hint, if any) to w, one line each.
func printSearchError(w io.Writer, err error) {
	fmt.Fprintf(w, "%v\n", err)
	var se *searchError
	if errors.As(err, &se) {
		if hint := se.Hint(); hint != "" {
			fmt.Fprintln(w, hint)
		}
	}
}

// searchBaseURL turns the --server value into the URL the search paths are
// appended to. An explicit http:// or https:// URL is used verbatim (minus a
// trailing slash) so the commands can be pointed at a local search service;
// anything else goes through the usual server normalization.
func searchBaseURL(server string) string {
	if strings.HasPrefix(server, "http://") || strings.HasPrefix(server, "https://") {
		return strings.TrimRight(server, "/")
	}
	return "https://" + normalizeServer(server)
}

// isLocalSearchBaseURL reports whether baseURL is a plain-http endpoint, i.e. a
// local development service rather than a JuliaHub install.
func isLocalSearchBaseURL(baseURL string) bool {
	return strings.HasPrefix(baseURL, "http://")
}

// searchTokenAllowed reports whether the stored JuliaHub token may be sent to
// baseURL: always over https, and over plain http only to a loopback host (the
// local-development case). Anywhere else the token would cross the network in
// cleartext, so the request goes out unauthenticated instead.
func searchTokenAllowed(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// --- request builders (pure; unit-tested without HTTP) ---

func validateSearchCommon(pattern string, limit int) error {
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("search pattern must not be empty")
	}
	if limit < 0 {
		return fmt.Errorf("--limit must be a positive integer")
	}
	return nil
}

func buildCodeSearchRequest(pattern string, packages, registries []string, pathFilter string, ignoreCase bool, limit int) (codeSearchRequest, error) {
	if err := validateSearchCommon(pattern, limit); err != nil {
		return codeSearchRequest{}, err
	}
	return codeSearchRequest{
		Pattern:    pattern,
		Package:    packages,
		Registry:   registries,
		MaxResults: limit,
		PathFilter: pathFilter,
		IgnoreCase: ignoreCase,
	}, nil
}

// validateChoices checks every value in got against allowed (case-sensitive),
// returning a usage error naming the flag and the valid values otherwise.
func validateChoices(flag string, got, allowed []string) error {
	for _, v := range got {
		ok := false
		for _, a := range allowed {
			if v == a {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("invalid --%s %q: must be one of %s", flag, v, strings.Join(allowed, ", "))
		}
	}
	return nil
}

func buildSymbolSearchRequest(pattern string, packages, registries, types, usages []string, limit int) (symbolSearchRequest, error) {
	if err := validateSearchCommon(pattern, limit); err != nil {
		return symbolSearchRequest{}, err
	}
	if err := validateChoices("type", types, symbolTypes); err != nil {
		return symbolSearchRequest{}, err
	}
	if err := validateChoices("usage", usages, symbolUsages); err != nil {
		return symbolSearchRequest{}, err
	}
	return symbolSearchRequest{
		Pattern:    pattern,
		Package:    packages,
		Registry:   registries,
		MaxResults: limit,
		Types:      types,
		Usages:     usages,
	}, nil
}

// buildDocsSearchRequest builds the docs search body. A nil threshold or
// strictPhrase leaves the server's configured default in effect; both are
// pointers so that an explicit value (strictphrase false included) is sent.
func buildDocsSearchRequest(pattern string, packages, registries []string, threshold *float64, strictPhrase *bool, limit int) (docsSearchRequest, error) {
	if err := validateSearchCommon(pattern, limit); err != nil {
		return docsSearchRequest{}, err
	}
	return docsSearchRequest{
		Pattern:      pattern,
		Package:      packages,
		Registry:     registries,
		MaxResults:   limit,
		Threshold:    threshold,
		StrictPhrase: strictPhrase,
	}, nil
}

// --- response decoding (pure) ---

// decodeSearchResponse interprets a v1 reply. A 2xx body is
// `{"results": [...], "truncated": bool, "unavailable": [names]}` with the
// optional `unavailable` field; anything else is a *searchError, decoded from
// the structured error body when possible and carrying the trimmed raw body as
// Message otherwise.
func decodeSearchResponse(status int, body []byte) (searchResponse, error) {
	if status < 200 || status > 299 {
		return searchResponse{}, decodeSearchError(status, body)
	}
	var resp searchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return searchResponse{}, fmt.Errorf("failed to parse search response: %w", err)
	}
	if len(resp.Results) == 0 || string(resp.Results) == "null" {
		resp.Results = json.RawMessage("[]")
	}
	return resp, nil
}

func decodeSearchError(status int, body []byte) *searchError {
	var er searchErrorResponse
	if err := json.Unmarshal(body, &er); err == nil && er.Code != "" {
		return &searchError{Status: status, Code: er.Code, Message: er.Message, Details: er.Details}
	}
	msg := strings.TrimSpace(string(body))
	if strings.HasPrefix(msg, "<") {
		// An HTML error page from the web server (e.g. nginx's 401), not
		// the search API: the status text says all there is to say.
		msg = http.StatusText(status)
	}
	switch status {
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		// The web server answered for a search backend it cannot reach: one
		// that is down, or one the install does not run. Say so instead of a
		// bare gateway status.
		return &searchError{
			Status:  status,
			Code:    "search_unavailable",
			Message: fmt.Sprintf("this search is not available on the server (%s): its backend is down or not enabled there", gatewayStatus(status, msg)),
		}
	case http.StatusGatewayTimeout:
		// The backend took longer than the web server waits, most often an
		// expensive query rather than a missing service.
		return &searchError{
			Status:  status,
			Code:    "search_timeout",
			Message: fmt.Sprintf("the search did not finish in time (%s); try a narrower pattern or limit it with --package/--registry", gatewayStatus(status, msg)),
		}
	}
	return &searchError{Status: status, Message: msg}
}

// gatewayStatus describes a gateway reply: "HTTP <status> <text>", plus the
// body text when it says more than the status text.
func gatewayStatus(status int, msg string) string {
	s := fmt.Sprintf("HTTP %d %s", status, http.StatusText(status))
	if msg != "" && msg != http.StatusText(status) {
		s += ": " + msg
	}
	return s
}

// decodeLegacySearchResponse interprets the pre-v1 `{"success","data"}`
// envelope (always delivered with HTTP 200). On success data is the results
// array; on failure it is the error string, surfaced as a *searchError with
// Code "legacy_error". The legacy API has no truncation flag.
func decodeLegacySearchResponse(body []byte) (searchResponse, error) {
	var env legacySearchResponse
	if err := json.Unmarshal(body, &env); err != nil {
		return searchResponse{}, fmt.Errorf("failed to parse legacy search response: %w", err)
	}
	if !env.Success {
		msg := strings.TrimSpace(string(env.Data))
		var s string
		if err := json.Unmarshal(env.Data, &s); err == nil {
			msg = s
		}
		return searchResponse{}, &searchError{Status: http.StatusOK, Code: "legacy_error", Message: msg}
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		env.Data = json.RawMessage("[]")
	}
	return searchResponse{Results: env.Data}, nil
}

// --- HTTP ---

// doSearchRequest POSTs body as JSON to baseURL+path and returns the status
// and body without interpreting them. An empty token sends no Authorization
// header (local development against a plain-http service).
func doSearchRequest(client *http.Client, baseURL, path, token string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest("POST", baseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("failed to create request: %w", err)
	}
	if token != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("failed to read response: %w", err)
	}
	return resp.StatusCode, respBody, nil
}

// postSearchWithToken runs one search against baseURL: the v1 route first,
// then the legacy route when v1 answers 404/405. It is the testable core of
// postSearch (token and client are injected).
func postSearchWithToken(client *http.Client, baseURL string, kind searchKind, token string, body any) (searchResponse, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return searchResponse{}, fmt.Errorf("failed to marshal request: %w", err)
	}

	status, respBody, err := doSearchRequest(client, baseURL, searchV1Prefix+string(kind), token, payload)
	if err != nil {
		return searchResponse{}, err
	}
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		return decodeSearchResponse(status, respBody)
	}
	// A 404/405 carrying a structured {code, message} body came from the v1
	// API itself, not from a web server that has no such route: report it
	// rather than re-running the search on the legacy route.
	if se := decodeSearchError(status, respBody); se.Code != "" {
		return searchResponse{}, se
	}

	// v1 is absent on this install: try the legacy envelope route.
	legacyStatus, legacyBody, err := doSearchRequest(client, baseURL, searchLegacyPrefix+string(kind), token, payload)
	if err != nil {
		return searchResponse{}, err
	}
	if legacyStatus == http.StatusNotFound || legacyStatus == http.StatusMethodNotAllowed {
		return searchResponse{}, &searchError{
			Status:  legacyStatus,
			Code:    "search_unavailable",
			Message: fmt.Sprintf("search API not available on this server (HTTP %d from %s%s, HTTP %d from %s%s)", status, searchV1Prefix, kind, legacyStatus, searchLegacyPrefix, kind),
		}
	}
	if legacyStatus < 200 || legacyStatus > 299 {
		return searchResponse{}, decodeSearchError(legacyStatus, legacyBody)
	}
	return decodeLegacySearchResponse(legacyBody)
}

// postSearch performs a search against baseURL (see searchBaseURL).
//
// Against a JuliaHub host the stored login's token is sent only when that
// login belongs to the host (tokenForServer); otherwise the request goes out
// without one, which JuliaHub.com-style installs accept, and a 401 is
// reported with a hint to log in. Against a plain-http local service a missing
// stored token is tolerated, and the token is never sent in cleartext to a
// non-loopback host (searchTokenAllowed).
func postSearch(baseURL string, kind searchKind, body any) (searchResponse, error) {
	var bearer string
	if isLocalSearchBaseURL(baseURL) {
		token, err := ensureActiveToken()
		switch {
		case err == nil && !searchTokenAllowed(baseURL):
			fmt.Fprintf(os.Stderr, "note: not sending the stored JuliaHub token over plain http to %s; the request goes out unauthenticated\n", baseURL)
		case err == nil:
			bearer = token.IDToken
		default:
			fmt.Fprintf(os.Stderr, "note: no stored JuliaHub token; sending an unauthenticated request to %s\n", baseURL)
		}
	} else {
		bearer = tokenForServer(strings.TrimPrefix(baseURL, "https://"))
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := postSearchWithToken(client, baseURL, kind, bearer, body)
	if bearer == "" {
		addLoginHint(err, strings.TrimPrefix(baseURL, "https://"))
	}
	return resp, err
}

// addLoginHint marks a 401/403 to an unauthenticated search with how to log
// in to host.
func addLoginHint(err error, host string) {
	var se *searchError
	if errors.As(err, &se) && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden) {
		se.LoginHint = fmt.Sprintf("this server requires a login: run 'jh auth login -s %s'", host)
	}
}

// --- which token to send ---

// loginMatchesServer reports whether a stored login (its server= value)
// belongs to host, the host the request goes to. A login stored as
// auth.<host> (the dex host of a JuliaHub.com-style install) belongs to
// <host> too.
func loginMatchesServer(loginServer, host string) bool {
	if loginServer == "" || host == "" {
		return false
	}
	login := normalizeServer(loginServer)
	return strings.EqualFold(login, host) || strings.EqualFold(login, "auth."+host)
}

// chooseToken is the decision behind tokenForServer: the ID token of the
// stored login if it belongs to host and is (or can be made) valid, else no
// token, plus a note for stderr explaining why none is sent (empty when there
// is no stored login at all — anonymous use needs no comment).
func chooseToken(host string, stored *StoredToken, readErr error, ensureValid func() (*StoredToken, error)) (token, note string) {
	if readErr != nil || stored == nil {
		return "", ""
	}
	if !loginMatchesServer(stored.Server, host) {
		return "", fmt.Sprintf("note: the stored JuliaHub login is for %s, not %s; searching without it (run 'jh auth login -s %s' to log in there)", stored.Server, host, host)
	}
	valid, err := ensureValid()
	if err != nil {
		return "", fmt.Sprintf("note: the stored login for %s could not be refreshed (%v); searching without it", host, err)
	}
	return valid.IDToken, ""
}

var (
	tokenNotesMu sync.Mutex
	tokenNotes   = map[string]bool{}
)

// tokenForServer returns the token to send to host (possibly none), printing
// chooseToken's note to stderr at most once per process.
func tokenForServer(host string) string {
	stored, readErr := readStoredTokenFor(host)
	if readErr != nil {
		// Not logged in to host: chooseToken says which server the login is for.
		stored, readErr = readStoredToken()
	}
	token, note := chooseToken(host, stored, readErr, func() (*StoredToken, error) { return ensureValidToken(host) })
	if note != "" {
		tokenNotesMu.Lock()
		if !tokenNotes[note] {
			tokenNotes[note] = true
			fmt.Fprintln(os.Stderr, note)
		}
		tokenNotesMu.Unlock()
	}
	return token
}

// --- package / registry filter resolution ---

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// isUUID reports whether s is a canonical 8-4-4-4-12 hex UUID.
func isUUID(s string) bool {
	return uuidRe.MatchString(s)
}

// dedupeStrings returns values without duplicates, first occurrence wins,
// order preserved.
func dedupeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	var out []string
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// packageUUIDsByName returns the UUIDs of the packages named name (exact,
// case-insensitive) from a package listing. A package appears once per
// registry with the same UUID, so the UUIDs are deduplicated; distinct
// packages that share a name each contribute their UUID.
func packageUUIDsByName(pkgs []RESTPackage, name string) []string {
	var uuids []string
	for _, p := range pkgs {
		if strings.EqualFold(p.Name, name) && p.UUID != "" {
			uuids = append(uuids, p.UUID)
		}
	}
	return dedupeStrings(uuids)
}

// lookupPackageUUIDs resolves one package name to its UUID(s): the REST
// package listing (packagesInfoPath) first, then the GraphQL package search, mirroring getPackageInfo's fallback
// for installs without the REST endpoint.
func lookupPackageUUIDs(server, name string) ([]string, error) {
	pkgs, _, restErr := fetchRESTPackages(server, name, 100, 0, nil)
	if restErr == nil {
		if found := packageUUIDsByName(pkgs, name); len(found) > 0 {
			return found, nil
		}
		return nil, fmt.Errorf("package not found: %s", name)
	}
	gql, gqlErr := fetchGraphQLPackages(server, name, 100, 0, nil)
	if gqlErr != nil {
		return nil, fmt.Errorf("failed to look up package %q: %v; GraphQL fallback: %w", name, restErr, gqlErr)
	}
	if found := packageUUIDsByNameGQL(gql, name); len(found) > 0 {
		return found, nil
	}
	return nil, fmt.Errorf("package not found: %s", name)
}

// packageUUIDsByNameGQL is packageUUIDsByName over GraphQL package rows.
func packageUUIDsByNameGQL(pkgs []Package, name string) []string {
	var uuids []string
	for _, p := range pkgs {
		if strings.EqualFold(p.Name, name) && p.UUID != "" {
			uuids = append(uuids, p.UUID)
		}
	}
	return dedupeStrings(uuids)
}

// resolveSearchPackages turns --package values into the UUID list the search
// API expects. UUIDs pass through; names are looked up via the package listing on
// server (a host, not a URL — the lookup is unavailable against a local
// http:// search service, where UUIDs must be given).
func resolveSearchPackages(server string, values []string, localOnly bool) ([]string, error) {
	var uuids []string
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if isUUID(v) {
			uuids = append(uuids, strings.ToLower(v))
			continue
		}
		if localOnly {
			return nil, fmt.Errorf("package %q cannot be resolved by name against a local http:// server; pass its UUID", v)
		}
		found, err := lookupPackageUUIDs(server, v)
		if err != nil {
			return nil, err
		}
		uuids = append(uuids, found...)
	}
	return dedupeStrings(uuids), nil
}

// --- output ---

// searchCodeResult / searchSymbolResult / searchDocsResult mirror the result
// objects of the three endpoints, for the human-readable tables. The JSON
// output path forwards the server's results untouched.
type searchCodeResult struct {
	File        string `json:"file"`
	Line        int    `json:"line"`
	Text        string `json:"text"`
	Package     string `json:"package"`
	Registry    string `json:"registry"`
	PackageName string `json:"packagename"`
}

type searchSymbolResult struct {
	File        string `json:"file"`
	Line        int    `json:"line"`
	Text        string `json:"text"`
	Package     string `json:"package"`
	Registry    string `json:"registry"`
	PackageName string `json:"packagename"`
	Usage       string `json:"usage"`
	Type        string `json:"type"`
}

type searchDocsSection struct {
	Page     string `json:"page"`
	Title    string `json:"title"`
	Category string `json:"category"`
	DocName  string `json:"docname"`
}

type searchDocsResult struct {
	Package     string              `json:"package"`
	PackageName string              `json:"packagename"`
	Version     string              `json:"version"`
	Registry    string              `json:"registry"`
	Score       float64             `json:"score"`
	Sections    []searchDocsSection `json:"sections"`
}

// oneLine collapses a match text onto a single trimmed line for table output.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func fileLine(file string, line int) string {
	if line > 0 {
		return fmt.Sprintf("%s:%d", file, line)
	}
	return file
}

func printSearchCount(w io.Writer, n int) {
	fmt.Fprintf(w, "Found %d result(s):\n\n", n)
}

func renderCodeResults(w io.Writer, raw json.RawMessage) error {
	var results []searchCodeResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return fmt.Errorf("failed to parse code search results: %w", err)
	}
	if len(results) == 0 {
		fmt.Fprintln(w, "No results found")
		return nil
	}
	printSearchCount(w, len(results))
	fmt.Fprintf(w, "%-30s %-15s %-50s %s\n", "PACKAGE", "REGISTRY", "FILE:LINE", "TEXT")
	fmt.Fprintf(w, "%-30s %-15s %-50s %s\n", strings.Repeat("-", 30), strings.Repeat("-", 15), strings.Repeat("-", 50), strings.Repeat("-", 40))
	for _, r := range results {
		fmt.Fprintf(w, "%-30s %-15s %-50s %s\n", r.PackageName, r.Registry, fileLine(r.File, r.Line), oneLine(r.Text))
	}
	return nil
}

func renderSymbolResults(w io.Writer, raw json.RawMessage) error {
	var results []searchSymbolResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return fmt.Errorf("failed to parse symbol search results: %w", err)
	}
	if len(results) == 0 {
		fmt.Fprintln(w, "No results found")
		return nil
	}
	printSearchCount(w, len(results))
	fmt.Fprintf(w, "%-30s %-15s %-8s %-6s %-50s %s\n", "PACKAGE", "REGISTRY", "TYPE", "USAGE", "FILE:LINE", "TEXT")
	fmt.Fprintf(w, "%-30s %-15s %-8s %-6s %-50s %s\n", strings.Repeat("-", 30), strings.Repeat("-", 15), strings.Repeat("-", 8), strings.Repeat("-", 6), strings.Repeat("-", 50), strings.Repeat("-", 40))
	for _, r := range results {
		fmt.Fprintf(w, "%-30s %-15s %-8s %-6s %-50s %s\n", r.PackageName, r.Registry, r.Type, r.Usage, fileLine(r.File, r.Line), oneLine(r.Text))
	}
	return nil
}

func renderDocsResults(w io.Writer, raw json.RawMessage) error {
	var results []searchDocsResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return fmt.Errorf("failed to parse docs search results: %w", err)
	}
	if len(results) == 0 {
		fmt.Fprintln(w, "No results found")
		return nil
	}
	printSearchCount(w, len(results))
	fmt.Fprintf(w, "%-30s %-12s %-15s %-8s %s\n", "PACKAGE", "VERSION", "REGISTRY", "SCORE", "SECTION")
	fmt.Fprintf(w, "%-30s %-12s %-15s %-8s %s\n", strings.Repeat("-", 30), strings.Repeat("-", 12), strings.Repeat("-", 15), strings.Repeat("-", 8), strings.Repeat("-", 40))
	for _, r := range results {
		section := ""
		if len(r.Sections) > 0 {
			section = oneLine(r.Sections[0].Title)
			if len(r.Sections) > 1 {
				section += fmt.Sprintf(" (+%d more)", len(r.Sections)-1)
			}
		}
		fmt.Fprintf(w, "%-30s %-12s %-15s %-8.3f %s\n", r.PackageName, r.Version, r.Registry, r.Score, section)
	}
	return nil
}

// writeJSONResults writes the machine-readable document with keys in order:
// `results`, `truncated`, and `unavailable` when non-empty. It is 2-space
// indented, with a trailing newline; the results array is the server's,
// re-indented but otherwise untouched.
func writeJSONResults(w io.Writer, resp searchResponse) error {
	if len(resp.Results) == 0 || string(resp.Results) == "null" {
		resp.Results = json.RawMessage("[]")
	}
	out, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode results: %w", err)
	}
	_, err = w.Write(append(out, '\n'))
	return err
}

// runSearch executes one search and writes the output: with asJSON only the
// JSON document goes to stdout; otherwise the table goes to stdout and any
// truncation or unavailable-registry notes go to stderr.
func runSearch(baseURL string, kind searchKind, body any, asJSON bool, render func(io.Writer, json.RawMessage) error) error {
	resp, err := postSearch(baseURL, kind, body)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONResults(os.Stdout, resp)
	}
	if err := render(os.Stdout, resp.Results); err != nil {
		return err
	}
	writeSearchNotes(os.Stderr, resp)
	return nil
}

func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
}

func unavailableNote(names []string) string {
	service := "the service they are searched through could not be reached"
	if len(names) == 1 {
		service = "the service it is searched through could not be reached"
	}
	return fmt.Sprintf("note: results from %s are missing: %s; try again later", joinNames(names), service)
}

func writeSearchNotes(w io.Writer, resp searchResponse) {
	if resp.Truncated {
		fmt.Fprintln(w, "note: results truncated (search stopped early)")
	}
	if len(resp.Unavailable) > 0 {
		fmt.Fprintln(w, unavailableNote(resp.Unavailable))
	}
}
