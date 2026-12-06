# Router Bench (`hypomnema gateway router-bench`)

Offline replay benchmark for evaluating System One chat routing on historical Bot chat turns (issue #2008).

It does **not** switch on live routing or change how any request is served. It measures decision latency, cheap-model quality, and cost on real traffic from the control plane's own database so the owner can decide whether to enable smart routing later.

## How it works

1. **Sample turns from SQLite.** Like the other server-side `hypomnema gateway` owner commands (`internal/controlplane/owner.go`, `internal/controlplane/gateway_cmd.go`), `router-bench` opens the control plane database (`HYPOMNEMA_DATABASE_PATH`) directly and reads the `N` most recent Bot chat user turns (`role = 'owner'`) that have a recorded non-empty coordinator reply (`role = 'coordinator'`) before the next user turn, along with the model the chat (or its Bot) runs with, up to `--history-turns` earlier owner/coordinator messages, and whether any tool row or tool part occurred before the reply. Turns with no reply are skipped; turns that used tools are counted apart as `needed_tools` and excluded from comparison and the gate.
2. **Pre-run judge sanity check.** Before scoring any real turn, `router-bench` runs synthetic pairs (one good answer vs. one empty or off-topic answer, with A/B swapping) through `--judge`. If any pair fails to mark the bad answer `clearly_worse`, the run stops with `INSUFFICIENT_DATA` and reports `judge_sanity=fail (k/n)`.
3. **Decision call (`/v1/systemone`).** For each comparable turn, `router-bench` sends the latest user message (trimmed and truncated to 2,000 characters, from 9router-go `smart_router.go:28-35` and 9router `systemoneRouter.js:7-9`) to the control plane's own gateway at `POST /v1/systemone` with an 8 s timeout, using the Settings → Decisions order (Jev first) unless `--decision-model` is set. Timeouts, HTTP errors, and unparseable responses count as fallbacks, never crashes.
4. **Cheap target re-answer (`/v1/chat/completions`).** Every comparable turn (both `easy` and `hard`) is re-answered through the control plane's own gateway by **each** model listed in `--cheap` separately (no fallback between models; default: `claude-subscription/claude-sonnet-5-5,antigravity-subscription/gemini-4-neon-medium`). Each request includes the Bot's prompt (`AGENTS.md` plus `hypomnema bots prompt` with dated memory entries written at or before the turn's `CreatedAt`) and up to `--history-turns` earlier messages (also capped by total characters). Known prompt gaps: pi's own `dist/core/system-prompt.js` layer, per-chat tool guide/skills, and post-turn memory edits/deletions or instruction changes are not reproduced. Replies with `finish_reason=length` are counted as `truncated` per model and not sent to the judge.
5. **Cross-vendor pairwise judge (`/v1/chat/completions`).** Each comparable turn's non-truncated cheap answer is compared against the recorded reply by a judge model from another vendor (`--judge`, default `codex-subscription/gpt-6.1-sol`) using a position-neutral pairwise prompt (MT-Bench `pair-v2` and LiteLLM `adaptive_router` `eval.py`) with randomised A/B order seeded by `--seed`. Verdicts map to `same`, `slightly_worse`, or `clearly_worse`; judge replies with `finish_reason=length` are counted as `judge_truncated` and not scored.
6. **Calibration / held-out split and threshold sweep.** Evaluated comparable turns are split deterministically 50/50 by `--seed` into a calibration half and a held-out half. Confidence thresholds from `0.60` to `0.90` (in `0.05` steps) are swept per cheap model on both halves using the System One decision label (`easy` with confidence ≥ threshold). The lowest threshold meeting the clearly-worse bar on the calibration half is selected and evaluated on the held-out half.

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
| `--cheap` | `claude-subscription/claude-sonnet-5-5,antigravity-subscription/gemini-4-neon-medium` | Comma-separated cheap target models, each measured separately (no fallback between models). |
| `--judge` | `codex-subscription/gpt-6.1-sol` | Cross-vendor judge model. |
| `--decision-model` | *(empty)* | Optional explicit System One decision model; empty uses Settings → Decisions order. |
| `--history-turns` | `10` | Maximum earlier owner/coordinator messages replayed before each turn (`0` disables history). |
| `--seed` | `1` | Deterministic seed for the calibration/held-out split and judge A/B order. |
| `--dry-run` | `false` | Count selected turns and estimate gateway calls without calling any model. |
| `--json` | `false` | Print the aggregate report as JSON. |
| `--gateway-url` | `http://127.0.0.1:8080` (from `HYPOMNEMA_HTTP_ADDR`) | Control plane gateway base URL. |
| `--gateway-key` | `$HYPOMNEMA_GATEWAY_KEY` | Gateway bearer key. When empty (and not `--dry-run`), an ephemeral benchmark key scoped only to the benchmark's models + decisions (and omitting upstream error text from `gateway_usage`) is minted and revoked on exit. |
| `--max-consecutive-errors` | `5` | Stop early after this many consecutive errors in any stage (decision, cheap target, or judge) and report partial aggregates. |

## Reading the report

- **Comparable turns & `needed_tools`:** turns whose recorded reply used tools are reported as `needed_tools=N` and excluded from comparison and the gate denominator.
- **Judge sanity (`judge_sanity=pass/fail (k/n)`):** synthetic sanity-check pass count before scoring real turns.
- **Decisions:** counts of `easy`, `hard`, and `fallbacks`, plus `p50` and `p95` latency in milliseconds.
- **Per-model verdicts & agreement:** one line per `--cheap` model with `answered`, `truncated`, `errors`, `judged`, `judge_truncated`, `judge_errors`, `same`, `slightly_worse`, `clearly_worse`, and per-model gate status.
- **Gateway requests & cost:** total requests and USD spend broken down by decision, cheap target, and judge calls.
- **Threshold sweep (`0.60`–`0.90`):** for each threshold, the share of comparable turns routed to the cheap model (`easy` with confidence ≥ threshold) and the share judged `clearly_worse` on both the calibration and held-out halves.
- **Gate:** `PASS`, `FAIL`, or `INSUFFICIENT_DATA` (per model and overall). Reports `PASS` only when, at the calibration-chosen threshold (routing `easy` turns with confidence ≥ threshold on held-out comparable turns, excluding `needed_tools`):
  - at least one routed held-out turn has a judge verdict and unjudged turns do not prevent proving the bar,
  - held-out `clearly_worse` share ≤ `5%` *(inference, to be confirmed with the owner on the numbers)*, and
  - decision latency `p95` < `8000 ms` (measured until the decision body is fully read or errors).

## Privacy and safety

- **Aggregates only:** no chat text, user prompt, recorded reply, cheap answer, judge reasoning, or raw gateway error body is ever printed to stdout, stderr, or logs. Ephemeral benchmark keys also suppress upstream error text in `gateway_usage` rows (keeping only status and outcome).
- **Gateway-only egress:** all model calls go strictly through the control plane's own model gateway, with HTTP redirects disabled.
- **Bounded run:** `--n` is capped at `1000`, and repeated gateway errors stop the run early while still printing the partial aggregate report.
