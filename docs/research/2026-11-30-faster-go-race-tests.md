# Making the slow Race group faster

Date: 2026-11-30. Issues: #1427 (measuring), #1433 (approved). The owner asked how other projects do this. Nothing
else below is approved.

## Where the time goes

`internal/controlplane/orchestration`, measured on Windows with `GOMAXPROCS=4 -parallel 4` and **without** `-race` at
1e964194, unless noted. Shares and gains under Race on Linux may differ.

- Tests whose name contains `Migration` or `Migrate` took 47.4-54.5 s over three runs, and all the others 21.2-22.2 s.
- With `synchronous=OFF` instead of `FULL` (a temporary edit of `internal/shared/sqlite/sqlite.go`, not kept, with the
  full and off runs alternating), they took 44.5-48.8 s and 6.9-9.0 s. All tests passed. So syncing to disk is most of
  the other tests' time on this machine, and only a small part of the migration tests' time.
- In a CPU profile of the migration tests with `synchronous=OFF` (the shares overlap), 75% is under SQLite's SQL
  parser (`sqlite3RunParser`), 33% under reloading the schema (`sqlite3InitOne`) and 29% under the check after a
  rename (`renameTableTest`).
  Inference: this work grows with both the schema and the number of migrations each test runs.

## What other projects do

Checked by hand in their code, docs or pull requests, except where the table says otherwise.

| Technique | From | For us |
|---|---|---|
| No race instrumentation in the translated SQLite engine | Gitea `Makefile:71-72` at 6057629e, go-gitea/gitea#39914 | #1427, being measured |
| One pass through the migrations, each test at its own version | Coder `coderd/database/migrations/migrate_test.go:348-450` at c1fec5f6, coder/coder#29460 | #1433. It targets the biggest share of the time, and every check must stay |
| `synchronous=OFF` with WAL, for test databases only | Grafana `pkg/services/sqlstore/sqlutil/sqlutil.go` and `sqlstore_testinfra.go` at e09ef249, grafana/grafana#97247. Its first aim was fewer flaky tests, and no time gain is given | Proposed, not approved |
| A journal in memory for the SQLite test config | Gitea `tests/sqlite.ini.tmpl:8`, go-gitea/gitea#39842 (one of several changes, with no number of its own) | Not chosen: our databases must be in WAL mode, which `sqlite.Open` checks |
| Hash top-level test names into shards and run each shard with `-run` | Tailscale `cmd/testwrapper/testwrapper.go` at 6e16dac, with 4 jobs for its integration tests under Race; tailscale/tailscale#19887. No time gain found | Only if it is still slow after the steps above: it shortens the wait but doesn't cut the work |
| Build Race test code on main to fill the build cache, with one writer per key | Gitea `.github/actions/go-cache/action.yml` and `cache-seeder.yml` | Later. Our Race caches were last saved on 2026-11-28, and a key is saved again only when `go.mod` or `go.sum` changes. Listed caches total 11.6 GB, so check the repository's cache limit first |
| Squash old migrations into one schema and remove their tests | GitLab `doc/development/database/migration_squashing.md` (on master, read 2026-11-30) | No: it removes checks |
| Raise the oldest supported version and retire older migrations | Gitea `modelmigration/migrations.go`, minimum version (from the survey, not checked by hand) | No: it drops upgrades and their checks |
| Keep Go's test results between CI runs | The survey found that Coder's `test-cache` action stores test data, such as Terraform providers, not Go test results, and found no measured gain elsewhere (not checked by hand) | No: no reference with a measured gain, and Race reruns every test on purpose (`-count=1`) |

## Recommendation

1. Finish measuring #1427, then do #1433. These target the engine and the migrations, where most of the time goes.
2. Add `synchronous=OFF` for test databases, as Grafana does:
   - Only a test helper can set it. `sqlite.Open` keeps `FULL` for everything that ships, still reads it back, and a
     test still proves that. WAL, foreign keys, the locking mode and the single connection stay the same.
   - Tests that check durability, recovery after a crash or the pragmas keep `FULL`. List them first. A test that opens
     its database through the product's own startup code also keeps `FULL`.
   - Accepted risk: if the operating system crashes or the power fails during a test, its temporary database can be
     corrupted. A crash of the test process alone doesn't lose committed data
     ([SQLite docs](https://www.sqlite.org/pragma.html#pragma_synchronous)).
   - Faster commits can change test timing, so measure it on CI separately, the same way as #1427. If a test fails,
     find the cause.
3. If orchestration is still the slowest job, consider Tailscale's split. Look at the build cache only once #1427's
   report gives its compile time.

Not checked: how much of this applies under Race on Linux. Only CI runs can show that.
