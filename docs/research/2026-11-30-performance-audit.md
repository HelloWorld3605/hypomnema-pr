# Performance audit beyond #1512

Date: 2026-11-30. Issue #1519, approved by the owner on 2026-11-30. This note brings together the ten areas for one
review. It uses isolated experiments and previously collected read-only observations from zm. Existing work on SQL,
locks, disk, provider speed, Zalo and CI is cited where it bears on the findings.

Repository read for the first runs: `main` at `50283f6e`. Machine: node worker, 12 cores, 31 GB, Go 1.27.4,
Node 24.22.3, Chromium headless shell 1255 (Chrome 159). Dataset: fake only (made-up chats, a mock provider, a fake pi
that is the coordinator test binary). Another worker's `orchestration.test` was running (~175% CPU) during the soak
and the re-runs; treat latencies as noisy by that much and see the A/A rows. The later runs give their base and
conditions in the relevant areas.

**Corrected on 2026-11-30** with the reviewed results of two follow-up investigations: the six lost Dispatches
([#1605](https://github.com/kl3inIT/hypomnema/issues/1605#issuecomment-7280996168)) and the 30 s `client_gone` rows
([#1606](https://github.com/kl3inIT/hypomnema/issues/1606#issuecomment-7281008488)). Both results were checked by a
model from another vendor. Each corrected passage is marked "Corrected 2026-11-30"; the original numbers and how they
were measured are kept beside it, so the two can be compared. Affected: area 7.1, the limits of areas 7 and 8, 9.1,
9.4, 10.2, 10.4 and the ranking. The real Dispatch ids once in 9.1 and the ranking are replaced by labels.

## Part 1: how references measure

The issue named commits; I cloned the current default branch of each, so I give both.

| Reference | Clone (issue's commit) | What it measures; noise control | Path:line read | Use at our size |
|---|---|---|---|---|
| t3code | `46f558a4` (`0fbd32628`) | One benchmark per surface (server, web, mobile); `ab` alternates A B then B A on one machine; A/A noise floors; a machine watcher records competing CPU; server benchmark: CPU, RSS, heap, first-request latency, `--soak`; web: production build, seeded server, headless Chromium, DOM size and heap after GC | `docs/internals/16_performance-regressions.md:3-63` (server, shared), `:65-89` (web); `scripts/metrics/core/run.ts:1-3,151,167` (alternation, watcher), `scripts/metrics/core/report.ts:1-2,245,249` (A/A floors) | Method copied: ABBA order, A/A first, cold/warm stated, DOM and heap. Its CI gates and bootstrap compare are not needed. |
| OpenClaw | `25bac1aec` (`e0cdb71ce`) | Session start on an isolated gateway: ACK, first provider request, first text, first tool, p50/p90/p95/max, fresh vs warm cohorts; mock provider; no browser rendering | `docs/reference/session-start-measurement.md:8-58`; `scripts/perf/turn-start-phases.ts:400-406,503` | Milestone list used for area 2 (new vs warm pi). Its busy-gateway fixture (10,800 sessions) is far larger than ours. |
| Bifrost | `38e2170` (`5ca2ca3`) | Go benchmarks of the gateway's per-streamed-event cost, apart from the provider's time | `core/providers/utils/ssestream_bench_test.go:3-13,58,81` | Idea used: separate our cost from the provider's. I measured end to end (direct vs through the gateway), because we have no per-event function to benchmark in isolation. |
| Coder | `6993824` (`c1fec5f6`) | One scale-test stage per traffic kind; dashboard stage with headless Chromium; web build visualizer behind `STATS` | `docs/install/validate/scale-testing.md:17-34`; `site/vite.config.mts:7,42` | Method only (a stage per kind of traffic). Its 2,000-user load is out of scope. The visualizer is the tool to find JS weight (proposal below). |
| LiteLLM | `7fb2c88b` | SDK overhead benchmarks with `mock_response` (no network): provider resolution, response build, token count, cost; run by CodSpeed on pushes to main | `tests/benchmarks/test_inference_benchmarks.py:1-9`; `.github/workflows/codspeed.yml:1-12`; benchmark list `tests/benchmarks/` (e.g. `test_sse_lines_benchmarks.py`) | Confirms the gateway method: mock the provider, measure only our overhead. Its CI service is a gate, not in this issue. |
| Hermes | `64a0dbbc` | TUI pipeline profile: `scripts/profile-tui.py` drives the TUI under `HERMES_DEV_PERF`, holds a key, summarizes a JSON-lines perf log, repeatable timing | `scripts/profile-tui.py:1-20`; `ui-tui/src/lib/perfPane.tsx:7-9` | Supports "drive the real built client, log timings, summarize". It is a TUI, so no browser method. |
| Grafana | `5ba96c87` | `e2e-playwright/dashboard-cujs` tests user journeys; I found no timing measurement in it (grep for `performance`, `measure`, `duration` in the CUJ spec) | `e2e-playwright/dashboard-cujs/README.md:1-5` | Not a source of a method; not used. |

Per area (the issue asks 3–4 references): web = t3code, Coder, Hermes (three; Grafana has none); Bot reply = OpenClaw,
t3code (two; searched `docs/` and `scripts/` of Hermes and LiteLLM for first-token or session-start measurement, found
none beyond LiteLLM's SDK benchmarks); gateway = Bifrost, LiteLLM, OpenClaw (mock provider), t3code (A/A); nodes/workers
and background = t3code (`--soak`, and `scaling` to split per-thread cost from fixed cost,
`docs/internals/16_performance-regressions.md:52-54`); public path = no reference has a method; I took plain `curl -w` timing. Start from what
most do: mock provider, alternate A and B, A/A first, record cold or warm.

## Measurement method

The original comparisons aimed for an A' arm (the same thing twice), ABBA alternation and 20 warm-up requests. The
individual areas state which repetitions were actually run. Median and max are shown (p95 only for n≥100); cold = fresh
browser context (empty HTTP cache), warm = second load in the same context; "settled"
= first paint seen and no DOM change for 1.5 s (the settle time is the last DOM mutation). Production web build
(`pnpm build`), served by the real control plane (`web/tests/server`) with the client API faked by a proxy.

## Results

### Area 3: gateway (chat completions wire only)

In-process `httptest` mock provider; the real handler and SQLite. Median of n (300 small, 100 for 1000 events and 1
MiB). Run 1 / run 2 (re-measured):

| Case | direct A | direct A' (A/A) | through gateway B | Extra |
|---|---|---|---|---|
| non-stream, small: first byte | 106 / 117 µs | 116 / 131 µs | 1.47 / 1.74 ms | ≈1.4–1.6 ms |
| stream 20 events: total | 298 / 308 µs | 317 / 316 µs | 1.90 / 2.02 ms | ≈1.7 ms |
| stream 1000 events: total | 7.78 / 7.03 ms | 7.67 / 7.19 ms | 14.7 / 13.6 ms | ≈6.5 ms, ≈7 µs per event |
| stream 20 events, 1 MiB prompt: first byte | 0.77 / 0.69 ms | 0.80 / 0.71 ms | 6.5 / 6.1 ms | ≈5.5 ms |
| non-stream, 1 MiB prompt | 0.68 / 0.62 ms | 0.68 / 0.68 ms | 6.8 / 6.8 ms | ≈6.2 ms |
| 128 concurrent × 10 streams × 200 events: wall / CPU | 0.37–0.42 s / 1.5 s | | 1.54–1.65 s / 5.5–6.0 s | CPU ≈3.7×, wall ≈4× |
| same at 128: heap in use at peak (run 1 only) | 13–20 MiB | | 27 MiB | |

CPU profile (run 1, synthetic): `recordUsage` 8% of samples, SQLite prepare 8.4%, `relayStream` 25%. Usage is written
inside the request path (`internal/controlplane/modelgateway/chat.go:362`). That the usage write is the cause of the
fixed 1.4 ms is inferred from the profile, not isolated. Cause of the 1 MiB cost (≈5 ms: body buffering or copy) not
isolated. Provider TTFT is hundreds of ms (#856), so this is ≲2% there. Not measured: the translated wires (messages,
responses, codex, claude, antigravity), tool-call streams, real network.

### Area 2: Bot reply

Fake pi, real Supervisor and SQLite; from the commit of the owner's message to the first coordinator text in the
database.

Run 1 / run 2: new pi p50 108 / 99 ms (p95 120 / 109, n=30); warm pi p50 10.2 / 9.0 ms (p95 15.8 / 12.1, n=90). Several
new chats at once, time until the last has text, p50 of 5 reps (run 2): 1 chat 101 ms, 4 → 410 ms, 8 → 904 ms, 16 → 1.96
s (run 1: 457, 945 ms, 2.1 s). That is ≈100–130 ms per chat in a line, which fits `procFor` holding `s.mu` through
`start` (`internal/controlplane/coordinator/coordinator.go:525-596`). The cause and fix belong to #1512; the numbers go
to #1520. The fake pi is a floor: real pi start time was not measured (no pi on the node). Not measured: gateway first
request, text delivery to the browser, SSE.

### Area 1: web client

Original build: 27 s; 585 JS files, 19.9 MB raw, 4.6 MB gzip; biggest: `monaco-appearance` 3.26 MB (816 KB gz),
`yaml.worker` 1.0 MB, `index` 936 KB (297 KB gz), `emacs-lisp` 790 KB, `cpp` 786 KB. The server sends gzip (a
`curl` with `Accept-Encoding: br, gzip` got `Content-Encoding: gzip`), not brotli. Assets are
`max-age=31536000, immutable`; `/` is `no-cache`.

#### Web re-measure with A/A

Production build of `main` `8dcf44d2` (`pnpm --dir web build`, 38 s), the control plane of `web/tests/server`, headless
Chromium (Playwright 1.x, chrome-headless-shell 159), same fake API as PR #1545's A.4, but **answering as the real
server does** (`FAKE_STREAM=cursor`: history page = newest `limit` messages, the client asks for 50; the stream sends
only what follows its cursor: `use-chat-stream.ts:27`, `clientapi/chats.go:454-466`, as the coordinator told). Series A
and B are identical and taken alternately (A,B,A,B…): 5 samples each, fresh browser context per sample; cold = first
visit, warm = second load in the same context. Median / max, ms. Desktop Chrome; phone = Pixel 7 profile with CPU 4×
throttle and 170 ms / 9 Mbit/s (an emulation).

| Page | Profile | Cold settle A | Cold settle B | A vs B | Warm settle A | Warm settle B | A vs B | FCP cold A / B | Transfer cold / warm | API calls | DOM |
|---|---|---|---|---|---|---|---|---|---|---|---|
| New chat | desktop | 472/555 | 460/500 | 2.6% | 243/269 | 240/303 | 1.3% | 460/448 | 979 / 5 KB | 17 | 268 |
| New chat | phone | 5,530/5,666 | 5,574/5,662 | 0.8% | 1,685/1,793 | 1,618/1,630 | 4.1% | 5,044/5,088 | 979 / 5 KB | 17 | 268 |
| Chat, 6 messages | desktop | 928/1,188 | 952/1,023 | 2.6% | 617/721 | 643/679 | 4.2% | 444/488 | 1,032 / 8 KB | 26–27 | 480 |
| Chat, 6 messages | phone | 6,804/6,888 | 6,684/6,981 | 1.8% | 2,217/2,469 | 2,347/2,543 | 5.9% | 5,064/5,080 | 1,033 / 8 KB | 27 | 480 |
| Chat, 600 messages | desktop | 1,029/1,178 | 1,006/1,090 | 2.3% | 723/761 | 720/729 | 0.4% | 468/444 | 1,043 / 18 KB | 26 | 1,748 |
| Chat, 600 messages | phone | 7,341/7,889 | 7,330/7,484 | 0.2% | 3,188/3,400 | 3,024/3,095 | 5.4% | 5,028/5,012 | 1,044 / 18 KB | 26–31 | 1,748 |

- In the explorer's A/A runs, settle medians varied by at most 6%, and transfer, JS (2.5–2.6 MB, 98–103 files),
  requests and DOM reported 0% noise. The independent review measured 9.3% on the cold desktop short chat
  (929 / 1,015 ms). Use an A/A run for the page and profile being compared.
- Against the earlier note (no A/A), the differences are far above that noise, so the earlier absolute numbers were
  load-dependent, or came from the other fake: short chat phone revisit 3.8 s then vs 2.2–2.3 s now; new-chat desktop
  first 0.74 s then vs 0.47 s now; 600-message chat desktop 2.3 s then vs 1.0 s now, phone first 14.2 s then vs 7.3 s
  now, phone revisit 11.3 s then vs 3.0–3.2 s now (the 600-message gain is the fake, as PR #1545 already found: 1,748
  elements, not 15,913).
- What dominates: the phone first visit's first paint (5.0 s) is the 2.5 MB of JavaScript over the emulated 9 Mbit/s and
  4× CPU, the same for every page; the warm load removes it (5–18 KB transferred). The 600-message chat renders 1,748
  elements, so the earlier "all messages rendered" worry applies only to a chat whose earlier pages were loaded by
  scrolling or that received many messages while open: **still not measured**.
- Not covered: Runs, a Task, heap and DOM over repeated use, real API sizes, a real phone.

Implementer's check (2026-11-30, see Appendix A.4): the first 600-message figure came from a fake API that sent
all 600 messages. Answered as the server answers (the newest 50 first), the same chat settled in about 1.0 s with
1,748 elements in the earlier desktop check. The A/A table above is the baseline for the three chat pages.

#### Other pages from the original run

Production build, 5 samples. These pages were outside the A/A re-measure. The phone profile is the same emulation.

| Page | Desktop first visit: FCP / settled | Desktop revisit: settled | Phone profile first: FCP / settled | Phone revisit: settled | Transfer (first) / JS loaded / API calls / DOM |
|---|---|---|---|---|---|
| Inbox | 0.41 / 0.44 s | 0.39 s | 3.4 / 3.8 s | 2.0 s | 797 KB / 2.0 MB (48) / 21 / 233 |
| Bots | 0.28 / 0.31 s | 0.31 s | 2.7 / 3.1 s | 1.8 s | 541 KB / 1.2 MB / 16 / 266 |
| Settings → Models | 0.31 / 0.31 s | 0.29 s | 3.2 / 3.4 s | 1.5 s | 548 KB / 1.2 MB / 9 / 248 |
| Settings → Usage | 0.32 / 0.33 s | 0.29 s | 2.5 / 2.8 s | 1.7 s | 568 KB / 1.4 MB / 7 / 52 |
| Machines | 0.32 / 0.30 s | 0.31 s | 2.5 / 2.7 s | 1.5 s | 440 KB / 1.0 MB / 6 / 200 |

### Area 4: nodes and workers

- Protocol only (e2e test, fake Runner, real WebSocket, n=30, two runs): task created → placed on the node p50 3.6–3.7
  ms (p95 5.5–6.3); created → `Runner.Start` called p50 11.3–11.9 ms (p95 15–18.5); created → TaskRunning p50 13.7 ms;
  worker's Finished → TaskSucceeded p50 5.6 ms (p95 6.9–8.5). The control plane and the node link are not where time
  goes.
- `git worktree add` of this repo (108 MB checkout), local clone, 5 runs: 0.84–0.87 s each (A/A spread 0.03 s); remove
  0.09 s. Setup script and agent start were not measured; they depend on the repository and the CLI.
- Node daemon (the one running on this node, `hypomnema-node run`, uptime 48 min, with this and two other workers
  running; read of /proc twice, 30 s apart): RSS 28.2 MB, 23 threads, 13–14 fds, CPU +50 ticks (0.5 s) in 30 s ≈ 1.7% of
  one core. Its timers are 10–30 s heartbeats and 5 min cleanup (`internal/shared/nodeproto/nodeproto.go:120-127`,
  `internal/node/daemon/*.go`), so no busy poll is visible.
- Not measured: reconnect cost, idle daemon with zero workers, real startup. Disk and memory-ceiling findings: none new;
  see #1472, #1501, #1313.

### Area 5: background and long use

A short run of 10 min, not a long soak.

Control plane = the real `hypomnema serve` of `web/tests/server` (uptime 50 min, after about 600 page loads), then a 590
s drive of ~7 owner reads a second plus a 1 s SSE open every 5 s; samples every ≈11 s (50): RSS 103.0 MB → 110.7 (57 s)
→ 112.4 (126 s) → 113.1 (265 s) → 113.2 (404 s) → 113.4 MB (590 s); the last 400 s grew 0.3 MB (≈0.04 MB/min): settled.
Threads 10 and fds 15 at every sample. CPU 9.9 s in 590 s ≈ 1.7% of a core under that load. Goroutine counts were NOT
measured: pprof is off and I may not turn it on. A 10-min run says nothing of a leak over days; t3code's `--soak` would
need a longer run.

Static reads: Zalo failed file downloads are marked (`internal/controlplane/messaging/zalo/store_past.go:169`) and
skipped by the backlog query (`:180` `media_error = ''`), so the retry is bounded on `main` (#1372 holds in code). The
first pass inferred that the 582 lines on 30 Nov were new messages each failing once. Area 9.4 adds evidence from
the later log sample. `serve.log` is
`StandardOutput=append:` by systemd with no rotation (`deploy/controlplane/setup-controlplane.sh:45-46`).

#### Production reads

Done by the coordinator on 2026-11-30 at about 06:20 UTC, read-only; I did not run them.

- serve.log 202,097,261 bytes; no logrotate rule for it in /etc/logrotate.d.
- Control plane v0.9.151, two reads 10 s apart: rchar +193 MB/s, syscr ≈47.7k/s, syscw ≈436/s, write_bytes ≈67 KB/s,
  wchar ≈211 KB/s; VmRSS 168.5 → 170.5 MB; 12 threads; 83–86 fds. The read rate (193 MB/s) is #1512's `rchar` finding.
  The log write rate (≈211 KB/s wchar) is small and the disk write rate is ≈67 KB/s: the cost of writing logs is low;
  the issue is that the file grows without a limit.

### Area 6: public path

The coordinator's single GETs from zm, 2026-11-30.

| Path | Public: DNS / connect / TLS / TTFB / total | Local 127.0.0.1 HTTP/1.1: TTFB / total |
|---|---|---|
| `/healthz` | 2.8 / 3.0 / 36.1 / 37.7 / 37.8 ms, 200 | 0.69 / 0.74 ms |
| `/` | TLS 36.5, TTFB 38.2 ms, 893 B | 0.56 / 0.61 ms |

From the coordinator's host, 3 GETs of `/healthz`: TTFB 49–130 ms. `server: openresty`, HTTP/2,
`cache-control: no-cache` on `/`. `ARCHITECTURE.md:8392-8396` says the address is served by the machine's Nginx Proxy
Manager (OpenResty) with Let's Encrypt, 130 MiB bodies, 720 s timeouts, and reached the control plane at
`172.17.0.1:18990`; it records 0.25 s per request through the domain and 1.5–14 s through Funnel (#581). So #581 is
still fixed (now 38 ms total from zm against 0.25 s recorded). The time is the TLS handshake and the proxy, not our
handler (<1 ms): inferred from one sample each, with a single GET per path; the cause of 36 ms TLS (key type, hairpin
through Docker) was not isolated.

### Area 7: AI performance and fallback chains

Base: `main` at `8dcf44d2`. Machine: node, 8 cores, load about 1 to 1.5 (checked with `ps` first: no #1520 or #1528
measurement ran here; the web run used one Chromium at a time). References were cloned shallow on 2026-11-30 and are
cited at their HEAD of that day: Bifrost `38e2170`, OpenClaw `0c5601677`, oh-my-pi (omp) `213e0bc`, LiteLLM `3c0f3738`,
new-api `04dfcbb` (the issue's older commits were not checked out; paths and lines below were read at these).

#### 7.0 Fault check, first (reported to the coordinator; #1550)

Setup: a Bot key whose model `primary` has ONE target, Bot fallback `backup` healthy (Appendix B.1; header timeout set
to 300 ms in the scratch copy because `responseHeaderTimeout` is a constant, 2 min, `chat.go:49`).

| Primary's failure | Result | Fallback served? |
|---|---|---|
| control: target answers 503 | 200 from backup, `attempts=2` | yes |
| refused connection | 502 `upstream_unavailable`, `outcome=transport_error` | **no** (`backupCalls=0`) |
| no response headers (300 ms in test, 2 min in prod) | 502 after the timeout, `transport_error` | **no** |
| stream: 200 sent, silent before first event | 200 already sent, then `truncated` "no event for 300ms" | **no** |
| stream stops after first text | `truncated` | no, correct (text already reached the client) |

Cause in code: `tryChat` sets `exhausted, code = false, ""` for a send error that is not a cooling error and continues
(`chat.go:469-481`); after the last target it returns `exhausted=false`, and `serveChat` runs `botFallbacks` only if
`exhausted` (`chat.go:378-379`). Earlier targets of the same model are tried (`continue`); only the LAST target's
transport error is the gap. The stream case: `relayStream` writes 200 and flushes before any provider event
(`chat.go:605-612`), so no switch is possible after that.
pi does not rescue it: the control plane sends `set_auto_retry=false` (`internal/controlplane/coordinator/proc.go:127`),
and pi 1.5.2 (`@earendil-works/pi-coding-agent`, `dist/core/agent-session.js`) has no model fallback (grep "fallback"
finds nothing; its retry is same-model and is off here). So a Bot turn on a dead provider fails (after up to 2 min for a
hang) while a 503 falls back at once.
References: Bifrost `docs/features/retries-and-fallbacks.mdx` (`transient` = network error or 5xx; `timeout` row:
"Fallbacks run after a provider or TTFT timeout; an expired request deadline ends the request, so no fallback runs");
`core/bifrost.go:5871-5912` `shouldTryFallbacks` (falls back on every primary error except cancel,
`AllowFallbacks=false`, and a caller fault of an inferred chain); `core/bifrost.go:6404-6411` (a first-token deadline
for every attempt but the last). OpenClaw `src/agents/failover-policy.ts:12-24` (`timeout` is a transient failover
reason).
How often in production: **0.** `transport_error` rows in 3 days: none; `truncated`: 5 (max 47.5 s; 3 `cyber_policy`, 1
`overloaded_error`, 1 "upstream closed before response.completed"). The fault has not hurt in 3 days; its cost when it
does is up to 2 min per Bot turn.

**Related findings from the same code (new, same family; add to #1550 or a sibling issue):**
1. **A transport error or header timeout on a subscription account does not rotate to the next account and does not rest
   the account.** `tryAccounts` returns at once when the attempt errs (`accounts.go:238`); `claudeDo` returns the error
   without cooling (`claude_adapter.go` `claudeDo`). Measured with 2 Claude accounts (B.2): header timeout on account 1
   gives 502, account 2 is never asked, and the next request goes to account 1 again (`backendCalls=[acc1]`,
   `cooledUntil_zero=true`). With fill-first order every request would lose the full timeout until the provider answers.
2. **A stream that stays silent before its first event has no idle timer on the translated adapters** (Claude, Codex
   chat path, Antigravity, OpenCode): `translated` calls `next()` on a bare `bufio.Scanner` (`translated.go:63-83,115`);
   only the Codex responses path holds its opening under `watchStreamIdle` with `openingMaxWait` 20 s
   (`codex_opening.go:34,55`). In the test the idle timeout was 300 ms yet account 1's silent stream was left only when
   the fake closed it after 3 s (`gap=3.003s`). In production only the client leaving, or the provider closing, ends it.
   Not seen in data (0 such rows), unknown how often it could happen.
3. Worker keys never get a Bot fallback: `botFallbacks` returns nothing when `key.ChatID == ""` (`chat.go`,
   `botFallbacks`). So the 738 `no_account` 429s of 3 days (opencode-go `hungerg-free` 378, `deepseek-v4.1-flash` 144,
   `gpt-6-luna` 127, `gpt-6.2-sol` 81, ...) reached their callers as 429 (inferred: no chat row in 3 days shows
   `attempts>1` or a `cooling_code`; R3 below).

#### 7.1 Time per provider and model, and what is not recorded

Per provider the issue already has p50/p95/max. Per model, successful streams with a first token, 3 days (R1, zm
read-only; the model name is stored as `provider/model`):

| Model | Calls | >10 s | >20 s | >30 s | >60 s | >110 s | >120 s | >300 s | max |
|---|---|---|---|---|---|---|---|---|---|
| claude-opus-5-5 | 27,063 | 728 | 131 | 81 | 41 | 11 | 7 | 0 | 177.3 s |
| gpt-6.2-sol | 13,487 | 1,295 | 45 | 2 | 1 | 0 | 0 | 0 | 69.5 s |
| deepseek-v4.1-flash | 2,480 | 379 | 166 | 11 | 1 | 0 | 0 | 0 | 63.0 s |
| hy4-flash-free | 5,033 | 16 | 0 | 0 | 0 | 0 | 0 | 0 | 13.8 s |
| gpt-6-luna | 1,021 | 8 | 1 | 1 | 0 | 0 | 0 | 0 | 31.4 s |
| claude-sonnet-5-5 | 795 | 7 | 0 | 0 | 0 | 0 | 0 | 0 | 14.7 s |
| 9 other models (≤281 calls each) | 622 | 9 | 0 | 0 | 0 | 0 | 0 | 0 | 19.5 s |

- **Effort is not recorded per call** (no column in `gateway_usage`; migrations `00019`…`00206`). Only a chat's current
  effort can be joined through `gateway_keys.chat_id` to `chats.effort`. R4: all 5,129 opus calls from chat keys have
  `(bot default)` effort, so effort cannot be split. What can be said: of opus's 81 calls over 30 s, **74 come from chat
  keys** (1.4% of 5,129 chat calls) and 7 from the other 21,934 (workers and others, 0.03%): slow first tokens are a
  Bot-turn problem, not a worker one (inferred for the 21,934 as "not chat").
- **Split by prompt size and cached share is recorded** (`prompt_tokens`, `cached_tokens`, `ttft_ms`) but was not read:
  one more read, if wanted.
- **Whole Bot turn breakdown** (model wait, tools, number of model calls, our code): not recorded per turn in
  `gateway_usage` and not done here; area 2's note covers the reply start.
- **A client leaves at 30 s:** R2 shows 68 `client_gone` rows lasting 29.9 to 30.0 s on opencode-go models
  (deepseek-v4.1-flash 51, hy4-flash-free 17), and R6 says all come from worker (Dispatch) keys, plus 1 from
  `listening-eval`; 12 of them had no first token. Who sets a 30 s limit is **unknown**: the repository sets none on the
  gateway call (grep of `internal/node` finds only unrelated 30 s values: lease, stop grace, upload); the runtime
  (opencode) is not read.

  **Corrected 2026-11-30 ([#1606](https://github.com/kl3inIT/hypomnema/issues/1606#issuecomment-7281008488)).**
  The cut comes from the omp CLI, not from the gateway and not from opencode: every opencode-go worker call in #1606's
  window came from omp. omp 18.18.6 compresses each skill's description in the background with a hard 30 s timer on the
  whole call (`packages/coding-agent/src/extensibility/skill-descriptions.ts:129`, `AbortSignal.timeout(30_000)`,
  `maxTokens: 1024`, 4 at a time); the call uses omp's `smol` role, which falls back to the worker's own model. On
  failure omp keeps a 100-character preview of the description. The main turns are not cut at 30 s.
  - #1606 counted again on zm over a **different window** (72 h from 13:42 UTC on 27 Nov, rows of 29–31 s): 57 rows,
    56 from workers (deepseek-v4.1-flash 42, hy4-flash-free 14) and 1 from `listening-eval`; 17 had no first token.
    The 68 above and these 57 come from different windows, so neither replaces the other; whether the eval row is among
    the 68 is inferred.
  - All 56 worker rows are small omp calls (prompt under 500 tokens). About 2% of small calls were cut (56 against about
    2,626 `ok`); calls of 500 tokens or more on the same models ran past 31 s and succeeded 342 times.
  - The mechanism is **reproduced**: with one skill installed, omp closed the request at about 30 s, and through a real
    gateway server the gateway recorded `client_gone` at 29,905 ms while the main call ended `ok` at 40 s. That each of
    the 56 rows has this cause is only **likely**, not proved row by row.
  - The `listening-eval` row's cause is **unknown**: the 30 s review deadline in `listening/semantic.go` first shipped in
    v0.9.147 (29 Nov), after that row (28 Nov).
  - A sentence that ended this bullet is **removed**. It drew a cost for the 30 s cuts from the 166 of 2,480
    deepseek-v4.1-flash calls over 20 s in the table above; those are R1 rows, successful streams (`outcome='ok'`)
    measured to their first token, not `client_gone` rows, so they say nothing about calls that were cut.
  - Of the `client_gone` rows, only #1606's 56 worker rows are matched to the mechanism, and only as **likely** omp's
    own deadline on a background call rather than main turns: the mechanism is reproduced, the cause of each row is not
    proved, and they are counted in #1606's window, not the 68's. Cost per #1606: small (no gateway retry, omp keeps a
    preview, no failed turn seen).
- **Other long rows:** `client_gone` of 601 s (gpt-6-luna, MemoryOS-class, out of scope) and 367 s (opus, 6 rows total,
  2 over 30 s); causes not checked.

#### 7.2 Cost of context

- The gateway puts 3 ephemeral, 1-hour cache breakpoints on every Claude request: system, last tool, last message
  (`claude/cache.go:8-31`, one-hour beta). The request body is **byte-identical between two identical calls 1.1 s
  apart** in every field (system, tools incl. decoy tools, messages, metadata, model): B.4. So the gateway adds nothing
  that changes the cached prefix. What pi puts in its system prompt over time is not read here; the 97% cached share
  says it is stable.
- A conversation keeps one account while its cache may be warm: pins in memory, Claude warm for 1 h, forgotten after 24
  h (`subscription/rank.go:19-28,165-198`). They are lost when the control plane restarts (map in memory, inferred as
  the cause of part of the account changes below). Antigravity carries no per-account cache
  (`antigravity_adapter.go:137`).
- Compaction and model change: both change the prefix, so one miss is expected; not measured separately.

#### 7.3 Fallback chains: what happens, measured with fake providers

A/A first: two identical healthy runs (A and A2), 5 repeats each, first text at the client **1 to 2 ms**. So differences
under about 3 ms below are noise. All rows: 2 Claude accounts, account 1 fails, account 2 healthy (B.2); "req 2" is the
next request.

| Failure of account 1 | Next step | Time from failure to account 2's request / first text | Account 1 afterwards (code) | Req 2 |
|---|---|---|---|---|
| 401 | refresh the token once on the same account, then account 2 | 1 ms / 3 ms (calls: acc1, acc1, acc2) | rests at least 1 h (`auth`, owner to fix: `accounts.go` `ownersWait`) | skips acc1 |
| 402 | account 2 | 0–1 ms / 3 ms | rests ≥1 h (`billing`) | skips acc1 |
| 429, no reset time | account 2 | 0 ms / 2 ms | rests 2 s, doubling to 5 min (`nextBackoff`, `accounts.go:35-36,473-482`) | skips acc1 |
| 429 with Retry-After 30 | account 2 | 0 ms / 2 ms | rests until the named reset (≤2 h) | skips acc1 |
| 429 with window `rejected` | account 2 | 0 ms / 2 ms | rests to the window's reset, else 1 h | skips acc1 |
| 503 | account 2 | 0 ms / 2 ms | 2 s doubling | skips acc1 |
| 500, 529 | **no account rotation** (`movesOn` lists 401, 402, 403, 429, 502, 503, 504 only, `accounts.go:70-78`); target-level, code `overloaded` moves on to the next target or the Bot fallback | 500: status 500 returned to the caller of this target at once (2 ms) | rests 30 s (`transientCooldown`) | acc2 serves |
| no response headers (2 min in prod) | **none** | the whole timeout, then 502 | **not rested** | asks acc1 again |
| 200, silent before the first event (Claude) | moves to acc2 only when the provider closes the stream; no idle timer (7.0 item 2) | 3.003 s = the fake's hang | rest observed in B.2 after req 2 (`cooledUntil_zero=false`) | acc2 |
| stream closes before first text | acc2 | 0 ms / 2 ms | per the code | acc2 |
| stream stops after first text | nothing (correct: text already sent), `truncated` | n/a | **not rested** | asks acc1 again |
| 20 requests at once, acc1 429 after 50 ms | each of the 20 asks acc1 once before it is rested, then acc2 | slowest 70 ms, total 71 ms; 20 wasted calls to acc1, 20 served by acc2 | rested | acc2 |

Chains other than a gateway target's accounts (read in code; the same fake approach for 7.0):

| Chain | Failure → next step | Time lost | Skip of the known-bad | References | Proposal |
|---|---|---|---|---|---|
| Model's targets (`tryChat`, `chat.go:445-502`) | codes usage_limit, rate_limit, billing, auth, overloaded move on (`codeMovesOn`, `chat.go:222-229`); client errors and unknown do not (tests `fallback_code_test.go`); transport error on a non-last target moves on, on the last does not (#1550) | next attempt within ms for refusals; the full timeout for a hang (2 min headers; 5 min idle on the path that has a timer) | account rests only (a target has no rest of its own; its accounts do) | Bifrost `docs/features/retries-and-fallbacks.mdx` (`transient`, `timeout`); `core/bifrost.go:5871-5912` | #1550 (owner decides) |
| Bot fallbacks (`serveChat`, `chat.go:373-395`) | tried in order only while nothing was sent; after the last target, when `exhausted`; every account resting counts as exhausted | ms, except after a hang | the usage row keeps the last code (`cooling_code`) | Bifrost fallbacks; OpenClaw `src/agents/embedded-agent-runner/run/llm-idle-timeout.ts:34-40` ("stream stalls must fail early enough for the existing model fallback chain") | none beyond #1550 |
| Worker role/profile chains (`scheduler.go:260-317`, `role_routing.go`) | decided when a Dispatch is placed, when a Task waits only for a limit; not on a failure inside a running worker; the worker's gateway key has no Bot fallback | up to one scheduler tick (`ScheduleEvery` = 2 s, `limits.go:106`) plus the Dispatch start (issue's data: created→started p50 4.3 s, p95 19.7 s) | account cooldown (`cooldown_end.go`) | omp `findRetryFallbackCandidates` (named at `scheduler.go:417`) | none: not enough data on in-run failures |
| Images (`images.go:333-375`) | providers in order, any failure moves on, result lists the failures | provider's own time; header timeout 5 min (`images.go:102`) | `imageRests` in memory (2 s doubling to 5 min, reset up to 2 h, 1 h for quota) | Bifrost (same classes) | none |
| Web search (`websearch/websearch.go:15-60,99-110`) | providers in order (keyed, keyless, subscriptions last), a failing key rests | 10 s per provider, 15–60 s per subscription, 2 min budget; R3: 17 web/search rows had 2–4 attempts, 1.9 s to 12.0 s | per key rest (`rest.go`) | OmniRoute `fallbackOnly`, omp `fallbackNotes` (named in the code's comments) | none |
| Audio TTS (`speech/retry.go:10-66`) | same key asked up to 3 times for 408/429/5xx (1 s doubling or Retry-After ≤60 s), then the key rests and the next key or provider is asked | up to 3 × 2 min (per attempt) plus the waits | key rest (`rest.go`) | ElevenLabs SDK `core/http_client.py` (named in the code) | none |

Gap to check, confirmed: the record keeps one row per request with the LAST `provider`, `upstream_model`, `account_id`,
`attempts` (targets only) and `cooling_code` (`usage.go:54-100`; `chat.go:451-477`). The time, reason and candidate of
each attempt are not kept; a transport failure only appears as a WARN `modelgateway.target_failed` log; accounts tried
inside one target do not count in `attempts`. In 3 days (R3) no chat row has `attempts>1` or a `cooling_code`: the
target and Bot-fallback chains were not used by chat in that window, so production data says nothing about their speed;
the fake tests above are the evidence.

#### 7.4 Slow is not failed: what a shorter limit would cut (3 days, R1)

No timeout is chosen. A first-event limit on a NON-last attempt (Bifrost's rule, `core/bifrost.go:6404-6411`) would cut
and re-send successful calls; the numbers it would cut:

| Limit | claude-opus-5-5 (of 27,063) | gpt-6.2-sol (13,487) | deepseek-v4.1-flash (2,480) | others |
|---|---|---|---|---|
| 300 s | 0 | 0 | 0 | 0 |
| 180 s | 0 (max 177.3 s) | 0 | 0 | 0 |
| 120 s (OpenClaw's cloud default, `llm-idle-timeout.ts:34-36`) | 7 (0.026%) | 0 | 0 | 0 |
| 60 s | 41 (0.15%) | 1 | 1 | 0 |
| 30 s | 81 (0.30%) | 2 | 11 | luna 1 |
| 20 s | 131 (0.48%) | 45 | 166 (6.7%) | luna 1 |

Effort: not recorded (7.1), so none of these can be split by effort; opus's 74 slow chat calls (>30 s) all had the bot
default. The references differ widely (OpenClaw 120 s cloud / 300 s local / 60 s cron `llm-idle-timeout.ts:34-40`; omp
900 s `packages/ai/src/utils/idle-iterator.ts:5-6`; LiteLLM `stream_timeout` `router.py:85`, `cooldown_time`
`router.py:105,158`; new-api 300 s `common/init.go:187`), so they support a per-model number at most. From our data:
opus needs more than 180 s to cut nothing; gpt-6.2-sol and the opencode-go models would tolerate 60 s with 1 cut each in
3 days. If chosen it needs its own issue and the owner's approval. Never after text or a tool call has reached the
client (`serveChat` already holds that rule, `chat.go` comment on `serveChat`).

### Area 8: which caches are needed

#### 8.1 Caches that exist

| Cache | Key / lifetime / limit | Invalid when | Hit rate |
|---|---|---|---|
| Claude prompt cache (provider's), breakpoints placed by the gateway | 3 ephemeral 1-hour breakpoints (`claude/cache.go:8-31`) | prefix changes: new conversation, compaction, model change, account change | cached share 96.3–97.8%/day for opus, 94.9–97.8% gpt-6.2-sol (issue's 7-day numbers); Claude subscription 97.4% (3 days) |
| Account pin per conversation | runtime+session; Claude 1 h warm, others while remembered, forgotten after 24 h; in memory (`rank.go:19-28,165-198`) | cooldown, restart, idle past warm time | not recorded |
| Web search answers | query; 5 min; 500 entries; single flight (`websearch/cache.go`, `websearch.go:99-103,251`) | TTL | not recorded |
| Search key balance | 5 min (`websearch/usage.go:32`) | TTL | n/a |
| Vendor model lists | read at most hourly per runtime (`subscription/vendormodels.go:39`), 2 min after start | hour | n/a |
| Account tokens | refreshed by a 5-min loop, 60 s lead on use (`subscription.go:34-44`); Antigravity 30 min, Codex 30 min, Claude 4 h leads | expiry | n/a |
| GitHub installation tokens, cloudcode version | until `TokenMargin` before expiry (`githubapp/tokens.go:59`); 6 h (`cloudcode/cloudcode.go:41`) | expiry | n/a |
| Account/image cooldown state | in memory, plus stored (`accountState`, `imageRests`) | reset time | n/a |
| Web client's query cache | `staleTime` 30 s default (`web/src/main.tsx:17`), some `Infinity` | refetch, mutations | revisit transfers 5–18 KB (B.5) |
| Static assets | `max-age=31536000, immutable`, `/` no-cache (`webui/webui.go:98-101`) | new build hash | warm loads transfer 5–18 KB |

#### 8.2 Decisions

| Candidate | Cost saved × frequency | Stale / consistency risk | Decision |
|---|---|---|---|
| A cache for the model list and account reads | #1512 row 4: each gateway call reads every account, Claude 76 queries and 15.9 ms, Codex 134 and 20.1 ms (1,921 calls/h → 31–39 s/h); row 7: model list 599 ms, ~5/h; row 10: accounts 9.4 ms | cooldowns, tokens and served lists must stay consistent across writers | **Not needed now.** Fix the N+1 first (#1512); a cache over it would hide it. Numbers are #1512's; not measured again |
| Provider prompt cache | already 95–98% | account change, restart | **Needed, exists, stable** (see 8.3); no change |
| Account pin made durable (survive restart) | 200 of 28,000 long Claude calls missed after an account change in 3 days (R5, 0.7%) | consistency with account state | **Not enough data**: causes of the 200 (restart, cooldown, 1 h) are not separated |
| Extra web-client cache / service worker | warm loads already 5–18 KB, 0.24–0.7 s desktop | stale UI | **Not needed** |
| Whole-answer cache (exact) | agent turns are one long conversation; the key includes the whole history, which changes each turn: hit rate about 0 for chats and workers (inferred, not measured) | answers depend on tools and current state (files, time, repositories); sharing between users would leak or serve wrong answers | **Not needed.** References agree: Bifrost `plugins/semanticcache/main.go:41-42` is off unless a cache key is set and skips conversations over 3 messages by default; LiteLLM honours per-request `no-cache`/`no-store` (`litellm/caching/caching_handler.py:297,1520`) |
| Semantic cache | same, plus a wrong near-match risk | the same, worse | **Not needed** (same references; threshold default 0.8, `main.go:36`) |
| Channel/prompt-cache affinity à la new-api, LiteLLM | new-api `service/channel_affinity.go` (TTL 3,600 s default, line 90-92, with usage stats), LiteLLM `router_utils/prompt_caching_cache.py:39-40` (300 s / 3,600 s pin) | | **Already done** by the account pin (above); keep |

#### 8.3 Prompt cache for Hypomnema's own Bots and workers

(3 days, R5; Claude subscription, prompts ≥20,000 tokens, successful, measured)

Misses are "under half cached". `first seen` = first long call of that key and model in the window; `account change` =
previous call on the key used another account; `within 5 min` = same account.

| Key kind | Long calls | Misses | first seen | account change | within 5 min | 5–60 min | >1 h |
|---|---|---|---|---|---|---|---|
| chat (Bots) | 5,100 | 276 (5.4%) | 217 | 31 | 28 | 0 | 0 |
| worker (Dispatch) | 22,643 | 665 (2.9%) | 260 | 169 | 236 | 0 | 0 |
| other (no chat or dispatch) | 38 | 38 (100%) | 3 | 1 | 29 | 5 | 0 |

- **Expected:** `first seen` is 480 of 979 misses (a new conversation or Dispatch); `within 5 min` 293 are mostly
  workers (236 of 22,643 = 1.0%): parallel agents inside one Dispatch key, compaction, a changed tool set. All 276 chat
  misses are 5.4% of 5,100 calls, and none comes after 5 min.
- **Account change** 201 (31 chat, 169 worker): the pin is in memory (restart loses it) and a resting account moves a
  conversation; causes not separated (**not enough data**).
- The 979 misses cover at least 19.58M prompt tokens (979 × 20,000), of which more than 9.79M were uncached by
  the miss definition. Exact missed prompt sizes were not read. The 6,871M total is for opus over 3 days, so these
  lower bounds across the Claude subscription calls do not establish an upper bound on the lost share.
- **Worth changing: no.** One check left, a cheap read: split the 293 `within 5 min` misses by whether the prompt shrank
  (a compaction) against the previous call.
- Out of scope as told: `gpt-6-luna`, `gpt-6.1-sol`; the 7-day numbers of the issue were not re-read.

#### Limits of areas 7 and 8

Whole Bot turn breakdown and the split of first tokens by prompt size (a read, not done); effort per call (not
recorded); the runtime behind the 30 s client limit (**corrected 2026-11-30**: found in #1606, omp's skill-description
timer, 7.1); in-run worker failures; real providers; chains of images, search
and audio were read in code, not run. The one-Claude-account tests use the repository's `accounts` mock, so cooldown
lengths in the table come from the code constants, not from timing.

### Area 9: the whole flow, tools and integrations

Method: existing records on zm read by the coordinator (22 read-only queries, one at a time, low priority, 30 Nov
07:5x–08:xx UTC; load 2.9–9.0 during them; none over 25 s except one tool query of 24.5 s that was capped). Window =
last 7 days (created_at ≥ now−7d), except the tool query (last 24 h). Dispatch counts now: 979 (972 in the issue + 7
new), failed 114 (same as the issue). Marked: **[measured]** = read from records, **[inferred]** = my reading.

#### 9.1 Failed Dispatches, by cause

(114 of 979, 7 days) [measured]

**Corrected 2026-11-30:** the fourth column was called "Time lost per Dispatch". Its values are the average of
`settled_at - created_at` per group (Q1), unchanged; they measure creation to settlement, not time lost. The examples were real Dispatch ids and
are replaced by labels, since the repository is public; the lost row's example is one of A–F in 9.4. The 35.7 h below
is a separate measure, `settled_at - started_at` summed over the six (Q9/Q22).

| Group (failure_class) | n | Example | Created to settlement, avg per Dispatch (Q1) | Cause |
|---|---|---|---|---|
| rate_limited: "You've hit your usage limit. Try again at …" (30 text variants merged) | 56 | example 1 | avg 352 s (all rate_limited) | a subscription account out of quota |
| rate_limited: "You've hit your usage limit. Upgrade to Pro" (Codex/ChatGPT text) | 13 | example 2 | avg 179 s | same |
| rate_limited: "429 no account of this provider can be used for now" (gateway) | 9 | example 3 | avg 17 s | every account of the provider cooling |
| worker_error: "stopped without finish: Failed to authenticate. API Error: 401 unknown or revoked…" | 9 | example 4 | avg 223 s | gateway key revoked/unknown during the run (cause of the revoke not read) |
| worker_error: "flagged for possible cybersecurity risk" | 3 | example 5 | avg 349 s | provider refusal |
| worker_error: other text (not grouped) | 3 | — | | |
| start_failed: "the shim did not start" (exit −1) | 7 | example 6 | avg 50 s | cause not read (needs node log) |
| start_failed: "the branch hyp/… does not exist on the repository" | 3 | example 7 | 2 s | a Task started from a branch not pushed |
| start_failed: "asking the control plane for the GitHub App's token" | 1 | example 8 | 11 s | control plane call failed |
| lost: "the node reconnected without this Dispatch (local_process_missing_after_node_reconnect)" | 6 | one of A–F (9.4) | settled after avg 21,396 s (created to settlement, Q1; mostly waiting: see the correction below) | see 9.4 (corrected 2026-11-30: host stops and refused final reports, #1605) |
| needs_auth: "401 unknown or revoked gateway key" | 4 | example 9 | 36 s | same key problem as the 9 worker_error 401 → 13 Dispatches in all |

Totals check: 78 + 15 + 11 + 6 + 4 = 114. Not failures but also not "succeeded": canceled 53 (avg 923 s), gated 21,
running 5.
Work done again: failed attempts per succeeded Task: reviewer 0.2, implementer-narrow 0.29, implementer-broad 0.02
(query 3). Run time of failed rate_limited attempts ≈ 78 × 352 s = 7.6 h; worker_error ≈ 0.9 h; lost ≈ 35.7 h
(see 9.4 for the reconnect records).
**Corrected 2026-11-30 ([#1605](https://github.com/kl3inIT/hypomnema/issues/1605#issuecomment-7280996168)):** the
35.7 h is the time from start until the six were marked lost (`settled_at - started_at`, Q9/Q22), not work really
lost. Most of it was waiting after the work had already stopped. Counted from start to the last sign of activity, the
work affected is about **1.75 h** in all (an estimate of time with activity), and not all of it had to be redone: three
of the Tasks ran again and succeeded, three were canceled. Each one's cause and fix are in 9.4.
Check: the same account hit again? **Not measured** (account id is not on `dispatches`).

#### 9.2 One Task from start to merge

[measured, succeeded Tasks finished in 7 days]

| Profile / kind | n | Task wall (avg / max, min) | to first Dispatch (avg s) | Dispatch run time (avg min, without owner waits) | owner waits inside Dispatches (avg min) | Dispatches per Task (avg) | failed per Task |
|---|---|---|---|---|---|---|---|
| reviewer narrow | 165 | 27.6 / 383.5 | 109 | 14.7 | 0.0 | 1.21 | 0.20 |
| reviewer broad | 122 | 25.3 / 374.4 | 61 | 15.0 | 0.0 | 1.22 | 0.20 |
| implementer narrow | 115 | 78.3 / 888.5 | 0 | 33.3 | 4.3 | 1.99 | 0.29 |
| implementer broad | 96 | 189.0 / 1127.3 | 61 | 76.0 | 2.5 | 2.64 | 0.02 |
| explorer broad / narrow | 13 / 9 | 12.9 / 44.1 | 0 | 12.5 / 22.1 | 0 / 3.9 | 1.08 / 1.89 | |
| planner broad | 7 | 97.8 | 0 | 15.1 | 0 | 2.14 | |
| implementer quick | 4 | 22.8 | 0 | 16.7 | 0 | 1.5 | |

Caveat: "to first Dispatch" counts from the Task's created_at, which for a reviewer includes waiting for the
implementer's pull request (inferred; `tasks` keeps no "became ready" time). Ready→Dispatch from `events` is below.

Where the rest of the wall time goes (e.g. implementer broad: 189 min = ~1 + 76 run + 2.5 owner wait + ~110 between
Dispatches) [measured gaps, query 4, all Dispatches created in 7 days]:

| What came before the gap | n | avg gap (min) | max (min) | total (h) | Who waits |
|---|---|---|---|---|---|
| previous Dispatch succeeded, Task got another (a follow-up: coordinator review round, CI fix, more work) | 255 | 55.3 | 953.2 | **234.8** | the Task's owner; includes time before owner follow-ups |
| failed rate_limited | 75 | 43.0 | 190.1 | **53.8** | system: waiting for the quota reset |
| gated (a question to the owner/coordinator) | 21 | 146.3 | 885.4 | 51.2 | **the owner/coordinator: not system time** |
| failed needs_auth | 1 | 149.0 | 149.0 | 2.5 | owner (login) |
| failed lost | 3 | 38.3 | 113.9 | 1.9 | system |
| failed start_failed / worker_error | 10 / 15 | 0.6 / 0.5 | 1.2 / 0.9 | 0.1 / 0.1 | system (retry at once) |

Follow-ups (`task_follow_ups`, query 5/6): coordinator 252 (asked 48.1 min after the previous Dispatch settled; next
Dispatch created p50 0.033 s, p90 0.092 s, p97 351.6 s, 14 of 250 over 60 s, max 27,067 s); owner 10 (asked 185.7 min
after, next Dispatch 0 s). So the control plane itself starts a follow-up in milliseconds; what is long is the 48 min
**before** it is asked (review + CI + the coordinator's own turn): the records hold no time for CI or the review round
apart, so they cannot be split here (`pull_request_ci` has no duration column, `review_verdicts` has created_at only).
Back-off ready→Dispatch (task.status events, query 7, `running→ready` after a failure, n=102): p50 29.1 s, p90 6,640 s,
max 11,403 s, 35 over 60 s = quota resets. `succeeded→ready` n=256 p50 0.033 s.
Dispatch start (created→started, avg): succeeded 6 s, rate_limited 7 s, canceled 13 s, worker_error 31 s, needs_auth 31
s (area 4 splits this further).
**Owner waiting and system costs**: Q4 measured 234.8 h of total gaps after succeeded Dispatches. In the separate
Q5/Q6 follow-up cohort, the time before the owner asked for more work was about 31 h (10 × 185.7 min), and the time
before coordinator requests was about 202 h (252 × 48.1 min, including review and CI). These are estimates for
different cohorts, so Q4 has no exact owner/system split. The ranking uses the coordinator estimate for comparison.
The 51.2 h of gate waits is separate from the owner follow-up estimate.

#### 9.3 Tools

(24 h of `dispatch_items`, 144-ish Dispatches; one query, 24.5 s on zm: do not widen) [measured]

| Tool | n | avg s | max s | avg result bytes | max bytes | failed |
|---|---|---|---|---|---|---|
| Bash / bash / shell (3 runtimes' shell) | 8,835 / 6,036 / 3,788 | 18.2 / 9.5 / 11.2 | 2,947 / 696 / 849 | 2.4 K / 2.7 K / 5.6 K | 31.7 K / 10.3 K / 62.8 K | 157 / 490 / 479 |
| read (opencode) / Read (Claude) | 818 / 282 | 0.16 / 0.47 | 106 / 78 | 2.5 K / 7.1 K | 9 K / 56.9 K | 152 / 3 |
| node_exec | 775 | 132.9 | 3,240 | 1.5 K | 41.8 K | 41 |
| node_process (waits for a background command) | 153 | 574.4 | 2,697 | 165 | 1.4 K | 15 |
| memory | 605 | 0.68 | 13.9 | 5.0 K | 8.8 K | 41 |
| publish_branch | 160 | 5.04 | 57 | 137 | 140 | 0 |
| web_fetch / web_search / mcp web_search | 95 / 22 / 20 | 1.73 / 1.77 / 2.29 | 10 / 6 / 5 | 8.0 K / 65 / 15.0 K | 22 K / 75 / 26 K | 8 / 0 / 0 |
| ask (waits for the owner) | 49 | 914 | 23,095 | 843 | 4.9 K | 9 |
| write / Write / Edit / edit / apply_patch / grep / eval / Monitor / ToolSearch / finish | small | ≤1.0 | eval 30 | ≤7 K | | |

Findings: result sizes are small (mean 0.1–8 K); the largest recorded are at the node's cap `MaxItemBytes = 64 KiB`
(internal/shared/nodeproto/nodeproto.go:1065; 62,839 B seen), so what the model really got is not in this table
(node_exec returns the first and last 32 KB, internal/controlplane/agentapi/nodes.go:~140). `node_exec` foreground
timeout default 60 s, max 300 s, longer goes to background (internal/shared/nodeproto/nodeproto.go:93-94); its 133 s
mean therefore includes background commands. `node_process` (574 s) and `ask` (914 s) are **waiting**, not work: do not
count them as tool slowness. Browser, device and MCP connected-service tools are **not in the records** for this window
(no browser/device rows in the top 25), so their latency is not measured; no fake-service test was built (would need the
browser stack; cost > value, see list at the end).
Parallel independent calls: **not measured**. Evidence only that the gateway never forces serial calls on the main path:
`parallel_tool_calls=false` is set only in `applyLite` (internal/controlplane/modelgateway/codex/request.go:582-601);
whether pi 1.5.2 runs two tool calls at once was not checked in its source.
Failure rates [measured, 24 h]: bash 8.1% (490/6036), shell 12.6%, Bash 1.8%, read 18.6% (opencode: probable "file not
found"), write 16.9%, web_fetch 8.4%, memory 6.8% — a failed tool call is usually a normal probe, so not a performance
finding.

#### 9.4 Channels, media and reconnects

- **Message → Bot turn** [measured, `chat_messages`, 7 days, query 17, load 9.0]: owner messages n=326 delivered to pi
  p50 0.287 s, p90 2.81 s, max 295.7 s; first coordinator text after delivery averages 66.4 s. System wake-ups (a Task
  or reply woke the Bot) n=1,929: p50 1.72 s, p90 26.3 s, max 2,585.8 s (35 s to the first text on average); approvals
  n=14 p50 1.5 s. The long tail is the chat's pi being busy (queued in `chat_queue`,
  internal/controlplane/orchestration/migrations/00086_chat_queue.sql) — inferred.
- **Reply → channel (Telegram, WhatsApp, Zalo, Lark): not measured.** No record holds the send time. Smallest fix is a
  timestamp (see area 10 table).
- **Zalo media, repeated work, #1372** [measured, serve.log tails, 8 MB ≈ 21 h from 29 Nov 10:43 UTC, coordinator's
  `tail -c`]: "zalo: a file could not be downloaded" is 16,891 of 28,620 lines (59%). Distinct message ids 7,151 vs
  16,876 lines (2.36 per message, max 6; line shape shows version v0.9.147 = before the #1372 fix, which shipped in
  v0.9.148 at 29 Nov 16:31; fix = commit 8622455a, internal/controlplane/messaging/zalo/media.go). Per hour (UTC): 29
  Nov 10h 1,587; 13h 2,574; 14h 4,575; 16h 2,284; 17h 2,427; 18h 1,423; 19h 1,177; 30 Nov 03h 273; 04h 164; 05h 371; 06h
  11. Last 3 MB of causes: HTTP 502 219, DNS lookup failure 101+92+88+87, HTTP 504 99. After v0.9.148 the rate is not
  zero: it comes in bursts at each restart (03:11 and 05:26 on 30 Nov). **Inferred**: `mediaFailureReason`
  (media.go:313-327) records only DNS "not found", 5xx, gone and too-large as final; a DNS timeout or a 429 stays
  "pending", and `backfillMedia` (media.go:108, queues up to 500 per batch, newest first) requeues it at every
  connection (messaging/zalo/past.go:41). So #1372 is **partly back or not fully closed**: add this evidence to
  #1372/#1472. Caps: 4 workers per account, queue 1,024, 5 min per file (media.go:36-43).
- **Competition with chats** (image/audio/video vs chat): not measured. The only shared resource seen: control plane CPU
  (≈55% of one core lifetime average, `ps` on zm) and the single SQLite writer; no per-feature split.
- **Reconnect cost** [measured, serve.log 30 Nov 05:25–05:27 UTC, one real restart]: `server stopping` 05:25:55.8; the
  two Bots' pi exited at +0.4 s; `server started` 05:26:13.6 (+17.8 s); first node hello +4.8 s after start; all 8 nodes
  said hello within 1.6 s (05:26:18.3–19.9); each node said hello **again** 4–25 s later with a new `instance_id` (node
  updated to the new release and restarted: inferred from the node_exec tool text "It ends if the node restarts, as when
  it updates", agentapi/nodes.go); pi of chat 1 restarted 05:26:36.5 (+40.7 s after stop), chat 2 05:26:43.2 (+47.4 s).
  The node keeps workers across daemon restarts through their shims (`internal/node/update.go:29-30`;
  `internal/node/node.go:411-423`). Six Dispatches were marked `local_process_missing_after_node_reconnect`
  (`internal/controlplane/orchestration/connect.go:50-55`) at four
  reported times: 28 Nov ≈03:49 (2 on one node, ran 7–9 min), 28 Nov 03:54 (2 on another node, ran 12.5 h each),
  30 Nov 03:11 (1 on a third node, 541 min) and 04:03 (1, 59 min). Listed control-plane restarts: 29/30 Nov 03:11:22
  and 05:25:55, and 28 Nov 03:27 and 03:54. The records shown establish no match within 30 s: 28 Nov ≈03:49 and
  30 Nov 04:03 have no matching listed restart, and the other times lack the precision to confirm a match.
  Why the six Dispatches were lost after reconnect remains open.

  **Corrected 2026-11-30 ([#1605](https://github.com/kl3inIT/hypomnema/issues/1605#issuecomment-7280996168)).** The
  four times above are when the Dispatches were settled `lost` (Q9/Q22 order by `settled_at`), and the spans ("ran
  12.5 h", "541 min", "59 min", "7–9 min") are start to settlement. Neither is when or how long the work ran: C and D
  stopped working on **27 Nov** (listed above under 28 Nov) and E on **29 Nov** (listed under 30 Nov), and the 12.5 h
  and 541 min were mostly waiting after the work had stopped. In each case the node had already dropped its local
  record before the hello that settled it (a final
  report the control plane accepted or refused removes the record, `internal/node/daemon/handle.go` `applied`), and
  `settleMissing` (`internal/controlplane/orchestration/connect.go`) then settled any live Dispatch the hello did not
  list. The causes were host stops and refused final reports, so matching the settlement times to control-plane
  restarts, as above, was not a test that could find them (inferred). Nodes are numbered 1–3 and Dispatches A–F as in
  #1605:

  | | Node | Last activity (UTC) | Work affected | Cause | Fixed in |
  |---|---|---|---|---|---|
  | A | 1 | 28 Nov 03:40 | ~9 min (Task re-ran and succeeded) | host hard-reset (no shutdown record); the node's accepted `exited` report left it `unknown`, then the next hello settled it | n/a |
  | B | 1 | 28 Nov 03:41 | ~0 (re-ran, succeeded) | host rebooted; then #1497 (`exited` at epoch 1 refused as stale) | v0.9.152 |
  | C | 2 | 27 Nov 15:29 | ~22 min (Task canceled) | host stopped uncleanly, down ~12 h; then #1497 | v0.9.152 |
  | D | 2 | 27 Nov 15:28 | ~40 s (Task canceled) | same as C | v0.9.152 |
  | E | 3 | 29 Nov 18:26 | ~15 min (Task canceled) | #1444: the adopted worker's start was never reported, so its reports were refused; it stayed `unknown` 8.7 h until a hello settled it | v0.9.150 |
  | F | 3 | 30 Nov 04:01 | up to ~57 min (re-ran, succeeded) | the upgrade window of #1444: a worker started under v0.9.149 reads `start_queued=0` after the update, so when the CLI exited with code 1 the node reported `start_failed`, which the control plane refused for a running Dispatch | a gap remains for workers started before v0.9.150 |

  Work affected in all: about 1.75 h (an estimate of time with activity; not all of it had to be redone), against the
  35.7 h of start to settlement. Evidence (#1605): node journals (`node.report_rejected` with the stale epoch for B, C,
  D; "is starting, not running" for E; "cannot end as start_failed" for F), control-plane events, wtmp for the host
  stops, a reproduction of F's case on `main`, and `git tag --contains` for the releases. Not proved: why the two hosts
  stopped, out-of-memory on node 3, F's deleted local row and why its CLI exited with code 1.

#### 9.5 References for area 9

(read by me at the shown commits unless marked)

| Item | Reference | Path:line | What it measures / does | Use here |
|---|---|---|---|---|
| Task time split | Coder c… `6993824` | docs/admin/integrations/prometheus.md:313,326,330 (`coderd_provisionerd_job_timings_seconds`, `coderd_workspace_builds_total`, `coderd_workspace_latest_build_status`) | job time as a histogram by status, builds by status | same idea: keep stage times, not only the end |
| | OpenClaw (issue list, `e0cdb71ce`, not re-read) | docs/reference/session-start-measurement.md:8-58 | ACK, first request, first text, first tool, p50–p95 | stage timestamps |
| | t3code `0fbd32628` (issue list, not re-read) | docs/internals/16_performance-regressions.md:3-63 | A/A noise, alternate runs | method used here for A/A |
| Restart that cuts a turn | Hermes `4c7beadc` | gateway/restart_when_idle.py:182-219; gateway/run.py:886-931 | restart waits for idle with a drain budget; boot drain before inbound opens | our `waitTurns` gives active work up to 5 min before stop; see 10.2 |
| Metrics collection cost | Coder `6993824` | coderd/prometheusmetrics/prometheusmetrics.go:347–375 (`agents_execution_seconds`) | wall time of the agent metrics collector | Area 9.3 derives tool time from our tool call and result timestamps |
| Retries after reconnect | Omnara (cited in internal/node/daemon/daemon.go:34-54, not re-read) | client.go L154-159, internal/machinedaemon/client.go:147-170 | backoff and reconcile | already followed |

Fewer than 3 references measure channel delay: none found in Hermes/OpenClaw/Coder by grep on "latency" in channel code
(not exhaustive); said so.

### Area 10: shared server capacity, start-up, update, growth, seeing early

#### 10.1 Shared host (zm)

[measured: 1 busy sample + sysstat; no quiet sample]

Sample 30 Nov 07:54 UTC (14:54 Vietnam), taken by the coordinator, low priority: `nproc` 4; load 8.05 / 5.20 / 4.34;
memory 15,992 MB total, 11,730 used, 283 free, 4,261 available; **swap 4,095/4,095 MB full**; pressure (PSI) cpu some
avg10 47.5% / avg60 36.5% / avg300 21.4%; memory some 0.24% / full 0; io some 12.0% / full 3.4%; vmstat: user 33–45%,
system 22–30%, idle 7–10%, iowait 6–11%, **steal 7–30%**; kernel OOM or hung-task events last 6 h: 0. Control plane
(`hypomnema serve`, pid 240056): RSS 191 MB (1.2%), 13 threads, 75 open files, VmSwap 1.7 MB, 54.9% of one core as a
lifetime average over 8,873 s, `rchar` 2.376 TB (≈267 MB/s average read, #1512's finding, not repeated). Memory by user
(labels anonymized): user A 3.75 GB (control plane's user, incl. Java and other services), user B 3.3 GB, user C 1.56
GB, user D 1.19 GB, root 1.14 GB, coordinator user 0.95 GB. Other load (named as source only): `unpigz`/dockerd image
extraction, Java processes, docling-serve, Grafana, Tempo (inferred other projects). sysstat (10-min points, 30 Nov):
03:30 user 28.1 / sys 25.8 / idle 37.9 / steal 6.5%; 07:30 user 26.5 / sys 22.9 / idle 40.5 / steal 9.8%; memory used
59% at 03:10 → 75% at 07:10. Load average during the coordinator's queries rose from 2.9 to 9.0 over an hour.
**What is left for a peak:** CPU idle 8–40%, but 7–30% steal and CPU pressure 47% mean a burst waits; memory available
4.3 GB with swap full (no room to absorb); the control plane is the smallest consumer by RSS. Not measured: quiet-hour
sample, per-process disk wait.

#### 10.2 Start, update and recovery

**Real restarts** [measured, serve.log `platform.server.stopping/started`, tails of 60 MB and 25 MB (reach 25 Nov)]: 22
stop→start pairs in 5.5 days (v0.9.131→v0.9.151, one release each) + 1 `started` with no `stopping` at 30 Nov 04:34
(killed, not stopped: inferred). The explorer listed 19 of the 22 stop→start gaps (s): 15, 5, 7, 14, 8, 13, 26, 23,
16, 17 (27 Nov 17:06), 17, 25, 21, 33, 11, 9.5, 5, 15, 18. Reported median 15 s, slowest 33 s (28 Nov 06:17).
Reconnect: see 9.4 (all nodes back 6.3 s after start;
chat Bots back 41–47 s after stop). The cause of the six lost Dispatches remains open (**corrected 2026-11-30**: found
in #1605; host stops and refused final reports. The refused reports are fixed in v0.9.150 and v0.9.152, except
#1444's upgrade window: a worker started before v0.9.150 can still be refused as F was. Host stops are not fixed; see
9.4).

**Why the gap exists** [code]: before stopping the service, `waitTurns` waits for active Bot turns, tools and renders
for up to 5 min by default (`internal/controlplane/selfupdate/update_unix.go:130-132`, `selfupdate.go:69-72`,
`layout_unix.go:70-85`). The measured stop→start gap begins after that wait. It includes `systemctl stop`, the synced
DB copy to `data/predeploy-*`, `hypomnema migrate` and `systemctl start` (`update_unix.go:132-159`,
`backup_unix.go:131,226`). The updater defers pruning to the newest 5 copies once a backup is published
(`update_unix.go:136-145,183-185`). `serve` checks the schema at startup
(`internal/controlplane/orchestration/migrate.go:54-77`). Node daemon restarts preserve worker shims (9.4).

**Isolated copy** [measured; scratch build of `main` at 5741d53e, `go build -p 2`; node with 4 vCPU/16 GB, other load
unknown; no network: `unshare -rn`; made-up rows sized to zm's: dispatch_items 236,893, gateway_usage 136,973,
chat_messages 33,089, events 24,387 × factor; DB 850 MB at 1×, 1.70 GB at 2×, 4.24 GB at 5× vs zm's 930 MB (91%)]:

| Factor | DB file | warm `serve` → /readyz (ms, 3 runs) | `migrate` no-op (ms) | copy + sync (backup) (ms, 3 runs) | table rebuild: gateway_usage / dispatch_items / chat_messages update (one run) |
|---|---|---|---|---|---|
| 1× | 850 MB | 312, 310, 313 | 133, 133, 133 | 1,427 / 1,361 / 2,043 | 1.3 s / 10.2 s / 1.1 s |
| 2× | 1.70 GB | 330, 320, 322 | 146, 140, 149 | 2,818 / 2,457 / 2,910 | 2.4 s / 38.0 s / 9.8 s |
| 5× | 4.24 GB | 318, 319, 318 | 171, 140, 151 | 12,042 / 14,788 / 15,349 | 2.8 s / 304.8 s / 37.7 s |

A/A: the three warm-start runs differ by ≤0.9% (1×), ≤3% (2×), ≤0.4% (5×); the copy differs up to 43% at 1× (disk
noise); the rebuild column has **one run per cell, no A/A** (marked: indicative). Cold first start with an empty DB:
migrate 1.6–1.9 s (all 214 migrations), ready 0.44 s, RSS 99 MB, stop 19 ms. Findings: ready time does not grow with
data (0.31 s); the backup copy grows ~linearly to 2× then 7× slower at 5× (page cache exceeded); a migration that
rebuilds `dispatch_items` would hold the stop window for ~10 s at today's size, ~38 s at 2×, ~5 min at 5×. Existing
migrations at zm's size: none rebuilds `dispatch_items`/`gateway_usage` in the last 12 files read (00206 rebuilds
`dispatches`+`tasks`, 3.3 k and 1.3 k rows: milliseconds), but `00135` rebuilt `gateway_usage` — a repeat on today's 137
k rows is the ~1.3 s above. zm's own restart gaps (median 15 s) are therefore mostly backup + service stop/start, not
migration, **inferred** (migration time is not logged: see 10.4).
References: Hermes `4c7beadc` gateway/restart_when_idle.py:182-219 (waits for idle, drain budget),
gateway/run.py:886-931 (restore drain before accepting input); OpenClaw `c79473bf3` docs/cli/backup.md:3 (SQLite
snapshots, schedules); Omnara reconcile (client.go, via our daemon.go:54); t3code `0fbd32628` startup profile (issue
list, not re-read). Our bounded pre-stop wait follows OpenClaw and Hermes, as cited in `layout_unix.go:70-76`.

#### 10.3 Growth at 1×, 2×, 5× today's data

[measured sizes; growth is inferred]

Today (zm, 30 Nov): `hypomnema.db` 929,923,072 B (227,218 pages × 4 KiB, 1 free page), WAL 4.9 MB (autocheckpoint 1000
pages = 4 MB, so the WAL stays bounded), `serve.log` 202,376,741 B, data folder 7,496 MB, disk 160/193 GB (83%), 34 GB
free. Rows: dispatches 3,328; tasks 1,276; runs 424; chats 486; bots 7; chat_messages max seq 33,089; events 24,387;
dispatch_items max rowid 236,893; gateway_usage max rowid 136,973; gateway_usage_daily 860. Per-table bytes: not
obtained (dbstat on zm was interrupted at 10 s).
Growth rates [measured]: serve.log 9.6 MB/day average (21 days), ≈9 MB/day now; DB: `predeploy` copies 689 MB (28 Nov
06:17) → 855 MB (30 Nov 05:22) = ~85 MB/day lately vs 44 MB/day over 21 days (inferred acceleration; copies are of
different moments).

| Item | 1× (today) | 2× | 5× | Bounded by |
|---|---|---|---|---|
| DB file | 0.93 GB | 1.9 GB | 4.6 GB | retention: `dispatch_items` 30 d (limits.go:56, dispatch.go:1220-1222), `gateway_usage` 31 d (modelgateway/purge.go:16,33), receipts 30 d/10,000; **no limit** on events, chat_messages, dispatches, tasks, runs (grep of DELETE/purge) → the two big tables plateau after day 30, the rest grows without bound |
| `predeploy-*` backups (5 kept) | 3.9 GB (689–855 MB each, 52% of the data folder) | 7.8 GB | 19–23 GB | `backupsKept = 5` (update_unix.go:183-185): scales with DB and with updates (22/5 days) |
| `serve.log` (never rotated: no logrotate rule names it; systemd `StandardOutput=append:`, deploy/controlplane/setup-controlplane.sh:45-46) | 202 MB, +3.5 GB/yr | +7 GB/yr | +17 GB/yr | nothing; 59% of lines are one Zalo warning |
| Backup/restore time (copy + sync, isolated) | 1.4–2.0 s | 2.5–2.9 s | 12–15 s | disk and page cache |
| Dispatch/chat flows | stage times independent of size at 0.31 s ready | | | not load-tested (not done on zm) |
| **First limit reached** | **disk**: 34 GB free; backups alone reach ~20 GB at 5× (before logs, other projects). At about 5.6 GB of additional DB and backup space per 1× of data growth, 34 GB free is used at about 7× total data (1 + 34/5.6), assuming other disk usage stays fixed; next: update window (backup copy 15 s, rebuild migrations minutes) at 5×; then page cache (DB 4.6 GB vs ≈4.5 GB buff/cache and swap full). CPU/memory of the control plane itself is not the limit (RSS 191 MB). | | | |

Backup/clean-up exists? **Yes, two**: the pre-update copy with prune (above) and retention deletes in `reapHousekeeping`
(orchestration/dispatch.go:1215-1233) and `Purge` (modelgateway/purge.go). **No** scheduled DB backup
(docs/decisions/2026-11-07-sqlite.md:41 says "set up with the deployment"; none found in deploy/, ARCHITECTURE.md grep)
— so the only DB copies are the 5 pre-update ones, taken at update time, all newer than 2 days. Disk clean-up proposals
stay with #1472: this evidence (backups 52% of the data folder, 5× growth ~20 GB) belongs there.
References: SQLite `VACUUM INTO`/Litestream (docs/decisions/2026-11-07-sqlite.md:41, ours); OpenClaw `c79473bf3`
docs/cli/backup.md:3; Hermes `4c7beadc` hermes_cli/backup_restore.py (exists; not read in depth); Coder `6993824`
retention for logs docs/admin/monitoring/logs.md (not read). Fewer than 3 read in full; said.

#### 10.4 Seeing problems early: smallest set

Which measurements would have shown the problems found, and what exists now [measured/read]:

| Problem found | Measurement that shows it | Exists today? | Proposed (no code now) |
|---|---|---|---|
| Quota waits 53.8 h/week; 78 rate_limited | failed Dispatch count by class per day | yes: `dispatches.failure_class`; no dashboard | a daily saved read-only query (query 2 above) |
| Lost Dispatches after node reconnect | `failure_class='lost'` with the node's hello and shim recovery records, its `node.report_rejected` journal lines and, for a host that stopped or rebooted (A–D in 9.4; A has no refused report), the host's `wtmp` boot and shutdown records (**corrected 2026-11-30**, #1605; first written as "by hour next to `platform.server.started`") | the original pair exists, and the listed times do not establish a match (**corrected 2026-11-30**: the causes were host stops and refused final reports, #1605, so control-plane restarts are not what shows them; #1605 read node journals, control-plane events and wtmp) | daily lost counts and correlation with node hello and shim recovery records; after #1605 the owner approved recording the node's boot ID in its hello (#1608) |
| Slow follow-up/review loop | gap between settled and next created, p50/p90 | derivable (query 4) | same |
| Task wall split (CI, review) | stage timestamps: CI done, review verdict, merge | partly: `review_verdicts.created_at`, `pull_request_ci.updated_at`; merge time not stored | add a "merged_at" only if the owner wants CI/review split; not before |
| Restart length | stop→started, migrate time, nodes-back time | log lines only; migrate time not logged | log `migrate_ms` and `ready_ms` in the existing `server started` line |
| Zalo warnings 59% of log | count by event/day | only by grep | the same daily query on a bounded tail |
| Host pressure (swap full, steal) | PSI, swap, steal | sysstat 10-min points exist; no alert | one weekly `sar` and `/proc/pressure` read |
| DB/backup growth | DB bytes, WAL bytes, `predeploy` size, free disk | `diskalert.go` exists (internal/controlplane/diskalert.go) | none new: reuse |
| Tool latency | per tool avg/max | yes in `dispatch_items` (30 d) | the 24-h query above, run once a week |
| Channel delay | received→reply sent | no | one `delivered_at`-style timestamp on the channel send (needs design) |

Smallest set = **6 daily read-only SQL queries + 1 restart-gap grep of a bounded tail + 1 weekly `sar`/PSI read**, no
new service; cost: ~1 s of zm CPU a day (the heaviest query seen, tools, took 24.5 s and runs weekly at most). This
follows Coder `6993824` (docs/admin/integrations/prometheus.md:203,220,259,313: counts of agents, request and DB-query
latency, job timings) and t3code (startup profile and noise rules, issue list). The control plane has optional pprof
(internal/controlplane/pprof.go, off on zm per #1512) and no `/metrics` endpoint was found listening on zm (`ss` for
9090/9100/3000/4318/3200 printed nothing). A change needs its own issue and the owner's approval.

#### Already fast enough

[with numbers]

Warm start 0.31 s at 1–5× (A/A ≤3%); owner message delivery p50 0.29 s, p90 2.8 s; follow-up Dispatch created in p50 33
ms, p90 92 ms; node reconnect 6.3 s after the server is up; Dispatch start 6 s avg; web_fetch/web_search 1.7–2.3 s avg;
memory tool 0.68 s; publish_branch 5 s; control plane RSS 191 MB.
Not worth changing: restart count itself (each is a release); node_exec/node_process/ask durations (they are waiting).
**Not measured and why:** reply→channel delay (no record); browser/device/MCP tool latency (no rows in the 24 h top
list); parallel tool calls (pi source not read); media vs chat CPU split (no per-feature counters); quiet-hour host
sample (only one busy sample and sysstat 10-min points); per-table DB bytes (dbstat interrupted on zm); real-restart
migration time (not logged); a 2×/5× test on zm itself (forbidden). No A/A on the table-rebuild numbers. Memory rule:
free memory stayed ≥ 9 GB available of 15 GB (never under 20%); one package at a time, `go build -p 2`.

## Ranking

Ranked by time or resources lost × how often. Task gaps, run time lost, disk growth and latency have different
units. The measured recurring Task costs come first, then other repeated costs, then rare or unmeasured cases
and work already tracked. Rows without comparable frequency use the explorers' ordering within each group.
Area 9.2 reports the owner follow-up estimate separately from coordinator follow-ups and gate waits. New findings are proposals for review.

**Ranking corrected 2026-11-30.** The lost Dispatches row was third, on 35.7 h of run time; with about 1.75 h of work
affected and its causes found and mostly fixed (#1605), it moves down among the smaller Dispatch failures, after the
failed starts. The 30 s `client_gone` row moves from the open area 7 proposals to the rows with no change, since its
cause is found and the owner chose no timeout change (#1606). No other row moves, and no new proposal is added.

| Area | Finding and scope | Cost and noise | Evidence | Proposed change and check | From | Risk | Status |
|---|---|---|---|---|---|---|---|
| 9 | Follow-up/review/CI gap after a succeeded Dispatch | ~202 h before coordinator follow-ups; ~31 h before owner follow-ups [separate estimates from Q5/Q6]. Q4 measured 234.8 h/week across all gaps; mean 55.3 min, max 953 min (n=255) | Q4–Q6 | First record CI/review/merge stage times; split the gap into CI, review and coordinator time | Coder `docs/admin/integrations/prometheus.md:313` | None for recording | Proposal; stage times need design |
| 9 | Quota resets hold Tasks | 53.8 h/week; p90 6,640 s ready wait; 78 failed Dispatches, 7.6 h run lost [measured] | 9.1 example 1, Q4 and Q7 | For these waits, measure how often an eligible existing role/profile fallback could have started before reset, and how much wait it could have saved | omp `findRetryFallbackCandidates` and our `scheduler.go:260-277,415-417` (area 7.3) | Count only compatible candidates allowed by the recorded Task and route | No issue yet; proposal |
| 3, 5, 8 | Account lookup N+1, high read rate and caches | 76 queries / 15.9 ms per Claude call, 134 / 20.1 ms per Codex call; 1,921 calls/h → 31–39 s/h (#1512); prompt cache 95–98% | #1512 rows 4, 7, 10; areas 5, 8.2 and 8.3 | Fix N+1 first and keep the prompt cache | Bifrost and LiteLLM (area 8.2) | Cache consistency across writers | #1512 part 2 in progress; no new cache |
| 9 | Zalo media warning repeats | 59% of log lines, 7,151 messages × 2.36, bursts 160–370/h after the fix [measured] | Bounded `serve.log` tails, `media.go:313-327` | Carry the evidence into #1372/#1472; count warnings per day after a restart | — | Low | Evidence for #1372/#1472 |
| 10 | Update window = stop + DB copy + migrate | Median 15 s, slowest 33 s; chat Bots back 41–47 s after stop (22 restarts/5 d) [measured]; copy 1.4→2.8→14 s at 1×/2×/5× [isolated, A/A ≤43%] | `selfupdate/update_unix.go:132-159` | Log `migrate_ms`/`ready_ms` first; measure restart gaps before considering copy before stop | Hermes `gateway/run.py:886` | Low | Proposal; needs design |
| 10 | Five pre-update DB copies | 3.9 GB = 52% of data folder; ~20 GB at 5× [measured/inferred] | `du` of `predeploy-*`, `update_unix.go:183` | Consider compression or retaining fewer copies; measure free GB | OpenClaw `docs/cli/backup.md:3` | Low | Tracked in #1472; needs design |
| 5, 10 | `serve.log` never rotated | 202 MB, +9.6 MB/day [measured]; disk 83% full | `setup-controlplane.sh:45-46`, logrotate rules | Consider rotation under #1472; measure size/day | — | Low | Tracked in #1472 |
| 9 | Failed starts and revoked gateway keys | 11 start_failed (7 "shim did not start"), 13 with 401 revoked gateway key [measured] | Dispatch examples in 9.1 | Read node logs for shim starts and find the cause of revocations; compare next 7 d counts | — | — | Proposal to investigate |
| 9 | Six Dispatches marked lost after node reconnect despite worker shims (**corrected 2026-11-30**, #1605) | Originally: 6 lost in 7 d, 35.7 h of run time; two ran 12.5 h; four reported times [measured]. Corrected: the 35.7 h is start to settlement; work affected ≈1.75 h (estimate of time with activity; three Tasks re-ran and succeeded, three were canceled) | 9.4; Q9/Q22; #1605 (node journals, control-plane events, wtmp, reproduction on `main`) | None proposed here. After #1605 the owner approved recording the node's boot ID in its hello (#1608) | #1605: Kubelet NodeSystemInfo.BootID for #1608 | Host stops remain possible; the #1444 upgrade gap remains for workers started before v0.9.150 | Causes found: host stops (A–D), #1497 fixed in v0.9.152 (B–D), #1444 fixed in v0.9.150 (E), #1444's upgrade window (F, not fixed for workers started before v0.9.150) |
| 7 | A Bot's last target fails by connection refused or no headers: no Bot fallback | 502 after up to 2 min per turn; 0 occurrences in 3 days; test noise 1–2 ms | B.1; `chat.go:378-379,469-481`; pi retry off `proc.go:127` | Treat a transport error and a header timeout on the last target as `exhausted`; rerun B.1 for `backupCalls=1` | Bifrost `docs/features/retries-and-fallbacks.mdx`, `core/bifrost.go:5871-5912` | One wait before switch; repeats if not rested | #1550; owner decides |
| 7 | A subscription account that hangs or errs by transport is neither rested nor rotated | Each request loses the whole timeout again (2 min) while it lasts; 0 seen | B.2 header-timeout row; `accounts.go:238` | Rest the account briefly and try the next one; rerun B.2 | OpenClaw `failover-policy.ts:12-24`; LiteLLM `cooldown_time` `router.py:105,158`; Bifrost keeps the same key for `transient` | Double sends if the provider got the request | Proposal related to #1550 |
| 7 | Translated adapters lack an idle timer before the first event | Unbounded in theory; max seen 177 s; 0 stalls seen | `translated.go:63-83,115`; B.2 silent row | Apply the Codex responses opening's idle bound; run B.2 with idle 300 ms | `codex_opening.go:34,55` (ours); Bifrost `core/bifrost.go:6404-6411` | Cuts slow successful calls; see 7.4 | Proposal; needs design |
| 7 | No per-attempt record | Cannot tell which account or step lost time | `usage.go:54-100` | Record time, reason and candidate for each attempt | Bifrost `docs/features/retries-and-fallbacks.mdx`, `fail_reason` per attempt | One more write per attempt | Proposal; needs design |
| 10 | Host short of swap/CPU from other services | Swap full, CPU PSI 47%, steal 7–30% in one busy sample [measured] | 10.1 | Note as a noise source; take a quiet-hour sample for comparison | — | — | No repo change proposed |
| 10 | Table-rebuild migration scales badly | `dispatch_items` rebuild 10 s → 38 s → 305 s at 1×/2×/5× [isolated, 1 run] | C.2 | Consider avoiding full rebuilds for large tables where ADD COLUMN works; check migration time in CI | goose practice (explorer) | Low | Proposal; needs design |
| 1 | Cold chat first paint on the phone profile; long-chat first load re-measured | 6 messages: FCP 5,064/5,080 ms across A/B medians, settles 6,804/6,684 ms; 600 messages: 1,748 DOM nodes and ~1.0 s desktop, ~7.3 s phone; A/A settle noise ≤6% in original runs; reviewer saw 9.3% on cold desktop short chat | Area 1; B.5 | Use the cursor fake for future comparisons. Bundle attribution via a visualizer remains a proposal; paged-back and long-open chats still unmeasured | t3code A/A and bounded windows; Coder `site/vite.config.mts:7,42` | A profile change can swamp small effects | Re-measured; no long-chat regression established |
| 2 | New chats start one after another | ≈100–130 ms per chat, linear; 16 chats → 2.0 s; repeat 2.1 / 1.96 s | `procFor` holds `s.mu` through `start` (`coordinator.go:525-596`) | Repeat A.2 after the lock change | OpenClaw session-start stages | — | Lock issue #1520 |
| 2 | Coordinator wake scans `chat_messages` | Tracked DB cost; this audit did not re-measure it | #1521 | Partial index for `ChatsWithUndelivered` | #1521 | — | #1521 merged |
| 3 | Gateway adds a fixed cost per call | 1.4–1.7 ms per request, ≈7 µs per event, ≈5.5–6.5 ms for a 1 MiB prompt, CPU 3.7× direct at 128 streams; A/A under 15 µs, two runs agree within 20% | A.1; CPU profile usage write 8%, SQLite prepare 8.4% (synthetic) | Re-run A.1 if load grows; changing usage-write timing could lose a row on crash | Bifrost `ssestream_bench_test.go:3-13`; LiteLLM `tests/benchmarks/test_inference_benchmarks.py:1-9` | Usage loss if deferred | No change proposed now |
| 4 | Offer/report path and reattach | Offer to Start 11 ms; report to result 6 ms; reconnect cost in 9.4 | A.3, Q9/Q22 | Keep the measured protocol path; question epoch after reattach tracked separately | Omnara reconcile (`daemon.go:34-54`) | — | Reattach question issue #1553 |
| 6 | Public path | 38 ms total, 36 ms TLS; one sample per path | Area 6 | No change proposed | — | — | #581 remains fixed in the recorded sample |
| 7 | 68 `client_gone` at 30 s on opencode-go worker keys (**corrected 2026-11-30**, #1606) | Originally: cause of client limit unknown; 166 of 2,480 deepseek calls (6.7%) took >20 s. Corrected: 56 worker rows in #1606's different window, all small omp calls (prompt under 500 tokens), about 2% of small calls; omp keeps a preview, no failed turn seen; the 68 and the 56 are from different windows | R2, R6; #1606 count and reproduction | No timeout change (owner, 2026-11-30) | omp 18.18.6 `skill-descriptions.ts:129` | — | Mechanism reproduced (omp's 30 s skill-description timer); each row's cause likely; the `listening-eval` row's cause unknown |
| 7, 9 | Related search and Muse findings | No added timing or frequency measurement here | Issue reports | Review TikTok sign-in/IP blocks, web refetch after stops, and Muse history wait under the filed issues | #1538, #1540, #1542 | — | #1538, #1540, #1542 open |
| 9 | CI skips two PR checks | No CI duration split in this audit | #1556 | Review PR coverage for `format:check` and `knip` in the filed issue | #1556 | — | #1556 open |

## Fast enough

With numbers, from this audit: warm pi reply 9–10 ms; desktop Inbox, Bots, Models, Usage, Machines settled in 0.3–0.45
s; chat revisits transfer 5–18 KB in the A/A runs; gateway heap 27 MiB at 128 streams; offer to Start 11 ms and report
to result 6 ms; node
daemon 28 MB RSS and ≈1.7% of a core with three workers; control plane ≈1.7% of a core under 7 req/s and RSS flat at 113
MB for 10 min; the public address 38 ms total (0.25 s recorded in the architecture); worktree add 0.85 s. These are my
own measurements; "fast enough" is for the owner to confirm, since no reference gives a threshold.

## What was not measured

Real pi and agent start, setup scripts; the browser leg and SSE of a Bot reply; the other gateway wires and tool-call
streams; Runs and Task pages; heap and DOM over repeated use; a real phone; polling in the browser; goroutines and
long-run (days) growth (pprof off, no soak on production);
log-write cost beyond the coordinator's /proc sample; the cause of the 36 ms TLS. Areas 7–10 list their own limits.

## Repeat it

In a scratch copy of the repo (not in the tree): copy the files below,
`pnpm --dir web install --frozen-lockfile && pnpm --dir web build`; Chromium libs on a node without sudo:
`apt-get download libatk1.0-0t64 libatk-bridge2.0-0t64 libatspi2.0-0t64`, extract with `dpkg-deb -x`, set
`LD_LIBRARY_PATH` to the extracted `usr/lib/x86_64-linux-gnu`; `pnpm exec playwright install chromium`.

- Gateway (≈15 s):
  `AUDIT=1 GOMAXPROCS=4 go test ./internal/controlplane/modelgateway/ -run TestZZAudit -count=1 -p 2 -v` with A.1.
- Bot reply (≈30 s):
  `AUDIT=1 GOMAXPROCS=4 go test ./internal/controlplane/coordinator/ -run TestZZReply -count=1 -p 2 -v` with A.2.
- Dispatch protocol (≈10 s): `AUDIT=1 GOMAXPROCS=4 go test ./internal/e2e/ -run TestZZDispatch -count=1 -p 2 -v` with
  A.3.
- Web: build the Zalo bridge (`pnpm --dir bridges/zalo install --frozen-lockfile && pnpm --dir bridges/zalo build`),
  start `GOMAXPROCS=4 go run -p 2 ./tests/server` in `web/` (needs `bridges/zalo/dist` and `web/dist` to exist), then
  from `web/`: `node audit/web-audit.mjs 5 chat-short chat-long600` with A.4 (≈5 min per page).
- Soak: A.5 with the server's PID (10 min).
- Gateway fallback, account rotation and cache prefix: B.1–B.4, with fake providers.
- Web A/A: B.5, with the cursor-aware fake API.
- Isolated startup and growth: Appendix C, with synthetic rows.
- Queries behind the recorded zm aggregates: B.6 and Appendix D.

Scripts stay out of `main`. A repeatable benchmark worth keeping, if wanted: A.1 (15 s, stable within ~20% between runs
on a loaded machine) and the web script's DOM-count/settle for the long chat (deterministic DOM count). No CI gate is
proposed.

## Appendix: scratch scripts

### A.1 gateway

`internal/controlplane/modelgateway/zz_audit_test.go` (package `modelgateway_test`; uses `newChatGateway`, `frame`,
`chunkText` etc. from `chat_test.go`):

```go
package modelgateway_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

func cpu() time.Duration {
	var r syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r)
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}
func pct(d []time.Duration, p float64) time.Duration {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d[int(float64(len(d)-1)*p)]
}

type res struct{ ttfb, total time.Duration }

func one(c *http.Client, url, key, body string) res {
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/chat/completions", strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	t0 := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		panic(err)
	}
	var b [1]byte
	_, _ = io.ReadFull(resp.Body, b[:])
	ttfb := time.Since(t0)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		panic(fmt.Sprint("status ", resp.StatusCode))
	}
	return res{ttfb, time.Since(t0)}
}

func TestZZAudit(t *testing.T) {
	if os.Getenv("AUDIT") == "" {
		t.Skip()
	}
	nEvents := 0
	tokenFrame := frame(chunkText)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if nEvents == 0 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, frame(chunkRole))
		fl.Flush()
		for i := 0; i < nEvents; i++ {
			_, _ = io.WriteString(w, tokenFrame)
			fl.Flush()
		}
		_, _ = io.WriteString(w, frame(chunkFinish)+frame(chunkUsage)+frameDone)
		fl.Flush()
	}))
	defer mock.Close()
	g := newChatGateway(t, modelgateway.Config{}, mock)
	gw := httptest.NewServer(g.mux)
	defer gw.Close()
	cl := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256}}
	small := `{"model":"gpt","messages":[{"role":"user","content":"hi"}]`
	long := `{"model":"gpt","messages":[{"role":"user","content":"` + strings.Repeat("lorem ipsum ", 87381) + `"}]`
	cases := []struct {
		name   string
		events int
		body   string
		n      int
	}{
		{"nonstream-small", 0, small + `}`, 300},
		{"stream-20ev", 20, small + `,"stream":true}`, 300},
		{"stream-1000ev", 1000, small + `,"stream":true}`, 100},
		{"stream-20ev-1MiB-prompt", 20, long + `,"stream":true}`, 100},
		{"nonstream-1MiB-prompt", 0, long + `}`, 100},
	}
	for _, c := range cases {
		nEvents = c.events
		type arm struct{ name, url, key string }
		arms := []arm{{"A(direct)", mock.URL, ""}, {"A'(direct)", mock.URL, ""}, {"B(gateway)", gw.URL, g.key}}
		samples := map[string][]res{}
		for w := 0; w < 20; w++ {
			one(cl, mock.URL, "", c.body)
			one(cl, gw.URL, g.key, c.body)
		}
		for i := 0; i < c.n; i++ {
			order := []int{0, 1, 2}
			if i%2 == 1 {
				order = []int{2, 1, 0}
			}
			for _, o := range order {
				a := arms[o]
				samples[a.name] = append(samples[a.name], one(cl, a.url, a.key, c.body))
			}
		}
		for _, a := range arms {
			var f, tt []time.Duration
			for _, r := range samples[a.name] {
				f = append(f, r.ttfb)
				tt = append(tt, r.total)
			}
			fmt.Printf("%-26s %-11s n=%d ttfb p50=%v max=%v | total p50=%v p95=%v max=%v\n", c.name, a.name, len(f), pct(f, .5), pct(f, 1), pct(tt, .5), pct(tt, .95), pct(tt, 1))
		}
	}
	nEvents = 200
	body := small + `,"stream":true}`
	for _, a := range []struct{ name, url, key string }{{"direct", mock.URL, ""}, {"gateway", gw.URL, g.key}, {"direct", mock.URL, ""}, {"gateway", gw.URL, g.key}} {
		for _, conc := range []int{8, 32, 128} {
			runtime.GC()
			c0 := cpu()
			t0 := time.Now()
			var wg sync.WaitGroup
			var mu sync.Mutex
			var tot []time.Duration
			for i := 0; i < conc; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for k := 0; k < 10; k++ {
						r := one(cl, a.url, a.key, body)
						mu.Lock()
						tot = append(tot, r.total)
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
			fmt.Printf("conc=%-3d %-8s streams=%d wall=%v cpu=%v p50=%v p95=%v max=%v\n", conc, a.name, conc*10, time.Since(t0).Round(time.Millisecond), (cpu() - c0).Round(time.Millisecond), pct(tot, .5), pct(tot, .95), pct(tot, 1))
		}
	}
}
```

### A.2 Bot reply

`internal/controlplane/coordinator/zz_audit_test.go` (package `coordinator`; uses `newSupervisorConfig` from
`coordinator_test.go`; the fake pi is that test binary):

```go
package coordinator

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

func firstText(t *testing.T, svc *orchestration.Service, id string, after time.Time, want int) time.Duration {
	for {
		msgs, _ := svc.ListChatMessages(t.Context(), id, 0, 0)
		n := 0
		for _, m := range msgs {
			if m.Role == orchestration.ChatCoordinator && strings.Contains(m.Text, "echo:") {
				n++
			}
		}
		if n >= want {
			return time.Since(after)
		}
		if time.Since(after) > 20*time.Second {
			t.Fatal("timeout")
		}
		time.Sleep(200 * time.Microsecond)
	}
}
func stat(d []time.Duration) string {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return fmt.Sprintf("n=%d p50=%v p95=%v max=%v", len(d), d[(len(d)-1)/2], d[int(float64(len(d)-1)*.95)], d[len(d)-1])
}
func TestZZReply(t *testing.T) {
	if os.Getenv("AUDIT") == "" {
		t.Skip()
	}
	svc, _ := newSupervisorConfig(t, Config{})
	ctx := t.Context()
	var cold, warm []time.Duration
	for i := 0; i < 30; i++ {
		c, err := svc.CreateChat(ctx, "", "")
		require.NoError(t, err)
		t0 := time.Now()
		_, err = svc.AddChatMessage(ctx, c.ID, orchestration.ChatOwner, "hello")
		require.NoError(t, err)
		cold = append(cold, firstText(t, svc, c.ID, t0, 1))
		for len(warm) < (i+1)*3 {
			time.Sleep(50 * time.Millisecond)
			t1 := time.Now()
			_, err = svc.AddChatMessage(ctx, c.ID, orchestration.ChatOwner, "again")
			require.NoError(t, err)
			warm = append(warm, firstText(t, svc, c.ID, t1, 2+(len(warm)%3)))
		}
	}
	fmt.Println("new pi :", stat(cold))
	fmt.Println("warm pi:", stat(warm))
	for _, k := range []int{1, 4, 8, 16} {
		var ds []time.Duration
		for rep := 0; rep < 5; rep++ {
			ids := make([]string, k)
			for i := range ids {
				c, _ := svc.CreateChat(ctx, "", "")
				ids[i] = c.ID
			}
			t0 := time.Now()
			for _, id := range ids {
				_, err := svc.AddChatMessage(ctx, id, orchestration.ChatOwner, "hello")
				require.NoError(t, err)
			}
			done := make(chan time.Duration, k)
			for _, id := range ids {
				go func() { done <- firstText(t, svc, id, t0, 1) }()
			}
			var worst time.Duration
			for range ids {
				worst = max(worst, <-done)
			}
			ds = append(ds, worst)
		}
		fmt.Printf("%2d new chats at once, time until the LAST has its first text: %s\n", k, stat(ds))
	}
}
```

### A.3 dispatch protocol

`internal/e2e/zz_audit_test.go` (package `e2e`; uses `newWorld`, `newFakeRunner`, `success` and `wait` from
`node_test.go`). It creates 30 Runs one by one; for each it clears the fake Runner's workers, times task created → the
test's `Schedule()` pass places it (`Created` not empty) → the fake Runner's `Start` called → `TaskRunning` after
`worker.Started`, and `worker.Finished` → `TaskSucceeded`, polling every 200 µs. Written out by the implementer from the
explorer's description; one run on 2026-11-30 at `8dcf44d2` gave p50 3.6, 10.3, 13.1 and 5.2 ms (p95 5.1, 12.6, 15.1,
5.9 ms), within the note's two runs except Runner.Start, 1 ms faster.

```go
package e2e

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
)

func zzStat(d []time.Duration) string {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return fmt.Sprintf("n=%d p50=%v p95=%v max=%v", len(d), d[(len(d)-1)/2], d[int(float64(len(d)-1)*.95)], d[len(d)-1])
}

func zzUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(200 * time.Microsecond)
	}
}

func TestZZDispatch(t *testing.T) {
	if os.Getenv("AUDIT") == "" {
		t.Skip()
	}
	w := newWorld(t)
	r := newFakeRunner()
	w.startNode(r, w.token)
	ctx := t.Context()
	var placed, started, running, done []time.Duration
	for i := 0; i < 30; i++ {
		r.mu.Lock()
		clear(r.workers)
		r.mu.Unlock()
		run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "audit", CreatedBy: "owner", Repo: "kl3inIT/second-bite"})
		require.NoError(t, err)
		t0 := time.Now()
		tasks, err := w.svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{{Ref: "a", Profile: "implementer", Spec: "s"}})
		require.NoError(t, err)
		id := tasks[0].ID
		zzUntil(t, func() bool {
			s, err := w.svc.Schedule(ctx)
			require.NoError(t, err)
			return len(s.Created) > 0
		})
		placed = append(placed, time.Since(t0))
		var worker daemon.Reporter
		zzUntil(t, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, x := range r.workers {
				worker = x
			}
			return worker != nil
		})
		started = append(started, time.Since(t0))
		require.NoError(t, worker.Started(ctx, "pid:42@1", "sess_1"))
		zzUntil(t, func() bool { return w.status(id) == orchestration.TaskRunning })
		running = append(running, time.Since(t0))
		t1 := time.Now()
		require.NoError(t, worker.Finished(ctx, success()))
		zzUntil(t, func() bool { return w.status(id) == orchestration.TaskSucceeded })
		done = append(done, time.Since(t1))
	}
	fmt.Println("created → placed on the node:  ", zzStat(placed))
	fmt.Println("created → Runner.Start called: ", zzStat(started))
	fmt.Println("created → TaskRunning:         ", zzStat(running))
	fmt.Println("Finished → TaskSucceeded:      ", zzStat(done))
}
```

### A.4 web

`web/audit/web-audit.mjs`. A proxy on 127.0.0.1:4190 forwards everything except `/api/v1/*` to the control plane on
:4180 and fakes the API (`/me`, `/bots`, `/chats`, `/tasks`, `/models`, `/gateway/models`, `/chats/cht_1`, its
workspaces, messages and stream with 6 or 600 messages: owner text, a tool call and a markdown reply with a code block
and a table; everything else `{data: []}`). For each page and profile (Desktop Chrome; Pixel 7 with a CDP CPU throttle
of 4× and 170 ms / 9 Mbit/s down) it makes a fresh browser context (cold), loads the page, waits for first paint and 1.5
s without DOM mutation, loads again in the same context (warm), and prints the median and max of FCP, LCP, settle,
transfer KB (CDP `Network.loadingFinished`), JS decoded KB and files, requests, fake-API calls and element count. The
explorer's own 109-line script was not kept; the implementer wrote this one from its description. Run from `web/` with
`LD_LIBRARY_PATH` (and, if fonts are missing, `FONTCONFIG_FILE`) set as above.

```js
// Web audit of issue #1519 (scratch, not for main). Usage, from web/ with the control plane of web/tests/server on
// :4180: node audit/web-audit.mjs <samples> <page>... ; PROFILE=desktop|phone|both (default both).
// A proxy on :4190 forwards all but /api/v1/* to :4180 and fakes the client API. FAKE_STREAM=all answers the chat's
// history and stream with every message whatever the cursor; FAKE_STREAM=cursor answers them as the server does
// (newest `limit` before `before`; the stream only after `after`, internal/controlplane/clientapi/chats.go:454-466).
import http from "node:http"
import { chromium, devices } from "@playwright/test"

const UPSTREAM = { host: "127.0.0.1", port: 4180 }
const PORT = 4190
const MODE = process.env.FAKE_STREAM ?? "all"
const pages = {
  "new-chat": "/", "chat-short": "/chats/cht_1", "chat-long600": "/chats/cht_1", inbox: "/inbox", bots: "/bots",
  models: "/settings/models", usage: "/settings/usage", machines: "/settings/machines",
}
const T = "2026-11-09T10:00:00Z"
const chat = { id: "cht_1", title: "audit", bot: "bot_1", working: false, coordinator: true, created_at: T, updated_at: T }
const bot = { id: "bot_1", main: true, name: "builder", provider: "gateway", model: "gpt-sol", effort: "high",
  instructions: "", memory: "", memory_limit: 2200, skills: [], skills_off: [], tools: [], tools_off: [],
  connections: { limited: false, names: [] }, workers: { limited: false, names: [] }, scopes: {}, tool_display: "on",
  guaranteed_dispatches: 4, created_at: T, updated_at: T }
const reply = "Here is the plan.\n\n```go\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n```\n\n| step | owner | state |\n|---|---|---|\n| build | bot | done |\n| test | worker | running |\n| deploy | owner | waiting |\n"
const triple = (n) => [
  { role: "owner", text: `Please check the build of step ${n} and tell me what failed.` },
  { role: "tool", text: "pi ran bash: make test", parts: [{ type: "tool_result", id: `t${n}`, name: "bash",
    args: { command: "make test" }, output: "ok  \tpkg/a\t0.4s\nok  \tpkg/b\t1.2s", duration_ms: 1600 }] },
  { role: "coordinator", text: reply },
]
const messages = (count) => Array.from({ length: count / 3 }, (_, i) => triple(i + 1)).flat()
  .map((m, i) => ({ seq: i + 1, chat_id: chat.id, created_at: T, ...m }))
let history = messages(6)
let apiCalls = 0

function fake(req, res, url) {
  apiCalls++
  const path = url.pathname.replace("/api/v1", "")
  const json = (body) => { res.writeHead(200, { "Content-Type": "application/json" }); res.end(JSON.stringify(body)) }
  if (path === `/chats/${chat.id}/stream`) {
    const after = MODE === "all" ? 0 : Number(url.searchParams.get("after") ?? req.headers["last-event-id"] ?? 0)
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" })
    res.write(`event: state\ndata: {"working":false}\n\n`)
    for (const m of history.filter((x) => x.seq > after)) res.write(`id: ${m.seq}\nevent: message\ndata: ${JSON.stringify(m)}\n\n`)
    return // held open, as the server holds it
  }
  if (path === `/chats/${chat.id}/messages`) {
    const before = Number(url.searchParams.get("before") ?? Infinity)
    const below = history.filter((m) => m.seq < before)
    const page = MODE === "all" ? below : below.slice(-Number(url.searchParams.get("limit") ?? 200))
    return json({ data: page, next_after: page.at(-1)?.seq ?? 0, next_before: page[0]?.seq, has_more: below.length > page.length })
  }
  if (path === "/me") return json({ id: "usr_1", name: "admin", kind: "owner" })
  if (path === "/bots") return json({ data: [bot] })
  if (path === "/chats") return json({ data: [chat] })
  if (path === "/tasks") return json({ data: [], runs: [], after: 0 })
  if (path === "/models") return json({ data: [{ provider: "gateway", name: "gpt-sol", kind: "model_gateway" }] })
  if (path === "/gateway/models") return json({ data: [{ name: "gpt-sol", targets: [{ provider: "openai", upstream_model: "gpt-sol" }], updated_at: T }] })
  if (path === `/chats/${chat.id}`) return json(chat)
  if (path === `/chats/${chat.id}/workspaces`) return json({ data: [{ id: "bot", kind: "bot", name: "builder", root: "/bots/builder", online: true }] })
  return json({ data: [] })
}

const proxy = http.createServer((req, res) => {
  const url = new URL(req.url, `http://127.0.0.1:${PORT}`)
  if (url.pathname.startsWith("/api/v1/")) return fake(req, res, url)
  const up = http.request({ ...UPSTREAM, path: req.url, method: req.method, headers: req.headers }, (r) => {
    res.writeHead(r.statusCode, r.headers); r.pipe(res)
  })
  up.on("error", () => res.destroy()); req.pipe(up)
})
await new Promise((ok) => proxy.listen(PORT, "127.0.0.1", ok))

const init = () => {
  globalThis.__lcp = 0; globalThis.__last = 0
  new PerformanceObserver((l) => { for (const e of l.getEntries()) globalThis.__lcp = e.startTime }).observe({ type: "largest-contentful-paint", buffered: true })
  new MutationObserver(() => { globalThis.__last = performance.now() }).observe(document, { subtree: true, childList: true, attributes: true, characterData: true })
}

async function load(page, cdp, path) {
  let transfer = 0, requests = 0
  const onFin = (e) => { transfer += e.encodedDataLength }, onReq = () => { requests++ }
  cdp.on("Network.loadingFinished", onFin); cdp.on("Network.requestWillBeSent", onReq)
  apiCalls = 0
  await page.goto(`http://127.0.0.1:${PORT}${path}`, { waitUntil: "commit" })
  await page.waitForFunction(() => {
    const fcp = performance.getEntriesByName("first-contentful-paint")[0]
    return fcp && performance.now() - Math.max(globalThis.__last, fcp.startTime) >= 1500
  }, null, { timeout: 120000, polling: 100 })
  const m = await page.evaluate(() => {
    const fcp = performance.getEntriesByName("first-contentful-paint")[0].startTime
    const js = performance.getEntriesByType("resource").filter((r) => r.name.endsWith(".js"))
    return { fcp, lcp: globalThis.__lcp, settle: Math.max(fcp, globalThis.__last), jsKB: js.reduce((s, r) => s + r.decodedBodySize, 0) / 1024,
      jsFiles: js.length, dom: document.getElementsByTagName("*").length }
  })
  cdp.off("Network.loadingFinished", onFin); cdp.off("Network.requestWillBeSent", onReq)
  return { ...m, transferKB: transfer / 1024, requests, api: apiCalls }
}

const stat = (xs) => { const s = [...xs].sort((a, b) => a - b); return `${Math.round(s[(s.length - 1) >> 1])}/${Math.round(s.at(-1))}` }
const [samples, ...names] = process.argv.slice(2)
const profiles = { desktop: devices["Desktop Chrome"], phone: devices["Pixel 7"] }
const wanted = (process.env.PROFILE ?? "both") === "both" ? ["desktop", "phone"] : [process.env.PROFILE]
const browser = await chromium.launch()
console.log(`mode=${MODE}; each cell is median/max of ${samples}; times in ms, sizes in KB`)
for (const name of names) {
  history = messages(name === "chat-long600" ? 600 : 6)
  for (const profile of wanted) {
    const runs = { cold: [], warm: [] }
    for (let i = 0; i < Number(samples); i++) {
      const context = await browser.newContext(profiles[profile])
      await context.addInitScript(init)
      const page = await context.newPage()
      const cdp = await context.newCDPSession(page)
      await cdp.send("Network.enable")
      if (profile === "phone") {
        await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 })
        await cdp.send("Network.emulateNetworkConditions", { offline: false, latency: 170, downloadThroughput: 9e6 / 8, uploadThroughput: -1 })
      }
      runs.cold.push(await load(page, cdp, pages[name]))
      runs.warm.push(await load(page, cdp, pages[name]))
      await context.close()
    }
    for (const [kind, rs] of Object.entries(runs)) {
      const col = (k) => stat(rs.map((r) => r[k]))
      console.log(`${name.padEnd(13)} ${profile.padEnd(7)} ${kind}: fcp=${col("fcp")} lcp=${col("lcp")} settle=${col("settle")} transfer=${col("transferKB")} js=${col("jsKB")} jsFiles=${col("jsFiles")} requests=${col("requests")} api=${col("api")} dom=${col("dom")}`)
    }
  }
}
await browser.close(); proxy.close(); process.exit(0)
```

Check of this script (implementer, 2026-11-30, `main` at `8dcf44d2`, a node of the same class, desktop profile, 5
samples, median/max; another worker's load not recorded):

| Page, fake | Cold FCP / settled | Warm settled | Transfer cold / warm | JS / files | API calls | Elements |
|---|---|---|---|---|---|---|
| Chat, 6 messages, `FAKE_STREAM=all` | 0.48/0.57 s / 0.95/1.02 s | 0.65 s | 1,033 KB / 8 KB | 2,614 KB / 103 | 27 | 480 |
| Chat, 600 messages, `FAKE_STREAM=all` | 0.47/0.56 s / 1.97/2.03 s | 1.79 s | 1,171 KB / 147 KB | 2,614 KB / 103 | 27–32 | 17,310 |
| Chat, 600 messages, `FAKE_STREAM=cursor` | 0.46/0.54 s / 1.01/1.15 s | 0.78 s | 1,043 KB / 18 KB | 2,614 KB / 103 | 26 | 1,748 |

The short chat comes within 3% of the original run in transfer, JS and calls, and its settle (0.95 s) is a little under the
original run's 1.06 s and 1.36 s. With every message given to the page (`all`), the long chat settles in 2.0 s against the
original run's 2.3 s, with a similar element count (the made-up messages differ). With the fake answering as the server does
(`cursor`: the history page holds the newest `limit` messages, and the client asks for 50,
`web/src/features/chat/use-chat-stream.ts:27`; the stream sends only what comes after its cursor,
`internal/controlplane/clientapi/chats.go:454-466`), the same chat settles in 1.0 s with 1,748 elements. The
original run's 15,913 elements suggest the explorer's fake gave the page all 600 messages; that is inferred, since its script was not
kept. A chat whose earlier pages were loaded by scrolling up, or that stayed open while hundreds of messages arrived,
was not measured.

### A.5 soak

`soak.sh PID [SECONDS] [BASE]` (bash). For 590 s by default: each loop reads
`/api/v1/{chats,bots,tasks,runs,nodes,approvals,me}`, every 5th loop opens the first chat's stream for 1 s, every 15th
loop prints `VmRSS` (kB), `Threads`, the open fds and the utime+stime ticks of the control plane's PID; it sleeps 0.5 s
between loops. The session cookie comes from `POST /api/v1/session` with the test server's owner and fixed test password
(`web/tests/server/main.go:44-46`). Written out by the implementer from the explorer's description; a 25 s trial against
`web/tests/server` printed 10 threads and 15 fds, as in Area 5.

```bash
#!/usr/bin/env bash
# Soak of issue #1519 (scratch, not for main): soak.sh PID [SECONDS] [BASE]
# Drives the control plane of web/tests/server and samples its process every 15th loop.
set -euo pipefail
pid=$1; secs=${2:-590}; base=${3:-http://127.0.0.1:4180}
jar=$(mktemp "${TMPDIR:?}/soak-cookie.XXXXXX"); trap 'rm -f "$jar"' EXIT
# The test server's owner and fixed test password: web/tests/server/main.go:44-46.
curl -sf -c "$jar" -H 'Content-Type: application/json' \
  -d '{"username":"owner","password":"browser tests"}' "$base/api/v1/session" >/dev/null
chat=$(curl -sf -b "$jar" "$base/api/v1/chats" | sed -n 's/.*"id":"\(cht_[^"]*\)".*/\1/p' | head -1)
tck=$(getconf CLK_TCK); end=$((SECONDS + secs)); loop=0
sample() {
  local rss thr fds cpu
  rss=$(awk '/^VmRSS/{print $2}' "/proc/$pid/status"); thr=$(awk '/^Threads/{print $2}' "/proc/$pid/status")
  fds=$(ls "/proc/$pid/fd" | wc -l); cpu=$(awk '{print $14+$15}' "/proc/$pid/stat")
  echo "t=${SECONDS}s rss_kb=$rss threads=$thr fds=$fds cpu_ticks=$cpu (CLK_TCK=$tck)"
}
sample
while ((SECONDS < end)); do
  for p in chats bots tasks runs nodes approvals me; do curl -s -o /dev/null -b "$jar" "$base/api/v1/$p"; done
  if ((loop % 5 == 0)) && [[ -n $chat ]]; then timeout 1 curl -s -N -o /dev/null -b "$jar" "$base/api/v1/chats/$chat/stream" || true; fi
  if ((loop % 15 == 0)); then sample; fi
  loop=$((loop + 1)); sleep 0.5
done
sample
```

## Appendix B: gateway fallback, cache and web A/A

Repeat in a scratch copy: `mkdir "$TMPDIR/s" && git archive 8dcf44d2 | tar -x -C "$TMPDIR/s"`; in
`internal/controlplane/modelgateway/chat.go` change `responseHeaderTimeout = 2 * time.Minute` to
`300 * time.Millisecond`; in `claude_adapter_test.go` add `StreamIdleTimeout: 300 * time.Millisecond` to the
`modelgateway.Config` of `newClaudeGateway`; add the files below; run each with
`GOMAXPROCS=4 go test -p 2 ./internal/controlplane/modelgateway -run <Test> -v -count=1 | grep RESULT` (about 2–10 s
each).

### B.1 Bot fallback

`zz_area7_test.go` (7.0), run `TestArea7Fallback`.

```go
package modelgateway_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

func TestArea7Fallback(t *testing.T) {
	chunk := `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n\n"
	cases := map[string]struct {
		handler http.HandlerFunc
		kill    bool
	}{
		"control_503":        {handler: plain(503, `{"error":{"message":"unavailable"}}`)},
		"refused_connection": {handler: plain(200, answer), kill: true},
		"header_timeout": {handler: func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
			}
		}},
		"stream_silent_before_first_event": {handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
			}
		}},
		"stream_stops_after_first_text": {handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			_, _ = io.WriteString(w, chunk)
			w.(http.Flusher).Flush()
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			primary, primaryCalls := provider(t, c.handler)
			backup, backupCalls := provider(t, plain(http.StatusOK, answer))
			g := newChatGateway(t, modelgateway.Config{
				StreamIdleTimeout: 300 * time.Millisecond,
				ChatFallbacks: func(context.Context, string, string) ([]string, error) { return []string{"backup"}, nil },
			}, primary, backup)
			for _, s := range []string{
				"name: primary\ntargets: [{provider: p1, model: up-1}]\n",
				"name: backup\ntargets: [{provider: p2, model: up-2}]\n",
			} {
				_, err := g.svc.ApplyModel(ctx, s)
				require.NoError(t, err)
			}
			g.chat(t, "chat_bot", "")
			_, key, err := g.svc.AddChatKey(ctx, "chat_bot", "", "primary")
			require.NoError(t, err)
			if c.kill {
				primary.Close()
			}
			start := time.Now()
			status, _, body := g.call(t, key, `{"model":"primary","stream":true,"messages":[]}`)
			u := g.lastUsage(t)
			t.Logf("RESULT %-34s status=%d elapsed=%s primaryCalls=%d backupCalls=%d usage{model=%s outcome=%s attempts=%d err=%q} body=%.80q",
				name, status, time.Since(start).Round(10*time.Millisecond), primaryCalls.calls(), backupCalls.calls(), u.Model, u.Outcome, u.Attempts, u.Error, body)
		})
	}
}
```

### B.2 Subscription accounts

`zz_area7b_test.go` (7.3 accounts, with the A/A rows), run `TestArea7Accounts`.

```go
package modelgateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

type stamp struct {
	mu sync.Mutex
	at []time.Time
	by []string
}

func (s *stamp) add(by string) { s.mu.Lock(); s.at = append(s.at, time.Now()); s.by = append(s.by, by); s.mu.Unlock() }

type timedWriter struct {
	*httptest.ResponseRecorder
	firstText time.Time
}

func (w *timedWriter) Write(b []byte) (int, error) {
	if w.firstText.IsZero() && strings.Contains(string(b), `"content":"`) {
		w.firstText = time.Now()
	}
	return w.ResponseRecorder.Write(b)
}
func (w *timedWriter) Flush() { w.ResponseRecorder.Flush() }

func hang(w http.ResponseWriter, r *http.Request) {
	select {
	case <-time.After(3 * time.Second):
	case <-r.Context().Done():
	}
}

func claudeErr(status int, typ string, hdr map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"`+typ+`","message":"x"}}`)
	}
}

func TestArea7Accounts(t *testing.T) {
	text := []string{claudeHello[0], claudeHello[1], claudeHello[2]}
	cases := []struct {
		name string
		bad  http.HandlerFunc
	}{
		{"A_healthy", stream(claudeHello...)},
		{"A2_healthy", stream(claudeHello...)},
		{"401", claudeErr(401, "authentication_error", nil)},
		{"402", claudeErr(402, "billing_error", nil)},
		{"429_no_reset (rate_limit)", claudeErr(429, "rate_limit_error", nil)},
		{"429_retry_after_30", claudeErr(429, "rate_limit_error", map[string]string{"Retry-After": "30"})},
		{"429_usage_window_rejected", claudeErr(429, "rate_limit_error", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected"})},
		{"500", claudeErr(500, "api_error", nil)},
		{"503", claudeErr(503, "overloaded_error", nil)},
		{"529", claudeErr(529, "overloaded_error", nil)},
		{"header_timeout(300ms)", hang},
		{"stream_silent_before_first_event", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			hang(w, r)
		}},
		{"stream_stops_before_first_text", stream(claudeHello[0])},
		{"stream_stops_after_first_text(then hangs)", func(w http.ResponseWriter, r *http.Request) {
			stream(text...)(w, r)
			hang(w, r)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var st stamp
			backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
				tok := r.Header.Get("Authorization")
				if strings.Contains(tok, "acc_2") {
					st.add("acc2")
					stream(claudeHello...)(w, r)
					return
				}
				st.add("acc1")
				c.bad(w, r)
			})
			acc := &accounts{ids: []string{"acc_1", "acc_2"}}
			g := newClaudeGateway(t, backend, acc)
			_ = modelgateway.CoolingAuth
			do := func() (int, time.Duration, time.Duration, string) {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(askClaude+`,"stream":true}`))
				req.Header.Set("Authorization", "Bearer "+g.key)
				w := &timedWriter{ResponseRecorder: httptest.NewRecorder()}
				start := time.Now()
				g.mux.ServeHTTP(w, req)
				ft := time.Duration(-1)
				if !w.firstText.IsZero() {
					ft = w.firstText.Sub(start)
				}
				return w.Code, ft, time.Since(start), w.Body.String()
			}
			code, ft, tot, body := do()
			n1 := len(st.by)
			var gap time.Duration = -1
			if len(st.at) >= 2 && st.by[0] == "acc1" && st.by[len(st.by)-1] == "acc2" {
				gap = st.at[len(st.at)-1].Sub(st.at[0])
			}
			u := g.lastUsage(t)
			code2, ft2, _, _ := do()
			n2 := len(st.by) - n1
			require.NotNil(t, body)
			t.Logf("RESULT %-42s req1: status=%d firstText=%s total=%s backendCalls=%v acc1->acc2 gap=%s outcome=%s attempts=%d | req2: status=%d firstText=%s backendCalls=%v cooledUntil_zero=%v",
				c.name, code, ft.Round(time.Millisecond), tot.Round(time.Millisecond), st.by[:n1], gap.Round(time.Millisecond), u.Outcome, u.Attempts,
				code2, ft2.Round(time.Millisecond), st.by[n1:n1+n2], acc.cooledUntil().IsZero())
		})
	}
}
```

A/A: `-run 'TestArea7Accounts/A' -count=5`.

### B.3 Concurrent requests

`zz_area7c_test.go` (20 at once), run `TestArea7Concurrent`.

```go
package modelgateway_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestArea7Concurrent(t *testing.T) {
	var a1, a2 atomic.Int32
	backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "acc_2") {
			a2.Add(1)
			stream(claudeHello...)(w, r)
			return
		}
		a1.Add(1)
		time.Sleep(50 * time.Millisecond)
		claudeErr(429, "rate_limit_error", nil)(w, r)
	})
	acc := &accounts{ids: []string{"acc_1", "acc_2"}}
	g := newClaudeGateway(t, backend, acc)
	var wg sync.WaitGroup
	var slow atomic.Int64
	start := time.Now()
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(askClaude+`,"stream":true}`))
			req.Header.Set("Authorization", "Bearer "+g.key)
			w := httptest.NewRecorder()
			s := time.Now()
			g.mux.ServeHTTP(w, req)
			if d := time.Since(s).Milliseconds(); d > slow.Load() {
				slow.Store(d)
			}
			if w.Code != 200 {
				t.Errorf("status %d", w.Code)
			}
		}()
	}
	wg.Wait()
	t.Logf("RESULT concurrent20: acc1 calls=%d acc2 calls=%d slowest=%dms total=%s", a1.Load(), a2.Load(), slow.Load(), time.Since(start).Round(time.Millisecond))
}
```

### B.4 Cache prefix

`zz_area8_test.go` (prefix stable), run `TestArea8PrefixStable`.

```go
package modelgateway_test

import (
	"encoding/json"
	"testing"
	"time"
)

func TestArea8PrefixStable(t *testing.T) {
	backend, got := claudeBackend(t, stream(claudeHello...))
	g := newClaudeGateway(t, backend, &accounts{})
	g.call(t, g.key, askClaude+`,"stream":true}`)
	_, a := got.last(t)
	time.Sleep(1100 * time.Millisecond)
	g.call(t, g.key, askClaude+`,"stream":true}`)
	_, b := got.last(t)
	var ja, jb map[string]json.RawMessage
	_ = json.Unmarshal([]byte(a), &ja)
	_ = json.Unmarshal([]byte(b), &jb)
	for k := range ja {
		t.Logf("RESULT field %-12s identical=%v bytes=%d", k, string(ja[k]) == string(jb[k]), len(ja[k]))
	}
}
```

### B.5 Web A/A

Prepare as in Appendix A.4 (`pnpm --dir bridges/zalo install --frozen-lockfile && pnpm --dir bridges/zalo build`;
`pnpm --dir web install --frozen-lockfile && pnpm --dir web build`; `go build -o $TMPDIR/testserver ./tests/server` in
`web/` and start it on :4180; Chromium: `pnpm exec playwright install chromium`; on a node without sudo, libs:
`apt-get download libatk1.0-0t64 libatk-bridge2.0-0t64 libatspi2.0-0t64 libxcomposite1 libxdamage1 libxfixes3 libxrandr2 libgbm1 libasound2t64 libxrender1 libxi6`,
`dpkg-deb -x` each into `$TMPDIR/libs`, `LD_LIBRARY_PATH=$TMPDIR/libs/usr/lib/x86_64-linux-gnu`). Edits to the A.4
script (saved as `web/audit-aa.mjs`):

1. `const MODE = process.env.FAKE_STREAM ?? "all"` becomes `?? "cursor"`.
2. Replace the block from `const runs = { cold: [], warm: [] }` through both closing braces of the profile and page
   loops (keep `await browser.close()` and what follows) with:

```js
    const runs = { A: { cold: [], warm: [] }, B: { cold: [], warm: [] } }
    for (let i = 0; i < Number(samples); i++) {
      for (const series of ["A", "B"]) {
        const context = await browser.newContext(profiles[profile])
        await context.addInitScript(init)
        const page = await context.newPage()
        const cdp = await context.newCDPSession(page)
        await cdp.send("Network.enable")
        if (profile === "phone") {
          await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 })
          await cdp.send("Network.emulateNetworkConditions", { offline: false, latency: 170, downloadThroughput: 9e6 / 8, uploadThroughput: -1 })
        }
        runs[series].cold.push(await load(page, cdp, pages[name]))
        runs[series].warm.push(await load(page, cdp, pages[name]))
        await context.close()
      }
    }
    for (const series of ["A", "B"]) for (const [kind, rs] of Object.entries(runs[series])) {
      const col = (k) => stat(rs.map((r) => r[k]))
      console.log(`${name.padEnd(13)} ${profile.padEnd(7)} ${series} ${kind}: fcp=${col("fcp")} lcp=${col("lcp")} settle=${col("settle")} transfer=${col("transferKB")} js=${col("jsKB")} jsFiles=${col("jsFiles")} requests=${col("requests")} api=${col("api")} dom=${col("dom")}`)
    }
  }
}
```

Run from `web/`: `node audit-aa.mjs 5 new-chat chat-short chat-long600` (about 50 minutes for both profiles; the phone
profile of the 600-message chat is the slow part). Raw output of this run (median/max, A then B):

```text
new-chat desktop A cold settle=472/555 warm 243/269 | B cold 460/500 warm 240/303 ; phone A cold 5530/5666 warm 1685/1793 | B cold 5574/5662 warm 1618/1630
chat-short desktop A cold 928/1188 warm 617/721 | B cold 952/1023 warm 643/679 ; phone A cold 6804/6888 warm 2217/2469 | B cold 6684/6981 warm 2347/2543
chat-long600 desktop A cold 1029/1178 warm 723/761 | B cold 1006/1090 warm 720/729 ; phone A cold 7341/7889 warm 3188/3400 | B cold 7330/7484 warm 3024/3095
```

### B.6 zm query recipes

Read-only, run by the coordinator, 3 days up to about 07:5x UTC on v0.9.151, `sqlite3 -readonly`,
`nice -n 19 ionice -c3`, one at a time, load 3.4–4.1. `SINCE` = `(strftime('%s','now')-259200)*1000`;
`created_at` is Unix ms and uses `gateway_usage_created`. R4–R6 are reconstructions from the supplied
query descriptions. For a historical replay, use the original window and a snapshot from that time.
Error text in query output stays private.

```sql
-- R1
SELECT model, COUNT(*) n, SUM(ttft_ms>10000) g10, SUM(ttft_ms>20000) g20,
       SUM(ttft_ms>30000) g30, SUM(ttft_ms>60000) g60, SUM(ttft_ms>110000) g110,
       SUM(ttft_ms>120000) g120, SUM(ttft_ms>300000) g300, MAX(ttft_ms) mx
FROM gateway_usage WHERE created_at >= (strftime('%s','now')-259200)*1000
  AND outcome='ok' AND ttft_ms IS NOT NULL AND stream=1
GROUP BY model ORDER BY n DESC LIMIT 15;

-- R2
SELECT model, outcome, status, cooling_code, substr(error,1,50) e, COUNT(*) n,
       SUM(attempts>1) multi, MAX(duration_ms) mx_ms, SUM(duration_ms>30000) over30
FROM gateway_usage WHERE created_at >= (strftime('%s','now')-259200)*1000 AND outcome<>'ok'
GROUP BY 1,2,3,4,5 ORDER BY n DESC LIMIT 40;

-- R2c: only truncated, 5, max 47,452 ms
SELECT outcome, COUNT(*), MAX(duration_ms) FROM gateway_usage
WHERE created_at >= (strftime('%s','now')-259200)*1000
  AND outcome IN ('transport_error','truncated') GROUP BY 1;

-- R3: only 17 web/search rows
SELECT model, provider, attempts, cooling_code, outcome, COUNT(*),
       CAST(AVG(duration_ms) AS INT), MAX(duration_ms), CAST(AVG(ttft_ms) AS INT)
FROM gateway_usage WHERE created_at >= (strftime('%s','now')-259200)*1000
  AND (attempts>1 OR cooling_code<>'')
GROUP BY 1,2,3,4,5 ORDER BY 6 DESC LIMIT 30;

-- R4: one row, bot default, opus, 5,129 calls, 74 / 35 / 11 over 30 / 60 / 110 s
SELECT u.model, COALESCE(NULLIF(c.effort,''),'(bot default)'), COUNT(*),
       SUM(u.ttft_ms>30000), SUM(u.ttft_ms>60000), SUM(u.ttft_ms>110000)
FROM gateway_usage u JOIN gateway_keys k ON k.id=u.key_id JOIN chats c ON c.id=k.chat_id
WHERE u.created_at >= (strftime('%s','now')-259200)*1000
  AND u.model IN ('claude-subscription/claude-opus-5-5','codex-subscription/gpt-6.2-sol')
  AND u.outcome='ok' AND u.ttft_ms IS NOT NULL AND u.stream=1
GROUP BY 1,2;

-- R5 (208 ms). Group misses without returning any key, account or chat ID.
WITH calls AS (
    SELECT CASE WHEN nullif(k.chat_id,'') IS NOT NULL THEN 'chat'
                WHEN nullif(k.dispatch_id,'') IS NOT NULL THEN 'worker' ELSE 'other' END AS kind,
           u.cached_tokens*2<u.prompt_tokens AS miss, u.account_id,
           u.created_at-lag(u.created_at) OVER w AS gap,
           lag(u.account_id) OVER w AS prev_account
    FROM gateway_usage u JOIN gateway_keys k ON k.id=u.key_id
    WHERE u.created_at >= (strftime('%s','now')-259200)*1000
      AND u.provider='claude-subscription' AND u.outcome='ok' AND u.estimated=0 AND u.prompt_tokens>=20000
    WINDOW w AS (PARTITION BY u.key_id, u.model ORDER BY u.created_at, u.id)
)
SELECT kind, count(*) AS long_calls, sum(miss) AS misses,
       sum(miss AND gap IS NULL) AS first_seen,
       sum(miss AND gap IS NOT NULL AND account_id IS NOT prev_account) AS account_change,
       sum(miss AND account_id IS prev_account AND gap<=300000) AS within_5m,
       sum(miss AND account_id IS prev_account AND gap>300000 AND gap<=3600000) AS between_5m_1h,
       sum(miss AND account_id IS prev_account AND gap>3600000) AS over_1h
FROM calls GROUP BY kind;

-- R6: 11 worker keys on opencode-go, 1 listening-eval. Report counts without names.
SELECT u.provider, u.model,
       CASE WHEN nullif(k.dispatch_id,'') IS NOT NULL THEN 'worker'
            WHEN nullif(k.chat_id,'') IS NOT NULL THEN 'chat' ELSE 'other' END AS kind,
       count(DISTINCT u.key_id) AS keys, count(*) AS calls, sum(u.ttft_ms IS NULL) AS no_first_token
FROM gateway_usage u JOIN gateway_keys k ON k.id=u.key_id
WHERE u.created_at >= (strftime('%s','now')-259200)*1000
  AND u.outcome='client_gone' AND u.duration_ms BETWEEN 29000 AND 31000
GROUP BY 1,2,3;
```

## Appendix C: isolated server capacity scripts

Scratch only, under `$TMPDIR/scripts`. The explorer supplied the start sequence and descriptions of
`seed.py`, `rebuild.py` and `bench.sh`. The runnable versions below reconstruct those descriptions.
Use an isolated copy of `main` at `5741d53e`. Build with `GOMAXPROCS=4 go build -p 2 -o "$TMPDIR/hyp" ./cmd/hypomnema`.
Run the benchmark under `unshare -rn bash -c 'ip link set lo up; bash "$TMPDIR/scripts/bench.sh"'`.

### C.1 Server start

`start.sh <datadir> <port>`.

```bash
#!/usr/bin/env bash
set -euo pipefail
data_dir=$1
port=$2
bin="$TMPDIR/hyp"
mkdir -p "$data_dir"
export HYPOMNEMA_DATABASE_PATH="$data_dir/hypomnema.db" HYPOMNEMA_HTTP_ADDR="127.0.0.1:$port"
export HYPOMNEMA_BROWSER=off HYPOMNEMA_BROWSER_DIR="$data_dir/browser"
export HYPOMNEMA_MEETINGS_DIR="$data_dir/meetings"
t0=$(date +%s%N)
env HOME="$data_dir" "$bin" migrate
printf 'migrate_ms=%s\n' "$(( ($(date +%s%N) - t0) / 1000000 ))"
t0=$(date +%s%N)
env HOME="$data_dir" "$bin" serve >"$data_dir/serve.log" 2>&1 &
pid=$!
trap 'kill -TERM "$pid" 2>/dev/null || true; wait "$pid" || true' EXIT
until curl -fs -o /dev/null "http://127.0.0.1:$port/readyz"; do
  kill -0 "$pid"
  sleep 0.05
done
printf 'ready_ms=%s\n' "$(( ($(date +%s%N) - t0) / 1000000 ))"
t0=$(date +%s%N)
kill -TERM "$pid"
wait "$pid"
trap - EXIT
printf 'stop_ms=%s\n' "$(( ($(date +%s%N) - t0) / 1000000 ))"
```

### C.2 Seed and rebuild

`seed.py <db> <factor>` inserts 236,893 / 136,973 / 33,089 / 24,387 rows × factor.
The values are synthetic, with foreign keys off for the seed, 50 key IDs and 486 chat IDs.

```python
import json
import random
import sqlite3
import sys

path, factor = sys.argv[1], int(sys.argv[2])
rng = random.Random(7)
word_pool = ["".join(rng.choices("abcdefghijklmnopqrstuvwxyz", k=6)) for _ in range(1000)]

def text(size):
    return " ".join(rng.choices(word_pool, k=(size + 6) // 7))[:size]

item_texts = [text(rng.randint(300, 4000)) for _ in range(400)]
with sqlite3.connect(path) as db:
    db.execute("PRAGMA foreign_keys=OFF")
    db.execute("PRAGMA synchronous=OFF")
    db.executemany(
        "INSERT INTO dispatch_items(dispatch_id,seq,kind,data,created_at) VALUES(?,?,?,?,?)",
        ((f"dsp_{i // 70:08d}", 1 + i % 70,
          rng.choice(("message", "reasoning", "tool_call", "tool_result", "notice")),
          json.dumps({"text": rng.choice(item_texts)}), i) for i in range(236893 * factor)),
    )
    db.executemany(
        """INSERT INTO gateway_usage
        (id,key_id,model,provider,upstream_model,stream,attempts,outcome,status,duration_ms,created_at)
        VALUES(?,?,?,?,?,1,1,'ok',200,1000,?)""",
        ((f"use_{i}", f"key_{i % 50}", "synthetic/model", "synthetic", "model", i)
         for i in range(136973 * factor)),
    )
    db.executemany(
        "INSERT INTO chat_messages(chat_id,role,text,created_at) VALUES(?,?,?,?)",
        ((f"chat_{i % 486}", rng.choice(("owner", "coordinator", "system")),
          text(rng.randint(100, 2500)), i) for i in range(33089 * factor)),
    )
    db.executemany(
        "INSERT INTO events(kind,payload,created_at) VALUES('task.status',?,?)",
        (('{"from":"running","to":"ready"}', i) for i in range(24387 * factor)),
    )
```

`rebuild.py <copy of db>`. Each case runs in its own transaction on a disposable copy.

```python
import sqlite3
import sys
import time

with sqlite3.connect(sys.argv[1], isolation_level=None) as db:
    db.execute("PRAGMA foreign_keys=OFF")

    def measure(label, statements):
        start = time.monotonic()
        db.execute("BEGIN")
        for statement in statements:
            db.execute(statement)
        db.execute("COMMIT")
        print(f"{label}: {time.monotonic() - start:.3f} s")

    for table in ("gateway_usage", "dispatch_items"):
        measure(table, (
            f"CREATE TABLE x AS SELECT * FROM {table}",
            f"DROP TABLE {table}",
            f"ALTER TABLE x RENAME TO {table}",
        ))
    measure("chat_messages", (
        "ALTER TABLE chat_messages ADD COLUMN zz TEXT",
        "UPDATE chat_messages SET zz=role",
        "ALTER TABLE chat_messages DROP COLUMN zz",
    ))
```

### C.3 Benchmark driver

`bench.sh` runs one factor at a time: three starts, three copies and one rebuild. It uses a fresh
scratch directory for each factor.

```bash
#!/usr/bin/env bash
set -euo pipefail
scripts="$TMPDIR/scripts"
work=$(mktemp -d "$TMPDIR/capacity.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
for factor in 1 2 5; do
  data_dir="$work/$factor"
  mkdir -p "$data_dir"
  printf '\nfactor=%s\n' "$factor"
  env HOME="$data_dir" HYPOMNEMA_DATABASE_PATH="$data_dir/hypomnema.db" "$TMPDIR/hyp" migrate
  db="$data_dir/hypomnema.db"
  python3 "$scripts/seed.py" "$db" "$factor"
  wc -c "$db"
  for repeat in 1 2 3; do bash "$scripts/start.sh" "$data_dir" 4180; done
  for repeat in 1 2 3; do
    t0=$(date +%s%N)
    cp -- "$db" "$data_dir/copy.db"
    sync
    printf 'copy_ms=%s\n' "$(( ($(date +%s%N) - t0) / 1000000 ))"
  done
  python3 "$scripts/rebuild.py" "$data_dir/copy.db"
done
```

## Appendix D: Dispatch and server queries

Read-only, through the coordinator, one per call. Q1 was supplied verbatim. Q2–Q22 below
reconstruct the supplied query descriptions. The last-24-hour bound on Q8 matters: it took
24.5 s on zm. Use `sqlite3 -readonly`; result snippets from Q1 stay private.

```sql
-- Q1 failure groups
SELECT failure_class,status,substr(replace(coalesce(result,''),char(10),' '),1,90) r,count(*) n,min(id) ex,round(avg(settled_at-created_at)/1000.0) FROM dispatches WHERE created_at>=(strftime('%s','now')-7*86400)*1000 AND status IN ('failed','abandoned','expired','unknown','stop_unknown','canceled') GROUP BY 1,2,3 ORDER BY n DESC;

-- Q2 status counts and average settle, start and owner wait (s)
SELECT status, failure_class, count(*) AS n, avg(settled_at-created_at)/1000.0 AS settle_s,
       avg(started_at-created_at)/1000.0 AS start_s, avg(waited_ms)/1000.0 AS wait_s
FROM dispatches WHERE created_at >= (strftime('%s','now')-7*86400)*1000
GROUP BY status, failure_class ORDER BY n DESC;

-- Q3 succeeded Tasks finished in 7 days, grouped by profile and kind
WITH totals AS (
    SELECT task_id, min(created_at) AS d,
           sum(coalesce(settled_at,updated_at)-coalesce(started_at,created_at)-waited_ms) AS runms,
           sum(waited_ms) AS waitms, count(*) AS nd, sum(status='failed') AS nfail
    FROM dispatches GROUP BY task_id
)
SELECT t.profile, t.kind, count(*), avg(t.finished_at-t.created_at)/60000.0 AS wall_min,
       max(t.finished_at-t.created_at)/60000.0 AS max_wall_min, avg(f.d-t.created_at)/1000.0 AS to_first_s,
       avg(f.runms)/60000.0 AS run_min, avg(f.waitms)/60000.0 AS wait_min, avg(f.nd), avg(f.nfail)
FROM tasks t JOIN totals f ON f.task_id=t.id
WHERE t.status='succeeded' AND t.finished_at >= (strftime('%s','now')-7*86400)*1000
GROUP BY t.profile, t.kind ORDER BY count(*) DESC;

-- Q4 gaps, by previous Dispatch status and failure class
WITH gaps AS (
    SELECT lag(status) OVER w AS previous_status, lag(failure_class) OVER w AS previous_class,
           created_at-lag(settled_at) OVER w AS gap_ms
    FROM dispatches WHERE created_at >= (strftime('%s','now')-7*86400)*1000
    WINDOW w AS (PARTITION BY task_id ORDER BY created_at,id)
)
SELECT previous_status, previous_class, count(*), avg(gap_ms)/60000.0 AS avg_min,
       max(gap_ms)/60000.0 AS max_min, sum(gap_ms)/3600000.0 AS total_h
FROM gaps WHERE gap_ms>=0 GROUP BY 1,2 ORDER BY total_h DESC;

-- Q5/Q6 follow-up gaps and nearest-rank percentiles
WITH follow_ups AS (
    SELECT f.asked_by, f.created_at-(
               SELECT max(settled_at) FROM dispatches d WHERE d.task_id=f.task_id AND d.settled_at<=f.created_at
           ) AS before_ask,
           (SELECT min(d.created_at) FROM dispatches d WHERE d.follow_up_id=f.id)-f.created_at AS after_ask
    FROM task_follow_ups f WHERE f.created_at >= (strftime('%s','now')-7*86400)*1000
), ranked AS (
    SELECT *, row_number() OVER (PARTITION BY asked_by ORDER BY after_ask) AS rn,
           count(*) OVER (PARTITION BY asked_by) AS n
    FROM follow_ups WHERE after_ask IS NOT NULL
)
SELECT asked_by, count(*), avg(before_ask)/60000.0 AS before_min,
       min(CASE WHEN rn*100>=n*50 THEN after_ask END)/1000.0 AS p50_s,
       min(CASE WHEN rn*100>=n*90 THEN after_ask END)/1000.0 AS p90_s,
       min(CASE WHEN rn*100>=n*97 THEN after_ask END)/1000.0 AS p97_s,
       sum(after_ask>60000) AS over_60s, max(after_ask)/1000.0 AS max_s
FROM ranked GROUP BY asked_by;

-- Q7 ready → next Dispatch
WITH waits AS (
    SELECT json_extract(e.payload,'$.from') AS previous,
           (SELECT min(d.created_at) FROM dispatches d
            WHERE d.task_id=e.task_id AND d.created_at>=e.created_at)-e.created_at AS wait_ms
    FROM events e WHERE e.kind='task.status' AND json_extract(e.payload,'$.to')='ready'
      AND e.created_at >= (strftime('%s','now')-7*86400)*1000
), ranked AS (
    SELECT *, row_number() OVER (PARTITION BY previous ORDER BY wait_ms) AS rn,
           count(*) OVER (PARTITION BY previous) AS n
    FROM waits WHERE wait_ms IS NOT NULL
)
SELECT previous, count(*), min(CASE WHEN rn*100>=n*50 THEN wait_ms END)/1000.0 AS p50_s,
       min(CASE WHEN rn*100>=n*90 THEN wait_ms END)/1000.0 AS p90_s,
       max(wait_ms)/1000.0 AS max_s, sum(wait_ms>60000) AS over_60s
FROM ranked GROUP BY previous;

-- Q8 tool_call to tool_result within the same Dispatch; last 24 h of Dispatches only
WITH items AS MATERIALIZED (
    SELECT i.dispatch_id, i.kind, i.data, i.created_at, json_extract(i.data,'$.call_id') AS call_id
    FROM dispatches d JOIN dispatch_items i ON i.dispatch_id=d.id
    WHERE d.created_at >= (strftime('%s','now')-86400)*1000
      AND i.kind IN ('tool_call','tool_result') AND json_valid(i.data)
)
SELECT json_extract(c.data,'$.tool') AS tool, count(*) AS n,
       avg(r.created_at-c.created_at)/1000.0 AS avg_s, max(r.created_at-c.created_at)/1000.0 AS max_s,
       avg(length(CAST(json_extract(r.data,'$.text') AS BLOB))) AS avg_bytes,
       max(length(CAST(json_extract(r.data,'$.text') AS BLOB))) AS max_bytes,
       sum(coalesce(json_extract(r.data,'$.failed'),0)) AS failed
FROM items c JOIN items r ON r.dispatch_id=c.dispatch_id AND r.call_id=c.call_id
WHERE c.kind='tool_call' AND r.kind='tool_result' GROUP BY tool ORDER BY n DESC LIMIT 25;

-- Q9/Q22 lost Dispatches, for comparison with restart times
SELECT id, created_at, started_at, settled_at, (settled_at-started_at)/1000.0 AS run_s
FROM dispatches WHERE failure_class='lost'
  AND created_at >= (strftime('%s','now')-7*86400)*1000 ORDER BY settled_at;

-- Q17 chat delivery and first persisted coordinator reply; returns aggregates only
WITH delivery AS (
    SELECT CASE WHEN kind='approval' THEN 'approval' WHEN role='owner' THEN 'owner'
                ELSE 'system' END AS delivery_kind,
           delivered_at-created_at AS delivery_ms,
           (SELECT min(r.created_at) FROM chat_messages r WHERE r.chat_id=m.chat_id
            AND r.role='coordinator' AND r.seq>m.seq AND r.created_at>=m.delivered_at)-m.delivered_at AS first_reply_ms
    FROM chat_messages m WHERE delivered_at IS NOT NULL AND role IN ('owner','system')
      AND created_at >= (strftime('%s','now')-7*86400)*1000
), ranked AS (
    SELECT *, row_number() OVER (PARTITION BY delivery_kind ORDER BY delivery_ms) AS rn,
           count(*) OVER (PARTITION BY delivery_kind) AS n
    FROM delivery
)
SELECT delivery_kind, count(*), min(CASE WHEN rn*100>=n*50 THEN delivery_ms END)/1000.0 AS p50_s,
       min(CASE WHEN rn*100>=n*90 THEN delivery_ms END)/1000.0 AS p90_s,
       max(delivery_ms)/1000.0 AS max_s, avg(first_reply_ms)/1000.0 AS avg_first_reply_s
FROM ranked GROUP BY delivery_kind;

-- Q20 table sizes and SQLite state
SELECT name,seq FROM sqlite_sequence WHERE name IN ('chat_messages','events');
SELECT 'dispatches',count(*) FROM dispatches UNION ALL SELECT 'tasks',count(*) FROM tasks
UNION ALL SELECT 'runs',count(*) FROM runs UNION ALL SELECT 'chats',count(*) FROM chats
UNION ALL SELECT 'bots',count(*) FROM bots UNION ALL SELECT 'gateway_usage_daily',count(*) FROM gateway_usage_daily
UNION ALL SELECT 'dispatch_items max rowid',max(rowid) FROM dispatch_items
UNION ALL SELECT 'gateway_usage max rowid',max(rowid) FROM gateway_usage;
PRAGMA page_count;
PRAGMA page_size;
PRAGMA freelist_count;
PRAGMA wal_autocheckpoint;
```

Shell reads: `ls -l` of `*.db*` and `serve.log`, `du -sm data/predeploy-*`, one `ps` / `vmstat` /
`free` / PSI sample, `sar` of the day, and one `head -1`. Use bounded log reads
(`tail -c 8000000`, `60000000`, `25000000` or `6000000` bytes); count warnings with
`grep -cF 'zalo: a file could not be downloaded'` and examine restart gaps with
`grep -E 'platform\.server\.(stopping|started)'`. Keep raw output private.
