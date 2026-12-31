# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

This is a Go-based CLI tool for interacting with JuliaHub, a platform for Julia computing. The CLI provides commands for authentication, dataset management, registry management, package management, project management, user information, token management, registry credential management, landing page management, vulnerability scanning, Git integration, and Julia integration.

## Architecture

The application follows a command-line interface pattern using the Cobra library with a modular file structure:

- **main.go**: Core CLI structure with command definitions and configuration management
- **auth.go**: OAuth2 device flow authentication with JWT token handling
- **envtoken.go**: Non-interactive auth with a long-term token: `JULIAHUB_TOKEN` (the JWT or a whole `token.toml`) or `JULIAHUB_TOKEN_FILE` (path), server from `JULIAHUB_SERVER`, else `JULIAHUB_HOST`, else the token's `iss` (`https://<server>/dex`, `auth.` stripped), else `JULIA_PKG_SERVER` (skipped for `*pkg.julialang.org`; notes on stderr once), else `~/.juliahub`. `readStoredToken` and `readConfigFile` return the env token / its server first (`storedTokenFromEnv`), so every command uses it; `~/.juliahub` is then not read for the token and never written (`readStoredTokenFile` / `readConfigFileServer` are the file-only readers). `StoredToken.Source` names the env source (shown by `jh auth status`). No refresh: an expired env token fails with `errExpiredUnrefreshable`. `jh auth login --with-token` (`loginWithToken`) reads a JWT or `token.toml` from stdin, refuses an expired one, and stores it in `~/.juliahub` with no refresh token (server: `-s`, else issuer, else configured)
- **jobsubmit.go**: `jh job submit` through `POST /api/v1/jobs` (multipart: `product_name` (default `standard-batch`), `node`, `node_count`, `node_process_per`, `worker_pool_type` (`elastic` for `--elastic`, `mpi` for `--mpi`: a multi-node MPI job, which needs `--nodes` ≥ 2 and excludes `--elastic` and `--min-workers`; the server sets `JULIAHUB_MPI`, the hostfile and the MPI launcher env for the job's own `mpiexec`), `worker_min_required`, `image_name`, `alias`, `user_env` (JSON), `limit_type`/`limit_value` (whole hours), files `file_code_jl`, `file_project_toml`, `file_manifest_toml`, `file_artifacts_toml`, and `file_appbundle_info` JSON) → `{"message","data":{"job_name"}}`; errors are `{"message"}`. Unset options are omitted so the server's defaults apply. Without `--node` the smallest CPU-only node of `GET /api/v1/config/compute/nodes` that fits `--cpu`/`--memory` (`selectComputeNode`; with a GPU `--image`, the GPU node with the fewest GPUs; node `memory` may be fractional). Without `--bundle` the code goes as `file_code_jl` with the `--project` environment (default: the script's dir, or cwd for `-e`/stdin, when it has a project file); of several manifests the one the job's Julia uses is sent as `Manifest.toml` (`jobManifestFor`: `Manifest-vX.Y.toml` when the `--image`'s display name or tag gives Julia X.Y (`imageJuliaVersion`), else the unversioned one, else with the version unknown the newest versioned one), with a note on stderr. `--bundle DIR` tars DIR (symlinks resolved first) under one top-level `appbundle/` dir (`buildAppbundle`: skips `.git`, directory symlinks, dangling symlinks and special files with a warning; fails when nothing is left; adds an empty Project.toml when DIR has no project file, and an empty Manifest.toml only then and when DIR has no manifest of any name) into a temp file that is removed right after the upload, or on Ctrl+C (`bundleAndUpload`), gets a presigned URL from `GET /jobs/appbundle_upload_url` (legacy envelope `{"success","message":{"upload_url"}}`), PUTs it without Authorization, and submits `file_appbundle_info` (`file_size` is an int32 server-side, so ≤ 2 GiB). With `--bundle`, `--command` or `--results` the job runs a generated Julia driver (`jobDriverCode`): `cd` into `appbundle/` when started in its parent, `RESULTS_FILE` from `JH_JOB_RESULTS` made absolute; in a `finally`, the results go to `$JULIAHUB_RESULTS_UPLOAD_DIR` (a file copied, a directory packed as `<name>.tar.gz`) because current runtimes upload only what is in that directory and ignore `RESULTS_FILE` set inside the job; without it (older runtimes) `RESULTS_FILE` points at the file or the packed `.tar.gz` next to the directory. The job body is `sh -c $JH_JOB_COMMAND`, `include` of a script inside the bundle, or `include_string` of the hex-encoded code. The job's workspace is `/home/jrun/workspace`, with the bundle extracted directly into it. `--image` takes `KEY`, `KEY:TAG` (an image's `image_key_name` and `image_tag`; untagged images are each key's default) or a display name such as `Julia 1.10`, resolved against the product's images (`resolveJobImage`; a display name shared by CPU and GPU images picks by the node's GPUs) and sent as `image_name`/`image_tag`. `jh job nodes` / `jh job images` (`GET /api/v1/config/compute/products`). `--port N` (1025-9008, 9010-23399, 23500-32767; `isValidExposedPort`) exposes the job's HTTP server: sent as `interactive_port`, with `--access` me/users/password/public → `interactive_authentication` me/juliahub/password/none (omitted → server default `me`), the password from `$JULIAHUB_JOB_PASSWORD` (`interactive_password`, 8-32 chars; never a flag) and `--dns-prefix` → `interactive_dns_prefix` (`validDNSPrefix`). The server silently ignores these for a product whose `configurable_features.port` is false, so `exposedPortProduct` switches to the batch product's interactive twin (`distributed-interactive`, `userinput`, port configurable, same image set: `standard-batch` → `standard-interactive`) and `checkExposeFeatures` refuses `--access`/`--dns-prefix` the product would ignore. The job is not given `PORT` in its environment. After submission the URL is the job's `proxy_link` (`fetchJobAppURL`; reserved at submit, serves once Running), printed and added to `--json` as `url`
- **jobstatus.go**: `jh job status` (`GET /api/v1/jobs/{job}`; `--json` passes the server's document through), `kill` (`DELETE /api/v1/jobs/{job}`), `list` (`GET /juliaruncloud/get_jobs?limit=N`, ≤ 2000, a JSON array or a `{"success":false,"message"}` envelope at 200; admins get every user's jobs, `is_owner` false on others' → USER column), `wait` and `logs` (`GET /api/v1/logs/jobs/{job}?log_out_type=json&response_format=json&direction=forward|backward&event_id=N&nentries=N`: entries oldest first in either direction, `eventId` is the paging anchor, `{"_meta":true,"end":"bottom"}` only once a finished job's log is read to its end, and only minutes after the job finished; log lines lag the job status by seconds, so `--follow` stops after the runtime's `Julia exited with status` line (plus one more fetch a second later for the runner's trailing lines), else after `jobLogDrainPolls` empty polls once the job is terminal; an empty output line arrives with `message` set to the JSON-encoded record (`isRawLogRecord`) and is printed blank; servers ignoring `response_format` send the array as a JSON string). Terminal statuses: `SubmitFailed`, `Failed`, `Stopped`, `Completed`. `jobClient` gets the token per request (`ensureValidToken` refreshes a refreshable token `tokenRefreshMargin` = 1 min before it expires) so long waits and uploads survive token expiry; polls retry network errors, 5xx and 401 up to `maxStatusPollFailures` in a row (`isRetryableJobPollError`; an unknown job (`errJobNotFound`) and a token that cannot be had (`noValidTokenError`: no login, expired without a refresh token, refresh refused) are final); after a 401 from `info`/`logs` the next request forces a refresh (`refreshRejectedToken`), since the server may consider a token expired before our clock does; following treats a 404 from the log service (`errJobLogNotFound`) as an empty log and counts status failures too; `catchUp` pages until an empty page or the end marker; `--wait`/`--follow`/`wait` exit 1 unless `Completed` (`errJobNotCompleted`), and Ctrl+C detaches (`detachOnInterrupt`) without killing the job
- **jobs.go**: Job result operations (list and download job files) via the Hasura REST job endpoint and the job file download endpoint
- **usage.go**: `jh job usage` — the user's concurrent jobs, vCPUs and GPUs against their per-user compute limits via `GET /api/v1/jobs/usage` (`{"jobs","vcpus","gpus"}`, each `{"used","limit"}`). Servers without the endpoint route the request to `GET /api/v1/jobs/{job_name}` and 404, reported as `errJobUsageUnsupported`
- **datasets.go**: Dataset operations (list, download, upload, status) with REST API integration
- **registries.go**: Registry operations (list, config, add, update, registrator) with REST API integration
- **register.go**: `jh package register` — package registration through the registrator API: `GET /registrator/v1/configStatus` (the caller's registries: `can_register`, `ready`, `git_server_type`), `POST /registrator/v1/register` with `{"requests":[{registry_name, repo_url, git_server_type, branch, notes, subdir}]}` → `{message, id}`, then polls `GET /registrator/v1/status/{id}` → `{state, message}` until `success` (message is usually the registry PR/MR URL) or `errored`. Status is stored per user, so poll with the submitting identity. `git_server_type` is `--git-server-type`, else detected from github.com/gitlab.com/bitbucket.org, else the registry's own type. Without a URL argument the repo is the cwd checkout's `origin` remote (`normalizeRepoURL`: the registrator rejects any `@` after the scheme, so scp-style `git@host:path` and `ssh://user@host/path` become `https://host/path` and a user in an http(s) URL is dropped; an explicit URL argument is normalized too, with a note on stderr) and checked-out branch (empty on detached HEAD). Poll failures: 4xx stops, network/5xx retried up to `maxStatusPollFailures` in a row
- **packages.go**: Package operations (search, dependency) with REST API primary path (`/api/v1/ui/packages/info`), GraphQL fallback, and documentation API (`/docs/{registry}/{package}/stable/pkg.json`)
- **projects.go**: Project management using GraphQL API. The server answers only allowlisted GraphQL documents ("query is not allowed" otherwise), so the Projects query is sent as an allowlisted document, never edited, trying the next one only when the server rejects the document itself ("query is not allowed", or a "field ... not found in type: 'projects'" `validation-failed` on a server without an allowlist): `listDocuments` are the web UI's own document as `projects.gql` (JuliaHub 26.4 on) and `projects_pre264.gql` (6.9 through 26.3). `jh clone` resolves `owner/name` with a server-side filter (`projectLookupFilter`, `projectLookupLimit` rows) through `lookupDocuments`, which add JuliaSim's `projects_juliasim.gql` (allowlisted from 6.7) as the last resort. Never use the JuliaSim document for listings: its `resources` field costs ~1 s per row. Page and filter only through the documents' variables. `jh project list` is paginated (`projectsPageSize` = 100 per page, one page per invocation, selected with `--page=N`, default 1) and filters by owner **server-side** (`buildProjectsFilter`). Never request the whole projects table: the Projects query costs the server several aggregates and permission checks per row, and an unpaginated request against a large install ran for hours after the 30 s client timeout fired
- **user.go**: User information retrieval using GraphQL API and REST API for listing users
- **tokens.go**: Token management operations (list) with REST API integration
- **credentials.go**: Registry credential management (list, add, update, delete) with REST API integration
- **landing.go**: Landing page management (show, update, remove) via the homepage layout API. The layout is a JSON widget array; the landing page is the `greeter` widget's `metadata.content` markdown. `update` replaces that content (adding a greeter as the first, full-width row and shifting the others down when none exists), `remove` drops the greeter widget; both POST the complete layout back, preserving every field the CLI does not model. There is no separate DELETE endpoint any more
- **vuln.go**: Vulnerability scanning for Julia packages via REST API
- **scan.go**: Trivy manifest scanning — discover and upload a Julia manifest (+ optional project file) and fetch results via the StaticAnalysis service. Manifest discovery recognizes every name Julia/Pkg accepts (`Manifest.toml`, `JuliaManifest.toml`, and version-specific `Manifest-v1.11.toml` / `JuliaManifest-v1.11.toml`); when a directory holds more than one, the user is prompted to select (defaults to the highest-precedence candidate). Project file is `Project.toml` or `JuliaProject.toml`
- **style.go**: terminal output helpers — `bold`/`dim` (ANSI only when stdout is a terminal, `NO_COLOR` is unset and `TERM` is not `dumb`; `colorEnabled`), `formatCount` (thousands separators), `sparkline`, rune-aware `truncate`/`pad`/`padLeft`, and `printField` (aligned `label  value` lines). Text output is for people; scripts should use `--json`
- **search.go**: `jh search code|symbols|docs` against the search service (`POST /search/v1/{code,sym,docs}`, legacy `POST /search/{code,sym,docs}` fallback), with request builders, response decoders, table renderers and the `--json` writer as pure functions; the cobra commands live in `main.go`
- **git.go**: Git integration (clone, push, fetch, pull) with JuliaHub authentication
- **julia.go**: Julia installation and management
- **run.go**: Julia execution with JuliaHub configuration
- **authfile.go**: Logins live in the Julia depot, `<depot>/servers/<server>/auth.toml` (`juliaAuthFilePath`, directory name as Pkg's `get_server_dir`), shared with Pkg; `readServerToken` / `parseAuthTOML` read it, `createJuliaAuthFile` (run.go) writes it. `readLegacyLogin` / `migrateLegacyLogin` move a token-bearing `~/.juliahub` from older jh versions into `auth.toml` on first read, only when the depot is `~/.julia` (`usesDefaultDepot`), replacing an existing `auth.toml` only when the legacy login is better (`storeLegacyLogin`, `betterLogin`: usable over unusable or unparsable, refreshable over not (an older jh's `jh run` copied `JULIAHUB_TOKEN` into auth.toml without a refresh token), else the later `exp`, whose refresh token is the one not rotated away); an `auth.toml` that exists but can't be read is an error, so `~/.juliahub` stays as is and its login is used; `~/.juliahub` is cut down to `server=` only if it still holds what was read (`replaceFileIf`, `StoredToken.legacyConfig`). `readServerToken` retries briefly on a missing or unparsable file (Pkg replaces auth.toml by delete-then-move); a read failure is not `noValidTokenError`. Before refreshing, `checkLoginSavable` checks the destination directory is writable. Otherwise an existing `auth.toml` is never overwritten (`createJuliaAuthFileIfMissing`, race-free via `os.Link`, or `O_EXCL` without hard links); `servers/<server>` is kept 0700 because Pkg rewrites auth.toml with default-umask permissions. `writeTokenToConfig` first moves a legacy login for another server into `~/.julia` (`keepLegacyLogin`, best-effort: a failure is a warning, the new login is still saved); `~/.juliahub` is replaced atomically (`writeFileAtomic`). `getJuliaDepotPath` expands a leading `~` as Julia does and is the login from then on. A login not moved (other depot, or the move failed) and without an `auth.toml` has `StoredToken.legacy`: `saveLogin` writes its refreshes back to `~/.juliahub` and `setupJuliaCredentials` gives Julia a copy, which is then used. `renewToken` refreshes the Pkg way: `GET refresh_url` with `Authorization: Bearer <refresh_token>` (https only), answer is a new auth.toml; logins jh writes use JuliaHub's `deviceRenewURL` (`/auth/renew/token.toml/device/`); when that endpoint is missing (404/405/501, or 400/401/403 at the default `deviceRenewURL`, as older servers' auth middleware answers) or answers with something other than an auth.toml, or, for jh's own `deviceRenewURL` only, fails (5xx or no answer: JuliaHub answers a refused token with a 500; a dex refusal then returns the retryable renew error), `refreshToken` falls back to dex `/dex/token` (`refreshAtDex`), keeping the renew `refresh_url` so Pkg can still use it; after any refresh failure `validToken` re-reads the login once in case Pkg or another jh rotated it
- **Configuration**: `~/.juliahub` holds only `server=` (the active server); `readStoredTokenFile` reads that server's `auth.toml`
- **Which login a request uses**: `ensureValidToken(server)` / `refreshRejectedToken(server)` return the login for the server the request goes to (`readStoredTokenFor`) and fail rather than return another server's, including a `JULIAHUB_TOKEN` for another server. `ensureActiveToken()` is only for commands about the active login itself (`jh auth env`, `jh run`) and `jh search` against a local plain-http service

### Key Components

1. **Authentication System** (`auth.go`):
   - Implements OAuth2 device flow for JuliaHub authentication
   - JWT token parsing and validation with automatic refresh
   - Supports multiple server environments (juliahub.com, custom servers)
   - Stores the login in the server's `auth.toml` (0600, atomic writes) and the active server in `~/.juliahub`

2. **API Integration**:
   - **REST API**: Used for dataset operations (`/api/v1/datasets`, `/datasets/{uuid}/url/{version}`), registry operations (`/api/v1/registry/registries/descriptions`, `/api/v1/registry/config/registry/{name}`, `/api/v1/registry/config/registrator/{name}`), package search/info primary path (`/api/v1/ui/packages/info`), token management (`/app/token/activelist`), user management (`/app/config/features/manage`), admin group management (`/app/config/groups`), registry credential management (old API tried first, new API fallback), landing page management (`/api/v1/ui/layout/homepage` GET/POST — the landing page is the `greeter` widget of the homepage layout array; the CLI rewrites only that widget and POSTs the whole layout back), and vulnerability scanning (`/api/v1/ui/vulnerabilities/packages/{name}`)
   - **GraphQL API**: Used for projects, user info, user list (`public_users`), group list, and package search/info fallback (`/v1/graphql`)
   - **Headers**: All GraphQL requests require `Authorization: Bearer <id_token>`, `X-Hasura-Role: jhuser`, and `X-Juliahub-Ensure-JS: true`
   - **Authentication**: Uses ID tokens (`token.IDToken`) for API calls

3. **Command Structure**:
   - `jh auth`: Authentication commands (login, refresh, status, env); `refresh -s SERVER` (`tokenToRefresh`) refuses when the stored login is for another server, so a refresh token is never sent to another server's dex; `login --with-token` stores a long-term token from stdin; `JULIAHUB_TOKEN`/`JULIAHUB_TOKEN_FILE` (+ `JULIAHUB_SERVER`/`JULIAHUB_HOST`) authenticate from the environment
   - `jh job submit`: Run a script / `-e` code / `--command` as a batch job (`--bundle`, `--results`, `--node` or `--cpu`/`--memory`, `--port`/`--access`/`--dns-prefix` to expose an app, `--wait`, `--follow`, `--json` → `{"job_name", "url"?}`)
   - `jh job list|status|wait|logs|kill|nodes|images`: Job management (see `jobstatus.go` / `jobsubmit.go`)
   - `jh job usage`: Compute usage against per-user limits (`--json`)
   - `jh job result`: Job result files (list, download)
   - `jh dataset`: Dataset operations (list, download, upload, status)
   - `jh registry`: Registry operations (list, config — all via REST API)
   - `jh registry config`: Show registry JSON config by name; subcommands add/update accept JSON via stdin or `--file`
   - `jh registry permission`: Registry permission management (list, set, remove)
   - `jh registry registrator`: Show registrator config by name; subcommand update accepts JSON via stdin or `--file`
   - `jh package register`: Register a package version via `/registrator/v1` (waits for the PR URL unless `--no-wait`)
   - `jh package`: Package search and dependency (REST primary via `/api/v1/ui/packages/info`, GraphQL fallback; dependency data from `/docs/{registry}/{package}/stable/pkg.json`)
   - `jh project`: Project management (list with GraphQL, paginated, supports user filtering via `--user` and page selection via `--page`)
   - `jh user`: User information (info, list via GraphQL `public_users`)
   - `jh group`: Group information (list via GraphQL)
   - `jh admin`: Administrative commands (user management, token management, group management, credential management, landing page)
   - `jh admin user`: User management (list all users with REST API, supports verbose mode)
   - `jh admin token`: Token management (list all tokens with REST API, supports verbose mode)
   - `jh admin group`: Group management (list all groups via REST API)
   - `jh admin credential`: Registry credential management (list, add, update, delete via REST API)
   - `jh admin credential list`: List all registry credentials (tokens, SSH keys, GitHub Apps); supports verbose mode
   - `jh admin credential add`: Add a credential — subcommands: `token`, `ssh`, `github-app`; accepts JSON argument or stdin
   - `jh admin credential update`: Update a credential — subcommands: `token`, `ssh`, `github-app`; accepts JSON argument or stdin
   - `jh admin credential delete`: Delete a credential — subcommands: `token`, `ssh`, `github-app`; takes positional identifier
   - `jh admin landing-page`: Landing page management (show/update/remove the home page's Welcome/greeter markdown card via the homepage layout API)
   - `jh vuln`: Vulnerability scanning for Julia packages (REST API; defaults to latest stable version via `GET /docs/<registry>/<package>/versions.json`; supports `--version` for a specific version, `--registry` to specify the registry for version lookup (default: General), `--advisory` to filter to a specific advisory ID, `--all` to show all advisories regardless of affected status, and `--verbose` for additional details)
   - `jh scan`: Manifest vulnerability scanning via the StaticAnalysis service (REST API under `/api/v0/static_analysis/`); uploads a `Manifest.toml` (and sibling `Project.toml` unless `--no-project`) and POSTs to `/manifest/scan` to obtain a `run_uuid`; subcommands `status` and `results` hit `/manifest/scan/status/{run_uuid}` and `/results/manifest/{run_uuid}`; **polls by default** and prints results when the scan completes — Ctrl+C detaches and the `run_uuid` (printed up front) can be passed to `jh scan status` / `jh scan results` later. Pass `--no-wait` to submit-and-exit. `--csv` requests `text/csv` (content-negotiated via `Accept` header)
   - `jh search`: Search across indexed packages — `code <pattern>` (RE2 over source files; `--path`, `--ignore-case`), `symbols <name>` (`--type function|type|macro|module`, `--usage define|use`, validated client-side), `docs <query>` (`--threshold` — a fraction 0-1 of the top score, `--strict-phrase[=false]` — tri-state, both omitted from the request unless set so the server's defaults apply), all with repeatable `--package` (name or UUID) / `--registry`, `--limit` and `--json`; `packages [term]` is `jh package search` under the search group (shares `runPackageSearch`)
   - `jh clone`: Git clone with JuliaHub authentication and project name resolution
   - `jh push/fetch/pull`: Git operations with JuliaHub authentication
   - `jh git-credential`: Git credential helper for seamless authentication
   - `jh julia`: Julia installation management
   - `jh run`: Julia execution with JuliaHub configuration
   - `jh run setup`: Setup Julia credentials without starting Julia

4. **Data Models**:
   - UUID strings for most entity IDs (projects, datasets, resources)
   - Integer IDs for user-related entities
   - Custom JSON unmarshaling for flexible date parsing (`CustomTime`)
   - GraphQL request/response structures with proper operation names

## Development Commands

### Build and Run
```bash
go build -o jh
./jh --help
```

### Run directly
```bash
go run . --help
```

### Code quality checks (always run before commits)
```bash
go fmt ./...
go vet ./...
go build
```

### Test authentication flow
```bash
go run . auth login -s juliahub.com
```

### Test dataset operations
```bash
go run . dataset list
go run . dataset download <dataset-name>
go run . dataset upload --new ./file.tar.gz
```

### Test package operations
```bash
go run . package search dataframes
go run . package search --verbose plots
go run . package search --limit 20 ml
go run . package search --registries General optimization
go run . package info DataFrames
go run . package info Plots --registries General

# Get package dependencies
go run . package dependency DataFrames
go run . package dependency DataFrames --indirect
go run . package dependency CSV --registry General

# Get package dependents (reverse dependencies)
go run . package dependents JuMP
go run . package dependents JuMP --indirect
go run . package dependents JuMP --json | jq .total
go run . package dependency JuMP --json
go run . package info JuMP --json
```

### Test job usage and result operations
```bash
go run . job nodes
go run . job images
go run . job submit -e 'println("hello")' --follow
go run . job submit --bundle ./run1 --command './run.sh' --results output --wait
go run . job submit --bundle ./app --port 8000 --time-limit unlimited app.jl
go run . job list
go run . job status jr-abc123xyz --json
go run . job logs -f --timestamps jr-abc123xyz
go run . job wait jr-abc123xyz
go run . job kill jr-abc123xyz
go run . job usage
go run . job usage --json
go run . job result list jr-abc123xyz
go run . job result list --all jr-abc123xyz
go run . job result list --json jr-abc123xyz
go run . job result download jr-abc123xyz
go run . job result download jr-abc123xyz results.tar.gz -o previous-run.tar.gz
go run . job result download jr-abc123xyz code.jl --type source -o src/
```

### Test registry operations
```bash
go run . registry list
go run . registry list --verbose
go run . registry config JuliaSimRegistry
go run . registry config JuliaSimRegistry -s nightly.juliahub.dev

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
}' | go run . registry config add
go run . registry config add --file registry.json

# Update an existing registry (same JSON schema, same flags)
go run . registry config update --file registry.json

# Show registrator config for a registry
go run . registry registrator MyRegistry

# Update registrator config (JSON via stdin or --file)
echo '{
  "enabled": true,
  "email": "pkg@example.com",
  "authorization": true,
  "ssl_verify": true,
  "registry_fork_url": null,
  "registry_deps": ["General"]
}' | go run . registry registrator update MyRegistry
go run . registry registrator update MyRegistry --file registrator.json

# Get, edit, push back
go run . registry registrator MyRegistry > registrator.json
go run . registry registrator update MyRegistry --file registrator.json
```

### Test project and user operations
```bash
go run . project list
go run . project list --page 2
go run . project list --user
go run . project list --user john
go run . user info
go run . user list
go run . group list
go run . admin user list
go run . admin user list --verbose
go run . admin group list
```

### Test token operations
```bash
go run . admin token list
go run . admin token list --verbose
TZ=America/New_York go run . admin token list --verbose  # With specific timezone
```

### Test credential operations
```bash
go run . admin credential list
go run . admin credential list --verbose

# Add credentials (JSON as argument or piped via stdin)
go run . admin credential add token '{"name":"MyToken","url":"https://github.com","value":"ghp_xxxx"}'
go run . admin credential add ssh '{"host_key":"github.com ssh-ed25519 AAAA...","private_key_file":"/home/user/.ssh/id_ed25519"}'
go run . admin credential add github-app '{"app_id":"12345","url":"https://github.com/my-org","private_key_file":"app.pem"}'

# Update credentials (partial update: only supply fields to change)
go run . admin credential update token '{"name":"MyToken","url":"https://github.com/new-org"}'
go run . admin credential update ssh '{"index":1,"private_key_file":"/home/user/.ssh/new_key"}'
go run . admin credential update github-app '{"app_id":"12345","private_key_file":"new_app.pem"}'

# Delete credentials
go run . admin credential delete token MyToken
go run . admin credential delete ssh 1
go run . admin credential delete github-app 12345
```

### Test landing page operations
```bash
go run . admin landing-page show
go run . admin landing-page update '# Welcome to JuliaHub'
go run . admin landing-page update --file landing.md
cat landing.md | go run . admin landing-page update
go run . admin landing-page remove
```

### Test vulnerability scan operations
```bash
go run . vuln MbedTLS_jll
go run . vuln MbedTLS_jll --version 2.28.1010+0
go run . vuln MbedTLS_jll --all
go run . vuln MbedTLS_jll --advisory JLSEC-2025-232
go run . vuln MbedTLS_jll --advisory JLSEC-2025-232 --verbose
go run . vuln MbedTLS_jll --verbose
go run . vuln MyPkg --registry MyRegistry
go run . vuln SomePackage -s nightly.juliahub.dev
```

### Test manifest scan operations
```bash
# Submit a scan for the current directory's Manifest.toml (+ sibling Project.toml);
# polls until done by default. Ctrl+C detaches — the scan keeps running on the server.
go run . scan

# Scan a project directory (still polls until done)
go run . scan ./my-project

# Scan an explicit manifest, write CSV results to a file
go run . scan Manifest.toml --project=Project.toml --csv --output results.csv

# Submit and return immediately without polling
go run . scan --no-wait

# Check status / fetch results for an earlier run_uuid
go run . scan status <run-uuid>
go run . scan results <run-uuid> --csv
```

### Test search operations
```bash
go run . search code "function foo" --limit 5
go run . search code "@kwdef" --package DataFrames --path "^src/" --ignore-case
go run . search symbols DataFrame --type type --usage define
go run . search docs "join two tables" --limit 5 --threshold 0.5
go run . search packages dataframes --registries General
go run . search code "innerjoin" --json | jq .truncated

# Against a locally running search service (no login needed; --package must be a UUID)
go run . search code "foo" --server http://localhost:4446
```

### Test Git operations
```bash
go run . clone john/my-project  # Clone from another user
go run . clone my-project       # Clone from logged-in user
go run . push
go run . fetch
go run . pull
```

### Test Git credential helper
```bash
# Setup credential helper (one-time setup)
go run . git-credential setup

# Test credential helper manually
echo -e "protocol=https\nhost=juliahub.com\npath=git/projects/test/test\n" | go run . git-credential get

# After setup, standard Git commands work seamlessly
git clone https://juliahub.com/git/projects/username/project.git
```

### Test Julia integration
```bash
# Install Julia (if not already installed)
go run . julia install

# Setup Julia credentials only
go run . run setup

# Run Julia REPL with credentials setup
go run . run

# Run Julia with credentials setup
go run . run -- -e "println(\"Hello from JuliaHub!\")"

# Run Julia script with project
go run . run -- --project=. script.jl

# Run Julia with multiple flags
go run . run -- --project=. --threads=4 -e "println(Threads.nthreads())"
```

## Dependencies

- `github.com/spf13/cobra`: CLI framework
- Standard library packages for HTTP, JSON, file I/O, multipart uploads

## Server Configuration

The CLI supports multiple JuliaHub environments:
- Default: `juliahub.com` (uses `auth.juliahub.com` for auth)
- Custom servers: Direct server specification. The dex (auth) host is found by `authServerFor`: enterprise installs serve dex at `<server>/dex`, JuliaHub.com-style installs at `auth.<server>/dex`. Login probes both OIDC discovery documents (`/dex/.well-known/openid-configuration`, concurrently, `auth.` preferred); when neither answers, the host the server's web login (`GET /login`, read alongside the probes, not followed) redirects to for `/dex/auth` is used if it serves its own discovery document (`loginRedirectAuthServer`, for installs whose dex lives on a shared auth host); refresh takes the host from the stored token's `iss` claim instead (`rememberAuthServerFromToken`). The stored `server=` stays the API host
- Server normalization: Automatically appends `.juliahub.com` to short names

## Authentication Flow

The application uses OAuth2 device flow:
1. Request device code from `/dex/device/code` (`requestDeviceCodeWithRetry`: no answer, or a 5xx without an OAuth error body, wraps `errDeviceCodeUnavailable` and is retried after `deviceCodeRetryDelays` (2/4/8/16 s, ~30 s total, enough for a single-replica dex pod to be rescheduled), each retry noted on stderr; OAuth errors and other 4xx fail at once)
2. Present verification URL to user
3. Poll `/dex/token` endpoint until authorization complete (`pollDeviceToken`, RFC 8628 §3.5: the server's `interval` (default 5 s) between polls, +5 s on `slow_down`, stop on `access_denied` / `expired_token` / after `expires_in` (15 min when the server sends none); a poll with no answer or a 5xx without a JSON body doubles the interval, capped at 1 min, and is retried). `requestDeviceCode` checks the device-code answer; the approval prompt goes to stderr because `jh git-credential get` can run the flow and git reads its stdout
4. Store the login in `<depot>/servers/<server>/auth.toml` and the server in `~/.juliahub` (`writeTokenToConfig`); warns on stderr when the depot is not `~/.julia` (`usesDefaultDepot`)
5. Refresh (`refreshToken`): at the login's `refresh_url` (`renewToken`), or, with none or a dex `refresh_url` from older jh versions, a `refresh_token` POST to `/dex/token`; the result is written back to `auth.toml`. `jh auth refresh -s X` refreshes X's login without changing the active server

## API Patterns

### GraphQL Integration
- **Endpoint**: `https://server/v1/graphql`
- **Required headers**: `Authorization: Bearer <id_token>`, `X-Hasura-Role: jhuser`
- **Request structure**: `{operationName: "...", query: "...", variables: {...}}`
- **User ID retrieval**: Projects use actual user ID from `getUserInfo()` call

### REST API Integration
- **Dataset operations**: Use presigned URLs for upload/download
- **Registry operations**: `/api/v1/registry/registries/descriptions` for listing registries
- **User management**: `/app/config/features/manage` endpoint for listing all users
- **Token management**: `/app/token/activelist` endpoint for listing all API tokens
- **Registry credentials**: `GET /api/v1/sysconfig/credentials` to fetch (returns `CredentialsInfo` object directly); `POST` to add tokens/apps; `PUT` to update tokens/apps or replace all SSH credentials; `DELETE` with `{tokens:[...], githubApps:[...]}` to delete
- **Package search/info primary**: `/api/v1/ui/packages/info` (the web UI's package listing) with `name`, `registries` (comma-separated names), `tags`, `licenses`, `sorts[0]` (`-score` when searching by name) and page-based pagination `pagination[type]=offset&pagination[page]=N&pagination[per_page]=M` (M ≤ 100); returns `{packages: [...], meta: {total: N}}`. The CLI's `--limit`/`--offset` window is mapped onto pages by `planRESTPages`. (The older `/packages/info` path is not routed by current JuliaHub: it falls through to the git `/packages/` handler and 404s.)
- **Package dependencies**: `/docs/{registry}/{package}/stable/pkg.json` for dependency information
- **Search**: `POST /search/v1/code`, `/search/v1/sym`, `/search/v1/docs` with a JSON body (`pattern`, `package` [UUIDs], `registry` [names], `maxresults`, plus per-kind `pathfilter`/`ignorecase`, `types`/`usages`, `threshold`/`strictphrase`); 200 → `{"results": [...], "truncated": bool, "unavailable": [names]?}` (`unavailable` is omitted when every registry answered), any failure → non-2xx `{"code", "message", "details"?}` with stable codes (`invalid_request`, `request_too_large`, `invalid_pattern`, `invalid_pathfilter`, `invalid_types`, `invalid_usages`, `invalid_registry`, `search_failed`, `metadata_unavailable`). Older installs have only `POST /search/{code,sym,docs}`, which answer 200 with `{"success": bool, "data": <results or error string>}`; the CLI retries there when v1 answers 404/405
- **Authentication**: Bearer token with ID token
- **Upload workflow**: 3-step process (request presigned URL, upload to URL, close upload)
- **Credential write pattern**: Targeted mutations via `POST`/`PUT`/`DELETE`; SSH operations require read-modify-write (fetch + full-replacement `PUT`) since `sshcreds` in PUT is a full replacement

### Data Type Handling
- Project/dataset IDs are UUID strings, not integers
- User IDs are integers
- Custom time parsing handles multiple date formats
- Flexible dataset identifier resolution (UUID, name, user/name)

## Git Integration

The CLI provides seamless Git integration with JuliaHub authentication through two approaches:

### Method 1: JuliaHub CLI Wrapper Commands
- **Clone**: `jh clone [username/]project` - resolves project names to UUIDs and clones with authentication
  - Format: `jh clone username/project` or `jh clone project` (defaults to logged-in user)
- **Push/Fetch/Pull**: `jh push/fetch/pull [args...]` - wraps Git commands with authentication headers
- **Authentication**: Uses `http.https://<server>/.extraHeader="Authorization: Bearer <id_token>"` (`gitAuthConfig`) for Git operations, so git sends the token to that server only, never to another remote
- **Argument passthrough**: All Git arguments are passed through to underlying commands
- **Folder naming**: Clone automatically renames UUID folders to project names
- **Conflict resolution**: Handles folder naming conflicts with automatic numbering

### Method 2: Git Credential Helper (Recommended)
- **Setup**: `jh git-credential setup` - configures Git to use JuliaHub CLI as credential helper
- **Multi-server support**: Automatically handles different JuliaHub instances
- **Automatic authentication**: Prompts for authentication when server doesn't match stored config
- **Standard Git commands**: Use `git clone`, `git push`, `git pull`, etc. directly without `jh` wrapper
- **Non-intrusive**: Only handles JuliaHub URLs, other URLs passed to other credential helpers
- **Protocol compliance**: Follows Git credential helper protocol with `get`, `store`, `erase` actions

#### Git Credential Helper Usage:
```bash
# One-time setup
jh git-credential setup

# Then use standard Git commands
git clone https://juliahub.com/git/projects/username/project.git
git push origin main
git pull origin main

# Works with multiple JuliaHub servers automatically
git clone https://internal.juliahub.com/git/projects/user/repo.git  # Auto-prompts for auth
git clone https://custom.juliahub.com/git/projects/user/repo.git    # Auto-prompts for auth
git clone https://github.com/user/repo.git                          # Ignored by helper
```

#### Git Credential Helper Implementation:
- **Domain detection**: Recognizes `*.juliahub.com` and configured custom servers
- **Server matching**: Compares requested host against `~/.juliahub` server field
- **Automatic login**: Runs OAuth2 device flow when server mismatch detected
- **Token management**: Stores and refreshes tokens per server automatically
- **Error handling**: Graceful fallback to other credential helpers for non-JuliaHub URLs

## Package Management

The CLI provides comprehensive package discovery and dependency analysis:

### Package Search and Info
- **Search**: `jh package search` uses GraphQL API to search packages across registries
- **Info**: `jh package info` retrieves detailed package metadata
- **Filtering**: Supports filtering by registry, installation status, and failures

### Package Dependency (`jh package dependency`)
- **Endpoint**: Uses package documentation API at `/docs/{registry}/{package}/stable/pkg.json`
- **Registry resolution**: Automatically uses first registry package belongs to, or specific registry via `--registry` flag
- **Dependency types**: Distinguishes between direct and indirect dependencies via `direct` field in API response
- **Display limits**:
  - Default: Shows up to 10 direct dependencies
  - With `--indirect`: Shows up to 10 direct and 50 indirect dependencies
- **Output format**:
  - Direct-only mode: Single table with columns: NAME, REGISTRY, UUID, VERSIONS
  - Indirect mode: Separate sections for direct and indirect dependencies with columns: NAME, REGISTRY, UUID, VERSIONS
  - Registry column shows which registry each dependency belongs to (empty for stdlib packages)

#### Implementation Details (`packages.go`)
- `getPackageDependencies()`: Main function for dependency retrieval
  1. Fetches all registries to get registry IDs for GraphQL query
  2. Searches for package using GraphQL to get registry information
  3. Determines target registry (first registry or user-specified)
  4. Fetches package documentation JSON from docs endpoint
  5. Filters and limits dependencies based on flags
  6. Displays results in formatted tables with separate sections

#### Data Structures
- `PackageDependency`: Represents a single dependency with fields for direct/indirect status, name, UUID, versions, registry, and slug
- `PackageDocsResponse`: Response from documentation API containing package metadata and dependencies array

## Julia Integration

The CLI provides Julia installation and execution with JuliaHub configuration:

### Julia Installation (`jh julia install`)
- Cross-platform installation (Windows via winget, Unix via official installer)
- Installs latest stable Julia version

### Julia Credentials
- **Authentication file**: Automatically creates `$JULIA_DEPOT_PATH/servers/<server>/auth.toml` (or `~/.julia/servers/<server>/auth.toml` if `JULIA_DEPOT_PATH` is not set)
- **Depot path detection**: Respects `JULIA_DEPOT_PATH` environment variable, uses first path if multiple are specified
- **Atomic writes**: Uses temporary file + rename for safe credential updates
- **Automatic updates**: Credentials are automatically refreshed when:
  - User runs `jh auth login`
  - User runs `jh auth refresh`
  - Token is refreshed via `ensureValidToken()`
  - User runs `jh run` or `jh run setup`

### Julia Commands

#### `jh run [-- julia-args...]` - Run Julia with JuliaHub configuration
```bash
jh run                                    # Start Julia REPL
jh run -- script.jl                       # Run a script
jh run -- -e "println(\"Hello\")"         # Execute code
jh run -- --project=. --threads=4 script.jl # Run with flags
```
- Sets up credentials, then starts Julia
- Arguments after `--` are passed directly to Julia without modification
- User controls all Julia flags (including `--project`, `--threads`, etc.)
- Environment variables set:
  - `JULIA_PKG_SERVER`: Points to your JuliaHub server
  - `JULIA_PKG_USE_CLI_GIT`: Set to `true` for Git integration

#### `jh run setup` - Setup credentials only (no Julia execution)
```bash
jh run setup
```
- Creates/updates `$JULIA_DEPOT_PATH/servers/<server>/auth.toml` with current credentials (or `~/.julia/servers/<server>/auth.toml` if not set)
- Does not start Julia
- Useful for explicitly updating credentials

## Development Notes

- All ID fields in GraphQL responses should be typed correctly (string for UUIDs, int64 for user IDs)
- GraphQL queries are embedded at compile time using `go:embed` from `.gql` files (`userinfo.gql`, `users.gql`, `groups.gql`, `projects.gql`, `projects_pre264.gql`, `projects_juliasim.gql`)
- Error handling includes both HTTP and GraphQL error responses
- Token refresh is automatic via `ensureValidToken()`
- File uploads use multipart form data with proper content types
- Julia auth files use TOML format with `preferred_username` from JWT claims
- Julia auth files use atomic writes (temp file + rename) to prevent corruption
- Julia credentials respect `JULIA_DEPOT_PATH` environment variable (uses first path if multiple are specified)
- Julia credentials are automatically updated after login and token refresh
- Git commands use `http.https://<server>/.extraHeader` for authentication and pass through all arguments
- Git credential helper provides seamless authentication for standard Git commands
- Multi-server authentication handled automatically via credential helper
- Project filtering supports `--user` parameter for showing specific user's projects or own projects; `jh project list --page N` fetches the Nth page of 100 (one page per invocation: a single Projects request, or two on a server that rejects the 26.4+ document)
- Clone command automatically resolves `username/project` format to project UUIDs
- Clone command supports `project` (without username) and defaults to the logged-in user's username
- Folder naming conflicts are resolved with automatic numbering (project-1, project-2, etc.)
- Credential helper follows Git protocol: responds only to JuliaHub URLs, ignores others
- `jh user list` uses GraphQL `public_users` query (via `users.gql`) and displays `<name> (<username>)` per line
- `jh group list` uses GraphQL groups query (via `groups.gql`) and displays one group name per line
- Admin user list command (`jh admin user list`) uses REST API endpoint `/app/config/features/manage` which requires appropriate permissions
- Admin group list command (`jh admin group list`) uses REST API endpoint `/app/config/groups` which requires appropriate permissions
- Admin user list output is compact by default (`<name> (<email>)`); use `--verbose` flag for detailed information (UUID, groups, features)
- Registry list output is concise by default (UUID and Name only); use `--verbose` flag for detailed information (owner, creation date, package count, description)
- Registry config command (`jh registry config <name>`) uses REST API endpoint `/api/v1/registry/config/registry/{name}` (GET) and prints the full JSON response
- Registry add/update commands (`jh registry config add` / `jh registry config update`) use REST API endpoint `/api/v1/registry/config/registry/{name}` (POST); the backend creates or updates based on whether the registry already exists
- Both commands accept the full registry JSON payload via `--file <path>` or stdin; the payload `name` field identifies the registry
- Registry add/update always poll `/api/v1/registry/config/registry/{name}/savestatus` every 3 seconds up to a 2-minute timeout
- Registry registrator command (`jh registry registrator <name>`) uses REST API endpoint `/api/v1/registry/config/registrator/{name}` (GET) and prints the full JSON response
- Registry registrator update command (`jh registry registrator update <name>`) uses REST API endpoint `/api/v1/registry/config/registrator/{name}` (POST); the registry name comes from the positional argument (`RegistratorInfo` has no `name` field)
- Registrator update validates that `"email"` is non-empty when `"enabled"` is true
- GET returns 404 "Registry not found" when no registrator has been configured for that registry yet
- Bundle provider type automatically sets `license_detect: false` in the payload
- Admin token list command (`jh admin token list`) uses REST API endpoint `/app/token/activelist` which requires appropriate permissions
- Token list output is concise by default (Subject, Created By, and Expired status only); use `--verbose` flag for detailed information (signature, creation date, expiration date with estimate indicator)
- Token dates are formatted in human-readable format and converted to local timezone (respects system timezone or TZ environment variable)
- Token expiration estimate indicator only shown when `expires_at_is_estimate` is true in API response
- Registry credential commands do not accept a `--server` flag; server is always read from `~/.juliahub` config
- Credential add/update commands accept JSON as a positional argument or from stdin (pass `-` or omit argument to read stdin)
- SSH and GitHub App private keys can be supplied inline (`private_key`, raw PEM) or via file path (`private_key_file`); both are base64-encoded into a `data:application/octet-stream;base64,...` data URL before sending
- Credential list output is concise by default; use `--verbose` to show token metadata (account login, expiry, scopes, rate limit) and SSH host keys
- SSH credentials are identified by 1-based index (from `list` output) for update and delete operations
- Token and GitHub App values/private keys are omitted from update requests when not changing them (server keeps existing value)
- `rate_limit_reset` in token metadata is a Unix timestamp (int64), displayed as local time in verbose mode
- Landing page commands (`jh admin landing-page`) use REST API: GET `/app/homepage` (show), POST `/app/config/homepage` (update), DELETE `/app/config/homepage` (remove); require appropriate permissions
- Landing page `update` command accepts content inline as an argument, from a file via `--file`, or piped via stdin (priority: `--file` > arg > stdin)
- Landing page response uses custom JSON unmarshaling (`homepageResponse`) to handle `message` being either an object or a string
- Package search (`jh package search`) and info (`jh package info`) both try REST API (`/api/v1/ui/packages/info`) first, then fall back to GraphQL (`FilteredPackages` / `FilteredPackagesCount` via `/v1/graphql`) on failure; `searchPackages` prints `warning: REST package search failed (...); falling back to GraphQL` to stderr when it falls back (`getPackageInfo` falls back silently)
- `--registries` resolution for `jh package search` / `jh package info` / `jh search packages` goes through `resolveRegistries(server, csv)` in `registries.go` (empty = all registries; unknown name → `Registry not found: '<name>'`)
- `jh package info` adds `details` (`packageDetails`) to each match: the listing's `downloads_timeseries` plus the stable `pkg.json` (`fetchPackageDocs`, one request per match): homepage, release date, contributors, `doctype`/`documenter_errored`, and dependency/dependent counts (unique UUIDs, direct wins). A failed `pkg.json` fetch prints a warning on stderr and leaves those fields empty. `restToInfo` also carries `owner`, `is_app`, `is_dyad` and `downloads_30d` (sum of the 30 daily counts), so `jh package search --json` gains them too; the GraphQL fallback has no download data and omits `downloads_30d`
- Package text output: `jh package info` and `search --verbose` print a card per package (`printPackageCard`: header `name  vX · registry · owner`, description, aligned fields, links including the JuliaHub page `https://<server>/ui/Packages/<registry>/<name>` from `packagePageURL`, install hint); `search` prints a table with STARS and DL/30 DAYS columns; `dependency` and `dependents` print `printPackageHeading`, the direct/indirect/total counts and tables, with standard libraries (no registry in pkg.json) shown as `stdlib`. `splitDependencies` collapses `deps` to one entry per UUID like `splitDependents`, for both text and `--json`. `--short` on `dependency`/`dependents` prints only `printPackageSummary` (`name  vX · registry: <countsSummary>`); it is mutually exclusive with `--json`
- `jh package info --json` prints the exact matches in the same `{"results": [...], "total": N}` document (`writePackagesJSON`; no match → empty `results`). `jh package dependency --json` prints `dependenciesDoc` and `jh package dependents --json` prints `dependentsDoc` (counts always cover every dependent; `dependents` lists indirect ones only with `--indirect`). All go through `writeJSON`; errors from these three commands go to stderr
- `jh package search` / `jh search packages --json` sets `PackageSearchParams.JSON`; both the REST and GraphQL paths then call `writePackagesJSON`, which prints `{"results": [...], "total": N}` (snake_case keys from `packageInfo`'s json tags, `tags` always an array) 2-space indented with a trailing newline — nothing else on stdout
- **JSON output convention** (`jh search *`): `--json` prints only the document on stdout, 2-space indented, trailing newline — `{"results": <server array, untouched>, "truncated": bool, "unavailable": [names]?}` for code/symbols/docs; warnings, the human-mode `note: results truncated (search stopped early)` and `note: results from <registries> are missing: ...; try again later` lines, and errors always go to stderr; exit code is 0/1 only
- `jh search` HTTP flow: `postSearch(baseURL, kind, body)` → `postSearchWithToken(client, baseURL, kind, token, body)` → `doSearchRequest(client, baseURL, path, token, body)`; v1 first, legacy route on 404/405, `search_unavailable` when both are missing or when a gateway answers 502/503 without a structured body, `search_timeout` on such a 504 (`decodeSearchError`). Non-2xx bodies become `*searchError{Status, Code, Message, Details}` (`Error()` is `<code>: <message>`, or `HTTP <status>: <body>` when undecodable; legacy `success:false` → code `legacy_error`); `printSearchError` adds a `known registries: ...` line from `details.known` on `invalid_registry`
- `--server` for `jh search code|symbols|docs` is resolved by `searchBaseURL`: an explicit `http://`/`https://` URL is used verbatim (trailing slash trimmed) so the commands can target a local search service (`--server http://localhost:4446`); anything else is `https://` + `normalizeServer`. Against an `http://` base a missing stored token is tolerated (request sent without `Authorization`, note on stderr) and `--package` must be a UUID since name lookup needs the REST package listing. Against an `https://` JuliaHub host the stored login's token is sent only when that login belongs to the host (`tokenForServer` / `chooseToken`; a login stored as `auth.<host>` counts) — otherwise the request goes out without a token (JuliaHub.com-style installs allow anonymous search and package listing), a note on stderr says why when a login for another server exists, and a 401 gets the hint `run 'jh auth login -s <host>'`. The REST package listing (`fetchRESTPackages`) follows the same rule, and `jh package search` / `jh search packages` fall back to the `--registries` names as given when the registry list cannot be fetched without a login
- `--package` names are resolved with `fetchRESTPackages(server, name, 100, 0, nil)` + exact case-insensitive match; the same package appears once per registry with the same UUID, so UUIDs are deduplicated, and distinct packages sharing a name all contribute; no match → `package not found: <name>`. `--registry` names are passed through verbatim for the server to validate
- REST API passes `--registries` as comma-separated registry names to the `registries` query param; GraphQL fallback passes registry IDs to the `registries` variable
- `fetchRegistries` in `registries.go` is used by `listRegistries`, `packageSearchCmd`, `packageInfoCmd`, and `packageDependencyCmd` to resolve registry names to IDs (for GraphQL) and names (for REST)
- Both REST and GraphQL package search/info paths produce identical output columns (Registry and Owner); GraphQL resolves registry names from the `registryIDs`/`registryNames` already in `PackageSearchParams` — no extra API call needed
- A package in multiple registries appears as multiple rows (one per registry) in both REST and GraphQL paths, since the GraphQL view (`package_rank_vw`) is already flattened per package-registry combination
- GraphQL fallback uses `package_search.gql` (`FilteredPackages`) for the package list and `package_search_count.gql` (`FilteredPackagesCount`) for the aggregate count as separate requests
- `executeGraphQL(server, token, req)` in `packages.go` is a shared helper for GraphQL POST requests (sets Authorization, Content-Type, Accept, X-Hasura-Role headers)
- `getPackageInfo` in `packages.go` implements exact name-match lookup using REST-first (`getPackageInfoREST`), GraphQL fallback (`getPackageInfoGraphQL`); `packageInfoCmd` in `main.go` resolves registries via `fetchRegistries`
- `jh package dependents` reads `reversedeps` from the same `pkg.json` (`fetchPackageDocs`). Entries carry `version` (singular), and a dependent can appear once as direct and once as indirect; `splitDependents` collapses them to one per UUID (direct wins), sorted by name
- `getPackageDependencies` locates the package's registry with `findPackageRegistry` (REST listing, GraphQL fallback), then fetches `/docs/{registry}/{package}/stable/pkg.json` for dependency data; no REST fallback (docs endpoint is authoritative)
- `jh vuln` uses two REST endpoints: vulnerabilities at `/api/v1/ui/vulnerabilities/packages/{name}?version=<ver>` and latest version at `/docs/<registry>/<package>/versions.json` (first entry is latest); no GraphQL fallback
- When no `--version` is given, `fetchLatestVersion` calls the versions.json endpoint (registry defaults to `General`, overridable with `--registry`)
- By default only advisories where `is_affected == true` are shown; `--all` overrides this
- Each advisory is printed as: Advisory ID (clickable OSC8 hyperlink to JuliaLang SecurityAdvisories), Affected (Yes/No), Severity scores (all, comma-separated), full Summary, Affected versions (one line), Version ranges (one line, with ranges type)
- `--advisory <id>` filters to a single advisory (case-insensitive match); same output format
- `--verbose` adds: Aliases, Published date, Modified date, References
- `advisoryLink` in `vuln.go` builds the OSC8 terminal hyperlink to `https://github.com/JuliaLang/SecurityAdvisories.jl/blob/main/advisories/published/<year>/<id>.md`
- `topSeverity` in `vuln.go` prefers CVSS_V3 scores; falls back to first available score; returns "N/A" if none

## Implementation Details

### Job Results (`jobs.go`)

- `fetchJobDetails` GETs `/api/rest/jobs/{jobname}` (Hasura REST, `X-Hasura-Role: jhuser`); the response is `{"details": [job]}`, an empty list meaning the job does not exist or is not visible. Each job's `files` entries have `name`, `type` (`input`, `source`, `project`, `result`), `size` and `hash` (both null while an upload is in progress) and `upload_timestamp`
- `jh job result list` shows `result` files by default, `--all` for every type; `--json` prints `{"job", "status", "files"}`
- `planJobDownloads` validates `--type`, selects files (download-all skips pending files with a stderr notice; a named pending file is an error) and resolves every destination up front, rejecting two files that would land on the same path. Download-all always treats `-o` as a directory; a named download treats it as a file unless it is an existing directory or ends in a separator
- `downloadJobFile` GETs `/jobs/{jobname}/files/{filename}?filetype=<type>`, which 302-redirects to a short-lived presigned object-store URL. `newJobHTTPClient` strips `Authorization` and `Referer` on every redirect: Go only strips Authorization cross-domain, and the object store rejects a second auth mechanism. It bounds only `ResponseHeaderTimeout`, not the whole request, so large downloads are not cut off
- Downloads stream to a temp file in the destination directory, are checked against the recorded `size` and `sha2_256` hash (stored as hex; base64 also accepted), then moved into place. Files with no usable hash are reported as "(not verified)". Without `--force`, `moveJobFileIntoPlace` uses `os.Link` so a file created at the destination during the download is not replaced
- Destination file names use only the base name of the server-supplied file name and must pass `filepath.IsLocal` (which also rejects Windows device names), so they cannot escape the output directory

### Registry Operations (`registries.go`)

**Shared helpers:**

- **`apiGet(url, idToken)`**: shared GET helper used by `listRegistries` and `getRegistryConfig`; retries up to 3 times on network errors or 500s, returns `[]byte` body on success
- **`readRegistryPayload(filePath)`**: reads JSON from `filePath` or stdin; validates `name` and `download_providers` are present and non-empty; returns raw `map[string]interface{}` for direct API forwarding

**`jh registry list` / `jh registry config`:**

- Both use `apiGet` for the HTTP call
- `listRegistries` unmarshals into `[]Registry` and formats output; `--verbose` adds owner, date, package count, and description
- `getRegistryConfig` pretty-prints the raw JSON response

**`jh registry config add` / `jh registry config update`:**

- Both call `submitRegistry(server, payload, operation)` with `operation` set to `"creation"` or `"update"` for status messages
- `submitRegistry` POSTs to `/api/v1/registry/config/registry/{name}` with retry on 500s, then calls `pollRegistrySaveStatus()`
- `pollRegistrySaveStatus` GETs `/api/v1/registry/config/registry/{name}/savestatus` every 3 seconds up to a 2-minute deadline

**`jh registry registrator <name>` / `jh registry registrator update`:**

- `getRegistrator` uses `apiGet` to GET `/api/v1/registry/config/registrator/{name}` and pretty-prints the JSON response
- `setRegistrator(server, name, filePath)` reads `RegistratorInfo` JSON from `--file` or stdin, validates `"email"` is set when `"enabled"` is true, then POSTs to `/api/v1/registry/config/registrator/{name}`
- No polling — the POST response is the final result

### Julia Credentials Management (`run.go`)

The Julia credentials system consists of three main functions:

1. **`createJuliaAuthFile(server, token)`**:
   - Determines depot path from `JULIA_DEPOT_PATH` environment variable (uses first path if multiple)
   - Falls back to `~/.julia` if `JULIA_DEPOT_PATH` is not set
   - Creates `{depot}/servers/<server>/auth.toml` with TOML-formatted credentials
   - Uses atomic writes: writes to temporary file, syncs, then renames
   - Includes all necessary fields: tokens, expiration, refresh URL, user info
   - `refresh_url` is the token's `RefreshURL`, else `deviceRenewURL(server)`; strings are TOML-quoted (`tomlString`)
   - `refresh_token`/`refresh_url` are left out without a refresh token, and `expires_in` when it is 0: Pkg refreshes whenever both are present and takes the earlier of `expires_at` and mtime + `expires_in`, so either would make Pkg refresh with an empty bearer (`authFileContent`)
   - Called by login, refresh (`validToken`, `jh auth refresh`) and `setupJuliaCredentials()`

2. **`setupJuliaCredentials()`**:
   - Public function called by:
     - `jh run` command (before starting Julia)
     - `jh run setup` command
     - `jh auth login` command (after successful login)
   - Ensures valid token via `ensureValidToken()`
   - Never writes a token from the environment (warns that Julia does not get it); a stored login is already there (rewriting it could undo a concurrent Pkg refresh)
   - Returns error if authentication fails

3. **`runJulia(args)`**:
   - Sets up credentials via `setupJuliaCredentials()`
   - Configures environment variables (`JULIA_PKG_SERVER`, `JULIA_PKG_USE_CLI_GIT`)
   - Executes Julia with user-provided arguments (no automatic flags)
   - Streams stdin/stdout/stderr to maintain interactive experience

### Automatic Credential Updates (`auth.go`)

`validToken` (behind `ensureValidToken()`) refreshes an expired or expiring login and writes it back to the same `auth.toml`, so jh and Pkg always share the latest (possibly rotated) refresh token.

### Command Structure

- **`jh run`**: Primary command - always starts Julia after setting up credentials
- **`jh run setup`**: Subcommand - only sets up credentials without starting Julia
- **`jh auth login`**: Automatically sets up Julia credentials after successful login
- **`jh auth refresh`**: Automatically sets up Julia credentials after successful refresh