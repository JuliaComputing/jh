package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func getJuliaDepotPath() (string, error) {
	var depotPath string
	if juliaDepot := os.Getenv("JULIA_DEPOT_PATH"); juliaDepot != "" {
		// Use first path from JULIA_DEPOT_PATH (paths are separated by : on Unix, ; on Windows)
		depotPaths := filepath.SplitList(juliaDepot)
		if len(depotPaths) > 0 {
			depotPath = depotPaths[0]
		}
		// Julia expands a leading ~ in each entry (expanduser).
		if depotPath == "~" || strings.HasPrefix(depotPath, "~"+string(filepath.Separator)) {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("failed to get user home directory: %w", err)
			}
			depotPath = filepath.Join(homeDir, depotPath[1:])
		}
	}

	// Fall back to ~/.julia if JULIA_DEPOT_PATH is not set
	if depotPath == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("failed to get user home directory: %w", err)
		}
		depotPath = filepath.Join(homeDir, ".julia")
	}

	return depotPath, nil
}

func createJuliaAuthFile(server string, token *StoredToken) error {
	return writeJuliaAuthFile(server, token, true)
}

// createJuliaAuthFileIfMissing writes token as server's auth.toml unless one
// exists at the moment of writing (so one written meanwhile is not replaced).
func createJuliaAuthFileIfMissing(server string, token *StoredToken) error {
	return writeJuliaAuthFile(server, token, false)
}

func writeJuliaAuthFile(server string, token *StoredToken, replace bool) error {
	authFilePath, err := juliaAuthFilePath(server)
	if err != nil {
		return err
	}
	return writeAuthFileAt(authFilePath, server, token, replace)
}

// prepareAuthDir creates a server's auth.toml directory, or makes it 0700:
// Pkg rewrites auth.toml with default-umask permissions when it refreshes, so
// the directory keeps the refresh token private.
func prepareAuthDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("failed to create %s: %w", dir, err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0700 {
		if err := chmodFile(dir, 0700); err != nil {
			return fmt.Errorf("failed to restrict %s to 0700: %w", dir, err)
		}
	}
	return nil
}

// linkFile and chmodFile are os.Link and os.Chmod, replaceable in tests.
var (
	linkFile  = os.Link
	chmodFile = os.Chmod
)

// authFileContent is the auth.toml Pkg reads for token.
func authFileContent(server string, token *StoredToken) (string, error) {
	claims, err := decodeJWT(token.IDToken)
	if err != nil {
		return "", fmt.Errorf("failed to decode JWT token: %w", err)
	}

	refreshURL := token.RefreshURL
	if refreshURL == "" {
		refreshURL = deviceRenewURL(server)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "expires_at = %d\n", claims.ExpiresAt)
	fmt.Fprintf(&b, "id_token = %s\n", tomlString(token.IDToken))
	fmt.Fprintf(&b, "access_token = %s\n", tomlString(token.AccessToken))
	// Pkg refreshes whenever refresh_token and refresh_url are both present
	// and the login has expired: without a refresh token it would send an
	// empty bearer to the renew endpoint.
	if token.RefreshToken != "" {
		fmt.Fprintf(&b, "refresh_token = %s\n", tomlString(token.RefreshToken))
		fmt.Fprintf(&b, "refresh_url = %s\n", tomlString(refreshURL))
	}
	// Pkg takes the earlier of expires_at and the file's mtime + expires_in:
	// an expires_in of 0 (unknown) would make the login expire when written.
	if token.ExpiresIn > 0 {
		fmt.Fprintf(&b, "expires_in = %d\n", token.ExpiresIn)
	}
	fmt.Fprintf(&b, "user_email = %s\n", tomlString(token.Email))
	fmt.Fprintf(&b, "expires = %d\n", claims.ExpiresAt)
	fmt.Fprintf(&b, "user_name = %s\n", tomlString(claims.PreferredUsername))
	fmt.Fprintf(&b, "name = %s\n", tomlString(token.Name))
	return b.String(), nil
}

// replaceAuthFileIf writes token to the auth.toml at path only if the file
// still holds old right before the rename; it reports whether it wrote.
func replaceAuthFileIf(path, server string, token *StoredToken, old string) (bool, error) {
	if err := prepareAuthDir(filepath.Dir(path)); err != nil {
		return false, err
	}
	content, err := authFileContent(server, token)
	if err != nil {
		return false, err
	}
	return replaceFileIf(path, content, &old)
}

func writeAuthFileAt(authFilePath, server string, token *StoredToken, replace bool) error {
	serverDir := filepath.Dir(authFilePath)
	if err := prepareAuthDir(serverDir); err != nil {
		return err
	}
	content, err := authFileContent(server, token)
	if err != nil {
		return err
	}

	// Use atomic write: write to temp file, then rename
	tempFile, err := os.CreateTemp(serverDir, ".auth.toml.tmp.*")
	if err != nil {
		return fmt.Errorf("failed to create temporary auth file: %w", err)
	}
	tempPath := tempFile.Name()

	// Clean up temp file on error
	defer func() {
		if tempFile != nil {
			tempFile.Close()
			os.Remove(tempPath)
		}
	}()

	// Write content to temp file
	if _, err := tempFile.WriteString(content); err != nil {
		return fmt.Errorf("failed to write auth.toml content: %w", err)
	}

	// Sync to ensure data is written to disk
	if err := tempFile.Sync(); err != nil {
		return fmt.Errorf("failed to sync auth.toml file: %w", err)
	}

	// Close temp file before rename
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary auth file: %w", err)
	}
	tempFile = nil // Prevent defer cleanup

	if !replace {
		// Link fails if the file exists; without hard links, O_EXCL does.
		defer os.Remove(tempPath)
		err := linkFile(tempPath, authFilePath)
		if err == nil || os.IsExist(err) {
			return nil
		}
		f, err := os.OpenFile(authFilePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if os.IsExist(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to create auth.toml file: %w", err)
		}
		_, err = f.WriteString(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(authFilePath) // never leave a partial login behind
			return fmt.Errorf("failed to write auth.toml file: %w", err)
		}
		return nil
	}

	// Atomically rename temp file to final location
	if err := os.Rename(tempPath, authFilePath); err != nil {
		return fmt.Errorf("failed to rename auth.toml file: %w", err)
	}

	return nil
}

// setupJuliaCredentials makes sure Julia has a valid login in the configured
// server's auth.toml. A stored login already lives there (and is refreshed in
// place). A token from the environment is never written anywhere: it is only
// for jh itself.
func setupJuliaCredentials() error {
	// Read server configuration
	server, err := readConfigFile()
	if err != nil {
		return fmt.Errorf("failed to read configuration: %w", err)
	}
	if _, source, _ := tokenFromEnv(); source != "" {
		path, err := juliaAuthFilePath(server)
		if err != nil {
			path = "<depot>/servers/" + server + "/auth.toml"
		}
		fmt.Fprintf(os.Stderr, "Warning: the token from %s is not passed to Julia; Julia uses the stored login in %s if there is one.\n", source, path)
		return nil
	}

	// Get valid token
	token, err := ensureActiveToken()
	if err != nil {
		return fmt.Errorf("authentication required: %w", err)
	}

	if token.legacy {
		// Not moved to auth.toml (see readStoredTokenFile): give Julia a copy,
		// as older jh versions did.
		if err := createJuliaAuthFile(server, token); err != nil {
			return fmt.Errorf("failed to create Julia auth file: %w", err)
		}
		return nil
	}
	// Rewriting the stored login could undo a refresh Pkg made meanwhile.
	return nil
}

func runJulia(args []string) error {
	// Setup Julia credentials
	if err := setupJuliaCredentials(); err != nil {
		return err
	}

	// Read server for environment setup
	server, err := readConfigFile()
	if err != nil {
		return fmt.Errorf("failed to read configuration: %w", err)
	}

	// Check if Julia is available
	if _, err := exec.LookPath("julia"); err != nil {
		return fmt.Errorf("Julia not found in PATH. Please install Julia first using 'jh julia install'")
	}

	// Set up environment variables
	env := os.Environ()
	env = append(env, fmt.Sprintf("JULIA_PKG_SERVER=https://%s", server))
	env = append(env, "JULIA_PKG_USE_CLI_GIT=true")

	// Prepare Julia command with user-provided arguments
	// Do not automatically add --project=. - let user control this
	cmd := exec.Command("julia", args...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Execute Julia
	return cmd.Run()
}
