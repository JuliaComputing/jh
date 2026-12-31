package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// gitServer is an https server that records the Authorization headers it is
// sent and refuses every request, which is enough to see what git sends.
func gitServer(t *testing.T) (host string, sent func() string) {
	t.Helper()
	var mu sync.Mutex
	var auth []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://"), func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(auth) == 0 {
			t.Error("git sent no request")
		}
		return strings.Join(auth, "|")
	}
}

// push, fetch and pull send the token to the JuliaHub server only, not to
// whatever other host the checkout's remote is on.
func TestGitCommandsSendTokenOnlyToTheServer(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for name, run := range map[string]func(string, []string) error{
		"push": pushProject, "fetch": fetchProject, "pull": pullProject,
	} {
		t.Run(name, func(t *testing.T) {
			clearTokenEnv(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_SSL_NO_VERIFY", "1")
			t.Setenv("GIT_TERMINAL_PROMPT", "0")
			t.Chdir(t.TempDir())

			hub, sentToHub := gitServer(t)
			other, sentToOther := gitServer(t)
			jwt := makeJWT(t, JWTClaims{ExpiresAt: time.Now().Add(time.Hour).Unix()})
			if err := createJuliaAuthFile(hub, &StoredToken{AccessToken: jwt, IDToken: jwt}); err != nil {
				t.Fatal(err)
			}
			if err := writeConfigFile(hub); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{
				{"init", "-q", "-b", "main"},
				{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "c"},
			} {
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}

			// The servers refuse, so the commands fail: only the headers matter.
			_ = run(hub, []string{"https://" + hub + "/git/projects/p", "main"})
			_ = run(hub, []string{"https://" + other + "/owner/repo", "main"})
			if got := sentToHub(); !strings.Contains(got, "Bearer "+jwt) {
				t.Errorf("sent to the JuliaHub server: %q; want the token", got)
			}
			if got := sentToOther(); strings.Contains(got, jwt) {
				t.Errorf("the token was sent to another host")
			}
		})
	}
}
