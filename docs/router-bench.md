# Router Bench (`hypomnema gateway router-bench`)

Offline replay benchmark for evaluating System One chat routing on historical Bot chat turns (issue #2008).

It does **not** switch on live routing or change how any request is served. It measures decision latency, cheap-model quality, and cost on real traffic from the control plane's own database so the owner can decide whether to enable smart routing later.

## How it works

1. **Sample turns from SQLite.** Like the other server-side `hypomnema gateway` owner commands (`internal/controlplane/owner.go`, `internal/controlplane/gateway_cmd.go`), `router-bench` opens the control plane database (`HYPOMNEMA_DATABASE_PATH`) directly and reads the `N` most recent Bot chat user turns (`role = 'owner'`) that have a recorded non-empty coordinator reply (`role = 'coordinator'`) before the next user turn, along with the model the chat (or its Bot) runs with. Turns with no reply are skipped.
2. **Decision call (`/v1/systemone`).** For each turn, `router-bench` sends the latest user message (trimmed and truncated to 2,000 characters, from 9router-go `smart_router.go:28-35` and 9router `systemoneRouter.js:7-9`) to the control plane's own gateway at `POST /v1/systemone` with an 8 s timeout, using the Settings → Decisions order (Jev first) unless `--decision-model` is set. Timeouts, HTTP errors, and unparseable responses count as fallbacks, never crashes.
3. **Cheap target re-answer (`/v1/chat/completions`).** Turns classified as `easy` are re-answered through the control plane's own gateway using `--cheap` in fallback order (default: `claude-subscription/claude-sonnet-5-5,antigravity-subscription/gemini-4-neon-medium`). Turns classified as `hard` or fallback are not re-answered.
4. **Cross-vendor pairwise judge (`/v1/chat/completions`).** Each easy turn's cheap answer is compared against the recorded reply by a judge model from another vendor (`--judge`, default `codex-subscription/gpt-6.1-sol`) using a position-neutral pairwise prompt (MT-Bench `pair-v2` and LiteLLM `adaptive_router` `eval.py`) with randomised A/B order seeded by `--seed`. Verdicts map to `same`, `slightly_worse`, or `clearly_worse`.
5. **Calibration / held-out split and threshold sweep.** Evaluated turns are split deterministically 50/50 by `--seed` into a calibration half and a held-out half. Confidence thresholds from `0.60` to `0.90` (in `0.05` steps) are swept on both halves. The lowest threshold meeting the clearly-worse bar on the calibration half is selected and evaluated on the held-out half.

## Running on the control plane

```bash
# 1. Dry-run first: counts turns and estimates gateway requests without calling any model
hypomnema gateway router-bench --dry-run

# 2. Run the benchmark (default: 200 turns, seed 1)
hypomnema gateway router-bench --n 200 --seed 1

# 3. Machine-readable JSON output
hypomnema gateway router-bench --n 200 --seed 1 --json
```

### Flags

| Flag | Default | Description |
|---|---|---|
| `--n` | `200` | Number of recent Bot chat user turns to sample (`1..1000`). |
| `--cheap` | `claude-subscription/claude-sonnet-5-5,antigravity-subscription/gemini-4-neon-medium` | Comma-separated cheap target models tried in order. |
| `--judge` | `codex-subscription/gpt-6.1-sol` | Cross-vendor judge model. |
| `--decision-model` | *(empty)* | Optional explicit System One decision model; empty uses Settings → Decisions order. |
| `--seed` | `1` | Deterministic seed for the calibration/held-out split and judge A/B order. |
| `--dry-run` | `false` | Count selected turns and estimate gateway calls without calling any model. |
| `--json` | `false` | Print the aggregate report as JSON. |
| `--gateway-url` | `http://127.0.0.1:8080` (from `HYPOMNEMA_HTTP_ADDR`) | Control plane gateway base URL. |
| `--gateway-key` | `$HYPOMNEMA_GATEWAY_KEY` | Gateway bearer key. When empty (and not `--dry-run`), an ephemeral benchmark key scoped only to the benchmark's models + decisions (and omitting upstream error text from `gateway_usage`) is minted and revoked on exit. |
| `--max-consecutive-errors` | `5` | Stop early after this many consecutive errors in any stage (decision, cheap target, or judge) and report partial aggregates. |

## Reading the report

- **Decisions:** counts of `easy`, `hard`, and `fallbacks`, plus `p50` and `p95` latency in milliseconds.
- **Verdicts & agreement:** counts of `same`, `slightly_worse`, and `clearly_worse`, plus `agreement` (share of judged easy turns that are not `clearly_worse`).
- **Gateway requests & cost:** total requests and USD spend broken down by decision, cheap target, and judge calls.
- **Threshold sweep (`0.60`–`0.90`):** for each threshold, the share of turns routed to the cheap model and the share judged `clearly_worse` on both the calibration and held-out halves.
- **Gate:** `PASS`, `FAIL`, or `INSUFFICIENT_DATA`. Reports `PASS` only when, at the calibration-chosen threshold:
  - at least one routed held-out turn has a judge verdict and unjudged turns do not prevent proving the bar,
  - held-out `clearly_worse` share ≤ `5%` *(inference, to be confirmed with the owner on the numbers)*, and
  - decision latency `p95` < `8000 ms` (measured until the decision body is fully read or errors).

## Privacy and safety

- **Aggregates only:** no chat text, user prompt, recorded reply, cheap answer, judge reasoning, or raw gateway error body is ever printed to stdout, stderr, or logs. Ephemeral benchmark keys also suppress upstream error text in `gateway_usage` rows (keeping only status and outcome).
- **Gateway-only egress:** all model calls go strictly through the control plane's own model gateway, with HTTP redirects disabled.
- **Bounded run:** `--n` is capped at `1000`, and repeated gateway errors stop the run early while still printing the partial aggregate report.
