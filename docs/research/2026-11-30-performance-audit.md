# Performance audit beyond #1512

Date: 2026-11-30. Issue #1519, approved by the owner on 2026-11-30. It measures, compares references and recommends. It
changes no product code, server or CI. Not covered here, and not repeated: SQL, locks and control-plane timers (#1512),
disk (#1472, #1501, #1517), the node memory ceiling (#1313), provider speed (#856), the Funnel path (#581), Zalo retry
(#1372), CI time (#1255, #1427). Bot-reply queueing numbers are for #1520.

Repository read: `main` at `50283f6e`. Machine: node worker, 12 cores, 31 GB, Go 1.27.4, Node 24.22.3, Chromium headless
shell 1255 (Chrome 159). Dataset: fake only (made-up chats, a mock provider, a fake pi that is the coordinator test
binary). No production data, no paid call, no login. Another worker's `orchestration.test` was running (~175% CPU)
during the soak and the re-runs; treat latencies as noisy by that much and see the A/A rows.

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
`docs/internals/16...:42-46`); public path = no reference has a method; I took plain `curl -w` timing. Start from what
most do: mock provider, alternate A and B, A/A first, record cold or warm.

## Method used (all areas)

A/A first: every comparison has an A' arm (the same thing twice); alternate ABBA; 20 warm-up requests; median and max
(p95 only for n≥100); cold = fresh browser context (empty HTTP cache), warm = second load in the same context; "settled"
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

Production build, 5 samples, median/max.

Build: 27 s; 585 JS files, 19.9 MB raw, 4.6 MB gzip; biggest: `monaco-appearance` 3.26 MB (816 KB gz), `yaml.worker` 1.0
MB, `index` 936 KB (297 KB gz), `emacs-lisp` 790 KB, `cpp` 786 KB. The server sends gzip (a `curl` with
`Accept-Encoding: br, gzip` got `Content-Encoding: gzip`), not brotli. Assets are `max-age=31536000, immutable`; `/` is
`no-cache`.

| Page | Desktop first visit: FCP / settled | Desktop revisit: settled | Phone profile* first: FCP / settled | Phone revisit: settled | Transfer (first) / JS loaded / API calls / DOM |
|---|---|---|---|---|---|
| New chat | 0.72 / 0.74 s | 0.68 s | 5.0 / 5.4 s | 2.2 s | 979 KB / 2.5 MB (98 files) / 17 / 268 |
| Chat, 6 messages | 0.53 / 1.06 s (run 2), 0.75 / 1.36 s (run 1) | 0.94 s | 4.9 / 7.0 s | 3.8 s | 1.03 MB / 2.6 MB (103) / 27–31 / 469 |
| Chat, 600 messages | 0.49 / 2.3 s | 2.4 s | 4.9 / 14.2 s | 11.3 s | 1.3 MB / 2.6 MB / 35–50 / 15,913 |
| Inbox | 0.41 / 0.44 s | 0.39 s | 3.4 / 3.8 s | 2.0 s | 797 KB / 2.0 MB (48) / 21 / 233 |
| Bots | 0.28 / 0.31 s | 0.31 s | 2.7 / 3.1 s | 1.8 s | 541 KB / 1.2 MB / 16 / 266 |
| Settings → Models | 0.31 / 0.31 s | 0.29 s | 3.2 / 3.4 s | 1.5 s | 548 KB / 1.2 MB / 9 / 248 |
| Settings → Usage | 0.32 / 0.33 s | 0.29 s | 2.5 / 2.8 s | 1.7 s | 568 KB / 1.4 MB / 7 / 52 |
| Machines | 0.32 / 0.30 s | 0.31 s | 2.5 / 2.7 s | 1.5 s | 440 KB / 1.0 MB / 6 / 200 |

\*Pixel 7 profile, CPU throttled 4×, 170 ms latency, 9 Mbit/s down: an emulation, not a phone. Revisit transfers 2–10 KB
(a 600-message chat: 274–410 KB because the stream is refetched). The chat settle of run 1 vs run 2 differ because of
machine load; the 600-message and phone numbers repeated within ~5%. The API is faked by a local proxy, so server time
is excluded; "API calls" counts requests. Not measured: Runs, a Task, heap and DOM over repeated use, real API response
sizes, a real phone, polling cost. No virtualization in the chat feature (`grep -li virtual web/src` finds csv-view,
gateway-key-sheet, transcript.tsx, files-panel only; chat code not read line by line). The chat time grows with messages
(15,913 DOM nodes at 600), consistent with all of them being rendered; a render profile was not taken, so that is
inferred.

Implementer's check (2026-11-30, see A.4): the 600-message numbers hold when the fake API gives the page all 600
messages. Answered as the server answers (the newest 50 first), the same chat settled in about 1.0 s with 1,748
elements. Finding 1 below rests on the first case.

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
582 lines on 30 Nov are, by inference, new messages each failing once; not checked. `serve.log` is
`StandardOutput=append:` by systemd with no rotation (`deploy/controlplane/setup-controlplane.sh:45-46`).

### Production reads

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
`cache-control: no-cache` on `/`. `ARCHITECTURE.md:8370-8376` says the address is served by the machine's Nginx Proxy
Manager (OpenResty) with Let's Encrypt, 130 MiB bodies, 720 s timeouts, and reached the control plane at
`172.17.0.1:18990`; it records 0.25 s per request through the domain and 1.5–14 s through Funnel (#581). So #581 is
still fixed (now 38 ms total from zm against 0.25 s recorded). The time is the TLS handshake and the proxy, not our
handler (<1 ms): inferred from one sample each, with a single GET per path; the cause of 36 ms TLS (key type, hairpin
through Docker) was not isolated.

## Ranking

Ranked by time or resources lost × how often; frequency is an estimate.

| # | Finding | Flow | Cost and noise | Cause evidence | Affects | Proposed change | From | Risk | How to check the gain | Design decision? |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | Long chats render every message | Open or revisit a chat with hundreds of messages | 600 msgs: desktop 2.3 s settle (max 2.7), phone profile 14.2 s first, 11.3 s revisit; 15,913 DOM nodes; reproduced in run 2 within 5% | DOM count and time grow with messages; no virtualization in chat code (grep, not read in depth) | Owner on every long chat; frequency estimate: daily, chats of 100–600 messages are common for long-running Bots | Window or virtualize the message list; load history in bounded pages | t3code `docs/internals/16_performance-regressions.md` "Bounded windows" (bounded byte and row windows on the wire) and `:65-89` (DOM size census); a list virtualizer for the render side has no reference read here: inference | Scroll position, search, copy of a hidden message | `web-audit.mjs 5 chat-long600`: settle and DOM count | Yes |
| 2 | First open of a chat on a slow phone | First load after a deploy or in a new browser | Phone profile: FCP 4.9 s, settled 7.0 s (6 msgs); 1.03 MB transfer, 2.6 MB JS in 103 files, 27–31 API calls; desktop 0.5 / 1.1 s | Measured sizes; settle ≫ FCP means work after first paint (27 calls and render) | Owner on phone after each release (assets are immutable, so only after a deploy); frequency estimate: weekly | Find what the chat route imports (bundle visualizer); defer what it does not need on first paint; merge the startup calls; offer brotli | Coder `site/vite.config.mts:7,42` (visualizer behind `STATS`); brotli: no reference read, inference | Low | `STATS` build; `web-audit.mjs 5 chat-short` on the phone profile | Maybe (API merge changes the client API) |
| 3 | New chats start one after another | Several Bots started at once | ≈100–130 ms per chat, linear: 16 chats → 2.0 s; A/A-style repeat 2.1 / 1.96 s | `procFor` holds `s.mu` through `start` (`coordinator.go:525-596`) | Owner when a routine or a team starts many chats; estimate: rare, bursts of 2–4 | Belongs to #1512 and #1520; no new proposal | — | — | `go test` with `AUDIT=1 -run TestZZReply` | Already in #1512/#1520 |
| 4 | Gateway adds a fixed cost per call | Every Bot model call | 1.4–1.7 ms per request, ≈7 µs per event, ≈5.5–6.5 ms with a 1 MiB prompt, CPU 3.7× direct at 128 streams; A/A under 15 µs, two runs agree within 20% | CPU profile: usage write 8%, SQLite prepare 8.4% (synthetic) | Every model call; frequency: thousands a day, cost ≲2% of provider TTFT (#856) so low value | Not worth acting on now; if load grows: record usage after the response is relayed or batch it, and avoid buffering a large body twice (cause unverified) | Bifrost `ssestream_bench_test.go:3-13` for per-event benchmarks; LiteLLM `tests/benchmarks/test_inference_benchmarks.py:1-9` (SDK overhead against a mock) | Losing a usage row on a crash | `AUDIT=1 -run TestZZAudit` | Yes (when usage is recorded) |
| 5 | serve.log is never rotated | Disk on zm | 202 MB now; written ≈211 KB/s wchar (cheap); disk 83% full | systemd `append:` with no logrotate rule (`setup-controlplane.sh:45-46`, coordinator's check) | zm's disk; frequency: grows every day | Add rotation: belongs to #1472, no change here | Not studied (disk is #1472) | — | — | Link to #1472 |

Finding 1's cost assumes the page holds every message of the chat; the implementer's check under A.4 found that the
client asks for the newest 50 first, so it applies to a chat paged back or left open while messages arrive, which was
not measured.

Not worth changing: the public-path TLS 36 ms (cost small, cause not found); the node and control-plane protocol (11 ms
offer, 6 ms report); the high `rchar` (own issue #1512).

## Fast enough

With numbers, from this audit: warm pi reply 9–10 ms; desktop Inbox, Bots, Models, Usage, Machines settled in 0.3–0.45
s; revisits transfer 2–10 KB; gateway heap 27 MiB at 128 streams; offer to Start 11 ms and report to result 6 ms; node
daemon 28 MB RSS and ≈1.7% of a core with three workers; control plane ≈1.7% of a core under 7 req/s and RSS flat at 113
MB for 10 min; the public address 38 ms total (0.25 s recorded in the architecture); worktree add 0.85 s. These are my
own measurements; "fast enough" is for the owner to confirm, since no reference gives a threshold.

## What was not measured

Real pi and agent start, setup scripts; the browser leg and SSE of a Bot reply; the other gateway wires and tool-call
streams; Runs and Task pages; heap and DOM over repeated use; a real phone; polling in the browser; node reconnect;
goroutines and long-run (days) growth (pprof off, no soak on production); an A/A run for the web part (spread within
runs is the only noise figure); log-write cost beyond the coordinator's /proc sample; the cause of the 36 ms TLS.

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

The short chat comes within 3% of the note in transfer, JS and calls, and its settle (0.95 s) is a little under the
note's 1.06 s and 1.36 s. With every message given to the page (`all`), the long chat settles in 2.0 s against the
note's 2.3 s, with a similar element count (the made-up messages differ). With the fake answering as the server does
(`cursor`: the history page holds the newest `limit` messages, and the client asks for 50,
`web/src/features/chat/use-chat-stream.ts:27`; the stream sends only what comes after its cursor,
`internal/controlplane/clientapi/chats.go:454-466`), the same chat settles in 1.0 s with 1,748 elements. The note's
15,913 elements suggest the explorer's fake gave the page all 600 messages; that is inferred, since its script was not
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
