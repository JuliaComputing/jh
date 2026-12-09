# jh CLI end-to-end tests

This package contains end-to-end tests for the `jh` CLI. They build the binary
and run its read/GET commands against a **live JuliaHub instance** — by default
the platform nightly instance **`nightly.juliahub.dev`**, which has the General
registry and its packages synced.

The tests are **implemented here** (versioned alongside the CLI) but **executed
by the JuliaHub platform nightly CI**, which deploys the instance and provisions
credentials. See [Running in CI](#running-in-ci).

## Layout

One file per command category, plus shared infrastructure:

| File | Commands |
|------|----------|
| [harness_test.go](harness_test.go) | `TestMain`, binary build, isolated-config auth, `runJH`/`runOK` |
| [helpers_test.go](helpers_test.go) | assertions, output parsers, backend-gap/skip helpers |
| [meta_test.go](meta_test.go) | `--version`, `--help` |
| [auth_test.go](auth_test.go) | `auth status`, `auth env` |
| [user_test.go](user_test.go) | `user info`, `user list`, identity cross-check |
| [group_test.go](group_test.go) | `group list` |
| [project_test.go](project_test.go) | `project list`, `project list --user <name>` |
| [dataset_test.go](dataset_test.go) | `dataset list` → `status`/`download` on the first entry |
| [package_test.go](package_test.go) | `package search`/`info`/`dependency` + not-found |
| [registry_test.go](registry_test.go) | `registry list` → `config`/`registrator`/`permission list` on a real registry |
| [vuln_test.go](vuln_test.go) | `vuln <package>` |
| [scan_test.go](scan_test.go) | `scan <manifest>` (--no-wait) → `scan status`/`results <uuid>` + input validation |
| [search_test.go](search_test.go) | `search packages/symbols/code … --json` (parsed JSON shape) + `search code "["` invalid-pattern error |
| [job_test.go](job_test.go) | `job list` |
| [admin_test.go](admin_test.go) | `admin user/token/group/credential list`, `landing-page show` |
| [verbose_test.go](verbose_test.go) | `--verbose` / flag variants of the read commands (`registry list`, `admin … list`, `package search`, `vuln --all/--verbose`) |
| [cli_test.go](cli_test.go) | no-credential CLI surface: subcommand `--help` wiring and `ExactArgs` validation (runs even without a login) |

## How the tests assert (production-ready, not exit-code theatre)

- **Identity** (deterministic on any instance): `auth status` and `user info`
  must report the same server and email the credentials represent, and the two
  commands must agree. Proves auth + a real GraphQL round-trip + correct parsing.
- **Entity chaining**: for commands that need a specific entity, the suite runs
  the `list` command, takes the **first entry**, and drives the detail command
  off it — e.g. `dataset list` → `dataset status`/`download <id>`, and
  `registry list` → `registry config`/`registrator`/`permission list <name>`.
- **Real structure**: listings must match a recognizable shape (`Found N …` /
  `No … found`); detail commands must contain the expected fields (a presigned
  download URL, a registry config `"name"`, a UUID, etc.).
- **Graceful skips on backend gaps, not CLI defects**: when a command is
  unavailable or unauthorized on the instance — missing admin permissions, an
  absent endpoint (404), or a transient timeout — the test **skips** via
  `skipIfUnsupported`. Genuine CLI defects (e.g. a response that fails to parse)
  are deliberately **not** matched by that helper, so they still fail. A GraphQL
  `query is not allowed` is one of them: the server answers only allowlisted
  documents, so it means the CLI sent the wrong document text, and the test
  fails. One known exception: the GraphQL fallback of `jh package` is
  allowlisted only up to JuliaHub 26.3, so from 26.4 a failed REST package call
  ends in "query is not allowed". The package tests skip that case by name
  (`skipIfPackageFallbackDisallowed`) instead of failing. Because a disallowed
  document fails, the suite targets servers whose allowlist has the CLI's
  current documents: JuliaHub 25.10 and later (`jh group list` and
  `jh user list` send web UI documents that 25.7 and 25.8 don't allowlist).
- **Admin commands** require elevated permissions: under a standard test user
  they skip; run under an admin credential they execute. (See
  [Running in CI](#running-in-ci) about credential selection.)

## Design

- **Build-tag gated.** Every file is tagged `//go:build e2e`, so the suite never
  runs as part of the normal `go test ./...` unit suite. Run it with
  `go test -tags e2e ./e2e/...`.
- **Read-mostly.** The suite exercises read/GET commands, so it is safe against a
  shared instance and needs no cleanup. The one exception is `scan`, which
  submits a manifest scan with `--no-wait` (no long poll, nothing to delete).
- **Adapts to the instance.** Tests assert real data/structure when the relevant
  endpoint is available and **skip** when it is not (absent endpoint, missing
  permissions, timeout). Genuine CLI defects, including a disallowed GraphQL
  document, still fail.
- **Skips without credentials.** If no credentials are available, the suite
  skips rather than fails.

## Coverage scope: live e2e vs. unit tests

Coverage of the CLI comes from two complementary layers:

- **This live e2e suite** (build-tag `e2e`) covers **read/GET** commands against a
  real instance, plus local input validation (e.g. `scan` on a missing manifest)
  and the no-credential CLI surface in [cli_test.go](cli_test.go).
- **Plain unit tests** in the repo root (package `main`, **no** build tag, run by
  `go test ./...`) cover the pure/parsing helpers that need no backend:
  manifest/project discovery and `resolveScanInputs` (`scan.go`), advisory link
  and severity selection (`vuln.go`), credential data-URL encoding and the
  add/update **validation** branches (`credentials.go`), the homepage-response
  unmarshaller (`landing.go`), registry-payload validation (`registries.go`),
  `git` URL detection and clone-path helpers (`git.go`), JWT decode/expiry
  (`auth.go`), admin-group parsing (`user.go`), token-date formatting
  (`tokens.go`), and the command-tree wiring (`main.go`).

### Why write/destructive paths are not exercised live

The following are **intentionally not** driven against the live instance, because
doing so would mutate or destroy shared state on a nightly that other suites rely
on, or has no safe disposable target:

| Area | Functions | Why skipped live |
|------|-----------|------------------|
| Registry create/update | `submitRegistry`, `pollRegistrySaveStatus`, `setRegistrator`, permission `set`/`remove` | Persistently mutate registry config |
| Credentials | add/update/delete `token`/`ssh`/`github-app` | Mutate instance-wide credential store |
| Datasets | `uploadDataset`, `createNewDataset`, `uploadToExistingDataset` | Create/overwrite datasets |
| Landing page | `setLandingPage`, `removeLandingPage` | Overwrites the instance landing page |
| Git / Julia / self-update | `cloneProject`, `pushProject`, `runJulia`, `julia install`, self-update | Spawn `git`/`julia`/installer subprocesses; not hermetic |

Where these have backend-independent logic — request-body construction, input
validation, encoding — that logic **is** unit-tested (see the credential
validation and registry-payload tests). Exercising the network mutations
themselves is deferred to a future change that uses an `httptest` server or a
disposable backend; see the PR discussion. The command **wiring** for all of
them is still covered by `TestCommandTreeWiring`.

## Authentication

The `jh` CLI authenticates **only** from its stored login — the server in
`~/.juliahub` and the tokens in the Julia depot's `servers/<server>/auth.toml` —
exactly as it does after a normal interactive `jh auth login`. The CLI is not modified
for CI; there is no environment-variable auth path.

For non-interactive/CI use, the **test harness** materializes a throwaway
login (`~/.juliahub` and `.julia/servers/<server>/auth.toml`) inside an isolated `HOME` from credentials the platform exports,
then runs `jh` against it. This reuses the same credential source the platform
already uses for its other live test suites (e.g. JuliaHub.jl): a headless login
produces an `auth.toml`, and the tokens plus server host are exported as env
vars. The harness translates those into that login (and sets `JULIA_DEPOT_PATH` to
the isolated `.julia`) and removes
`JULIAHUB_TOKEN`, `JULIAHUB_TOKEN_FILE`, `JULIAHUB_SERVER`, `JULIAHUB_HOST` and `JULIA_PKG_SERVER`
from the environment `jh` runs with: `jh` itself treats `JULIAHUB_TOKEN` as a
long-term token that overrides the stored login, and the suite exercises the file
path. `TestAuthTokenFromEnv` covers the environment path separately, passing the
active id token as `JULIAHUB_TOKEN` with an empty `HOME`.

| Variable                | Read by    | Meaning                                                       |
| ----------------------- | ---------- | ------------------------------------------------------------- |
| `JULIAHUB_SERVER`       | harness    | Target host, e.g. `https://nightly.juliahub.dev` (scheme optional). Written as the `server=` line of `~/.juliahub`. |
| `JULIAHUB_ID_TOKEN`     | harness    | OIDC `id_token` from `auth.toml` — written as `id_token` in the isolated `auth.toml`, used by most `jh` API calls. |
| `JULIAHUB_TOKEN`        | harness    | OAuth `access_token` from `auth.toml` — written as `access_token` (optional; falls back to the id token). |
| `JULIAHUB_REFRESH_TOKEN`| harness    | Optional `refresh_token`; written as `refresh_token` (with JuliaHub's renew `refresh_url`) if present. |

When these are supplied, the harness writes the isolated config and runs `jh`
with `HOME` pointed at it, so a stale login on the runner cannot interfere and a
developer's real login is never touched. When they are absent, the suite
falls back to the real login (a developer's existing `jh auth login`).

> **Note:** Most `jh` commands send the **`id_token`** as the bearer token (only
> a few dataset operations use the access token). The platform `auth.toml`
> contains both — make sure the CI step exports `JULIAHUB_ID_TOKEN`, not only
> `JULIAHUB_TOKEN`.

## Running locally

Against your existing `jh auth login` (from the repo root):

```bash
make e2e            # all tests
make e2e-fast       # skips the slow project-list tests (GraphQL can be slow)

# or directly:
go test -tags e2e -v ./e2e/...
go test -tags e2e -v -run TestDataset ./e2e/...     # one category
```

Against a different instance without touching your login — supply explicit
credentials and the harness writes a throwaway isolated config:

```bash
JULIAHUB_SERVER=https://nightly.juliahub.dev \
JULIAHUB_ID_TOKEN="$(jh auth env | sed -n 's/^JULIAHUB_ID_TOKEN=//p')" \
  go test -tags e2e -v ./e2e/...
```

To test a prebuilt binary instead of rebuilding, set `JH_BIN`:

```bash
JH_BIN=./jh go test -tags e2e -v ./e2e/...
```

## Running in CI

These tests run from the **JuliaHub platform** repo's nightly CI, which already
deploys `nightly.juliahub.dev`, provisions test credentials, and has a headless
login (`login-and-get-auth-toml`) that yields an `auth.toml`. The wiring there:

1. A composite action `.github/actions/jh-cli-e2e/` performs the headless login,
   extracts the `id_token` **and** `access_token` from the `auth.toml`, checks
   out this repo, and runs `go test -tags e2e ./e2e/...` with `JULIAHUB_SERVER` /
   `JULIAHUB_ID_TOKEN` / `JULIAHUB_TOKEN` set (the harness turns those into a
   `~/.juliahub`).
2. A `jh-cli-e2e-tests` job in `platform-instance-tests.yml` (gated by a
   `run-jh-cli-tests` input), modelled on the existing `juliahubjl-tests` job.
3. `build-nightly.yml` enables it for the `nightly.juliahub.dev` run.

> **Credential selection.** That job authenticates as the standard **test** user,
> so the `admin *` tests skip there. To exercise them in CI, point the job at the
> **admin** credential (already exposed by `reusable-get-credentials`); admin is a
> superset, so the non-admin tests still pass.
>
> **Export the id token.** Most `jh` commands send the `id_token` as the bearer
> token; only a few dataset operations use the access token. Make sure the CI
> step exports `JULIAHUB_ID_TOKEN`, not only `JULIAHUB_TOKEN`.
