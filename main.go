package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Version information (set during build)
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func getConfigFilePath() string {
	homeDir, _ := os.UserHomeDir()
	return filepath.Join(homeDir, ".juliahub")
}

// readConfigFile returns the server jh talks to by default: the server of a
// token set in the environment (see envtoken.go), else the one stored in
// ~/.juliahub, else juliahub.com.
func readConfigFile() (string, error) {
	if t, ok, err := storedTokenFromEnv(); ok {
		if err != nil {
			return "", err
		}
		return t.Server, nil
	}
	return readConfigFileServer()
}

// readConfigFileServer returns the server stored in ~/.juliahub, or
// juliahub.com.
func readConfigFileServer() (string, error) {
	configPath := getConfigFilePath()
	file, err := os.Open(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "juliahub.com", nil // default server
		}
		return "", err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "server=") {
			return strings.TrimPrefix(line, "server="), nil
		}
	}
	return "juliahub.com", nil // default if no server line found
}

// writeConfigFile atomically replaces ~/.juliahub, so a concurrent reader
// never sees it without a server.
func writeConfigFile(server string) error {
	return writeFileAtomic(getConfigFilePath(), "server="+server+"\n")
}

// writeFileAtomic replaces path with content (0600) via a temporary file.
func writeFileAtomic(path, content string) error {
	_, err := replaceFileIf(path, content, nil)
	return err
}

// replaceFileIf is writeFileAtomic, done only if path still holds *old right
// before the rename (when old is not nil). It reports whether it wrote.
func replaceFileIf(path, content string, old *string) (bool, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp.*")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if old != nil {
		if cur, err := os.ReadFile(path); err != nil || string(cur) != *old {
			return false, nil
		}
	}
	return true, os.Rename(f.Name(), path)
}

func writeTokenToConfig(server string, token TokenResponse) error {
	if err := keepLegacyLogin(server); err != nil {
		// The new login matters more than an older jh's login for another
		// server, which is lost when ~/.juliahub is rewritten below.
		fmt.Fprintf(os.Stderr, "Warning: %v; log in to that server again when you next need it.\n", err)
	}
	path, err := juliaAuthFilePath(server)
	if err != nil {
		return err
	}
	if err := writeAuthFileAt(path, server, storedFromTokenResponse(server, token), true); err != nil {
		return fmt.Errorf("could not save the login to %s: %w", path, err)
	}
	if !usesDefaultDepot() {
		fmt.Fprintf(os.Stderr, "Warning: JULIA_DEPOT_PATH is set, so the login is stored in %s, not ~/.julia; jh and Julia only find it while JULIA_DEPOT_PATH starts with that depot.\n", path)
	}
	return writeConfigFile(server)
}

func getServerFromFlagOrConfig(cmd *cobra.Command) (string, error) {
	server, err := rawServerFromFlagOrConfig(cmd)
	if err != nil {
		return "", err
	}
	return normalizeServer(server), nil
}

// rawServerFromFlagOrConfig returns the --server value as given, or the
// configured server when the flag was not used, without normalization. The
// search commands use it so an explicit http(s):// URL survives (see
// searchBaseURL); everything else goes through getServerFromFlagOrConfig.
func rawServerFromFlagOrConfig(cmd *cobra.Command) (string, error) {
	server, _ := cmd.Flags().GetString("server")
	if cmd.Flags().Changed("server") {
		return server, nil
	}
	// Read from config file if no -s flag was provided
	return readConfigFile()
}

func normalizeServer(server string) string {
	if server == "juliahub" {
		return "juliahub.com"
	}
	if strings.HasSuffix(server, ".com") || strings.HasSuffix(server, ".dev") {
		return server
	}
	return server + ".juliahub.com"
}

var rootCmd = &cobra.Command{
	Use:     "jh",
	Short:   "JuliaHub CLI",
	Version: version,
	Long: `A command line interface for interacting with JuliaHub.

JuliaHub is a platform for Julia computing that provides dataset management,
job execution, project management, Git integration, and package hosting capabilities.

Available command categories:
  auth      - Authentication and token management
  dataset   - Dataset operations (list, download, upload, status)
  package   - Package search and exploration
  registry  - Registry management (list registries)
  project   - Project management (list, filter by user)
  user      - User information and profile
  admin     - Administrative commands (user management, token management)
  clone     - Clone projects with automatic authentication
  push      - Push changes with authentication
  fetch     - Fetch updates with authentication
  pull      - Pull changes with authentication
  julia     - Julia installation and management
  run       - Run Julia with JuliaHub configuration
  vuln      - Scan a package for known vulnerabilities

Use 'jh <command> --help' for more information about a specific command.`,
}

var authCmd = &cobra.Command{
	Use:   "auth",
	Short: "Authentication commands",
	Long: `Manage authentication with JuliaHub.

Authentication uses OAuth2 device flow to securely authenticate with JuliaHub.
The login for a server is stored where Julia's Pkg keeps it,
<depot>/servers/<server>/auth.toml (the depot is the first entry of
JULIA_DEPOT_PATH, else ~/.julia), and refreshed automatically when needed.
~/.juliahub records which server jh uses.

NON-INTERACTIVE USE (CI)

For CI jobs and other unattended use, give jh a long-term token, created by a
JuliaHub administrator under Admin → Token (downloaded as token.toml). The
token acts as the JuliaHub user whose email it was created for. Either:

  JULIAHUB_TOKEN        the token: the id_token value from token.toml, or the
                        whole token.toml content
  JULIAHUB_TOKEN_FILE   path to token.toml (or to a file holding the token),
                        e.g. a CI "file" variable

and optionally the server it is for (by default, the token's issuer, else
JULIA_PKG_SERVER):

  JULIAHUB_SERVER       e.g. juliahub.example.com (JULIAHUB_HOST also works)

A token in the environment takes precedence over the stored login, which is
then not read and never replaced. It is only used by jh itself: it is never
written anywhere, so 'jh run' does not pass it to Julia (Julia uses the stored
login in auth.toml, if there is one). Alternatively, store a long-term
token as the login with 'jh auth login --with-token'. Long-term tokens are not
refreshed: when one expires, jh reports it and a new one is needed.`,
}

var authLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Login to JuliaHub",
	Long: `Authenticate with JuliaHub using OAuth2 device flow.

This command will:
1. Request a device code from the authentication server
2. Display a verification URL for you to visit
3. Wait for you to authorize the device in your browser
4. Store the authentication tokens locally`,
	Example: "  jh auth login\n  jh auth login -s custom-server.com\n  jh auth login --with-token < token.toml",
	Run: func(cmd *cobra.Command, args []string) {
		server, _ := cmd.Flags().GetString("server")
		serverFlagUsed := cmd.Flags().Changed("server")

		if withToken, _ := cmd.Flags().GetBool("with-token"); withToken {
			if !serverFlagUsed {
				server = ""
			}
			if err := loginWithToken(os.Stdin, server); err != nil {
				fmt.Fprintf(os.Stderr, "Login failed: %v\n", err)
				os.Exit(1)
			}
			return
		}
		if _, source, _ := tokenFromEnv(); source != "" {
			fmt.Fprintf(os.Stderr, "Note: a token is set in %s; it takes precedence over this login until it is unset.\n", source)
		}

		if !serverFlagUsed {
			// Read from config file if no -s flag was provided
			configServer, err := readConfigFile()
			if err != nil {
				fmt.Printf("Failed to read config: %v\n", err)
				os.Exit(1)
			}
			server = configServer
		}

		server = normalizeServer(server)
		fmt.Printf("Logging in to %s...\n", server)

		token, err := deviceFlow(server)
		if err != nil {
			fmt.Printf("Login failed: %v\n", err)
			os.Exit(1)
		}

		// Save token and server to config file
		if err := writeTokenToConfig(server, *token); err != nil {
			fmt.Fprintf(os.Stderr, "Login failed: %v\n", err)
			os.Exit(1)
		}

		fmt.Println("Successfully authenticated!")
	},
}

var authRefreshCmd = &cobra.Command{
	Use:   "refresh",
	Short: "Refresh authentication token",
	Long: `Refresh the stored authentication token using the refresh token.

This command manually refreshes your authentication token. Tokens are
automatically refreshed when needed, but you can use this command to
refresh them proactively.

By default the login for the configured server is refreshed; with --server,
the login for that server (from its auth.toml), without changing the
configured server.`,
	Example: "  jh auth refresh\n  jh auth refresh -s custom-server.com",
	Run: func(cmd *cobra.Command, args []string) {
		server, _ := cmd.Flags().GetString("server")
		storedToken, err := tokenToRefresh(server, cmd.Flags().Changed("server"))
		if err != nil {
			fmt.Printf("Cannot refresh: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Refreshing token for server: %s\n", storedToken.Server)

		if err := checkLoginSavable(storedToken); err != nil {
			fmt.Printf("Cannot refresh: %v\n", err)
			os.Exit(1)
		}
		refreshedToken, err := refreshToken(storedToken)
		if err != nil {
			fmt.Printf("Failed to refresh token: %v\n", err)
			os.Exit(1)
		}
		refreshedToken.keepOrigin(storedToken)
		if err := saveLogin(refreshedToken); err != nil {
			fmt.Printf("Failed to save refreshed token: %v\n", err)
			os.Exit(1)
		}

		fmt.Println("Token refreshed successfully!")
	},
}

// tokenToRefresh returns the login 'jh auth refresh' refreshes: with
// serverSet (the --server flag was given), the one for server, else the one
// for the configured server.
func tokenToRefresh(server string, serverSet bool) (*StoredToken, error) {
	if t, ok, err := storedTokenFromEnv(); ok {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("the token from %s is a long-term token and cannot be refreshed", t.Source)
	}
	var stored *StoredToken
	var err error
	if serverSet {
		if strings.TrimSpace(server) == "" {
			return nil, errors.New("--server is empty")
		}
		server = normalizeServer(server)
		if configured, cerr := readConfigFile(); cerr == nil && strings.EqualFold(configured, server) {
			// Reads the login as it was saved (and migrates one from an older jh).
			stored, err = readStoredTokenFile()
		} else {
			stored, err = readServerToken(server)
		}
	} else {
		stored, err = readStoredTokenFile()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read stored token: %w", err)
	}
	if stored.RefreshToken == "" {
		return nil, errNotRefreshable
	}
	return stored, nil
}

var authStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show authentication status",
	Long: `Display information about the current authentication token.

Shows details including:
- Server configuration
- Token validity status
- User information
- Token expiration times
- Available refresh capabilities`,
	Example: "  jh auth status",
	Run: func(cmd *cobra.Command, args []string) {
		// Read the current stored token
		storedToken, err := readStoredToken()
		if err != nil {
			fmt.Printf("Failed to read stored token: %v\n", err)
			fmt.Println("You may need to run 'jh auth login' first")
			os.Exit(1)
		}

		// Display formatted token information
		fmt.Print(formatTokenInfo(storedToken))
	},
}

var authEnvCmd = &cobra.Command{
	Use:   "env",
	Short: "Print environment variables for authentication",
	Long: `Print environment variables for authentication in shell format.

This command ensures you have a valid authentication token and outputs
environment variables that can be used by other tools or scripts.`,
	Example: "  jh auth env\n  eval $(jh auth env)",
	Run: func(cmd *cobra.Command, args []string) {
		if err := authEnvCommand(); err != nil {
			fmt.Printf("Failed to get authentication environment: %v\n", err)
			os.Exit(1)
		}
	},
}

var jobCmd = &cobra.Command{
	Use:   "job",
	Short: "Job management commands",
	Long: `Run Julia code as jobs on JuliaHub and manage them.

"jh job submit" runs a script (or -e code) on a JuliaHub node, with the
Project.toml and Manifest.toml of your environment. Follow it with
"jh job status", "jh job logs" and "jh job wait", stop it with "jh job kill",
and fetch the files it produced with "jh job result". "jh job nodes" lists the
machines jobs can run on, and "jh job usage" your compute usage against your
limits.`,
}

var jobSubmitCmd = &cobra.Command{
	Use:     "submit [script.jl | -]",
	Aliases: []string{"start"},
	Short:   "Run Julia code or a shell command as a job",
	Long: `Submit a batch job to run on JuliaHub.

The job runs a Julia script, stdin when the script is "-", the -e
expression, or with --command a shell command (run with sh -c).

Without --bundle only that code is sent, with the Julia environment of
--project (a directory or its Project.toml): by default, the script's
directory (the current directory for -e and stdin) when it holds a
Project.toml. Its manifest and Artifacts.toml are sent with it; without a
manifest the job resolves the dependencies itself. Of several manifests, the
one the job's Julia uses is sent: Manifest-v1.X.toml for an --image of Julia
1.X, else Manifest.toml (JuliaManifest*.toml likewise). --no-project sends
no environment.

--bundle DIR uploads the whole directory (up to 2 GiB; .git is left out) and
runs the job inside it, in the environment of DIR's Project.toml and
manifest (an empty environment when DIR has no project file; without a
manifest the job resolves the dependencies itself). A script inside DIR is
run from there, so it can include and read the files next to it.

--results PATH (relative to the job's working directory: the bundle, with
--bundle) is uploaded as the job's result file when the job ends, even if it
fails; a directory is packed into NAME.tar.gz first (output/ becomes
output.tar.gz). Download it with "jh job result download". Code in the job
can also save files itself: current JuliaHub uploads whatever is in
$JULIAHUB_RESULTS_UPLOAD_DIR, older versions the path in ENV["RESULTS_FILE"].

Without --node the job runs on the smallest CPU-only node, or the smallest
with at least --cpu vCPUs and --memory GB ("jh job nodes" lists them); with
a GPU --image, on the GPU node with the fewest GPUs that fits.
--image picks the image, such as another Julia version: NAME, NAME:TAG or a
description such as "Julia 1.10" ("jh job images" lists them).
--time-limit takes whole hours ("4", "4h") or "unlimited"; the server's
default is 2 hours. --env KEY=VALUE sets an environment variable in the job
(a bare KEY copies the local value).

--nodes, --procs-per-node, --elastic and --min-workers run a distributed job:
the code runs on the main process, with Distributed.jl workers on the nodes.

--port N exposes an HTTP server the job runs (a web app or an API) at its
own https:// address, printed when the job is accepted ("jh job status"
shows it as Link). The server must listen on 0.0.0.0 at that port, which
must be in 1025-9008, 9010-23399 or 23500-32767. Such a job is submitted under the interactive product that goes
with --product (standard-interactive for standard-batch) and runs until its
code exits, its time limit or "jh job kill". --access says who can reach it:
me (the default: only you, logged in), users (anyone logged in to this
JuliaHub), password (anyone with the password in $JULIAHUB_JOB_PASSWORD,
8 to 32 characters) or public (anyone). --dns-prefix NAME serves it at a
fixed NAME.<apps domain> instead of a random one.

--mpi with --nodes=N runs a multi-node MPI job instead: the code runs on the
main node once all N-1 worker nodes are up, and launches the ranks itself,
e.g. with MPI.jl's mpiexec. The job's environment already holds the hostfile
and launcher settings, so mpiexec -n N spans the nodes with no extra flags,
for MPICH (MPI.jl's default), Intel MPI and Open MPI alike. Needs a JuliaHub
version with MPI support.

The job name (e.g. jr-abc123xyz) is printed when the job is accepted. --wait
waits for the job to finish and prints its status; --follow prints its log
until it finishes. Either way the command exits 1 if the job does not
complete, and Ctrl+C stops waiting without stopping the job. --json prints
{"job_name": ...} (with "url" for --port), or with --wait the finished
job's document (as "jh job status --json").`,
	Example: `  jh job submit script.jl
  jh job submit --project=. --cpu=8 --memory=32 --time-limit=4h train.jl
  jh job submit --image="Julia 1.10" script.jl
  jh job submit -e 'using LinearAlgebra; println(norm(rand(1000)))' --follow
  jh job submit --bundle=run1 --command='./run.sh' --results=output --wait
  cat script.jl | jh job submit - --env N=100 --wait
  jh job submit --nodes=4 --procs-per-node=8 distributed.jl
  jh job submit --bundle=app --port=8000 --time-limit=unlimited app.jl
  jh job submit --nodes=4 --mpi --bundle=. mpi_main.jl
  JULIAHUB_JOB_PASSWORD=... jh job submit --port=8000 --access=password --dns-prefix=mydemo app.jl`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		opts := jobSubmitOptionsFromFlags(cmd.Flags(), args)
		exitOnJobError("Failed to submit job", runJobSubmit(server, opts))
	},
}

// jobSubmitOptionsFromFlags reads "jh job submit"'s flags and arguments.
// Scripts drive jh with these flags, so keep them stable.
func jobSubmitOptionsFromFlags(f *pflag.FlagSet, args []string) jobSubmitOptions {
	var opts jobSubmitOptions
	if len(args) == 1 {
		opts.Script = args[0]
	}
	opts.Expr, _ = f.GetString("eval")
	opts.Command, _ = f.GetString("command")
	opts.Bundle, _ = f.GetString("bundle")
	opts.Results, _ = f.GetString("results")
	opts.CPU, _ = f.GetInt("cpu")
	opts.Memory, _ = f.GetInt("memory")
	opts.Project, _ = f.GetString("project")
	opts.NoProject, _ = f.GetBool("no-project")
	opts.Product, _ = f.GetString("product")
	opts.Node, _ = f.GetString("node")
	opts.NodeCount, _ = f.GetInt("nodes")
	opts.ProcsPerNode, _ = f.GetInt("procs-per-node")
	opts.Elastic, _ = f.GetBool("elastic")
	opts.MPI, _ = f.GetBool("mpi")
	opts.MinWorkers, _ = f.GetInt("min-workers")
	opts.MinWorkersSet = f.Changed("min-workers")
	opts.Image, _ = f.GetString("image")
	opts.Port, _ = f.GetInt("port")
	opts.Access, _ = f.GetString("access")
	opts.DNSPrefix, _ = f.GetString("dns-prefix")
	opts.Alias, _ = f.GetString("name")
	opts.Env, _ = f.GetStringArray("env")
	opts.TimeLimit, _ = f.GetString("time-limit")
	opts.Wait, _ = f.GetBool("wait")
	opts.Follow, _ = f.GetBool("follow")
	opts.JSON, _ = f.GetBool("json")
	opts.Timestamps, _ = f.GetBool("timestamps")
	return opts
}

// exitOnJobError exits 1 after printing err, if any. A job that ran but did
// not complete is reported as it is, without the prefix.
func exitOnJobError(prefix string, err error) {
	if err == nil {
		return
	}
	var notCompleted *errJobNotCompleted
	if errors.As(err, &notCompleted) {
		fmt.Fprintf(os.Stderr, "%s\n", err)
	} else {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
	}
	os.Exit(1)
}

var jobListCmd = &cobra.Command{
	Use:   "list",
	Short: "List your recent jobs",
	Long: `List your most recent jobs, newest first, with their status, submission
time and run time. Jobs still being set up (SubmitInitialized) and jobs that
failed to submit are not listed.

For administrators the listing covers every user's jobs, with a USER column.`,
	Example: `  jh job list
  jh job list --limit 100
  jh job list --json | jq -r '.jobs[] | select(.status == "Running") | .jobname'`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		limit, _ := cmd.Flags().GetInt("limit")
		asJSON, _ := cmd.Flags().GetBool("json")
		exitOnJobError("Failed to list jobs", listJobs(server, limit, asJSON))
	},
}

var jobStatusCmd = &cobra.Command{
	Use:     "status <job-name>",
	Aliases: []string{"show"},
	Short:   "Show a job's status and details",
	Long: `Show a job's status, resources, timing, cost and event history.

--json prints the server's job document unchanged.`,
	Example: `  jh job status jr-abc123xyz
  jh job status --json jr-abc123xyz | jq -r .status`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		exitOnJobError("Failed to get job status", showJobStatus(server, args[0], asJSON))
	},
}

var jobWaitCmd = &cobra.Command{
	Use:   "wait <job-name>",
	Short: "Wait for a job to finish",
	Long: `Wait for a job to finish, reporting status changes on stderr, then print
its details. Exits 1 unless the job completed. Ctrl+C stops waiting without
stopping the job.`,
	Example: `  jh job wait jr-abc123xyz && jh job result download jr-abc123xyz`,
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		exitOnJobError("Failed to wait for job", watchJob(server, args[0], false, asJSON, false))
	},
}

var jobLogsCmd = &cobra.Command{
	Use:   "logs <job-name>",
	Short: "Print a job's log",
	Long: `Print a job's log: everything it printed, and JuliaHub's messages about it.

--tail N prints only the last N entries. --follow (-f) keeps printing new
entries until the job finishes; Ctrl+C stops following without stopping the
job. --timestamps prefixes each line with its time and log level.

A job's log is available once it starts running.`,
	Example: `  jh job logs jr-abc123xyz
  jh job logs -f jr-abc123xyz
  jh job logs --tail 50 --timestamps jr-abc123xyz`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		follow, _ := cmd.Flags().GetBool("follow")
		tail, _ := cmd.Flags().GetInt("tail")
		timestamps, _ := cmd.Flags().GetBool("timestamps")
		exitOnJobError("Failed to get job logs", showJobLogs(server, args[0], follow, tail, timestamps))
	},
}

var jobKillCmd = &cobra.Command{
	Use:     "kill <job-name>",
	Aliases: []string{"stop"},
	Short:   "Stop a running job",
	Long: `Stop a job and release its resources. The job ends with status Stopped;
files it already uploaded are kept.`,
	Example: `  jh job kill jr-abc123xyz`,
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		exitOnJobError("Failed to stop job", runJobKill(server, args[0]))
	},
}

var jobNodesCmd = &cobra.Command{
	Use:   "nodes",
	Short: "List the nodes jobs can run on",
	Long: `List the machine types jobs can run on, smallest first: vCPUs, memory in GB,
GPUs and hourly price. Pass a NODE name to "jh job submit --node".`,
	Example: `  jh job nodes
  jh job nodes --json`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		exitOnJobError("Failed to list nodes", showJobNodes(server, asJSON))
	},
}

var jobImagesCmd = &cobra.Command{
	Use:   "images",
	Short: "List the images batch jobs can run in",
	Long: `List the job images of a product (default: standard-batch). Pass an IMAGE
name to "jh job submit --image"; without one, jobs run in the base image for
their node (CPU or GPU).`,
	Example: `  jh job images
  jh job images --json`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		product, _ := cmd.Flags().GetString("product")
		asJSON, _ := cmd.Flags().GetBool("json")
		exitOnJobError("Failed to list images", showJobImages(server, product, asJSON))
	},
}

var jobUsageCmd = &cobra.Command{
	Use:   "usage",
	Short: "Show your compute usage against your limits",
	Long: `Show how many jobs you have active, and the vCPUs and GPUs allocated to
them, against the per-user limits set by your JuliaHub administrator.

A job counts from submission until it finishes; its vCPUs and GPUs are the
per-node counts times its number of nodes. JuliaHub rejects a job submission
that would take any of these above its limit, so scripts can use this to check
whether a job fits before submitting it (use --json).

Requires a JuliaHub version that reports compute usage.`,
	Example: "  jh job usage\n  jh job usage --json",
	Args:    cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		if err := showJobUsage(server, asJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get compute usage: %v\n", err)
			os.Exit(1)
		}
	},
}

var jobResultCmd = &cobra.Command{
	Use:   "result",
	Short: "List and download job result files",
	Long: `List and download the result files of a JuliaHub job.

A job produces a result file by setting the RESULTS_FILE environment variable
to a file path (in Julia, ENV["RESULTS_FILE"] = "results.tar.gz"); JuliaHub
uploads that file when the job finishes. Jobs are identified by their name,
e.g. jr-abc123xyz.`,
}

var jobResultListCmd = &cobra.Command{
	Use:   "list <job-name>",
	Short: "List a job's result files",
	Long: `List the result files of a job with their size and upload time.

Use --all to list every file attached to the job (input, source, project and
result files) with its type.`,
	Example: "  jh job result list jr-abc123xyz\n  jh job result list --all jr-abc123xyz\n  jh job result list --json jr-abc123xyz",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		all, _ := cmd.Flags().GetBool("all")
		asJSON, _ := cmd.Flags().GetBool("json")
		if err := listJobResults(server, args[0], all, asJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to list job results: %v\n", err)
			os.Exit(1)
		}
	},
}

var jobResultDownloadCmd = &cobra.Command{
	Use:   "download <job-name> [file-name]",
	Short: "Download a job's result files",
	Long: `Download result files of a job.

With a file name, downloads that file; without one, downloads every result
file of the job (skipping files whose upload is still in progress). Files are
saved in the current directory under their own names unless --output is given:
with a file name, --output is the destination path (or a directory to save
into); without one, --output is always a directory, created if needed.

Existing files are not overwritten unless --force is given. Each download is
checked against the size JuliaHub recorded and, when JuliaHub recorded a
SHA-256 hash for the file, verified against it.

Use --type to download another kind of job file (input, source, project).`,
	Example: "  jh job result download jr-abc123xyz\n  jh job result download jr-abc123xyz results.tar.gz\n  jh job result download jr-abc123xyz results.tar.gz -o previous-run.tar.gz\n  jh job result download jr-abc123xyz -o results/",
	Args:    cobra.RangeArgs(1, 2),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		fileName := ""
		if len(args) == 2 {
			fileName = args[1]
		}
		output, _ := cmd.Flags().GetString("output")
		fileType, _ := cmd.Flags().GetString("type")
		force, _ := cmd.Flags().GetBool("force")
		if err := downloadJobResults(server, args[0], fileName, output, fileType, force); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to download job results: %v\n", err)
			os.Exit(1)
		}
	},
}

var datasetCmd = &cobra.Command{
	Use:   "dataset",
	Short: "Dataset management commands",
	Long: `Manage datasets on JuliaHub.

Datasets are versioned collections of data files that can be shared
and accessed across JuliaHub. Each dataset has a unique ID and can
have multiple versions.

Supported operations:
- List available datasets
- Download datasets by ID, name, or user/name
- Upload new datasets or new versions
- Check dataset status and download information`,
}

var datasetListCmd = &cobra.Command{
	Use:   "list",
	Short: "List datasets",
	Long: `List all datasets accessible to you on JuliaHub.

Displays information including:
- Dataset ID (UUID)
- Dataset name
- Owner information
- Size and version
- Visibility and tags
- Last modification date`,
	Example: "  jh dataset list\n  jh dataset list -s custom-server.com",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		if err := listDatasets(server); err != nil {
			fmt.Printf("Failed to list datasets: %v\n", err)
			os.Exit(1)
		}
	},
}

var datasetDownloadCmd = &cobra.Command{
	Use:   "download <dataset-identifier> [version] [local-path]",
	Short: "Download a dataset",
	Long: `Download a dataset from JuliaHub.

Dataset identifier can be:
- UUID (e.g., 12345678-1234-5678-9abc-123456789abc)
- Dataset name (e.g., my-dataset)
- User/dataset format (e.g., username/my-dataset)

Version format: v1, v2, v3, etc. If not provided, downloads latest version.
Local path is optional - if not provided, uses dataset name with .tar.gz extension.`,
	Example: "  jh dataset download my-dataset\n  jh dataset download username/my-dataset v2\n  jh dataset download 12345678-1234-5678-9abc-123456789abc v1 ./local-file.tar.gz",
	Args:    cobra.RangeArgs(1, 3),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		datasetID := args[0]
		version := ""
		localPath := ""

		// Parse arguments based on count
		if len(args) >= 2 {
			// Check if second argument is a version (starts with 'v')
			if strings.HasPrefix(args[1], "v") {
				version = args[1]
				if len(args) >= 3 {
					localPath = args[2]
				}
			} else {
				// Second argument is local path
				localPath = args[1]
			}
		}

		if err := downloadDataset(server, datasetID, version, localPath); err != nil {
			fmt.Printf("Failed to download dataset: %v\n", err)
			os.Exit(1)
		}
	},
}

var datasetUploadCmd = &cobra.Command{
	Use:   "upload [dataset-identifier] <file-path>",
	Short: "Upload a dataset",
	Long: `Upload a file to create a new dataset or add a new version to an existing dataset.

Two modes of operation:
1. Create new dataset: Use --new flag with just the file path
2. Add version to existing dataset: Provide dataset identifier and file path

Dataset identifier can be:
- UUID (e.g., 12345678-1234-5678-9abc-123456789abc)
- Dataset name (e.g., my-dataset)
- User/dataset format (e.g., username/my-dataset)

The upload process uses a secure 3-step presigned URL workflow.`,
	Example: "  jh dataset upload --new ./my-data.tar.gz\n  jh dataset upload my-dataset ./new-version.tar.gz\n  jh dataset upload username/my-dataset ./update.tar.gz",
	Args:    cobra.RangeArgs(1, 2),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		isNew, _ := cmd.Flags().GetBool("new")

		var datasetID, filePath string

		if len(args) == 1 {
			// Only one argument - must be file path with --new flag
			if !isNew {
				fmt.Printf("Error: --new flag is required when no dataset UUID is provided\n")
				os.Exit(1)
			}
			filePath = args[0]
		} else {
			// Two arguments - first is dataset UUID, second is file path
			if isNew {
				fmt.Printf("Error: --new flag cannot be used with dataset UUID\n")
				os.Exit(1)
			}
			datasetID = args[0]
			filePath = args[1]
		}

		if err := uploadDataset(server, datasetID, filePath, isNew); err != nil {
			fmt.Printf("Failed to upload dataset: %v\n", err)
			os.Exit(1)
		}
	},
}

var datasetStatusCmd = &cobra.Command{
	Use:   "status <dataset-identifier> [version]",
	Short: "Show dataset status",
	Long: `Show dataset status and download information.

Dataset identifier can be:
- UUID (e.g., 12345678-1234-5678-9abc-123456789abc)
- Dataset name (e.g., my-dataset)
- User/dataset format (e.g., username/my-dataset)

Version format: v1, v2, v3, etc. If not provided, shows latest version.

Displays:
- Dataset name and version
- Download URL (presigned)
- Availability status`,
	Example: "  jh dataset status my-dataset\n  jh dataset status username/my-dataset v2\n  jh dataset status 12345678-1234-5678-9abc-123456789abc",
	Args:    cobra.RangeArgs(1, 2),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		datasetIdentifier := args[0]
		version := ""
		if len(args) > 1 {
			version = args[1]
		}

		if err := statusDataset(server, datasetIdentifier, version); err != nil {
			fmt.Printf("Failed to get dataset status: %v\n", err)
			os.Exit(1)
		}
	},
}

func registryMutateHelp(verb string) string {
	var verbLine, nameNote, updateNote string
	if verb == "add" {
		verbLine = "Add a new Julia package registry on JuliaHub."
		nameNote = "// required"
	} else {
		verbLine = "Update an existing Julia package registry on JuliaHub."
		nameNote = "// required; identifies the registry to update"
		updateNote = "\n\nThe registry is identified by the \"name\" field. All fields are replaced\nwith the provided values; omitted optional fields revert to defaults."
	}

	return verbLine + `

Reads the registry configuration from a JSON file (--file) or stdin.
The JSON is validated and forwarded to the API as-is.` + updateNote + `

Registry ` + verb + ` is polled until completion (up to 2 minutes).
Use ` + "`jh registry config <name>`" + ` to inspect the result afterward.

REGISTRY JSON SCHEMA

  {
    "name":            "<registry-name>",  ` + nameNote + `
    "license_detect":  true,
    "artifact":        { "download": true },
    "docs":            {
                         "download": true,
                         "docgen_check_installable": false,
                         "html_size_threshold_bytes": null
                       },
    "metadata":        { "download": true },
    "pkg":             { "download": true, "static_analysis_runs": [] },
    "enabled":         true,
    "display_apps":    true,
    "owner":           "<username>",  // optional; defaults to current user
    "sync_schedule":   null,          // or: see SYNC SCHEDULE below
    "download_providers": [ <provider>, ... ]  // required; one or more entries
  }

SYNC SCHEDULE

  {
    "interval_sec": 420,
    "days":         [1, 2, 3, 4, 5, 6, 7],
    "start_hour":   0,
    "end_hour":     24,
    "timezone":     "UTC"
  }

PROVIDER TYPES

  gitserver — sync from a Git repository:
  {
    "type":                   "gitserver",
    "url":                    "<repo-url>",
    "server_type":            "github|gitlab|bitbucket|bare-git",
    "github_credential_type": "pat|app",
    "user_name":              "<user>",
    "credential_key":         "<token-id>",
    "api_host":               null,
    "host":                   ""
  }

  cacheserver — sync from a JuliaHub package cache:
  {
    "type":           "cacheserver",
    "host":           "<hostname>",
    "credential_key": "<token-id>"
  }

  bundle — local bundle (sets license_detect: false automatically):
  {
    "type":           "bundle",
    "credential_key": ""
  }

  genericserver — generic server with basic auth:
  {
    "type": "genericserver",
    "auth": {
      "type":           "basic",
      "user_name":      "<user>",
      "credential_key": "<token-id>"
    }
  }`
}

var vulnCmd = &cobra.Command{
	Use:   "vuln <package-name>",
	Short: "Show known vulnerabilities for a package",
	Long: `Show known security vulnerabilities for a Julia package.

Defaults to checking the latest stable version of the package. Use --version to
check a specific version. Only advisories that affect the queried version are shown
by default; use --all to list all advisories regardless of affected status.

Use --advisory to look up a specific advisory by ID.`,
	Example: "  jh vuln MbedTLS_jll\n  jh vuln MbedTLS_jll --version 2.28.1010+0\n  jh vuln MbedTLS_jll --all\n  jh vuln MbedTLS_jll --advisory JLSEC-2025-232",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		packageName := args[0]
		version, _ := cmd.Flags().GetString("version")
		advisory, _ := cmd.Flags().GetString("advisory")
		registry, _ := cmd.Flags().GetString("registry")
		all, _ := cmd.Flags().GetBool("all")
		verbose, _ := cmd.Flags().GetBool("verbose")

		if version == "" {
			latest, err := fetchLatestVersion(server, registry, packageName)
			if err != nil {
				fmt.Printf("Failed to fetch latest version: %v\n", err)
				os.Exit(1)
			}
			version = latest
		}

		vulns, err := fetchVulnerabilities(server, packageName, version)
		if err != nil {
			fmt.Printf("Failed to fetch vulnerabilities: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Package: %s", packageName)
		if version != "" {
			fmt.Printf(" (%s)", version)
		}
		fmt.Println()
		fmt.Println()

		if advisory != "" {
			for _, v := range vulns {
				if strings.EqualFold(v.AdvisoryID, advisory) {
					printAdvisory(&v, verbose)
					return
				}
			}
			fmt.Printf("Advisory %q not found for package %s.\n", advisory, packageName)
			os.Exit(1)
		}

		var toShow []PackageVulnerability
		for _, v := range vulns {
			if all || (v.IsAffected != nil && *v.IsAffected) {
				toShow = append(toShow, v)
			}
		}

		if len(toShow) == 0 {
			if all {
				fmt.Println("No vulnerabilities found.")
			} else {
				fmt.Println("No known vulnerabilities affecting this version.")
			}
			return
		}

		suffix := "ies"
		if len(toShow) == 1 {
			suffix = "y"
		}
		fmt.Printf("Found %d vulnerabilit%s:\n\n", len(toShow), suffix)

		for i := range toShow {
			if i > 0 {
				fmt.Println()
			}
			printAdvisory(&toShow[i], verbose)
		}
	},
}

var scanCmd = &cobra.Command{
	Use:   "scan [path]",
	Short: "Scan a Julia Manifest.toml for vulnerable dependencies",
	Long: `Upload a Julia Manifest.toml (and optionally Project.toml) to JuliaHub
and run a Trivy vulnerability scan against the pinned dependencies.

If [path] is a directory, the manifest is discovered inside it. Every name
Julia recognizes is detected — Manifest.toml, JuliaManifest.toml, and
version-specific variants like Manifest-v1.11.toml — and if more than one is
present you are prompted to pick one. A sibling project file (Project.toml or
JuliaProject.toml) is included unless --no-project is set. If [path] is a file,
it is treated as the manifest. Defaults to the current directory when [path]
is omitted.

By default the command submits the scan and polls until it finishes, then
prints the results. The server-assigned run_uuid is printed up front, so
you can interrupt with Ctrl+C at any time and resume later with:

  jh scan status <run-uuid>
  jh scan results <run-uuid>

Pass --no-wait to submit the scan and return immediately. Use --csv to
fetch results as CSV instead of JSON.`,
	Example: `  jh scan
  jh scan ./my-project
  jh scan Manifest.toml --project=Project.toml
  jh scan --no-wait
  jh scan --csv --output results.csv`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		path := ""
		if len(args) == 1 {
			path = args[0]
		}
		projectOverride, _ := cmd.Flags().GetString("project")
		noProject, _ := cmd.Flags().GetBool("no-project")
		tool, _ := cmd.Flags().GetString("tool")
		noWait, _ := cmd.Flags().GetBool("no-wait")
		csv, _ := cmd.Flags().GetBool("csv")
		output, _ := cmd.Flags().GetString("output")
		pollSec, _ := cmd.Flags().GetInt("poll-interval")
		timeoutSec, _ := cmd.Flags().GetInt("timeout")

		inputs, err := resolveScanInputs(path, projectOverride, noProject)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "Uploading %s", inputs.ManifestPath)
		if inputs.ProjectPath != "" {
			fmt.Fprintf(os.Stderr, " (+ %s)", inputs.ProjectPath)
		}
		fmt.Fprintln(os.Stderr)

		runUUID, err := submitManifestScan(server, tool, inputs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}

		fmt.Fprintf(os.Stderr, "Submitted scan: %s\n", runUUID)

		if noWait {
			fmt.Println(runUUID)
			return
		}

		// Trap Ctrl+C while polling so the user can leave the scan
		// running on the server and reattach later via `jh scan status`
		// / `jh scan results`.
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
		go func() {
			<-sigChan
			fmt.Fprintf(os.Stderr, "\nLeaving scan %s running on the server.\n", runUUID)
			fmt.Fprintf(os.Stderr, "Check progress with:\n  jh scan status %s\n", runUUID)
			fmt.Fprintf(os.Stderr, "Fetch results once complete with:\n  jh scan results %s\n", runUUID)
			os.Exit(0)
		}()

		fmt.Fprintf(os.Stderr, "Polling for completion (Ctrl+C to detach)...\n")
		_, err = pollManifestScanUntilDone(
			server, runUUID,
			time.Duration(pollSec)*time.Second,
			time.Duration(timeoutSec)*time.Second,
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}

		body, err := fetchManifestScanResults(server, runUUID, csv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		if err := writeResultsOutput(body, output, csv); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	},
}

var scanStatusCmd = &cobra.Command{
	Use:   "status <run-uuid>",
	Short: "Show status of a manifest scan",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		status, err := fetchManifestScanStatus(server, args[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		printManifestScanStatus(status)
	},
}

var scanResultsCmd = &cobra.Command{
	Use:   "results <run-uuid>",
	Short: "Fetch results for a completed manifest scan",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		csv, _ := cmd.Flags().GetBool("csv")
		output, _ := cmd.Flags().GetString("output")
		body, err := fetchManifestScanResults(server, args[0], csv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		if err := writeResultsOutput(body, output, csv); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	},
}

var packageCmd = &cobra.Command{
	Use:   "package",
	Short: "Package search and registration commands",
	Long: `Search, explore and register Julia packages on JuliaHub.

Packages are Julia libraries that provide reusable functionality. JuliaHub
hosts packages from multiple registries and provides comprehensive search
capabilities including filtering by tags, registries, and more.`,
}

var packageRegisterCmd = &cobra.Command{
	Use:   "register [repo-url]",
	Short: "Register a package version in a JuliaHub registry",
	Long: `Register a new version of a package in a registry hosted on JuliaHub.

This is the command-line equivalent of the "Register Packages" page: JuliaHub
opens a pull (or merge) request against the registry for the version found on
the given branch. The command waits for the registration to finish and prints
the pull request URL; use --no-wait to submit and return immediately.

Without a repo-url, the package is the git checkout in the current directory:
its "origin" remote is the repository URL and, unless --branch is given, the
checked-out branch is registered (on a detached HEAD, as in most CI jobs, the
registrator uses the repository's default branch; pass --branch then).

The git server type is detected for github.com, gitlab.com and bitbucket.org;
otherwise the registry's own server type is used. Override it with
--git-server-type.

Requirements:
  - you need the register privilege on the registry
  - when the registry requires authorized registration (the default), your
    JuliaHub account must be connected to the package's git server (done once
    in the web UI) and have write access to the package repository

Registration status is kept per user: check it with the same account that
submitted it. See 'jh auth --help' for authenticating in CI.`,
	Example: `  jh package register --registry MyRegistry
  jh package register --registry MyRegistry https://github.com/org/MyPkg.jl --branch main
  jh package register -r MyRegistry --subdir lib/SubPkg --notes "Fixes #12"
  jh package register -r MyRegistry https://git.example.com/team/MyPkg.jl --git-server-type gitlab --no-wait`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		opts := registerOptions{Wait: true}
		opts.Registry, _ = cmd.Flags().GetString("registry")
		opts.Branch, _ = cmd.Flags().GetString("branch")
		opts.Subdir, _ = cmd.Flags().GetString("subdir")
		opts.Notes, _ = cmd.Flags().GetString("notes")
		opts.GitServerType, _ = cmd.Flags().GetString("git-server-type")
		noWait, _ := cmd.Flags().GetBool("no-wait")
		opts.Wait = !noWait
		interval, _ := cmd.Flags().GetInt("poll-interval")
		timeout, _ := cmd.Flags().GetInt("timeout")
		if interval < 1 || timeout < 1 {
			fmt.Fprintln(os.Stderr, "Error: --poll-interval and --timeout must be at least 1 second")
			os.Exit(1)
		}
		opts.PollInterval = time.Duration(interval) * time.Second
		opts.Timeout = time.Duration(timeout) * time.Second

		if len(args) == 1 {
			opts.RepoURL = normalizeRepoURL(args[0])
			if opts.RepoURL != strings.TrimSpace(args[0]) {
				fmt.Fprintf(os.Stderr, "note: registering %s (the registrator does not accept a user in the repository URL)\n", opts.RepoURL)
			}
		} else {
			repoURL, branch, err := repoFromCheckout(".")
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			opts.RepoURL = repoURL
			if !cmd.Flags().Changed("branch") {
				opts.Branch = branch
			}
		}

		if err := registerPackage(server, opts); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	},
}

var packageSearchCmd = &cobra.Command{
	Use:   "search [search-term]",
	Short: "Search for packages",
	Long: `Search for Julia packages on JuliaHub.

Displays package information including:
- Package name, owner, and UUID
- Version information
- Description and repository
- Tags and star count
- License information

Filtering options:
- Filter by registry using --registries flag (searches all registries by default)

Use --verbose flag for comprehensive output, or get a concise summary by default.`,
	Example: "  jh package search dataframes\n  jh package search --verbose plots\n  jh package search --limit 20 ml\n  jh package search --registries General optimization",
	Args:    cobra.MaximumNArgs(1),
	Run:     runPackageSearch,
}

// splitRegistryNames splits a comma-separated --registries value, dropping
// empty entries.
func splitRegistryNames(csv string) []string {
	var names []string
	for _, n := range strings.Split(csv, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	return names
}

// runPackageSearch is the shared body of `jh package search` and
// `jh search packages`: resolve the --registries filter, then search (REST
// first, GraphQL fallback), printing a table or, with --json, only the JSON
// document on stdout.
func runPackageSearch(cmd *cobra.Command, args []string) {
	server, err := getServerFromFlagOrConfig(cmd)
	if err != nil {
		fmt.Printf("Failed to get server config: %v\n", err)
		os.Exit(1)
	}

	search := ""
	if len(args) > 0 {
		search = args[0]
	}

	limit, _ := cmd.Flags().GetInt("limit")
	offset, _ := cmd.Flags().GetInt("offset")
	verbose, _ := cmd.Flags().GetBool("verbose")
	asJSON, _ := cmd.Flags().GetBool("json")
	registryNamesStr, _ := cmd.Flags().GetString("registries")

	registryIDs, registryNames, err := resolveRegistries(server, registryNamesStr)
	if errors.Is(err, errRegistryFetch) {
		// Listing registries needs a login, but the REST package listing is
		// public on JuliaHub.com-style installs: search with the names as
		// given (only the GraphQL fallback needs registry IDs).
		registryIDs, registryNames = nil, splitRegistryNames(registryNamesStr)
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	if err := searchPackages(PackageSearchParams{
		Server:        server,
		Search:        search,
		Limit:         limit,
		Offset:        offset,
		RegistryIDs:   registryIDs,
		RegistryNames: registryNames,
		Verbose:       verbose,
		JSON:          asJSON,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to search packages: %v\n", err)
		os.Exit(1)
	}
}

var packageInfoCmd = &cobra.Command{
	Use:   "info <package-name>",
	Short: "Get detailed information about a package",
	Long: `Display detailed information about a specific Julia package by exact name match.

Shows comprehensive package information including:
- Package name, UUID, and owner
- Version information and status
- Description and repository
- Tags and star count
- License information
- Documentation links

The package name must match exactly (case-insensitive).`,
	Example: "  jh package info DataFrames\n  jh package info Plots\n  jh package info --json CSV",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		packageName := args[0]
		asJSON, _ := cmd.Flags().GetBool("json")
		registryNamesStr, _ := cmd.Flags().GetString("registries")

		registryIDs, registryNames, err := resolveRegistries(server, registryNamesStr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}

		if err := getPackageInfo(server, packageName, registryIDs, registryNames, asJSON); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get package info: %v\n", err)
			os.Exit(1)
		}
	},
}

var packageDependencyCmd = &cobra.Command{
	Use:   "dependency <package-name>",
	Short: "List package dependencies",
	Long: `List dependencies for a specific Julia package.

By default, shows all direct dependencies. Use --indirect flag to include
both direct and indirect dependencies.

The command fetches dependency information from the package documentation
JSON endpoint. If a package exists in multiple registries, it uses the
first registry by default. You can specify a different registry using
the --registry flag.`,
	Example: "  jh package dependency DataFrames\n  jh package dependency --indirect Plots\n  jh package dependency --registry General CSV\n  jh package dependency --short JuMP\n  jh package dependency --json JuMP",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		packageName := args[0]
		asJSON, _ := cmd.Flags().GetBool("json")
		short, _ := cmd.Flags().GetBool("short")
		registryName, _ := cmd.Flags().GetString("registry")
		showIndirect, _ := cmd.Flags().GetBool("indirect")

		if err := getPackageDependencies(server, packageName, registryName, showIndirect, asJSON, short); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get package dependencies: %v\n", err)
			os.Exit(1)
		}
	},
}

var packageDependentsCmd = &cobra.Command{
	Use:   "dependents <package-name>",
	Short: "List packages that depend on a package",
	Long: `List the reverse dependencies of a Julia package: the packages that
depend on it.

Prints the number of direct and indirect dependents and lists the direct
ones. Use --indirect to list the indirect dependents as well.

The data comes from the same package documentation JSON endpoint as
jh package dependency, for the package's stable version. If a package
exists in multiple registries, it uses the first registry by default.
You can specify a different registry using the --registry flag.`,
	Example: "  jh package dependents JuMP\n  jh package dependents --indirect DataFrames\n  jh package dependents --registry General CSV\n  jh package dependents --short JuMP\n  jh package dependents --json JuMP",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		packageName := args[0]
		asJSON, _ := cmd.Flags().GetBool("json")
		short, _ := cmd.Flags().GetBool("short")
		registryName, _ := cmd.Flags().GetString("registry")
		showIndirect, _ := cmd.Flags().GetBool("indirect")

		if err := getPackageDependents(server, packageName, registryName, showIndirect, asJSON, short); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get package dependents: %v\n", err)
			os.Exit(1)
		}
	},
}

var searchCmd = &cobra.Command{
	Use:   "search",
	Short: "Search code, symbols, documentation and packages",
	Long: `Search the Julia packages indexed on JuliaHub.

Four kinds of search are available, one per subcommand:

  code      grep-style regular-expression search over package source files
  symbols   definitions and uses of functions, types, macros and modules
  docs      semantic search over rendered package documentation
  packages  the package catalogue (name, description, tags), as jh package search

code, symbols and docs accept --package (name or UUID, repeatable) and
--registry (name, repeatable) to narrow the search, and --limit to cap the
number of results. Every subcommand takes --json, which prints only a JSON
document on stdout — {"results": [...], "truncated": bool, "unavailable": [...]} for code, symbols
and docs (unavailable is omitted when complete); {"results": [...], "total": N} for packages — with notes and errors
on stderr, so the output can be consumed by scripts and tool-calling agents.

--server accepts a JuliaHub host (as elsewhere) or, for local development of
the search service, a full URL such as http://localhost:4446.`,
	Example: `  jh search code "Base.@kwdef" --package DataFrames
  jh search symbols DataFrame --type type --usage define
  jh search docs "join two tables" --limit 5
  jh search packages dataframes --json`,
}

var searchCodeCmd = &cobra.Command{
	Use:   "code <pattern>",
	Short: "Search package source code with a regular expression",
	Long: `Search the source files of indexed packages for a regular expression.

The pattern is RE2 syntax (Go/Rust-style; no backreferences). Use --path to
keep only files whose path matches a second regular expression, and
--ignore-case for a case-insensitive match. Each result is one matching line
with its package, registry, file and line number.`,
	Example: `  jh search code "function foo"
  jh search code "@kwdef" --package DataFrames --package CSV
  jh search code "TODO" --path "src/.*\.jl$" --registry General --limit 20
  jh search code "mutable struct" --ignore-case --json`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		baseURL, server := searchTarget(cmd)
		packages, _ := cmd.Flags().GetStringArray("package")
		registries, _ := cmd.Flags().GetStringArray("registry")
		pathFilter, _ := cmd.Flags().GetString("path")
		ignoreCase, _ := cmd.Flags().GetBool("ignore-case")
		limit, _ := cmd.Flags().GetInt("limit")
		asJSON, _ := cmd.Flags().GetBool("json")

		uuids, err := resolveSearchPackages(server, packages, isLocalSearchBaseURL(baseURL))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		body, err := buildCodeSearchRequest(args[0], uuids, registries, pathFilter, ignoreCase, limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		if err := runSearch(baseURL, searchCode, body, asJSON, renderCodeResults); err != nil {
			printSearchError(os.Stderr, err)
			os.Exit(1)
		}
	},
}

var searchSymbolsCmd = &cobra.Command{
	Use:   "symbols <name>",
	Short: "Search symbol definitions and uses",
	Long: `Search for a symbol — a function, type, macro or module name — across the
indexed packages, distinguishing where it is defined from where it is used.

--type restricts the symbol kind (function, type, macro, module) and --usage
the occurrence kind (define, use); both are repeatable.`,
	Example: `  jh search symbols DataFrame
  jh search symbols innerjoin --type function --usage define
  jh search symbols @time --type macro --package BenchmarkTools
  jh search symbols Tables --usage use --limit 50 --json`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		baseURL, server := searchTarget(cmd)
		packages, _ := cmd.Flags().GetStringArray("package")
		registries, _ := cmd.Flags().GetStringArray("registry")
		types, _ := cmd.Flags().GetStringArray("type")
		usages, _ := cmd.Flags().GetStringArray("usage")
		limit, _ := cmd.Flags().GetInt("limit")
		asJSON, _ := cmd.Flags().GetBool("json")

		uuids, err := resolveSearchPackages(server, packages, isLocalSearchBaseURL(baseURL))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		body, err := buildSymbolSearchRequest(args[0], uuids, registries, types, usages, limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		if err := runSearch(baseURL, searchSym, body, asJSON, renderSymbolResults); err != nil {
			printSearchError(os.Stderr, err)
			os.Exit(1)
		}
	},
}

var searchDocsCmd = &cobra.Command{
	Use:   "docs <query>",
	Short: "Search package documentation",
	Long: `Search the rendered documentation of indexed packages with a natural-language
query. Results are packages ranked by relevance score, each with the matching
documentation sections.

--threshold keeps only results scoring at least that fraction (0-1) of the
best result's score. --strict-phrase requires the query to appear as a phrase;
--strict-phrase=false matches documents containing its words separately.
Without either flag the server's defaults apply (on a default install: a
threshold of 0.15 and strict phrase matching).`,
	Example: `  jh search docs "read a CSV file into a DataFrame"
  jh search docs "differential equations" --registry General --limit 5
  jh search docs "sparse matrix" --threshold 0.5 --json
  jh search docs "group by" --strict-phrase --package DataFrames
  jh search docs "sparse matrix factorization" --strict-phrase=false`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		baseURL, server := searchTarget(cmd)
		packages, _ := cmd.Flags().GetStringArray("package")
		registries, _ := cmd.Flags().GetStringArray("registry")
		var strictPhrase *bool
		if cmd.Flags().Changed("strict-phrase") {
			v, _ := cmd.Flags().GetBool("strict-phrase")
			strictPhrase = &v
		}
		limit, _ := cmd.Flags().GetInt("limit")
		asJSON, _ := cmd.Flags().GetBool("json")
		var threshold *float64
		if cmd.Flags().Changed("threshold") {
			v, _ := cmd.Flags().GetFloat64("threshold")
			threshold = &v
		}

		uuids, err := resolveSearchPackages(server, packages, isLocalSearchBaseURL(baseURL))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		body, err := buildDocsSearchRequest(args[0], uuids, registries, threshold, strictPhrase, limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		if err := runSearch(baseURL, searchDocs, body, asJSON, renderDocsResults); err != nil {
			printSearchError(os.Stderr, err)
			os.Exit(1)
		}
	},
}

var searchPackagesCmd = &cobra.Command{
	Use:   "packages [search-term]",
	Short: "Search the package catalogue",
	Long: `Search for Julia packages by name, description and tags — the same search as
jh package search, under the search group.

Filter by registry with --registries (comma-separated). Use --verbose for the
full per-package listing, or --json for {"results": [...], "total": N}.`,
	Example: `  jh search packages dataframes
  jh search packages --registries General optimization
  jh search packages --limit 20 plots --json`,
	Args: cobra.MaximumNArgs(1),
	Run:  runPackageSearch,
}

// searchTarget resolves the --server flag for the search subcommands into the
// base URL the search paths are appended to and the bare host used for
// package-name lookups. It exits on a config read failure like the other
// commands do.
func searchTarget(cmd *cobra.Command) (baseURL, server string) {
	raw, err := rawServerFromFlagOrConfig(cmd)
	if err != nil {
		fmt.Printf("Failed to get server config: %v\n", err)
		os.Exit(1)
	}
	baseURL = searchBaseURL(raw)
	server = strings.TrimPrefix(strings.TrimPrefix(baseURL, "https://"), "http://")
	return baseURL, server
}

var registryCmd = &cobra.Command{
	Use:   "registry",
	Short: "Registry management commands",
	Long: `Manage Julia package registries on JuliaHub.

Registries are collections of Julia packages that can be registered and
installed. JuliaHub supports multiple registries including the General
registry, custom organizational registries, and test registries.`,
}

var registryConfigCmd = &cobra.Command{
	Use:     "config <name>",
	Short:   "Show or modify the configuration for a registry",
	Example: "  jh registry config JuliaSimRegistry\n  jh registry config JuliaSimRegistry -s nightly.juliahub.dev",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := getRegistryConfig(server, args[0]); err != nil {
			fmt.Printf("Failed to get registry config: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryConfigAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Add a new registry",
	Long:  registryMutateHelp("add"),
	Example: `  # Cache server — pipe JSON via stdin
  echo '{
    "name": "MyRegistry",
    "license_detect": true,
    "artifact":  {"download": true},
    "docs":      {"download": true, "docgen_check_installable": false, "html_size_threshold_bytes": null},
    "metadata":  {"download": true},
    "pkg":       {"download": true, "static_analysis_runs": []},
    "enabled": true, "display_apps": true, "owner": "admin", "sync_schedule": null,
    "download_providers": [{
      "type": "cacheserver", "host": "https://pkg.juliahub.com",
      "credential_key": "JC Auth Token"
    }]
  }' | jh registry config add

  # Read from file
  jh registry config add --file registry.json

  # GitHub with Personal Access Token
  echo '{
    "name": "MyRegistry",
    "license_detect": true,
    "artifact": {"download": true}, "docs": {"download": true, "docgen_check_installable": false, "html_size_threshold_bytes": null},
    "metadata": {"download": true}, "pkg": {"download": true, "static_analysis_runs": []},
    "enabled": true, "display_apps": true, "owner": "", "sync_schedule": null,
    "download_providers": [{
      "type": "gitserver",
      "url": "https://github.com/MyOrg/MyRegistry.git",
      "server_type": "github", "github_credential_type": "pat",
      "user_name": "myuser", "credential_key": "my-pat-token-id",
      "api_host": null, "host": ""
    }]
  }' | jh registry config add`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		filePath, _ := cmd.Flags().GetString("file")

		payload, err := readRegistryPayload(filePath)
		if err != nil {
			fmt.Printf("Failed to read registry payload: %v\n", err)
			os.Exit(1)
		}

		if err := createRegistry(server, payload); err != nil {
			fmt.Printf("Failed to add registry: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryConfigUpdateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update an existing registry",
	Long:  registryMutateHelp("update"),
	Example: `  # Update cache server URL — pipe JSON via stdin
  echo '{
    "name": "MyRegistry",
    "license_detect": true,
    "artifact":  {"download": true},
    "docs":      {"download": true, "docgen_check_installable": false, "html_size_threshold_bytes": null},
    "metadata":  {"download": true},
    "pkg":       {"download": true, "static_analysis_runs": []},
    "enabled": true, "display_apps": true, "owner": "admin", "sync_schedule": null,
    "download_providers": [{
      "type": "cacheserver", "host": "https://pkg-new.juliahub.com",
      "credential_key": "JC Auth Token"
    }]
  }' | jh registry config update

  # Read from file
  jh registry config update --file registry.json

  # Update GitHub registry to use a new credential
  echo '{
    "name": "MyRegistry",
    "license_detect": true,
    "artifact": {"download": true}, "docs": {"download": true, "docgen_check_installable": false, "html_size_threshold_bytes": null},
    "metadata": {"download": true}, "pkg": {"download": true, "static_analysis_runs": []},
    "enabled": true, "display_apps": true, "owner": "", "sync_schedule": null,
    "download_providers": [{
      "type": "gitserver",
      "url": "https://github.com/MyOrg/MyRegistry.git",
      "server_type": "github", "github_credential_type": "pat",
      "user_name": "myuser", "credential_key": "new-pat-token-id",
      "api_host": null, "host": ""
    }]
  }' | jh registry config update`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		filePath, _ := cmd.Flags().GetString("file")

		payload, err := readRegistryPayload(filePath)
		if err != nil {
			fmt.Printf("Failed to read registry payload: %v\n", err)
			os.Exit(1)
		}

		if err := updateRegistry(server, payload); err != nil {
			fmt.Printf("Failed to update registry: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryListCmd = &cobra.Command{
	Use:   "list",
	Short: "List registries",
	Long: `List all package registries on JuliaHub.

By default, displays only UUID and Name for each registry.
Use --verbose flag to display comprehensive information including:
- Registry UUID
- Registry name and ID
- Owner information
- Creation date
- Package count
- Description
- Registration status`,
	Example: "  jh registry list\n  jh registry list --verbose\n  jh registry list -s custom-server.com",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		verbose, _ := cmd.Flags().GetBool("verbose")

		if err := listRegistries(server, verbose); err != nil {
			fmt.Printf("Failed to list registries: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryPermissionCmd = &cobra.Command{
	Use:   "permission",
	Short: "Manage registry permissions",
	Long: `Manage access permissions for a Julia package registry.

Permissions control which users and groups can access the registry.
Supported privilege levels:
  download          - read-only access to download packages
  register          - download access plus ability to register packages

The registry owner and admins can always manage permissions regardless of settings.`,
}

var registryPermissionListCmd = &cobra.Command{
	Use:     "list <registry>",
	Short:   "List permissions for a registry",
	Example: "  jh registry permission list MyRegistry\n  jh registry permission list MyRegistry -s custom.juliahub.com",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := listRegistryPermissions(server, args[0]); err != nil {
			fmt.Printf("Failed to list permissions: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryPermissionSetCmd = &cobra.Command{
	Use:   "set <registry>",
	Short: "Add or update a permission for a user or group",
	Long: `Add or update access permission for a user or group on a registry.

Exactly one of --user or --group must be provided.
Privilege must be 'download' or 'register'.`,
	Example: "  jh registry permission set MyRegistry --user alice --privilege download\n  jh registry permission set MyRegistry --group devs --privilege register",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		user, _ := cmd.Flags().GetString("user")
		group, _ := cmd.Flags().GetString("group")
		privilege, _ := cmd.Flags().GetString("privilege")
		if user == "" && group == "" {
			fmt.Println("Error: one of --user or --group is required")
			os.Exit(1)
		}
		if user != "" && group != "" {
			fmt.Println("Error: only one of --user or --group may be specified")
			os.Exit(1)
		}
		if privilege == "" {
			fmt.Println("Error: --privilege is required (download or register)")
			os.Exit(1)
		}
		if err := setRegistryPermission(server, args[0], user, group, privilege); err != nil {
			fmt.Printf("Failed to set permission: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryPermissionRemoveCmd = &cobra.Command{
	Use:   "remove <registry>",
	Short: "Remove a permission for a user or group",
	Long: `Remove access permission for a user or group from a registry.

Exactly one of --user or --group must be provided.`,
	Example: "  jh registry permission remove MyRegistry --user alice\n  jh registry permission remove MyRegistry --group devs",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		user, _ := cmd.Flags().GetString("user")
		group, _ := cmd.Flags().GetString("group")
		if user == "" && group == "" {
			fmt.Println("Error: one of --user or --group is required")
			os.Exit(1)
		}
		if user != "" && group != "" {
			fmt.Println("Error: only one of --user or --group may be specified")
			os.Exit(1)
		}
		if err := removeRegistryPermission(server, args[0], user, group); err != nil {
			fmt.Printf("Failed to remove permission: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryRegistratorCmd = &cobra.Command{
	Use:     "registrator <name>",
	Short:   "Show the registrator configuration for a registry",
	Example: "  jh registry registrator MyRegistry\n  jh registry registrator MyRegistry -s nightly.juliahub.dev",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := getRegistrator(server, args[0]); err != nil {
			fmt.Printf("Failed to get registrator config: %v\n", err)
			os.Exit(1)
		}
	},
}

var registryRegistratorUpdateCmd = &cobra.Command{
	Use:   "update <registry>",
	Short: "Update the registrator configuration for a registry",
	Long: `Update the registrator configuration for a Julia package registry.

Reads the registrator configuration from a JSON file (--file) or stdin.

REGISTRATOR JSON SCHEMA

  {
    "enabled":           true,               // enable/disable registrator
    "email":             "<email>",          // required when enabled
    "authorization":     true,               // allow only package authors to register
    "ssl_verify":        true,               // verify SSL certificates
    "registry_fork_url": "<url>",            // URL to a forked registry with write access (optional, null to unset)
    "registry_deps":     ["<registry>", ...] // registries whose packages may be dependencies
  }`,
	Example: "  jh registry registrator update MyRegistry --file registrator.json\n  jh registry registrator MyRegistry | jh registry registrator update MyRegistry",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		filePath, _ := cmd.Flags().GetString("file")
		if err := setRegistrator(server, args[0], filePath); err != nil {
			fmt.Printf("Failed to update registrator config: %v\n", err)
			os.Exit(1)
		}
	},
}

var projectCmd = &cobra.Command{
	Use:   "project",
	Short: "Project management commands",
	Long: `Manage projects on JuliaHub.

Projects are collections of code, data, and configurations that define
a computational environment. They can include Julia packages, datasets,
and job configurations.

Project listing functionality is fully implemented using GraphQL API with
support for filtering by user (--user flag).`,
}

var projectListCmd = &cobra.Command{
	Use:   "list",
	Short: "List projects",
	Long: `List all projects on JuliaHub.

Displays comprehensive information about your projects including:
- Project ID and name
- Owner information
- Description and visibility
- Product type and creation date
- Deployment status (total, running, pending)
- Tags and user roles
- Archive and deployment status

Uses GraphQL API to fetch detailed project information. Results are
paginated and filtered on the server: one page of 100 projects, most
recently created first, is fetched per invocation (see --page).`,
	Example: "  jh project list\n  jh project list --page 2\n  jh project list --user\n  jh project list --user john",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		userFilter, _ := cmd.Flags().GetString("user")
		userFilterProvided := cmd.Flags().Changed("user")
		page, _ := cmd.Flags().GetInt("page")

		if err := listProjects(server, userFilter, userFilterProvided, page); err != nil {
			fmt.Printf("Failed to list projects: %v\n", err)
			os.Exit(1)
		}
	},
}

var juliaCmd = &cobra.Command{
	Use:   "julia",
	Short: "Julia installation and management",
	Long: `Install and manage Julia programming language.

Provides commands to install Julia on your system using platform-specific
installers. Supports Windows (via winget), macOS, and Linux (via official installer).

Julia is required to use the 'jh run' command.`,
}

var juliaInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Install Julia",
	Long: `Install Julia programming language on your system.

Installation methods by platform:
- Windows: Uses winget to install from Microsoft Store
- macOS/Linux: Uses the official Julia installer script

If Julia is already installed, this command will report the current version.`,
	Example: "  jh julia install",
	Run: func(cmd *cobra.Command, args []string) {
		if err := juliaInstallCommand(); err != nil {
			fmt.Printf("Failed to install Julia: %v\n", err)
			os.Exit(1)
		}
	},
}

var userCmd = &cobra.Command{
	Use:   "user",
	Short: "User information commands",
	Long: `Display user information from JuliaHub.

Shows comprehensive user information including:
- User ID, name, and username
- Email addresses
- Group memberships
- Roles and permissions
- Terms of service acceptance status

Uses GraphQL API to fetch detailed user information.`,
}

var userListGQLCmd = &cobra.Command{
	Use:     "list",
	Short:   "List all users",
	Example: "  jh user list\n  jh user list -s custom.juliahub.com",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := listUsersGQL(server); err != nil {
			fmt.Printf("Failed to list users: %v\n", err)
			os.Exit(1)
		}
	},
}

var groupCmd = &cobra.Command{
	Use:   "group",
	Short: "Group information commands",
}

var groupListGQLCmd = &cobra.Command{
	Use:     "list",
	Short:   "List all groups",
	Example: "  jh group list\n  jh group list -s custom.juliahub.com",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := listGroupsGQL(server); err != nil {
			fmt.Printf("Failed to list groups: %v\n", err)
			os.Exit(1)
		}
	},
}

var userInfoCmd = &cobra.Command{
	Use:   "info",
	Short: "Show user information",
	Long: `Show detailed user information from JuliaHub.

Displays comprehensive information about the current user including:
- User ID and personal details
- Email addresses
- Group memberships
- Roles and permissions
- Terms of service acceptance status
- Survey submission status`,
	Example: "  jh user info",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		if err := showUserInfo(server); err != nil {
			fmt.Printf("Failed to get user info: %v\n", err)
			os.Exit(1)
		}
	},
}

var userListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all users",
	Long: `List all users from JuliaHub.

By default, displays only Name and Email for each user.
Use --verbose flag to display comprehensive information including:
- UUID and email addresses
- Names
- JuliaHub groups and site groups
- Feature flags

This command requires appropriate administrator permissions to view all users (including staged).`,
	Example: "  jh admin user list\n  jh admin user list --verbose",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		verbose, _ := cmd.Flags().GetBool("verbose")

		if err := listUsers(server, verbose); err != nil {
			fmt.Printf("Failed to list users: %v\n", err)
			os.Exit(1)
		}
	},
}

var cloneCmd = &cobra.Command{
	Use:   "clone <username/project> [local-path]",
	Short: "Clone a project from JuliaHub",
	Long: `Clone a project from JuliaHub using Git.

This command:
1. Looks up the project by username and project name
2. Retrieves the project UUID from JuliaHub
3. Clones the project using Git with proper authentication

The project identifier must be in the format 'username/project'.
The local path is optional - if not provided, clones to './project-name'.

Requires Git to be installed and available in PATH.`,
	Example: "  jh clone john/my-project\n  jh clone jane/data-analysis ./my-local-folder",
	Args:    cobra.RangeArgs(1, 2),
	Run: func(cmd *cobra.Command, args []string) {
		// Check if git is installed
		if err := checkGitInstalled(); err != nil {
			fmt.Printf("Git check failed: %v\n", err)
			os.Exit(1)
		}

		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		projectIdentifier := args[0]
		localPath := ""
		if len(args) > 1 {
			localPath = args[1]
		}

		if err := cloneProject(server, projectIdentifier, localPath); err != nil {
			fmt.Printf("Failed to clone project: %v\n", err)
			os.Exit(1)
		}
	},
}

var pushCmd = &cobra.Command{
	Use:   "push [git-args...]",
	Short: "Push to JuliaHub using Git with authentication",
	Long: `Push to JuliaHub using Git with proper authentication.

This command is a wrapper around 'git push' that automatically adds the
required authentication headers for JuliaHub. All arguments are passed
through to the underlying git push command.

This command must be run from within a cloned JuliaHub project directory.`,
	Example: "  jh push\n  jh push origin main\n  jh push --force\n  jh push origin feature-branch\n  jh push --set-upstream origin main",
	Run: func(cmd *cobra.Command, args []string) {
		// Check if git is installed
		if err := checkGitInstalled(); err != nil {
			fmt.Printf("Git check failed: %v\n", err)
			os.Exit(1)
		}

		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		if err := pushProject(server, args); err != nil {
			fmt.Printf("Failed to push: %v\n", err)
			os.Exit(1)
		}
	},
}

var fetchCmd = &cobra.Command{
	Use:   "fetch [git-args...]",
	Short: "Fetch from JuliaHub using Git with authentication",
	Long: `Fetch from JuliaHub using Git with proper authentication.

This command is a wrapper around 'git fetch' that automatically adds the
required authentication headers for JuliaHub. All arguments are passed
through to the underlying git fetch command.

This command must be run from within a cloned JuliaHub project directory.`,
	Example: "  jh fetch\n  jh fetch origin\n  jh fetch --all\n  jh fetch origin main\n  jh fetch --prune",
	Run: func(cmd *cobra.Command, args []string) {
		// Check if git is installed
		if err := checkGitInstalled(); err != nil {
			fmt.Printf("Git check failed: %v\n", err)
			os.Exit(1)
		}

		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		if err := fetchProject(server, args); err != nil {
			fmt.Printf("Failed to fetch: %v\n", err)
			os.Exit(1)
		}
	},
}

var pullCmd = &cobra.Command{
	Use:   "pull [git-args...]",
	Short: "Pull from JuliaHub using Git with authentication",
	Long: `Pull from JuliaHub using Git with proper authentication.

This command is a wrapper around 'git pull' that automatically adds the
required authentication headers for JuliaHub. All arguments are passed
through to the underlying git pull command.

This command must be run from within a cloned JuliaHub project directory.`,
	Example: "  jh pull\n  jh pull origin main\n  jh pull --rebase\n  jh pull --no-commit\n  jh pull origin feature-branch",
	Run: func(cmd *cobra.Command, args []string) {
		// Check if git is installed
		if err := checkGitInstalled(); err != nil {
			fmt.Printf("Git check failed: %v\n", err)
			os.Exit(1)
		}

		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		if err := pullProject(server, args); err != nil {
			fmt.Printf("Failed to pull: %v\n", err)
			os.Exit(1)
		}
	},
}

var runCmd = &cobra.Command{
	Use:   "run [-- julia-args...]",
	Short: "Run Julia with JuliaHub configuration",
	Long: `Run Julia with JuliaHub configuration and credentials.

This command:
1. Sets up JuliaHub credentials (~/.julia/servers/<server>/auth.toml)
2. Starts Julia with the specified arguments

Arguments after -- are passed directly to Julia without modification.
Use 'jh run setup' to only setup credentials without starting Julia.

Environment variables set when running Julia:
- JULIA_PKG_SERVER: Points to your JuliaHub server
- JULIA_PKG_USE_CLI_GIT: Enables CLI git usage

Requires Julia to be installed (use 'jh julia install' if needed).`,
	Example: `  jh run                                      # Start Julia REPL
  jh run -- script.jl                         # Run a script
  jh run -- -e "println(\"Hi\")"               # Execute code
  jh run -- --project=. --threads=4 script.jl # Run with options`,
	Run: func(cmd *cobra.Command, args []string) {
		// Setup credentials and run Julia
		if err := runJulia(args); err != nil {
			fmt.Printf("Failed to run Julia: %v\n", err)
			os.Exit(1)
		}
	},
}

var runSetupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Setup JuliaHub credentials for Julia",
	Long: `Setup JuliaHub credentials in ~/.julia/servers/<server>/auth.toml without starting Julia.

This command:
1. Ensures you have valid JuliaHub authentication
2. Creates/updates Julia authentication files (~/.julia/servers/<server>/auth.toml)

A token from JULIAHUB_TOKEN or JULIAHUB_TOKEN_FILE is not passed to Julia: it
is only for jh itself, and jh prints a warning.

Credentials are automatically setup when:
- Running 'jh auth login'
- Running 'jh auth refresh'
- Running 'jh run' (before starting Julia)

This command is useful for explicitly updating credentials without starting Julia.`,
	Example: `  jh run setup  # Setup credentials only`,
	Run: func(cmd *cobra.Command, args []string) {
		// Only setup Julia credentials
		if err := setupJuliaCredentials(); err != nil {
			fmt.Printf("Failed to setup Julia credentials: %v\n", err)
			os.Exit(1)
		}
		if _, source, _ := tokenFromEnv(); source != "" {
			fmt.Printf("No Julia credentials were set up: the token from %s is used only by jh\n", source)
			return
		}
		fmt.Println("Julia credentials setup complete")
	},
}

var gitCredentialCmd = &cobra.Command{
	Use:   "git-credential",
	Short: "Git credential helper commands",
	Long: `Git credential helper for JuliaHub authentication.

This command provides Git credential helper functionality for seamless
authentication with JuliaHub repositories. Use 'jh git-credential setup'
to configure Git to use this helper.`,
}

var gitCredentialHelperCmd = &cobra.Command{
	Use:   "helper",
	Short: "Act as git credential helper (internal use)",
	Long: `Internal command used by Git as a credential helper.

This command is called by Git automatically when credentials are needed
for JuliaHub repositories. It should not be run directly by users.

Git will call this with different actions as separate commands:
- get: Return credentials for authentication
- store: Store credentials (no-op for JuliaHub)
- erase: Erase credentials (no-op for JuliaHub)`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		// Git credential helpers are called as separate commands with action names
		// This shouldn't be called directly - individual action commands should be used
		fmt.Printf("Git credential helper: use specific action commands (get, store, erase)\n")
		os.Exit(1)
	},
}

var gitCredentialGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Get credentials for Git (internal use)",
	Long:  `Internal command called by Git to get credentials for JuliaHub repositories.`,
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		if err := gitCredentialHelper("get"); err != nil {
			fmt.Printf("Git credential helper failed: %v\n", err)
			os.Exit(1)
		}
	},
}

var gitCredentialStoreCmd = &cobra.Command{
	Use:   "store",
	Short: "Store credentials for Git (internal use)",
	Long:  `Internal command called by Git to store credentials. This is a no-op for JuliaHub.`,
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		if err := gitCredentialHelper("store"); err != nil {
			fmt.Printf("Git credential helper failed: %v\n", err)
			os.Exit(1)
		}
	},
}

var gitCredentialEraseCmd = &cobra.Command{
	Use:   "erase",
	Short: "Erase credentials for Git (internal use)",
	Long:  `Internal command called by Git to erase credentials. This is a no-op for JuliaHub.`,
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		if err := gitCredentialHelper("erase"); err != nil {
			fmt.Printf("Git credential helper failed: %v\n", err)
			os.Exit(1)
		}
	},
}

var gitCredentialSetupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Setup git credential helper for JuliaHub",
	Long: `Configure Git to use JuliaHub CLI as a credential helper.

This command configures your local Git installation to automatically
use JuliaHub authentication when accessing JuliaHub repositories.

The configuration is applied globally and will affect all Git operations
for JuliaHub repositories on this machine.

After running this command, you can use standard Git commands
(git clone, git push, git pull, git fetch) with JuliaHub repositories
without needing to use the 'jh' wrapper commands.`,
	Example: "  jh git-credential setup\n  git clone https://juliahub.com/git/projects/username/project.git",
	Run: func(cmd *cobra.Command, args []string) {
		if err := gitCredentialSetup(); err != nil {
			fmt.Printf("Failed to setup git credential helper: %v\n", err)
			os.Exit(1)
		}
	},
}

var adminCmd = &cobra.Command{
	Use:   "admin",
	Short: "Administrative commands",
	Long: `Administrative commands for JuliaHub.

These commands provide administrative functionality for managing JuliaHub
resources such as users, tokens, groups, and system configuration.

Note: Some commands may require administrative permissions.`,
}

var adminUserCmd = &cobra.Command{
	Use:   "user",
	Short: "User management commands",
	Long: `Administrative commands for managing users on JuliaHub.

Provides commands to list and manage users across the JuliaHub instance.

Note: These commands require appropriate administrative permissions.`,
}

var adminLandingCmd = &cobra.Command{
	Use:   "landing-page",
	Short: "Landing page management commands",
	Long: `Administrative commands for managing the custom landing page on JuliaHub.

The landing page is the markdown "Welcome" (greeter) card of the home page
layout (the same layout edited under Administrator > Settings > Custom Landing
Page). These commands read and write that card through the homepage layout
API; the rest of the layout is left untouched.

Note: These commands require appropriate administrative permissions.`,
}

var landingShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show the current landing page content",
	Long: `Fetch the current custom landing page content from JuliaHub.

Prints the markdown content of the home page's Welcome (greeter) card. If the
home page has no saved layout, or the layout has no Welcome card, reports that
no custom content is set.`,
	Example: "  jh admin landing-page show",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := showLandingPage(server); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
	},
}

var landingUpdateCmd = &cobra.Command{
	Use:   "update [markdown-content]",
	Short: "Update the custom landing page content",
	Long: `Update the custom landing page content on JuliaHub.

Provide the markdown content directly as an argument or use --file to read
it from a file. If neither is provided, content is read from stdin.
The content must be valid markdown.

The content replaces the text of the home page's Welcome (greeter) card. If
the saved layout has no such card, one is added as the first, full-width row
and the other cards move down one row.`,
	Example: "  jh admin landing-page update '# Welcome'\n  jh admin landing-page update --file landing.md\n  cat landing.md | jh admin landing-page update",
	Args:    cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		filePath, _ := cmd.Flags().GetString("file")
		contentArg := ""
		if len(args) > 0 {
			contentArg = args[0]
		}

		content, err := readContentFromFileOrArgOrStdin(filePath, contentArg)
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}

		if err := setLandingPage(server, content); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
	},
}

var landingRemoveCmd = &cobra.Command{
	Use:   "remove",
	Short: "Remove the custom landing page",
	Long: `Remove the custom landing page on JuliaHub.

Removes the Welcome (greeter) card from the home page layout; the other cards
stay as they are. This action can be undone by setting a new landing page with
'update', which adds the card back.`,
	Example: "  jh admin landing-page remove",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := removeLandingPage(server); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
	},
}

var adminTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Token management commands",
	Long: `Administrative commands for managing API tokens on JuliaHub.

Provides commands to list and manage API tokens across the JuliaHub instance.

Note: These commands require appropriate administrative permissions.`,
}

var adminGroupCmd = &cobra.Command{
	Use:   "group",
	Short: "Group management commands",
	Long: `Administrative commands for managing groups on JuliaHub.

Provides commands to list and manage groups across the JuliaHub instance.`,
}

var groupListCmd = &cobra.Command{
	Use:     "list",
	Short:   "List all groups",
	Example: "  jh admin group list\n  jh admin group list -s custom.juliahub.com",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := listGroups(server); err != nil {
			fmt.Printf("Failed to list groups: %v\n", err)
			os.Exit(1)
		}
	},
}

var adminCredentialCmd = &cobra.Command{
	Use:   "credential",
	Short: "Credential management commands",
	Long: `Administrative commands for managing credentials on JuliaHub.

Provides commands to list and add credentials including tokens,
SSH keys, and GitHub Apps used for private package registry access.

Note: These commands require appropriate administrative permissions.`,
}

var credentialListCmd = &cobra.Command{
	Use:   "list",
	Short: "List credentials",
	Long: `List all credentials configured on JuliaHub.

Displays credentials grouped by type: Tokens, SSH Keys, and GitHub Apps.

By default, shows Name and URL for tokens, and index number and hostname for SSH keys.
Use --verbose flag to display additional details including:
- Token account login, expiry, scopes, and rate limit info
- SSH host key strings`,
	Example: "  jh admin credential list\n  jh admin credential list --verbose",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		verbose, _ := cmd.Flags().GetBool("verbose")

		if err := listCredentials(server, verbose); err != nil {
			fmt.Printf("Failed to list credentials: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Add a credential",
	Long: `Add a new credential to JuliaHub.

Use one of the subcommands to add a specific credential type:
  token      - Add a token-based credential (e.g. GitHub PAT)
  ssh        - Add SSH key credentials (host key + private key)
  github-app - Add a GitHub App credential`,
}

var credentialAddTokenCmd = &cobra.Command{
	Use:   "token [JSON]",
	Short: "Add a token credential",
	Long: `Add a token-based registry credential (e.g. a GitHub personal access token).

Accepts a JSON object as a positional argument or from stdin (use "-" or omit
the argument to read from stdin).

JSON fields:
  name   string  Token name (required)
  url    string  URL prefix this token applies to (required)
  value  string  Token value (required)`,
	Example: `  jh admin credential add token '{"name":"MyGHToken","url":"https://github.com","value":"ghp_xxxx"}'
  echo '{"name":"MyGHToken","url":"https://github.com","value":"ghp_xxxx"}' | jh admin credential add token`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		jsonData, err := readJSONInput(args)
		if err != nil {
			fmt.Printf("Failed to read input: %v\n", err)
			os.Exit(1)
		}

		if err := addCredentialToken(server, jsonData); err != nil {
			fmt.Printf("Failed to add token credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialAddSSHCmd = &cobra.Command{
	Use:   "ssh [JSON]",
	Short: "Add an SSH credential",
	Long: `Add SSH key credential.

Accepts a JSON object as a positional argument or from stdin (use "-" or omit
the argument to read from stdin).

JSON fields:
  host_key         string  SSH host key string, e.g. from ssh-keyscan (required)
  private_key      string  Raw SSH private key content (PEM)
  private_key_file string  Path to SSH private key file

Provide either private_key or private_key_file, not both.`,
	Example: `  jh admin credential add ssh '{"host_key":"github.com ssh-ed25519 AAAA...","private_key_file":"/home/user/.ssh/id_ed25519"}'
  jh admin credential add ssh '{"host_key":"github.com ssh-ed25519 AAAA...","private_key":"-----BEGIN OPENSSH PRIVATE KEY-----\n..."}'`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		jsonData, err := readJSONInput(args)
		if err != nil {
			fmt.Printf("Failed to read input: %v\n", err)
			os.Exit(1)
		}

		if err := addCredentialSSH(server, jsonData); err != nil {
			fmt.Printf("Failed to add SSH credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialAddGitHubAppCmd = &cobra.Command{
	Use:   "github-app [JSON]",
	Short: "Add a GitHub App credential",
	Long: `Add a GitHub App credential.

Accepts a JSON object as a positional argument or from stdin (use "-" or omit
the argument to read from stdin).

JSON fields:
  app_id           string  GitHub App numeric ID (required)
  url              string  URL prefix this App applies to (required)
  private_key      string  Raw App private key content (PEM)
  private_key_file string  Path to GitHub App private key (.pem) file

Provide either private_key or private_key_file, not both.`,
	Example: `  jh admin credential add github-app '{"app_id":"12345","url":"https://github.com/my-org","private_key_file":"app.pem"}'
  jh admin credential add github-app '{"app_id":"12345","url":"https://github.com/my-org","private_key":"-----BEGIN RSA PRIVATE KEY-----\n..."}'`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		jsonData, err := readJSONInput(args)
		if err != nil {
			fmt.Printf("Failed to read input: %v\n", err)
			os.Exit(1)
		}

		if err := addCredentialGitHubApp(server, jsonData); err != nil {
			fmt.Printf("Failed to add GitHub App credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialUpdateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update an existing credential",
	Long: `Update an existing credential on JuliaHub.

Use one of the subcommands to update a specific credential type:
  token      - Update a token credential (url and/or value)
  ssh        - Update an SSH credential (host key and/or private key)
  github-app - Update a GitHub App credential (url and/or private key)`,
}

var credentialUpdateTokenCmd = &cobra.Command{
	Use:   "token [JSON]",
	Short: "Update a token credential",
	Long: `Update an existing token credential.

Accepts a JSON object as a positional argument or from stdin.

JSON fields:
  name   string  Token name — identifies the token to update (required)
  url    string  New URL prefix
  value  string  New token value

At least one of url or value must be provided.`,
	Example: `  jh admin credential update token '{"name":"MyGHToken","url":"https://github.com/new-org"}'
  jh admin credential update token '{"name":"MyGHToken","value":"ghp_newvalue"}'`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		jsonData, err := readJSONInput(args)
		if err != nil {
			fmt.Printf("Failed to read input: %v\n", err)
			os.Exit(1)
		}
		if err := updateCredentialToken(server, jsonData); err != nil {
			fmt.Printf("Failed to update token credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialUpdateSSHCmd = &cobra.Command{
	Use:   "ssh [JSON]",
	Short: "Update an SSH credential",
	Long: `Update an existing SSH credential by its 1-based index.

Accepts a JSON object as a positional argument or from stdin.

JSON fields:
  index            int     1-based position in the SSH key list (required)
  host_key         string  New SSH host key string
  private_key      string  New raw SSH private key content (PEM)
  private_key_file string  Path to new SSH private key file

At least one of host_key, private_key, or private_key_file must be provided.
Provide either private_key or private_key_file, not both.`,
	Example: `  jh admin credential update ssh '{"index":1,"host_key":"github.com ssh-ed25519 AAAA..."}'
  jh admin credential update ssh '{"index":1,"private_key_file":"/home/user/.ssh/new_key"}'`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		jsonData, err := readJSONInput(args)
		if err != nil {
			fmt.Printf("Failed to read input: %v\n", err)
			os.Exit(1)
		}
		if err := updateCredentialSSH(server, jsonData); err != nil {
			fmt.Printf("Failed to update SSH credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialUpdateGitHubAppCmd = &cobra.Command{
	Use:   "github-app [JSON]",
	Short: "Update a GitHub App credential",
	Long: `Update an existing GitHub App credential.

Accepts a JSON object as a positional argument or from stdin.

JSON fields:
  app_id           string  GitHub App ID — identifies the App to update (required)
  url              string  New URL prefix
  private_key      string  New raw App private key content (PEM)
  private_key_file string  Path to new GitHub App private key (.pem) file

At least one of url, private_key, or private_key_file must be provided.
Provide either private_key or private_key_file, not both.`,
	Example: `  jh admin credential update github-app '{"app_id":"12345","url":"https://github.com/new-org"}'
  jh admin credential update github-app '{"app_id":"12345","private_key_file":"new_app.pem"}'`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		jsonData, err := readJSONInput(args)
		if err != nil {
			fmt.Printf("Failed to read input: %v\n", err)
			os.Exit(1)
		}
		if err := updateCredentialGitHubApp(server, jsonData); err != nil {
			fmt.Printf("Failed to update GitHub App credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialDeleteCmd = &cobra.Command{
	Use:   "delete",
	Short: "Delete a credential",
	Long: `Delete a credential from JuliaHub.

Use one of the subcommands to delete a specific credential type:
  token      - Delete a token by name
  ssh        - Delete an SSH key by 1-based index
  github-app - Delete a GitHub App by App ID`,
}

var credentialDeleteTokenCmd = &cobra.Command{
	Use:     "token <name>",
	Short:   "Delete a token credential",
	Example: "  jh admin credential delete token MyGHToken",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := deleteCredentialToken(server, args[0]); err != nil {
			fmt.Printf("Failed to delete token credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialDeleteSSHCmd = &cobra.Command{
	Use:     "ssh <index>",
	Short:   "Delete an SSH credential by 1-based index",
	Example: "  jh admin credential delete ssh 1",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		var index int
		if _, err := fmt.Sscan(args[0], &index); err != nil || index <= 0 {
			fmt.Printf("Invalid index %q: must be a positive integer\n", args[0])
			os.Exit(1)
		}
		if err := deleteCredentialSSH(server, index); err != nil {
			fmt.Printf("Failed to delete SSH credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var credentialDeleteGitHubAppCmd = &cobra.Command{
	Use:     "github-app <app-id>",
	Short:   "Delete a GitHub App credential by App ID",
	Example: "  jh admin credential delete github-app 12345",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}
		if err := deleteCredentialGitHubApp(server, args[0]); err != nil {
			fmt.Printf("Failed to delete GitHub App credential: %v\n", err)
			os.Exit(1)
		}
	},
}

var tokenListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all tokens",
	Long: `List all API tokens from JuliaHub.

By default, displays only Subject, Created By, and Expired status for each token.
Use --verbose flag to display comprehensive information including:
- Subject and signature
- Created by and creation date
- Expiration date (with estimate indicator)
- Expiration status

This command requires appropriate permissions to view all tokens.`,
	Example: "  jh admin token list\n  jh admin token list --verbose",
	Run: func(cmd *cobra.Command, args []string) {
		server, err := getServerFromFlagOrConfig(cmd)
		if err != nil {
			fmt.Printf("Failed to get server config: %v\n", err)
			os.Exit(1)
		}

		verbose, _ := cmd.Flags().GetBool("verbose")

		if err := listTokens(server, verbose); err != nil {
			fmt.Printf("Failed to list tokens: %v\n", err)
			os.Exit(1)
		}
	},
}

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update jh to the latest version",
	Long: `Check for updates and automatically download and install the latest version of jh.

This command fetches the latest release information from GitHub and compares
it with the current version. If an update is available, it downloads and runs
the appropriate install script for your platform.

The update process will replace the current installation with the latest version.`,
	Example: "  jh update\n  jh update --force",
	Run: func(cmd *cobra.Command, args []string) {
		force, _ := cmd.Flags().GetBool("force")
		if err := runUpdate(force); err != nil {
			fmt.Printf("Update failed: %v\n", err)
			os.Exit(1)
		}
	},
}

func init() {
	authLoginCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	authRefreshCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobSubmitCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobSubmitCmd.Flags().StringP("eval", "e", "", "Julia code to run instead of a script")
	jobSubmitCmd.Flags().String("command", "", "Shell command to run (with sh -c) instead of Julia code")
	jobSubmitCmd.Flags().String("bundle", "", "Directory to upload and run the job in")
	jobSubmitCmd.Flags().String("results", "", "File or directory to upload as the job's result when it ends")
	jobSubmitCmd.Flags().Int("cpu", 0, "Minimum vCPUs of the node (picks the smallest CPU-only node that fits)")
	jobSubmitCmd.Flags().Int("memory", 0, "Minimum memory of the node in GB")
	jobSubmitCmd.Flags().String("project", "", "Julia environment to send: a directory or its Project.toml (default: the script's directory if it has one)")
	jobSubmitCmd.Flags().Bool("no-project", false, "Send no environment; the job uses the image's default one")
	jobSubmitCmd.Flags().String("node", "", "Node to run on (default: the smallest CPU-only node that fits --cpu/--memory; see 'jh job nodes')")
	jobSubmitCmd.Flags().String("time-limit", "", "Time limit in whole hours (e.g. 4 or 4h) or 'unlimited' (default: the server's, 2 hours)")
	jobSubmitCmd.Flags().StringArray("env", nil, "Environment variable for the job, KEY=VALUE or KEY to copy the local value (repeatable)")
	jobSubmitCmd.Flags().String("name", "", "Display name for the job (default: the script's file name)")
	jobSubmitCmd.Flags().String("image", "", "Job image: NAME, NAME:TAG or a description such as \"Julia 1.10\" (default: the base image for the node; see 'jh job images')")
	jobSubmitCmd.Flags().String("product", defaultJobProduct, "JuliaHub product to run the job under")
	jobSubmitCmd.Flags().Int("nodes", 0, "Number of nodes for a distributed job (default 1)")
	jobSubmitCmd.Flags().Int("procs-per-node", 0, "Julia processes per node for a distributed job (default 1)")
	jobSubmitCmd.Flags().Bool("elastic", false, "Let workers join a distributed job as they become available")
	jobSubmitCmd.Flags().Bool("mpi", false, "Run a multi-node MPI job across --nodes (the code launches the ranks with mpiexec)")
	jobSubmitCmd.Flags().Int("min-workers", 0, "Workers a distributed job waits for before starting (default: all of them)")
	jobSubmitCmd.Flags().Int("port", 0, "Expose the HTTP server the job runs on this port at an https:// address")
	jobSubmitCmd.Flags().String("access", "", "Who can reach the --port: me (default), users, password ($JULIAHUB_JOB_PASSWORD) or public")
	jobSubmitCmd.Flags().String("dns-prefix", "", "Fixed DNS name for the --port's address (default: a random one)")
	jobSubmitCmd.Flags().Bool("wait", false, "Wait for the job to finish and print its status")
	jobSubmitCmd.Flags().BoolP("follow", "f", false, "Print the job's log until it finishes")
	jobSubmitCmd.Flags().Bool("timestamps", false, "With --follow, prefix log lines with their time and level")
	jobSubmitCmd.Flags().Bool("json", false, "Print only a JSON document on stdout ({\"job_name\"}, or the job's details with --wait)")
	jobListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobListCmd.Flags().Int("limit", 20, fmt.Sprintf("Number of jobs to list (at most %d)", maxJobListLimit))
	jobListCmd.Flags().Bool("json", false, "Print only a JSON document ({\"jobs\": [...]}, the server's job rows) on stdout")
	jobStatusCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobStatusCmd.Flags().Bool("json", false, "Print only the server's job document on stdout")
	jobWaitCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobWaitCmd.Flags().Bool("json", false, "Print only the finished job's document on stdout")
	jobLogsCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobLogsCmd.Flags().BoolP("follow", "f", false, "Keep printing new log entries until the job finishes")
	jobLogsCmd.Flags().Int("tail", 0, "Print only the last N entries")
	jobLogsCmd.Flags().Bool("timestamps", false, "Prefix each line with its time and log level")
	jobKillCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobNodesCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobNodesCmd.Flags().Bool("json", false, "Print only a JSON document ({\"nodes\": [...]}) on stdout")
	jobImagesCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobImagesCmd.Flags().String("product", defaultJobProduct, "Product whose images to list")
	jobImagesCmd.Flags().Bool("json", false, "Print only the product's JSON document on stdout")
	jobUsageCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobUsageCmd.Flags().Bool("json", false, "Print only a JSON document ({\"jobs\", \"vcpus\", \"gpus\"}, each {\"used\", \"limit\"}) on stdout")
	jobResultListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobResultListCmd.Flags().Bool("all", false, "List all job files (input, source, project, result), not just results")
	jobResultListCmd.Flags().Bool("json", false, "Print only a JSON document ({\"job\", \"status\", \"files\": [...]}) on stdout")
	jobResultDownloadCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	jobResultDownloadCmd.Flags().StringP("output", "o", "", "Destination file or directory (default: current directory)")
	jobResultDownloadCmd.Flags().String("type", jobResultFileType, "Job file type to download: result, input, source or project")
	jobResultDownloadCmd.Flags().Bool("force", false, "Overwrite existing files")
	datasetListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	datasetDownloadCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	datasetUploadCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	datasetUploadCmd.Flags().Bool("new", false, "Create a new dataset")
	datasetStatusCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	packageSearchCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	packageSearchCmd.Flags().Int("limit", 10, "Maximum number of results to return")
	packageSearchCmd.Flags().Int("offset", 0, "Number of results to skip")
	packageSearchCmd.Flags().String("registries", "", "Filter by registry names (comma-separated, e.g., 'General,CustomRegistry')")
	packageSearchCmd.Flags().Bool("verbose", false, "Show detailed package information")
	packageSearchCmd.Flags().Bool("json", false, "Print only a JSON document ({\"results\": [...], \"total\": N}) on stdout")
	packageInfoCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	packageInfoCmd.Flags().String("registries", "", "Filter by registry names (comma-separated, e.g., 'General,CustomRegistry')")
	packageInfoCmd.Flags().Bool("json", false, "Print only a JSON document ({\"results\": [...], \"total\": N}) on stdout")
	packageDependencyCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	packageDependencyCmd.Flags().String("registry", "", "Specify registry name (uses first registry if not specified)")
	packageDependencyCmd.Flags().Bool("indirect", false, "Include indirect dependencies")
	packageDependencyCmd.Flags().Bool("json", false, "Print only a JSON document ({\"name\", \"version\", \"registry\", \"dependencies\": [...]}) on stdout")
	packageDependencyCmd.Flags().Bool("short", false, "Print only one line: the direct, indirect and total dependencies counts")
	packageDependencyCmd.MarkFlagsMutuallyExclusive("short", "json")
	packageDependentsCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	packageDependentsCmd.Flags().String("registry", "", "Specify registry name (uses first registry if not specified)")
	packageDependentsCmd.Flags().Bool("indirect", false, "Also list indirect dependents")
	packageDependentsCmd.Flags().Bool("json", false, "Print only a JSON document ({\"name\", \"version\", \"registry\", \"direct\", \"indirect\", \"total\", \"dependents\": [...]}) on stdout")
	packageDependentsCmd.Flags().Bool("short", false, "Print only one line: the direct, indirect and total dependents counts")
	packageDependentsCmd.MarkFlagsMutuallyExclusive("short", "json")
	registryListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	registryListCmd.Flags().Bool("verbose", false, "Show detailed registry information")
	projectListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	projectListCmd.Flags().String("user", "", "Filter projects by user (leave empty to show only your own projects)")
	projectListCmd.Flags().Int("page", 1, "Page of projects to list (100 per page, most recently created first)")
	userInfoCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	userListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	userListCmd.Flags().Bool("verbose", false, "Show detailed user information")
	tokenListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	tokenListCmd.Flags().Bool("verbose", false, "Show detailed token information")
	credentialListCmd.Flags().Bool("verbose", false, "Show detailed credential information")
	landingShowCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	landingUpdateCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	landingUpdateCmd.Flags().StringP("file", "f", "", "Path to a markdown file to use as landing page content")
	landingRemoveCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	cloneCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	pushCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	fetchCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	pullCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	updateCmd.Flags().Bool("force", false, "Force update even if current version is newer than latest release")
	vulnCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	vulnCmd.Flags().StringP("version", "V", "", "Package version to check (defaults to latest stable)")
	vulnCmd.Flags().StringP("advisory", "a", "", "Look up a specific advisory by ID")
	vulnCmd.Flags().StringP("registry", "r", "General", "Registry name for version lookup")
	vulnCmd.Flags().Bool("all", false, "Show all advisories regardless of affected status")
	vulnCmd.Flags().BoolP("verbose", "v", false, "Show full advisory details (aliases, dates, details, references)")
	scanCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	scanCmd.Flags().String("project", "", "Path to Project.toml (defaults to sibling of the manifest if present)")
	scanCmd.Flags().Bool("no-project", false, "Skip Project.toml even if a sibling file exists")
	scanCmd.Flags().StringP("tool", "t", "juliahub-trivy", "Static analysis tool id")
	scanCmd.Flags().Bool("no-wait", false, "Submit the scan and return immediately, printing the run_uuid")
	scanCmd.Flags().Bool("csv", false, "Fetch results as CSV instead of JSON (ignored with --no-wait)")
	scanCmd.Flags().StringP("output", "o", "", "Write results to this file instead of stdout")
	scanCmd.Flags().Int("poll-interval", 3, "Poll interval in seconds while waiting")
	scanCmd.Flags().Int("timeout", 600, "Max seconds to wait for the scan to finish")
	scanStatusCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	scanResultsCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	scanResultsCmd.Flags().Bool("csv", false, "Fetch results as CSV")
	scanResultsCmd.Flags().StringP("output", "o", "", "Write results to this file instead of stdout")
	for _, c := range []*cobra.Command{searchCodeCmd, searchSymbolsCmd, searchDocsCmd} {
		c.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server, or a full http(s):// URL of a search service")
		c.Flags().StringArray("package", nil, "Restrict to a package by name or UUID (repeatable)")
		c.Flags().StringArray("registry", nil, "Restrict to a registry by name (repeatable)")
		c.Flags().Int("limit", 0, "Maximum number of results (default: server default)")
		c.Flags().Bool("json", false, "Print only JSON on stdout ({\"results\": [...], \"truncated\": bool, \"unavailable\": [...] when incomplete})")
	}
	searchCodeCmd.Flags().String("path", "", "Only search files whose path matches this regular expression")
	searchCodeCmd.Flags().Bool("ignore-case", false, "Case-insensitive match")
	searchSymbolsCmd.Flags().StringArray("type", nil, "Symbol kind: function, type, macro or module (repeatable)")
	searchSymbolsCmd.Flags().StringArray("usage", nil, "Occurrence kind: define or use (repeatable)")
	searchDocsCmd.Flags().Float64("threshold", 0, "Keep results scoring at least this fraction (0-1) of the best result's score (default: server setting)")
	searchDocsCmd.Flags().Bool("strict-phrase", false, "Require the query to appear as a phrase; --strict-phrase=false matches its words separately (default: server setting)")
	searchPackagesCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	searchPackagesCmd.Flags().Int("limit", 10, "Maximum number of results to return")
	searchPackagesCmd.Flags().Int("offset", 0, "Number of results to skip")
	searchPackagesCmd.Flags().String("registries", "", "Filter by registry names (comma-separated, e.g., 'General,CustomRegistry')")
	searchPackagesCmd.Flags().Bool("verbose", false, "Show detailed package information")
	searchPackagesCmd.Flags().Bool("json", false, "Print only a JSON document ({\"results\": [...], \"total\": N}) on stdout")

	authLoginCmd.Flags().Bool("with-token", false, "Read a long-term token (the JWT or a token.toml) from stdin and store it instead of logging in interactively")
	authCmd.AddCommand(authLoginCmd, authRefreshCmd, authStatusCmd, authEnvCmd)
	jobResultCmd.AddCommand(jobResultListCmd, jobResultDownloadCmd)
	jobCmd.AddCommand(jobSubmitCmd, jobListCmd, jobStatusCmd, jobWaitCmd, jobLogsCmd, jobKillCmd, jobNodesCmd, jobImagesCmd, jobUsageCmd, jobResultCmd)
	datasetCmd.AddCommand(datasetListCmd, datasetDownloadCmd, datasetUploadCmd, datasetStatusCmd)
	packageRegisterCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	packageRegisterCmd.Flags().StringP("registry", "r", "", "Registry to register the package in (required)")
	packageRegisterCmd.Flags().StringP("branch", "b", "", "Branch to register (default: the checked-out branch, or the repository's default branch)")
	packageRegisterCmd.Flags().String("subdir", "", "Subdirectory of the repository that holds the package")
	packageRegisterCmd.Flags().String("notes", "", "Release notes added to the registry pull request")
	packageRegisterCmd.Flags().String("git-server-type", "", "Where the package is hosted: github, gitlab, bitbucket or bare-git (default: detected)")
	packageRegisterCmd.Flags().Bool("no-wait", false, "Submit the registration and return without waiting for the result")
	packageRegisterCmd.Flags().Int("poll-interval", 5, "Seconds between status checks while waiting")
	packageRegisterCmd.Flags().Int("timeout", 600, "Max seconds to wait for the registration to finish")
	_ = packageRegisterCmd.MarkFlagRequired("registry")
	packageCmd.AddCommand(packageSearchCmd, packageInfoCmd, packageDependencyCmd, packageDependentsCmd, packageRegisterCmd)
	registryConfigCmd.Flags().StringP("server", "s", "", "JuliaHub server")
	registryConfigAddCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	registryConfigAddCmd.Flags().StringP("file", "f", "", "Path to JSON config file (reads from stdin if omitted)")
	registryConfigUpdateCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	registryConfigUpdateCmd.Flags().StringP("file", "f", "", "Path to JSON config file (reads from stdin if omitted)")
	registryConfigCmd.AddCommand(registryConfigAddCmd, registryConfigUpdateCmd)
	registryPermissionListCmd.Flags().StringP("server", "s", "", "JuliaHub server")
	registryPermissionSetCmd.Flags().StringP("server", "s", "", "JuliaHub server")
	registryPermissionSetCmd.Flags().String("user", "", "Username to set permission for")
	registryPermissionSetCmd.Flags().String("group", "", "Group name to set permission for")
	registryPermissionSetCmd.Flags().String("privilege", "", "Privilege level: download or register")
	registryPermissionRemoveCmd.Flags().StringP("server", "s", "", "JuliaHub server")
	registryPermissionRemoveCmd.Flags().String("user", "", "Username to remove permission for")
	registryPermissionRemoveCmd.Flags().String("group", "", "Group name to remove permission for")
	registryPermissionCmd.AddCommand(registryPermissionListCmd, registryPermissionSetCmd, registryPermissionRemoveCmd)
	registryRegistratorCmd.Flags().StringP("server", "s", "", "JuliaHub server")
	registryRegistratorUpdateCmd.Flags().StringP("server", "s", "", "JuliaHub server")
	registryRegistratorUpdateCmd.Flags().StringP("file", "f", "", "Path to JSON config file (reads from stdin if omitted)")
	registryRegistratorCmd.AddCommand(registryRegistratorUpdateCmd)
	registryCmd.AddCommand(registryListCmd, registryConfigCmd, registryPermissionCmd, registryRegistratorCmd)
	projectCmd.AddCommand(projectListCmd)
	userListGQLCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	userCmd.AddCommand(userInfoCmd, userListGQLCmd)
	groupListGQLCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	groupCmd.AddCommand(groupListGQLCmd)
	groupListCmd.Flags().StringP("server", "s", "juliahub.com", "JuliaHub server")
	adminGroupCmd.AddCommand(groupListCmd)
	adminUserCmd.AddCommand(userListCmd)
	adminTokenCmd.AddCommand(tokenListCmd)
	credentialAddCmd.AddCommand(credentialAddTokenCmd, credentialAddSSHCmd, credentialAddGitHubAppCmd)
	credentialUpdateCmd.AddCommand(credentialUpdateTokenCmd, credentialUpdateSSHCmd, credentialUpdateGitHubAppCmd)
	credentialDeleteCmd.AddCommand(credentialDeleteTokenCmd, credentialDeleteSSHCmd, credentialDeleteGitHubAppCmd)
	adminCredentialCmd.AddCommand(credentialListCmd, credentialAddCmd, credentialUpdateCmd, credentialDeleteCmd)
	adminLandingCmd.AddCommand(landingShowCmd, landingUpdateCmd, landingRemoveCmd)
	adminCmd.AddCommand(adminUserCmd, adminTokenCmd, adminGroupCmd, adminCredentialCmd, adminLandingCmd)
	juliaCmd.AddCommand(juliaInstallCmd)
	runCmd.AddCommand(runSetupCmd)
	gitCredentialCmd.AddCommand(gitCredentialHelperCmd, gitCredentialGetCmd, gitCredentialStoreCmd, gitCredentialEraseCmd, gitCredentialSetupCmd)
	scanCmd.AddCommand(scanStatusCmd, scanResultsCmd)
	searchCmd.AddCommand(searchCodeCmd, searchSymbolsCmd, searchDocsCmd, searchPackagesCmd)

	rootCmd.AddCommand(authCmd, jobCmd, datasetCmd, projectCmd, packageCmd, registryCmd, userCmd, groupCmd, adminCmd, juliaCmd, cloneCmd, pushCmd, fetchCmd, pullCmd, runCmd, gitCredentialCmd, updateCmd, vulnCmd, scanCmd, searchCmd)
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
