# JuliaHub CLI (`jh`)

A command-line interface for interacting with JuliaHub, a platform for Julia computing that provides dataset management, job execution, project management, Git integration, and package hosting capabilities.

## Features

- **Authentication**: OAuth2 device flow authentication with JWT token handling
- **Dataset Management**: List, download, upload, and check status of datasets
- **Jobs**: Run Julia scripts, code or shell commands as batch jobs (optionally with a whole directory), follow their logs, wait for them, stop them, and download their results
- **Package Management**: Search and explore Julia packages across registries via REST API (GraphQL fallback), with dependency analysis
- **Registry Management**: List, add, and update Julia package registries
- **Project Management**: List and filter projects using GraphQL API
- **Git Integration**: Clone, push, fetch, and pull with automatic JuliaHub authentication
- **Julia Integration**: Install Julia and run with JuliaHub package server configuration
- **User Management**: Display user information, list users and groups
- **Vulnerability Scanning**: Scan Julia packages for known security vulnerabilities
- **Manifest Scanning**: Upload a `Manifest.toml` for a server-side Trivy vulnerability scan of its pinned dependencies
- **Search**: Search package source code (regex), symbol definitions and uses, and rendered documentation across the indexed packages, with `--json` output for scripts and agents
- **Administrative Commands**: Manage users, groups, tokens, credentials, and system resources (requires admin permissions)

## Installation

### Quick Install

#### Linux and macOS

Install the latest release automatically:

```bash
curl -sSfL https://raw.githubusercontent.com/JuliaComputing/jh/main/install.sh | sh
```

Or download and run the script manually:

```bash
wget https://raw.githubusercontent.com/JuliaComputing/jh/main/install.sh
chmod +x install.sh
./install.sh
```

**Options:**
- `--install-dir DIR`: Custom installation directory (default: `$HOME/.local/bin`)
- `--help`: Show help message

**Custom installation directory example:**
```bash
curl -sSfL https://raw.githubusercontent.com/JuliaComputing/jh/main/install.sh | sh -s -- --install-dir /usr/local/bin
```

#### Windows

**Option 1: PowerShell (Recommended)**

```powershell
# Download and run the PowerShell installer
Invoke-WebRequest -Uri "https://raw.githubusercontent.com/JuliaComputing/jh/main/install.ps1" -OutFile "install.ps1"; .\install.ps1; Remove-Item install.ps1
```

Or download and run manually:
```powershell
# Download the installer
Invoke-WebRequest -Uri "https://raw.githubusercontent.com/JuliaComputing/jh/main/install.ps1" -OutFile "install.ps1"

# Run the installer
.\install.ps1

# Clean up
Remove-Item install.ps1
```

**Option 2: Command Prompt (CMD)**

```cmd
curl -L "https://raw.githubusercontent.com/JuliaComputing/jh/main/install.bat" -o install.bat && install.bat && del install.bat
```

Or download and run manually:
```cmd
curl -L "https://raw.githubusercontent.com/JuliaComputing/jh/main/install.bat" -o install.bat
install.bat
del install.bat
```

**Windows Installation Notes:**
- PowerShell script supports custom install directory: `.\install.ps1 -InstallDir "C:\tools\bin"`
- PowerShell script can automatically add to PATH: will prompt unless you use `-NoPrompt`
- For automated installs: `.\install.ps1 -NoPrompt` (won't add to PATH automatically)
- Default install location: `%USERPROFILE%\.local\bin`
- CMD script requires curl (available in Windows 10 1803+ and Windows 11)
- After installation, restart your terminal or run `refreshenv` to use `jh` command

### Download Binary Manually

Download the latest release from the [GitHub releases page](https://github.com/JuliaComputing/jh/releases).

Available for:
- Linux (amd64, arm64)
- macOS (amd64, arm64)
- Windows (amd64, arm64)

### Build from Source

```bash
git clone https://github.com/JuliaComputing/jh
cd jh
go build -o jh .
```

## Quick Start

1. **Authenticate with JuliaHub:**

   ```bash
   jh auth login
   ```

2. **List your datasets:**

   ```bash
   jh dataset list
   ```

3. **List your projects:**

   ```bash
   jh project list
   ```

4. **Clone a project:**

   ```bash
   jh clone username/project-name
   ```

5. **Setup Git credential helper** (recommended for seamless Git operations):
   ```bash
   jh git-credential setup
   # Now you can use standard Git commands with JuliaHub repositories
   git clone https://juliahub.com/git/projects/uuid.git
   ```

## Commands

### Authentication (`jh auth`)

- `jh auth login` - Login to JuliaHub using OAuth2 device flow
  - `jh auth login -s yourinstall` to login to yourinstall.juliahub.com
  - `jh auth login --with-token < token.toml` - Store a long-term token (the JWT, or the `token.toml` an administrator downloads from Admin → Token) instead of logging in interactively; it is used as is and never refreshed
- `jh auth refresh` - Refresh authentication token
  - `jh auth refresh -s yourinstall` to refresh the login for yourinstall.juliahub.com, whichever server is active
- `jh auth status` - Show authentication status
- `jh auth env` - Print environment variables for authentication

### Dataset Management (`jh dataset`)

- `jh dataset list` - List all accessible datasets
- `jh dataset download <dataset-id> [version] [local-path]` - Download a dataset
- `jh dataset upload [dataset-id] <file-path>` - Upload a dataset
- `jh dataset status <dataset-id> [version]` - Show dataset status

### Jobs (`jh job`)

- `jh job submit [script.jl | -]` - Run a script, `-e` code or a `--command` shell command as a batch job; `--bundle DIR` uploads a directory to run in, `--results PATH` uploads a file or directory as the result, `--node` or `--cpu`/`--memory` pick the machine, `--image` the Julia version, `--nodes` with `--mpi` a multi-node MPI job, `--wait`/`--follow` wait for it (`--json` for scripts); `--port N` serves the job's web app or API at its own https:// address (`--access me|users|password|public`, `--dns-prefix`)
- `jh job list` - List your recent jobs (`--limit`, `--json`)
- `jh job status <job-name>` - Show a job's status, resources, timing and events (`--json` prints the server's document)
- `jh job wait <job-name>` - Wait for a job to finish; exits 1 unless it completed
- `jh job logs <job-name>` - Print a job's log (`-f` to follow, `--tail N`, `--timestamps`)
- `jh job kill <job-name>` - Stop a job
- `jh job nodes` / `jh job images` - The machines and images jobs can run on
- `jh job usage` - Show your active jobs, and the vCPUs and GPUs allocated to them, against your compute limits (`--json` for scripts; needs a JuliaHub version that reports compute usage)
- `jh job result list <job-name>` - List a job's result files (`--all` for every job file, `--json` for scripts)
- `jh job result download <job-name> [file-name]` - Download one or all result files (`-o` destination, `--force` to overwrite, `--type` for other job file types)

### Package Management (`jh package`)

- `jh package search [search-term]` - Search for Julia packages
  - Default: Shows Name, Registry, Owner, Version, and Description
  - `jh package search --verbose` - Show detailed package information including UUID, repository, tags, stars, docs, and license
  - `--registries <names>` - Filter by registry names (comma-separated, e.g. `General,MyRegistry`)
  - `--limit <n>` - Maximum results to return (default: 10)
  - `--offset <n>` - Number of results to skip
  - `--json` - Print only `{"results": [...], "total": N}` on stdout (also available as `jh search packages`)
- `jh package info <package-name>` - Get detailed information about a specific package (exact name match, case-insensitive): the listing fields (owner, stars, license, latest version, downloads over the last 30 days, app/Dyad type) plus the stable version's homepage, release date, dependency and dependent counts, contributors and docs build type
  - `jh package info --registries General` - Search in specific registries only
  - `jh package info --json` - Print only `{"results": [...], "total": N}` on stdout
- `jh package dependency <package-name>` - List package dependencies
  - Default: Shows up to 10 direct dependencies (NAME, REGISTRY, UUID, VERSIONS)
  - `jh package dependency --indirect` - Include both direct and indirect dependencies
  - `jh package dependency --registry General` - Specify registry to use
  - `jh package dependency --short` - Print one line: `JuMP  v1.32.1 · General: 9 direct · 40 indirect · 49 total dependencies`
  - `jh package dependency --json` - Print only `{"name", "version", "registry", "dependencies": [...]}` on stdout (`--indirect` adds the indirect ones)
- `jh package dependents <package-name>` - List packages that depend on a package (reverse dependencies)
  - Default: Prints direct/indirect/total counts and lists the direct dependents (NAME, REGISTRY, UUID)
  - `jh package dependents --indirect` - Also list indirect dependents
  - `jh package dependents --registry General` - Specify registry to use
  - `jh package dependents --short` - Print one line: `JuMP  v1.32.1 · General: 335 direct · 94 indirect · 429 total dependents`
  - `jh package dependents --json` - Print only `{"name", "version", "registry", "direct", "indirect", "total", "dependents": [...]}` on stdout; the counts always cover every dependent, `dependents` lists the indirect ones only with `--indirect`
- `jh package register --registry <name> [repo-url]` - Register a new package version in a JuliaHub registry (opens the registry pull/merge request, like the web UI's Register Packages page) and wait for the result
  - Without `repo-url`, uses the current git checkout: its `origin` remote and checked-out branch. SSH remotes (`git@host:org/Pkg.jl`, `ssh://git@host/...`) are registered as `https://host/...`, since the registrator does not accept a user in the URL
  - `jh package register --branch <branch>` - Branch to register (on a detached HEAD the registrator uses the default branch)
  - `jh package register --subdir <dir>` / `--notes <text>` - Package subdirectory and release notes
  - `jh package register --git-server-type gitlab` - Where the package is hosted (`github`, `gitlab`, `bitbucket`, `bare-git`); detected for github.com, gitlab.com and bitbucket.org, otherwise the registry's own type
  - `jh package register --no-wait` - Submit and return; `--poll-interval` / `--timeout` tune the wait (default 5 s / 600 s)

### Registry Management (`jh registry`)

- `jh registry list` - List all package registries on JuliaHub
  - Default: Shows only UUID and Name
  - `jh registry list --verbose` - Show detailed registry information including owner, creation date, package count, and description
- `jh registry config <name>` - Show the full JSON configuration for a registry
- `jh registry config add` - Add a new registry (JSON payload via stdin or `--file`)
- `jh registry config update` - Update an existing registry (same JSON schema as add, same flags)
- `jh registry permission list <registry>` - List permissions for a registry
- `jh registry permission set <registry> --user|--group <name> --privilege download|register` - Add or update a permission
- `jh registry permission remove <registry> --user|--group <name>` - Remove a permission


### Project Management (`jh project`)

- `jh project list` - List all accessible projects
- `jh project list --user` - List only your projects
- `jh project list --user <username>` - List specific user's projects

### Git Credential Helper (Recommended)

- `jh git-credential setup` - Configure Git to use JuliaHub authentication
- After setup, use standard Git commands: `git clone`, `git push`, `git pull`

### Git Operations

- `jh clone <username/project> [local-path]` - Clone a JuliaHub project by username/project name
- `jh push [git-args...]` - Push with authentication
- `jh fetch [git-args...]` - Fetch with authentication
- `jh pull [git-args...]` - Pull with authentication

`push`, `fetch` and `pull` send your login to the active server only (or the one given with `-s`). With a remote on any other host they run as plain `git` does.

### Julia Integration

- `jh julia install` - Install Julia programming language
- `jh run [-- julia-args...]` - Run Julia with JuliaHub configuration
- `jh run setup` - Setup JuliaHub credentials for Julia without starting Julia

### User Information (`jh user`)

- `jh user info` - Show detailed information about the logged-in user
- `jh user list` - List all users (`<name> (<username>)` format, via GraphQL)

### Group Information (`jh group`)

- `jh group list` - List all groups (one per line, via GraphQL)

### Administrative Commands (`jh admin`)

#### User Management
- `jh admin user list` - List all users (requires appropriate permissions)
  - Default: Shows `<name> (<email>)` per line
  - `jh admin user list --verbose` - Show detailed user information including UUID, groups, and features

#### Group Management
- `jh admin group list` - List all groups via REST API (requires appropriate permissions)

#### Token Management
- `jh admin token list` - List all tokens (requires appropriate permissions)
  - Default: Shows only Subject, Created By, and Expired status
  - `jh admin token list --verbose` - Show detailed token information including signature, creation date, expiration date (with estimate indicator)

#### Credential Management
- `jh admin credential list` - List all credentials (tokens, SSH keys, GitHub Apps)
  - `jh admin credential list --verbose` - Show detailed info including token metadata (account, expiry, scopes, rate limit) and SSH host keys
- `jh admin credential add token <JSON>` - Add a token credential
- `jh admin credential add ssh <JSON>` - Add SSH key credentials
- `jh admin credential add github-app <JSON>` - Add a GitHub App credential
- `jh admin credential update token <JSON>` - Update an existing token credential
- `jh admin credential update ssh <JSON>` - Update an SSH credential by 1-based index
- `jh admin credential update github-app <JSON>` - Update an existing GitHub App credential
- `jh admin credential delete token <name>` - Delete a token credential
- `jh admin credential delete ssh <index>` - Delete an SSH credential by 1-based index
- `jh admin credential delete github-app <app-id>` - Delete a GitHub App credential

All `add` and `update` commands accept JSON as a positional argument or from stdin:
```bash
jh admin credential add token '{"name":"MyToken","url":"https://github.com","value":"ghp_xxxx"}'
echo '{"name":"MyToken","url":"https://github.com","value":"ghp_xxxx"}' | jh admin credential add token
```

#### Landing Page Management
The landing page is the markdown "Welcome" (greeter) card of the home page layout, the one edited under Administrator → Settings → Custom Landing Page. These commands edit only that card via the homepage layout API (`/api/v1/ui/layout/homepage`) and leave the rest of the layout untouched.

- `jh admin landing-page show` - Print the current landing page markdown (reports "No custom content set" when the layout has no Welcome card)
- `jh admin landing-page update <markdown-content>` - Set the landing page markdown (adds a Welcome card as the first row if the layout has none)
  - `jh admin landing-page update --file landing.md` - Read content from a file
  - `cat landing.md | jh admin landing-page update` - Read content from stdin
- `jh admin landing-page remove` - Remove the Welcome card from the home page layout

### Vulnerability Scanning (`jh vuln`)

- `jh vuln <package-name>` - Show known vulnerabilities for a Julia package
  - Defaults to the latest stable version (fetched from the registry); only shows advisories where that version is affected
  - `--version <ver>` - Check a specific version instead of the latest
  - `--registry <name>` - Registry to use for version lookup (default: `General`)
  - `--advisory <id>` - Filter to a specific advisory ID (e.g. a CVE or GHSA identifier)
  - `--all` - Show all advisories regardless of whether the queried version is affected
  - `--verbose` / `-v` - Show additional details: aliases, published/modified dates, and references
  - Advisory IDs are clickable links to the JuliaLang SecurityAdvisories repository
  - Each advisory shows: severity scores, affected status, full summary, affected versions, and version ranges

### Manifest Scanning (`jh scan`)

- `jh scan [path]` - Upload a `Manifest.toml` (and the sibling `Project.toml` when present), queue a Trivy vulnerability scan, and (by default) poll until it finishes
  - `path` may be a directory (looks for `Manifest.toml` and `Project.toml` inside) or a manifest file; defaults to the current directory
  - `--project <path>` - Use an explicit `Project.toml` instead of the auto-detected sibling
  - `--no-project` - Skip the `Project.toml` even if a sibling exists
  - `--tool <id>` - Static analysis tool id (default: `juliahub-trivy`)
  - `--no-wait` - Submit and return immediately, printing only the `run_uuid`
  - `--csv` - Request results as CSV (negotiated via the `Accept` header; ignored with `--no-wait`)
  - `--output <file>` / `-o` - Write the results to a file instead of stdout
  - `--poll-interval <sec>` - Poll cadence while waiting (default: 3)
  - `--timeout <sec>` - Max seconds to wait for the scan (default: 600)
  - The `run_uuid` is printed up front, so Ctrl+C during polling leaves the scan running on the server; resume with `jh scan status` / `jh scan results`
- `jh scan status <run-uuid>` - Show lifecycle status (`staging`, `initiated`, `queued`, `completed`, `failed`) plus tool/timing info and any failure reason
- `jh scan results <run-uuid>` - Fetch results for a finished scan
  - `--csv` - CSV output instead of JSON
  - `--output <file>` / `-o` - Write to a file instead of stdout

### Search (`jh search`)

Search the Julia packages indexed on JuliaHub. Every subcommand takes `--json`, which prints only a JSON document on stdout (notes and errors go to stderr), so the output can be consumed directly by scripts and by tool-calling agents.

- `jh search code <pattern>` - Regular-expression (RE2) search over package source files; one result per matching line with package, registry, `file:line` and the line text
  - `--package <name|uuid>` - Restrict to a package (repeatable; names are resolved to UUIDs via the package catalogue)
  - `--registry <name>` - Restrict to a registry (repeatable)
  - `--path <regex>` - Only search files whose path matches
  - `--ignore-case` - Case-insensitive match
  - `--limit <n>` - Maximum number of results (default: the server's)
  - `--json` - `{"results": [...], "truncated": bool, "unavailable": [...]}`; `unavailable` (omitted when every registry answered) lists registries whose results are missing because the service they are searched through could not be reached
- `jh search symbols <name>` - Find where a function, type, macro or module is defined and used
  - `--type <kind>` - `function`, `type`, `macro` or `module` (repeatable)
  - `--usage <kind>` - `define` or `use` (repeatable)
  - `--package`, `--registry`, `--limit`, `--json` as for `code`
- `jh search docs <query>` - Natural-language search over rendered package documentation; results are packages ranked by score with their matching sections
  - `--threshold <x>` - Keep results scoring at least `x` (0-1) times the best result's score
  - `--strict-phrase` / `--strict-phrase=false` - Require the query as a phrase / match its words separately (default: the server's setting, strict on a default install)
  - `--package`, `--registry`, `--limit`, `--json` as for `code`
- `jh search packages [search-term]` - The package catalogue search (same as `jh package search`), with `--registries`, `--limit`, `--offset`, `--verbose` and `--json` (`{"results": [...], "total": N}`)
- `--server` / `-s` accepts a JuliaHub host as elsewhere, or a full URL such as `--server http://localhost:4446` to point `code`/`symbols`/`docs` at a locally running search service (no stored login required; the request is sent unauthenticated with a note on stderr, and `--package` must then be given as a UUID). The stored token is only ever sent over `https://`, or over `http://` to a loopback host; a plain-http URL on any other host gets an unauthenticated request and a note
- Older JuliaHub installs expose only the legacy search routes; the CLI detects this and falls back to them automatically. In human-readable mode `note: results truncated (search stopped early)` on stderr means the server stopped before exhausting the index; `note: results from <registries> are missing: ...; try again later` means results from those registries are missing because the service they are searched through could not be reached

### Update (`jh update`)

- `jh update` - Check for updates and automatically install the latest version
- `jh update --force` - Force update even if current version is newer than latest release

## Configuration

`~/.juliahub` (0600) records the active server. The login for each server is stored where Julia's Pkg keeps it, `<depot>/servers/<server>/auth.toml` (the depot is the first entry of `JULIA_DEPOT_PATH`, else `~/.julia`), so `jh` and Julia share one set of tokens and either can refresh them. The login therefore follows `JULIA_DEPOT_PATH`, as Pkg's does. `jh auth login` warns when `JULIA_DEPOT_PATH` puts the login somewhere other than `~/.julia`. A login stored in `~/.juliahub` by an older `jh` is moved into `~/.julia` the first time it is read (a usable existing `auth.toml` is kept instead; one that does not parse, or is expired without a refresh token, is replaced); while `JULIA_DEPOT_PATH` points elsewhere it stays in `~/.juliahub` (and `jh run` gives Julia a copy, as before).

Default server: `juliahub.com`

Commands go to the active server unless `--server` / `-s` names another, and always use the login for the server they go to; a login is never sent to a different server. `jh auth login -s <server>` logs in to a server and makes it the active one; logins to other servers are kept.

### Non-interactive use (CI)

In CI, give `jh` a JuliaHub **long-term token** through the environment instead of logging in. An administrator creates one under Admin → Token for the account the job should act as, and downloads it as `token.toml`.

| Variable | Meaning |
| --- | --- |
| `JULIAHUB_TOKEN` | The token: the `id_token` value from `token.toml`, or the whole file's content |
| `JULIAHUB_TOKEN_FILE` | Path to `token.toml` (or to a file holding the token), e.g. a GitLab "file" CI variable. `JULIAHUB_TOKEN` wins if both are set |
| `JULIAHUB_SERVER` | The server the token is for, e.g. `juliahub.example.com` (`JULIAHUB_HOST` also works; `JULIAHUB_SERVER` wins). Default: the token's issuer, else `JULIA_PKG_SERVER` (unless it is `pkg.julialang.org`) |

A token in the environment takes precedence over the stored login, which is then not read and never replaced, and works with every command. It is only sent to the server it is for: a command with `-s` naming a different server fails. When the token's issuer is not the server itself (for example, servers that sign in through `auth.juliahub.com`), set `JULIAHUB_SERVER`. It is only for `jh` itself and is never written anywhere: `jh run` and `jh run setup` warn that it is not passed to Julia, which uses the stored login in `<depot>/servers/<server>/auth.toml` if there is one. `jh auth status` shows where the token came from. Long-term tokens are not refreshed: when one expires, `jh` says so and a new token is needed.

```bash
export JULIAHUB_SERVER=juliahub.example.com
export JULIAHUB_TOKEN="$(cat token.toml)"
jh auth status
jh registry list
```

## Examples

### Dataset Operations

```bash
# List datasets
jh dataset list

# Download latest version of a dataset
jh dataset download my-dataset

# Download specific version
jh dataset download username/dataset-name v2

# Upload new dataset
jh dataset upload --new ./my-data.tar.gz

# Upload new version to existing dataset
jh dataset upload my-dataset ./updated-data.tar.gz
```

### Job Submission

```bash
# Run a script in its directory's environment (Project.toml + Manifest.toml are sent along)
jh job submit train.jl

# Pick a machine, raise the time limit, and print the log until the job ends
jh job submit --cpu 8 --memory 32 --time-limit 4h --follow train.jl

# Run on another Julia version (see 'jh job images'; NAME:TAG works too)
jh job submit --image "Julia 1.10" train.jl

# Upload a directory, run a shell command inside it, and keep its output directory as the result
# (uploaded as output.tar.gz, even when the command fails)
jh job submit --bundle ./run1 --command './run.sh' --results output --wait
jh job result download <job-name> output.tar.gz

# Serve a web app or API: the job listens on 0.0.0.0:8000 and is reachable at the printed URL
# (only by you by default; --access users|password|public widens that, and the password
# for --access password is read from $JULIAHUB_JOB_PASSWORD). It runs until stopped.
jh job submit --bundle ./app --port 8000 --time-limit unlimited app.jl
jh job kill <job-name>

# A multi-node MPI job: run.jl starts on the main node once the 3 worker nodes are up and
# launches the ranks itself, e.g. run(`$(MPI.mpiexec()) -n 4 $(Base.julia_cmd()) --project ranks.jl`)
jh job submit --nodes 4 --mpi --bundle ./mpi-run run.jl --follow

# Scripted use
job=$(jh job submit --json script.jl | jq -r .job_name)
jh job wait "$job" && jh job result download "$job"
jh job status --json "$job" | jq -r .status
jh job logs -f "$job"
jh job kill "$job"
```

### Job Result Operations

When a job finishes, JuliaHub uploads the files the job wrote to the directory in `ENV["JULIAHUB_RESULTS_UPLOAD_DIR"]` (older job images upload the single file whose path the job set in `ENV["RESULTS_FILE"]`). Jobs started with `jh job submit --results PATH` upload `PATH` this way, even when they fail. Results are limited to 5 GiB per job.

```bash
# Check your compute usage against your limits (e.g. before submitting a job)
jh job usage
jh job usage --json | jq '.vcpus.limit - .vcpus.used'

# List a job's result files
jh job result list jr-abc123xyz

# List every file attached to the job, with its type
jh job result list --all jr-abc123xyz

# Download all result files into the current directory
jh job result download jr-abc123xyz

# Download one result file to a specific path (e.g. to reuse a previous run's output)
jh job result download jr-abc123xyz results.tar.gz -o previous-run.tar.gz

# Download into a directory, overwriting existing files
jh job result download jr-abc123xyz -o results/ --force
```

### Package Operations

```bash
# Search for packages by name
jh package search dataframes

# Search with verbose output
jh package search --verbose plots

# Filter by registry
jh package search --registries General optimization

# Limit and paginate results
jh package search --limit 20 --offset 0 ml

# Get detailed info about a specific package
jh package info DataFrames
jh package info Plots --registries General

# List package dependencies
jh package dependency DataFrames              # Shows up to 10 direct dependencies
jh package dependency DataFrames --indirect   # Includes indirect dependencies
jh package dependency CSV --registry General  # Use specific registry

# List reverse dependencies (dependents)
jh package dependents JuMP                    # Counts, plus the direct dependents
jh package dependents JuMP --indirect         # Also lists indirect dependents

# Register a new version (run inside the package's git checkout)
jh package register --registry MyRegistry
jh package register -r MyRegistry https://github.com/org/MyPkg.jl --branch main --notes "Bug fixes"
jh package register -r MyRegistry https://git.example.com/team/MyPkg.jl --git-server-type gitlab --no-wait
```

### Registry Operations

```bash
# List all registries (UUID and Name only)
jh registry list

# List registries with detailed information
jh registry list --verbose

# List registries on custom server
jh registry list -s yourinstall

# Show full configuration for a registry
jh registry config JuliaSimRegistry
jh registry config JuliaSimRegistry -s nightly.juliahub.dev

# Add a registry (JSON via stdin or --file)
echo '{
  "name": "MyRegistry",
  "license_detect": true,
  "artifact": {"download": true},
  "docs": {"download": true, "docgen_check_installable": false, "html_size_threshold_bytes": null},
  "metadata": {"download": true},
  "pkg": {"download": true, "static_analysis_runs": []},
  "enabled": true, "display_apps": true, "owner": "", "sync_schedule": null,
  "download_providers": [{
    "type": "cacheserver", "host": "https://pkg.juliahub.com",
    "credential_key": "JC Auth Token"
  }]
}' | jh registry config add

# Or use a file
jh registry config add --file registry.json

# Update an existing registry (same JSON schema, registry identified by "name" field)
jh registry config update --file registry.json
```

### Project Operations

```bash
# List all projects you have access to
jh project list

# List only your projects
jh project list --user

# List projects by specific user
jh project list --user alice
```

### User and Group Operations

```bash
# List users (GraphQL)
jh user list

# List groups (GraphQL)
jh group list
```

### Administrative Operations

```bash
# List all users (requires admin permissions)
jh admin user list

# List users with detailed information
jh admin user list --verbose

# List all groups via REST (requires admin permissions)
jh admin group list

# List all tokens (requires admin permissions)
jh admin token list

# List tokens with detailed information including signatures and dates
jh admin token list --verbose

# List tokens on custom server
jh admin token list -s yourinstall

# Use specific timezone for date display
TZ=America/New_York jh admin token list --verbose

# List credentials
jh admin credential list
jh admin credential list --verbose

# Add a token credential (JSON as argument or via stdin)
jh admin credential add token '{"name":"MyGHToken","url":"https://github.com","value":"ghp_xxxx"}'

# Add SSH credentials (private key from file)
jh admin credential add ssh '{"host_key":"github.com ssh-ed25519 AAAA...","private_key_file":"/home/user/.ssh/id_ed25519"}'

# Add a GitHub App credential
jh admin credential add github-app '{"app_id":"12345","url":"https://github.com/my-org","private_key_file":"app.pem"}'

# Update a token's URL (partial update — only supply fields to change)
jh admin credential update token '{"name":"MyGHToken","url":"https://github.com/new-org"}'

# Update an SSH key by index (use list to find the index)
jh admin credential update ssh '{"index":1,"private_key_file":"/home/user/.ssh/new_key"}'

# Delete credentials
jh admin credential delete token MyGHToken
jh admin credential delete ssh 1
jh admin credential delete github-app 12345
```

### Landing Page Operations

```bash
# Show current custom landing page
jh admin landing-page show

# Set landing page from inline markdown
jh admin landing-page update '# Welcome to JuliaHub'

# Set landing page from a file
jh admin landing-page update --file landing.md

# Set landing page from stdin
cat landing.md | jh admin landing-page update

# Remove the custom landing page (drops the Welcome card from the home page layout)
jh admin landing-page remove
```

### Vulnerability Scanning

```bash
# Scan latest stable version (only shows advisories where it is affected)
jh vuln MbedTLS_jll

# Scan a specific version
jh vuln MbedTLS_jll --version 2.28.1010+0

# Show all advisories regardless of affected status
jh vuln MbedTLS_jll --all

# Filter to a specific advisory
jh vuln MbedTLS_jll --advisory JLSEC-2025-232

# Show extra details (aliases, dates, references)
jh vuln MbedTLS_jll --verbose

# Use a non-General registry for version lookup
jh vuln MyPkg --registry MyRegistry

# Scan against a custom server
jh vuln SomePackage -s nightly.juliahub.dev
```

### Manifest Scanning

```bash
# Scan the Manifest.toml + Project.toml in the current directory; polls until done
jh scan

# Scan the manifest from a specific project directory
jh scan ./my-project

# Use an explicit manifest file and override the Project.toml path
jh scan Manifest.toml --project=Project.toml

# Write CSV results to a file instead of JSON on stdout
jh scan --csv --output results.csv

# Submit the scan and return immediately (prints just the run_uuid)
jh scan --no-wait

# Check the status of an earlier scan (e.g. after Ctrl+C or --no-wait)
jh scan status <run-uuid>

# Pull results for a finished scan
jh scan results <run-uuid>
jh scan results <run-uuid> --csv --output results.csv
```

### Search

```bash
# Regex search over package source; restrict to two packages and a registry
jh search code "@kwdef" --package DataFrames --package CSV --registry General

# Only files under src/, case-insensitive, at most 20 hits
jh search code "todo" --path "^src/" --ignore-case --limit 20

# Where is the DataFrame type defined?
jh search symbols DataFrame --type type --usage define

# Every use of the @time macro
jh search symbols @time --type macro --usage use --limit 50

# Documentation search, five best packages
jh search docs "read a CSV file into a DataFrame" --limit 5

# Package catalogue search under the search group
jh search packages dataframes --registries General

# Machine-readable output for scripts and agents: only JSON on stdout
jh search code "function innerjoin" --json | jq '.results[] | .packagename + " " + .file'
jh search packages plots --json | jq '.results[0].uuid'

# Point the code/symbols/docs commands at a local search service
jh search code "foo" --server http://localhost:4446 --package a93c6f00-e57d-5684-b7b6-d8193f3e46c0
```

### Git Workflow

```bash
# Option 1: Use JuliaHub CLI wrapper commands (resolves uuids for you)
jh clone alice/my-project
cd my-project
# Make changes...
jh push

# Option 2: Use Git credential helper (recommended)
jh git-credential setup
git clone https://juliahub.com/git/projects/uuid
cd my-project
# Make changes...
git push
```

Note: It's recommended to use the git-credential helper, but you can still
clone using `jh clone username/project-name`; otherwise you need the project's uuid

### Julia Workflow

```bash
# Install Julia (if not already installed)
jh julia install

# Setup JuliaHub credentials only
jh run setup

# Start Julia REPL with JuliaHub configuration
jh run

# Run a Julia script
jh run -- script.jl

# Execute Julia code directly
jh run -- -e "println(\"Hello from JuliaHub!\")"

# Run Julia with project and multiple threads
jh run -- --project=. --threads=4 script.jl
```

Note: Arguments after `--` are passed directly to Julia. The `jh run` command:
1. Sets up JuliaHub credentials in `$JULIA_DEPOT_PATH/servers/<server>/auth.toml` (or `~/.julia/servers/<server>/auth.toml` if `JULIA_DEPOT_PATH` is not set)
2. Configures `JULIA_PKG_SERVER` environment variable
3. Starts Julia with your specified arguments

## Architecture

- **Built with Go** using the Cobra CLI framework
- **Authentication**: OAuth2 device flow with JWT token management
- **APIs**: REST API for datasets and package search/info (primary); GraphQL API for projects, user info, package search/info fallback, and package dependency lookup
- **Git Integration**: Seamless authentication via HTTP headers or credential helper
- **Cross-platform**: Supports Windows, macOS, and Linux

## Development

### Build and Test

```bash
# Run tests
go test ./...

# Build
go build -o jh .

# Code quality checks
go fmt ./...
go vet ./...
```

### Contributing

1. Fork the repository
2. Create a feature branch
3. Make changes with tests
4. Run `go fmt ./...` and `go vet ./...`
5. Submit a pull request

### Releasing

To create a new release:

1. Create and push a version tag:

   ```bash
   git tag v1.0.0
   git push origin v1.0.0
   ```

2. GitHub Actions will automatically:

   - Build binaries for all platforms
   - Create a GitHub release with the binaries
   - Include version information in the binaries

3. Version information is embedded in binaries:
   ```bash
   jh --version  # Shows version, commit, and build date
   ```
