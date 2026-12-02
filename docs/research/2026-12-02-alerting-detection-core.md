# Alerting: a detection layer in code before the agent

Date: 2026-12-02. Read-only study. Why: the owner read VersusControl/versus-incident ("Your AI SRE Teammate") and
wants the same for his systems: his company's Kubernetes cluster first, cost on AWS, and reports sent over
WhatsApp, on one standard architecture rather than an adapter per case. He asked that the base layer be code, not a
model (owner, 2026-12-02), and named the module `alerting` (owner, 2026-12-02).

References, cloned in `.tmp/`: `versus-incident` (Go, MIT), `grafana` (only `pkg/services/ngalert`, read with
`git show HEAD:<path>`), `robusta` (Python), `keep` (Python), `holmesgpt` (Python).

## What Versus Incident is

- A product installed beside one system (Docker, Helm). Three ways in: webhook alerts from other tools, log
  detection (its "AI SRE agent") and a read-only Kubernetes view.
- Log detection runs without a model. A Drain-style miner turns lines into patterns (`pkg/agent/miner.go`); an EWMA
  baseline per pattern (`pkg/stats/ewma.go:44-56`, alpha 0.2 at `worker.go:147`, 24 hour-of-day buckets folded in
  `catalog.go:617`) gives a z-score; a batch is `VerdictUnknown` (a new pattern), `VerdictKnownPattern` or
  `VerdictSpike` (`pkg/core/agent_signal.go:122-130`).
- Lifecycle modes `training`, `shadow`, `detect` (`pkg/agent/mode.go`): training learns and never classifies;
  shadow classifies and records "would alert" (`shadow.go`, capped at 1000) without calling the model or sending;
  detect sends.
- The model comes after detection: `ai/detect` grades one finding (severity, confidence) and `ai/analyze`
  investigates with read-only tools (logs, metrics, Kubernetes, recent changes, runbooks). With no model, or over
  its quota (`ai/rate.go`, 60 calls an hour) or on a cache hit (`ai/cache.go`, 1 h), a templated finding goes out
  instead (`deterministic_finding.go`).
- Unreleased designs only, no code: an AWS FinOps agent (`src/in-development/aws-finops-agent.md`: daily Cost
  Explorer read, "what moved the cost", savings guides, PDF, at most 20 paid requests a day) and AWS Harness.

## The detection core compared

| | Versus | Grafana ngalert | Robusta | Keep | HolmesGPT |
|---|---|---|---|---|---|
| Collection | Poll every 30 s, one timestamp cursor per source (`cursors.go`, `worker_tick.go:25-47`); Kubernetes polled per kind, Pods 30 s, Nodes 1 m, ConfigMaps 5 m (`pkg/kubernetes/capture.go:215`) | Ticker scheduler, each rule on its interval with jitter (`schedule/schedule.go:183,352-413`); no cursor, each evaluation queries anew | Kubernetes changes and Alertmanager alerts pushed to `/api/handle`, `/api/alerts` (`runner/web.py`); no cursor | Webhooks; provider pull weekly by default (`api/consts.py:9`) | `fetch_issues` per source (`plugins/interfaces.py`) |
| Detection | Patterns, z ≥ 3.0 or an absolute ceiling (`spike.go:151`); Kubernetes rules (`pkg/kubernetes/breaks/breaks.go:107`): crash loop, image pull, config error, evicted, failed, unschedulable for 2 m, rollout stalled, workload unavailable, job failed, node not ready; OOM and restarts are evidence, not breaks (`breaks/evidence.go:62`) | Threshold rules through the expression engine (`eval/eval.go`) | Triggers: crash loop at `restartCount >= 2`, image pull on a Pod older than 120 s, OOM killed, evicted, Warning events, job failed (`core/triggers/`) | CEL rules over alerts with timeframe and threshold (`rulesengine/rulesengine.py`, `models/db/rule.py:35-70`) | None: the model starts from an issue |
| Learning normal | training, shadow, detect; known after 100 sightings, spikes after 20 (`brain_log.go:389`, `config/agent.go:100-103`) | None | None | None | None |
| State of one condition | Detection episode keyed by a fingerprint: opened, coalesced, escalated, reopened; closed after 10 quiet minutes; notify only on open or escalation (`storage/detection_episode.go`); Kubernetes: 10 alerts per 5 minutes then one roll-up, and breaks open at start stay quiet until seen healthy (`issue_alerts.go`) | Normal, Pending, Alerting, Recovering, NoData, Error; `For` before Alerting, `KeepFiringFor` before Normal; resend after a delay, a resolution sent once (`state/state.go`, `manager.go:23`) | Fingerprint of subject and aggregation key (`core/reporting/base.py:400-408`); in-memory rate limit per playbook and owner, lost on restart (`utils/rate_limiter.py`) | Status firing, resolved, acknowledged, suppressed, pending, maintenance (`models/alert.py:48`); dedup by fingerprint and hash (`alert_deduplicator.py`) | Open or closed, for display |
| Persistence | Postgres `vs_*` tables, among them `vs_detection_episodes` with one open row per fingerprint; cursors in Redis | `alert_rule_state`, one row per rule, with a state cache in memory flushed by a persister (`store/proto_instance_database.go:225`, `persister_async.go`) | Memory | SQL models (`models/db/alert.py`) | None |
| The model | After detection, behind a cache and a rate limit, with a template fallback | None | After the finding, as an enrichment (`core/reporting/holmes.py`) | A workflow step | The core |
| Package | `pkg/agent`, `pkg/kubernetes/{breaks,changes,…}`, `pkg/signalsources` with a registry | `pkg/services/ngalert/{schedule,eval,state,store,notifier}` | `core/{triggers,reporting,sinks,schedule}` | `keep/api`, `rulesengine` | `holmes/core` |

## What most of them do

1. Detection is plain code; a model, where there is one, runs after a finding exists and never decides whether one
   fires (Versus, Robusta, Keep, Grafana).
2. One stable fingerprint per condition, with firing and resolved apart (Versus, Robusta, Keep, Grafana).
3. A condition must hold for a while before it counts (Grafana `For`, Robusta `restartCount >= 2` and 120 s,
   Versus 2 minutes for unschedulable and a sustain count for spikes).
4. Repeats are held back: a resend delay or quiet period, a new notice on escalation only (Grafana, Versus,
   Keep's throttle, Robusta's rate limit).
5. State is durable in the database, with a cache in memory on the hot path (Grafana, Versus).
6. Kubernetes breaks are read from container waiting and terminated reasons and from Job and Deployment conditions
   (Versus, Robusta).

## Destinations and the common record

Studied the same day: Robusta's `Finding` with typed blocks and `SinkBase.write_finding` with per-sink `match`
rules (`core/reporting/base.py:248`, `core/sinks/sink_base.py:62`), Keep's `AlertDto` and one provider class that
both reads and notifies (`providers/base/base_provider.py:47`), Versus's `AlertProvider` with one hard-coded branch
per channel (`pkg/common/factory_alert.go`), HolmesGPT's `DestinationPlugin`. None has a WhatsApp destination.

## Hypomnema today (main at f348895f)

- Routines run prompts or scripts on a schedule; a prompt Routine can run a check script first and wake the Bot only
  when it prints something (#656). A script keeps state only in files of the Bot's folder.
- There is no common record and no common destination. The node disk alert (`diskalert.go`), a failing Routine
  (`routines.go` `Runner.alert`) and `TellOwner` (`channels/channels.go:1137`) each send their own way, to the
  owner's Lark.
- A Routine's run cannot send on WhatsApp or Zalo. `whatsapp_send` runs on the owner's turn only
  (`agentapi/messaging_tools.go:33,338,665`); a Routine's run ends his turn (`orchestration/chats.go:1089-1096`,
  `OwnerTurn`), so the send is refused unless he already approved that exact message (#748). `ARCHITECTURE.md`
  said a full-access Routine run still sends with his approval; corrected in the change that adds this note.
- AWS is a Connection (`integration/aws.go`), read through `hypomnema exec`; read-only is what the role's IAM
  policy allows. There is no Kubernetes Connection.
- The investigation half already exists: Bots with Connections, `node_exec`, approvals and chats.

## Layout and name

- `pkg/` is a community habit; Go enforces only `internal/`. Versus and Grafana use `pkg/` because other
  repositories import them (Versus's enterprise edition attaches through hooks such as `SetModeResolver`).
  Hypomnema is an application and keeps `internal/` ([layout research](2026-11-07-go-repository-layout.md)).
- Following `docs/conventions.md` (one package per domain, store apart, as Grafana's `ngalert` and its `store`),
  the proposal is `internal/controlplane/alerting` for the logic, a sub-package per source
  (`alerting/kubernetes`, later `alerting/awscost`, as Versus's `pkg/signalsources` and `pkg/kubernetes/breaks`),
  and `orchestration/alertingstore` for its tables.
- Name: `alerting`, as Grafana's (owner, 2026-12-02). "Watch" was dropped: Kubernetes' watch API is what a
  collector uses. "SRE" names the agent's role, not the layer.

## Proposed, not approved

A first version of `alerting`: a read-only Kubernetes source with Versus's break rules, Grafana's state machine
(pending, firing, recovering, resolved; `for` and a resend delay), findings in Postgres keyed by fingerprint, delivery
to the owner's Lark and to a chosen WhatsApp chat with his approval, and a Bot woken only on a new or escalated
finding. Log patterns and learning normal (training, shadow, detect) come after. On-call paging, actions on the
cluster and a separate install are left out: no on-call team exists.

## Order changed: AWS cost, then servers, then Kubernetes (owner, 2026-12-02)

### AWS cost

| Reference | Data and price | Detection | Path |
|---|---|---|---|
| Versus (design only) | Cost Explorer, Budgets and recommendations through a read-only role, once a day at 09:00; at most 20 paid requests a day | An increase that stays up three days and adds at least $100 a month, once per increase; today's partial day never fires; one-time fees and credits are their own rows and never alert; a new account is "Learning" for 14 days; "missing is never zero", a failed refresh keeps the last data marked stale | `.tmp/versus-incident/src/in-development/aws-finops-agent.md` |
| slack-aws-cost-guardian (small, Python) | About 5 Cost Explorer calls a run, daily; the day two days back, credits excluded | 14-day baseline per service; fires on a change of at least $10, or 50 %, or 2.5 standard deviations; a new service at $1 or more; critical at twice a threshold | `.tmp/danjamk-slack-aws-cost-guardian/analysis/anomaly_detector.py:157-200` |
| Komiser (Go) | Its own inventory | Budget and usage thresholds only, no change detection | `.tmp/tailwarden-komiser/models/alert.go` |
| AWS Cost Anomaly Detection | `GetAnomalies`; needs a monitor first (`CreateAnomalyMonitor`, a write), 24 h before it detects, 10 days for a new service; per-request price not stated in the pages read | Its own model, about three runs a day, gives root causes; cannot be tuned | docs.aws.amazon.com `API_GetAnomalies.html`, `getting-started-ad.html` |
| AWS Health, CloudWatch | Health's API needs a Business support plan or higher; a CloudWatch alarm costs $0.10 a month | AWS's events; thresholds on metrics | docs.aws.amazon.com `health-api.html` |

Cost Explorer's API costs $0.01 a request, each page counted (`ce-api-best-practices.html`). Both references with
code compute their own change from `GetCostAndUsage` by service and day; the one with persistence (Versus) holds an
increase for days before it counts, as Grafana's `for` does for metrics.

### Servers

| | Beszel | Nezha | Hypomnema node today |
|---|---|---|---|
| Metrics | CPU, memory, swap, disk, disk IO, network, temperature, load, GPU (`internal/entities/system/system.go:22`) | The same, with connections, processes and transfer quotas (`model/rule.go`) | Heartbeat every 10 s with CPU %, memory used, disk used of the work volume, load1, GPUs (`internal/shared/nodeproto/nodeproto.go:120,216`) |
| Rule | Name, threshold `value`, `min` minutes (`internal/alerts/alerts_system.go`) | `Type`, `Min`, `Max`, `Duration`, servers covered (`model/rule.go`) | Disk only: ok, low, told with 30 min debounce (`orchestration/disk.go`) |
| Holding | Average of stored one-minute rows over `min` minutes | More than 70 % of a window failing | None: only the latest values are kept |
| Offline | A timer of `min` minutes, cancelled on return; "up" sent only after a "down" (`alerts_status.go`) | An `offline` rule type | Offline after 30 s without a heartbeat (`orchestration/limits.go:110`) |
| State | `triggered` stored on the alert; history with `resolved` | In memory | Disk alert's state in the database |
