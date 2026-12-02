#!/usr/bin/env node
// The replay of the triage's decision (issue #1216, decision 9): each case of issue #1206's replay set
// (triage-cases.json, or the file THU_KY_CASES names) runs twice through the triage as it runs:
//
//   - today's: new-messages.mjs's check as it is, then the triage's run on what it printed (triage-run.mjs runTriage,
//     the prompt, the Bot's tools over the case's world), as triage.eval.mjs runs a case;
//   - the decision's: the check with its decision on, which asks the decision model one choice question per
//     conversation and sets aside what it calls "skip" at 0.6 or more, then the triage's run on what it printed; no
//     run when it woke no one. When its check printed what today's did, the triage's run has the same input, and
//     today's run is its run.
//
// Each run is scored as triage.eval.mjs scores it (triage-run.mjs judge): what the case expects of the Inbox and the
// notes. The two are compared case by case: they agree when both pass or both fail; the decision is better when only
// its run passes, worse when only today's does. A case that allows an item or none (labelOf "either") is reported,
// not scored, in both, as OpenMausBot's live eval of room routing reports its "nobody" messages
// (server/decider/room-routing.eval.test.ts). It reports each answer's choice and probability, its latency, its tokens
// and its cost, the triage's runs and their cost, per case and in all.
//
// An answer is measured within waitMs and scored at deadlineMs, the check's 4 s: one that comes later is recorded
// with its choice and its latency, and is no answer to the check, which keeps the conversation as it does when it
// waits no more (review round 1 of PR #1719).
//
// Run as a program, it replays the cases through the model gateway's POST /v1/systemone and prints the report, or
// with --json the rows and the summary:
//
//   HYPOMNEMA_GATEWAY_URL=<the gateway's root> HYPOMNEMA_GATEWAY_KEY=<a key that may make decisions> \
//     THU_KY_CLAUDE=<the claude to run> [THU_KY_DECIDE_MODEL=<provider>/<model>] [THU_KY_CASES=<file>] \
//     node deploy/thu-ky/triage-decision-replay.mjs [--json]
//
// The gateway's Go test runs it so with a fake decision upstream and triage-fake-claude.mjs in place of a model
// (internal/controlplane/modelgateway/systemone_triage_test.go); triage-decision.eval.mjs runs it against the real
// models, only when asked.
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

import { check, decision, keyOf, readChoice, sources } from "./new-messages.mjs";
import { fakeWorld, served } from "./triage-fake.mjs";
import { judge, noRun, runTriage, worldOf } from "./triage-run.mjs";

const here = dirname(fileURLToPath(import.meta.url));

// changes says whether a case's final item differs from the item it began as.
function changes(c, f) {
  const item = (c.items ?? []).find((i) => i.id === f.id) ?? {};
  if (f.why_open !== undefined && f.why_open !== item.why_open) return true;
  if (f.state !== undefined && f.state !== (item.state ?? "open")) return true;
  if (f.due !== undefined && f.due !== Boolean(item.due_date)) return true;
  if (f.due_text !== undefined && !new RegExp(f.due_text).test(item.due_date ?? "")) return true;
  if (f.project !== undefined && f.project !== (item.project ?? "")) return true;
  return false;
}

// labelOf is what today's triage must do in a case, from its expectations (README.md, "The replay cases"): "act" when
// it adds an item, closes, drops, comments on or changes one, or keeps a fact in the owner's notes; "none" when it
// must leave everything as it was; "either" when the case allows an item or none, which the replay does not score.
export function labelOf(c) {
  const e = c.expect ?? {};
  const [min, max] = Array.isArray(e.adds) ? e.adds : [e.adds ?? 0, e.adds ?? 0];
  const notes = Object.values(c.layouts ?? {}).some((l) => l.expect?.has || l.expect?.full);
  if (min > 0 || e.done?.length || e.dropped?.length || e.comments?.length || notes ||
    (e.final ?? []).some((f) => changes(c, f))) {
    return "act";
  }
  return max > 0 ? "either" : "none";
}

// checkOf is new-messages.mjs's check of a case's world, as triage-run.mjs checkLines runs it, with the seam's
// setting and decide when given: what it printed, its lines past the intro, and every conversation it knows, told now
// or waiting for the next check.
async function checkOf(c, extra = {}) {
  const fake = fakeWorld(worldOf(c));
  const all = Object.fromEntries(sources(served.tools).map((s) => [keyOf(s), c.since]));
  const got = await check({ tools: served.tools, call: async (name, args) => fake.call(name, args),
    state: { sources: all, woke: c.since }, now: new Date(fake.latest + 60_000), ...extra });
  return { wake: got.wake, text: got.text, lines: got.text.split("\n").slice(1), conversations: got.conversations };
}

// triageOf runs the triage on what a check printed, and scores it; a check that woke no one leaves the world as it was.
async function triageOf(c, checked, { claude, model, prompt }) {
  const world = worldOf(c);
  const run = checked.wake ? await runTriage({ claude, model, world, lines: checked.lines, prompt }) : noRun(world);
  const failures = judge(c, run);
  return { run: checked.wake ? "ran" : "not woken", passed: failures.length === 0, failures, cost: run.cost ?? 0 };
}

// replay runs every case through today's triage and the decision's. decide asks the decision model (gatewayDecide),
// waited for waitMs and scored at deadlineMs; claude, model and prompt are the triage's run's (runTriage). before(c)
// is called before a case is replayed. It gives a row per case and their summary.
export async function replay(cases, {
  decide, claude, model, prompt, deadlineMs = decision.timeoutMs, waitMs = deadlineMs, before = () => {},
}) {
  const rows = [];
  let triageRuns = 0;
  for (const c of cases) {
    before(c);
    const label = labelOf(c);
    const todayCheck = await checkOf(c);
    const today = await triageOf(c, todayCheck, { claude, model, prompt });
    if (today.run === "ran") triageRuns += 1;

    const answers = [];
    const pending = [];
    const ask = async (body, options) => {
      const started = performance.now();
      let a;
      try {
        a = await decide(body, options);
      } catch (error) {
        answers.push({ ms: performance.now() - started,
          error: options.signal.aborted ? `no answer in time (${waitMs} ms)` : error.message });
        throw error;
      }
      const ms = performance.now() - started;
      const late = ms > deadlineMs;
      answers.push({ ms, model: a?.model, ...(readChoice(a) ?? { error: "an answer that does not check out" }),
        ...(late ? { late } : {}), inputTokens: a?.usage?.input_tokens ?? 0, cost: a?.usage?.cost ?? 0 });
      // The check waits no more than its deadline: a later answer is none to it.
      if (late) throw new Error(`answered after ${deadlineMs} ms`);
      return a;
    };
    const recorded = (body, options) => {
      const asked = ask(body, options);
      pending.push(asked.catch(() => {}));
      return asked;
    };
    const decidedCheck = await checkOf(c, { config: { triageDecisions: true }, decide: recorded,
      decisionTimeoutMs: waitMs });
    // An answer that came too late is still recorded, once its request ends.
    await Promise.all(pending);
    const same = decidedCheck.text === todayCheck.text;
    const decided = same ? { ...today, run: "same as today's" }
      : await triageOf(c, decidedCheck, { claude, model, prompt });
    if (decided.run === "ran") triageRuns += 1;

    const aside = todayCheck.conversations.filter((w) => !decidedCheck.conversations.includes(w));
    const outcome = label === "either" ? "unscored"
      : today.passed === decided.passed ? "agree" : decided.passed ? "better" : "worse";
    rows.push({
      name: c.name, label, outcome, today: { ...today, conversations: todayCheck.conversations.length },
      decided: { ...decided, conversations: decidedCheck.conversations.length }, aside, answers,
      inputTokens: answers.reduce((n, a) => n + (a.inputTokens ?? 0), 0),
      decisionCost: answers.reduce((n, a) => n + (a.cost ?? 0), 0),
      triageCost: today.cost + (decided.run === "ran" ? decided.cost : 0),
    });
  }
  const all = rows.flatMap((r) => r.answers);
  const count = (outcome) => rows.filter((r) => r.outcome === outcome).length;
  const scored = rows.filter((r) => r.outcome !== "unscored");
  return {
    rows,
    summary: {
      cases: rows.length, agree: count("agree"), better: count("better"), worse: count("worse"),
      unscored: count("unscored"), todayPasses: scored.filter((r) => r.today.passed).length,
      decidedPasses: scored.filter((r) => r.decided.passed).length, scored: scored.length,
      asked: all.length, failures: all.filter((a) => a.error && !a.late).length, late: all.filter((a) => a.late).length,
      latencies: all.map((a) => a.ms).sort((a, b) => a - b),
      inputTokens: rows.reduce((n, r) => n + r.inputTokens, 0),
      decisionCost: rows.reduce((n, r) => n + r.decisionCost, 0), triageRuns,
      triageCost: rows.reduce((n, r) => n + r.triageCost, 0),
    },
  };
}

const said = (a) => (a.error && !a.late ? `error: ${a.error}`
  : `${a.choice}@${a.p}${a.late ? ` after ${Math.round(a.ms)} ms` : ""}`);
const verdict = (passed) => (passed ? "passes" : "fails");

// report is the replay as text: the summary first, then a line per case, then each failure, then what made each
// worse case fail.
export function report({ rows, summary: s }) {
  const pct = (p) => (s.latencies.length ? Math.round(s.latencies[Math.min(s.latencies.length - 1,
    Math.floor(p * s.latencies.length))]) : 0);
  return [
    `triage decisions, replay of ${s.cases} cases against today's triage: ${s.agree} agree, ${s.better} better, ` +
      `${s.worse} worse, ${s.unscored} unscored`,
    `of ${s.scored} scored cases, today's triage passes ${s.todayPasses}, with the decision ${s.decidedPasses}; ` +
      `${s.triageRuns} triage runs, $${s.triageCost.toFixed(4)}`,
    `${s.asked} questions, ${s.failures} failed, ${s.late} answered after ${decision.timeoutMs / 1000} s; latency ` +
      `p50 ${pct(0.5)} ms, p95 ${pct(0.95)} ms; input tokens ${s.inputTokens}, decision cost $${s.decisionCost.toFixed(6)}`,
    ...rows.map((r) => `${r.outcome.toUpperCase()} ${r.name} [${r.label}] today ${verdict(r.today.passed)}, with the ` +
      `decision ${verdict(r.decided.passed)} (${r.decided.run}); ${r.answers.map(said).join(", ") || "not asked"}; ` +
      `${r.aside.length} of ${r.today.conversations} conversations set aside; decision $${r.decisionCost.toFixed(6)}, ` +
      `triage $${r.triageCost.toFixed(4)}`),
    ...rows.flatMap((r) => r.answers.filter((a) => a.error && !a.late).map((a) => `FAILED ${r.name}: ${a.error}`)),
    ...rows.filter((r) => r.outcome === "worse").map((r) => `  ${r.name}: ${r.decided.failures.join("; ")}`),
  ].join("\n");
}

// gatewayDecide asks the model gateway's POST /v1/systemone at url with a gateway key that may make decisions, the
// model when one is named (else the gateway's own order, decision 8a), and gives the answer; any status but 200 is a
// refusal with what the gateway said.
export function gatewayDecide({ url, key, model, fetch = globalThis.fetch }) {
  return async (body, { signal } = {}) => {
    const res = await fetch(`${url.replace(/\/+$/, "")}/v1/systemone`, {
      method: "POST", signal,
      headers: { "content-type": "application/json", authorization: `Bearer ${key}` },
      body: JSON.stringify(model ? { model, ...body } : body),
    });
    const text = await res.text();
    if (res.status !== 200) throw new Error(`the gateway answered ${res.status}: ${text.slice(0, 300)}`);
    return JSON.parse(text);
  };
}

// fromEnvironment is the replay as the environment names it (above), for this program and triage-decision.eval.mjs.
export function fromEnvironment(env = process.env) {
  const url = env.HYPOMNEMA_GATEWAY_URL ?? "";
  const key = env.HYPOMNEMA_GATEWAY_KEY ?? "";
  if (!url || !key) {
    throw new Error("set HYPOMNEMA_GATEWAY_URL and HYPOMNEMA_GATEWAY_KEY (a key that may make decisions)");
  }
  const file = env.THU_KY_CASES ? resolve(env.THU_KY_CASES) : join(here, "triage-cases.json");
  return {
    cases: JSON.parse(readFileSync(file, "utf8")).cases,
    decide: gatewayDecide({ url, key, model: env.THU_KY_DECIDE_MODEL }),
    claude: env.THU_KY_CLAUDE || "claude",
    model: env.HYPOMNEMA_TEST_CLAUDE_MODEL,
    prompt: env.THU_KY_PROMPT ? resolve(env.THU_KY_PROMPT) : undefined,
  };
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const { cases, ...options } = fromEnvironment();
  const result = await replay(cases, options);
  if (process.argv.includes("--json")) {
    process.stderr.write(`${report(result)}\n`);
    process.stdout.write(JSON.stringify({ summary: result.summary, rows: result.rows }));
  } else {
    process.stdout.write(`${report(result)}\n`);
  }
}
