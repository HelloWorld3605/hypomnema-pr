# Continuous integration

[CI](../.github/workflows/ci.yml) runs on pull requests and pushes to `main`.
`Changes` skips downstream jobs for changes confined to Markdown or `docs/`.
On pull requests it reads changed files from the GitHub API without checking out the repository,
and filters jobs by surface (`go`, `web`, and `web_server`, issue #2209):
Go jobs (`Static`, `Unit`, `Race`) run on Go/shared/migration/OpenAPI/tooling/CI changes;
web client jobs (`Web checks`, `Web e2e`) run on `web/**`, `api/openapi.yaml`, `Makefile`, or `.github/**` changes;
`Web e2e (server)` runs on `web/**`, `api/**`, `internal/controlplane/**`, `internal/shared/**`, `go.mod`, `go.sum`, `Makefile`, or `.github/**` changes;
and `Web build` runs whenever either `web` or `web_server` is active.
On non-docs pushes to `main` and manual dispatches, every surface runs.
On pushes to `main` `Changes` diffs the checked-out repository.
`Required` is the branch protection check. It runs after every check, including
the Unit, Race and browser matrices. It requires every job whose surface gate is active to succeed
and every gated-off job to be skipped.
A failed, cancelled, or unexpectedly skipped job makes the gate fail.

| Job | What runs |
| --- | --- |
| Static | `make verify-static`. On a PR, Go code generation checks run when schema, queries, generated files or generator inputs change. Migration checks compare against main and allow time-named migrations. On main they compare against the previous push SHA and refuse time-named migrations. `govulncheck` runs on pushes to `main` and manual dispatches. |
| Unit | `make unit` runs the video packages and the rest of the Go suite in parallel. Both jobs install pinned ffmpeg and ffprobe. The non-video job sets up and requires the coordinator's bubblewrap sandbox. |
| Race | `make race` partitions all Go packages into API, clients, control plane and other groups. PRs run the clients and control-plane groups. Pushes and manual dispatches run all five groups. Unit covers all groups on PRs. Race does not check SQLite's engine (`modernc.org/sqlite/lib`, built with `-race=false`, issue #1427) nor `checkptr` in `modernc.org/...` (#517): it does not see races inside the engine, whose own locks are not instrumented; our code and the driver are. |
| Web checks | All code runs lint and unit test the web client. All code runs also check unused code (knip) and formatting. PRs check the generated web API client when its inputs or outputs change. Pushes and manual dispatches also run the Zalo bridge and pi extension checks. |
| Web build | One production frontend build. The build also typechecks the web client. The cache uses the tracked web tree, Node version and runner platform. The job shares `web/dist` as a run artifact. |
| Web e2e | Eight Playwright shards share the desktop and phone projects at test-level granularity. Each starts only Vite preview using the shared web build. |
| Web e2e (server) | Runs Playwright's `server` project (`web/tests/server.spec.ts`) against the Go control plane (`go run ./tests/server`) embedding the shared web build. |

All Go jobs (`Static`, `Unit`, `Race`, `Web e2e (server)`) share one `~/go/pkg/mod` cache
(populated by `Static` on `main` via `.github/actions/setup-go`) and keep
per-job `~/.cache/go-build` caches scoped by exact Go version (issue #2003).
The [Release](../.github/workflows/release.yml) workflow also uses `.github/actions/setup-go`
to restore `main`'s shared `~/go/pkg/mod` cache read-only without writing tag-scoped caches
(issue #2100).
`Static` installs the prebuilt `golangci-lint` binary at the exact version
pinned in `tools/ci/go.mod` and caches `~/.cache/golangci-lint` on `main`, while
local `make lint` continues to run `go tool`. Main pushes seed the shared module
and `golangci-lint` caches by exact key and restore-then-save per-job build caches
with a Go-version-scoped prefix fallback so dependency bumps stay warm (#2204);
PRs restore with prefix fallback without writing caches. The Playwright
jobs restore the pnpm store and the headless Chromium cache; `Web e2e (server)`
also runs `go mod download` before Playwright so it never downloads Go modules
inside Playwright's web server (#1459). The setup-web action installs the pinned pnpm
release binary directly from GitHub Releases, checks that `pnpm --version`
matches web/package.json's `packageManager`, and fails with that cause when it
does not (#1773). When a failed shard outlives the web artifact, rerun all jobs to
rebuild the artifact.

To rehearse the main checks against a CI branch, use
`gh workflow run ci.yml --ref <branch>`. A manual dispatch runs the full
matrix and refuses time-named migrations. It compares migrations against
current main when run on a branch, or against its first parent on main.
Releases still wait for the tagged commit's successful **push** CI run and
build their own binaries and bundled assets.

Use `gh run list --workflow ci.yml` to find a run and
`gh run view <run-id> --json jobs` for its job and step timestamps. For the
previous layout, see the [CI research note](research/2026-11-10-ci-and-tests.md).

## The `hypomnema/review` status

On GitHub, the control plane posts `hypomnema/review` on each observed pull request head (issue #1937).
A worker head that needs review starts `pending`. A correct verdict for that full SHA posts `success`.
An incorrect verdict posts `failure` with a link to the reviewer Task. A push needs its own verdict. A
blocked or unavailable review, including a review held at the round limit, leaves the status pending
and the control plane wakes the coordinator. Hypomnema's CI reader evaluates `Required` and the other CI
checks without counting this status.

The GitHub App observes PRs when they open, reopen or receive a push. Owner and owner-session branches
without a worker association get `success` with “no review needed.” Docs-only work can use a quick
Task, the same exemption as other quick work. A quick Task must report publishing that exact head
through `publish_branch` to qualify. The follower also picks up open worker heads while their Runs
are active and keeps looking up quick heads after their Runs finish. GitLab uses the existing
`review` commit status and quick-head lookup.

The repository's Connection token posts the status. It needs “Commit statuses: write” or a classic
token with `repo` scope. The GitHub App reads PRs and receives webhook deliveries. The follower retries
failed requests on its next pass for up to a day.

### Enable the required status

1. After the control-plane release is live, verify `hypomnema/review` appears on new worker and owner
   heads. Check already-open PRs before enabling the rule. An open owner PR that predates the rollout
   needs a new delivery, such as reopening it or pushing its next change. The migration requeues
   previously posted worker statuses for open Runs and quick PRs the control plane still follows.
2. The coordinator asks the owner before changing branch protection. Keep `Required` and the other
   required checks, and add `hypomnema/review` to the required status checks for `main`. Choose the
   status's posting source if GitHub offers it. GitHub auto-merge then waits for both CI and review.
3. Confirm a worker PR stays open with auto-merge enabled and green CI while the review status is
   pending. Confirm a correct review changes the status to success only on its reviewed head.
