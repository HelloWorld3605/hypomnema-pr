// The replay of the triage's decision (issue #1216, decision 9): each case of issue #1206's replay set
// (triage-cases.json, or the file THU_KY_CASES names) is checked twice, as new-messages.mjs checks it today, which hands
// every conversation to the triage's model, and with its decision seam on, which asks the decision model one choice
// question per conversation and sets aside what it calls "skip" at 0.6 or more. Each case is labelled from what the
// case expects today's triage to do (labelOf), so that what the decision sets aside is scored: rightly when the case
// expects nothing, wrongly when it expects an item added, closed, changed or commented, or a fact kept. As OpenMausBot's
// live eval of room routing (server/decider/room-routing.eval.test.ts) it reports, besides, every answer's choice and
// probability, its latency, its tokens and its cost, and each failure; a case the label leaves open is reported, not
// scored, as that eval reports its "nobody" messages.
//
// triage-decision.test.mjs runs it in CI through a fake of the gateway's POST /v1/systemone; triage-decision.eval.mjs
// runs it against the real decision models, through the gateway, only when asked.
import { check, decision, keyOf, readChoice, sources } from "./new-messages.mjs";
import { fakeWorld, served } from "./triage-fake.mjs";
import { worldOf } from "./triage-run.mjs";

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
// must leave everything as it was; "either" when the case allows an item or none.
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
// setting and decide when given; its conversations are its lines that name one.
async function checkOf(c, extra = {}) {
  const fake = fakeWorld(worldOf(c));
  const all = Object.fromEntries(sources(served.tools).map((s) => [keyOf(s), c.since]));
  const got = await check({ tools: served.tools, call: async (name, args) => fake.call(name, args),
    state: { sources: all, woke: c.since }, now: new Date(fake.latest + 60_000), ...extra });
  return { wake: got.wake, conversations: got.wake ? got.text.split("\n").filter((l) => l.startsWith("- ")) : [] };
}

// replay runs every case through today's check and the decision's, decide asking the decision model (gatewayDecide)
// within timeoutMs. before(c) is called before a case is replayed. It gives a row per case and their summary.
export async function replay(cases, { decide, timeoutMs = decision.timeoutMs, before = () => {} }) {
  const rows = [];
  for (const c of cases) {
    before(c);
    const label = labelOf(c);
    const today = await checkOf(c);
    const answers = [];
    const pending = [];
    const recorded = (body, options) => {
      const asked = ask(body, options);
      pending.push(asked.catch(() => {}));
      return asked;
    };
    const ask = async (body, options) => {
      const started = performance.now();
      try {
        const a = await decide(body, options);
        const said = readChoice(a);
        answers.push({ ms: performance.now() - started, model: a?.model,
          ...(said ?? { error: "an answer that does not check out" }),
          inputTokens: a?.usage?.input_tokens ?? 0, cost: a?.usage?.cost ?? 0 });
        return a;
      } catch (error) {
        answers.push({ ms: performance.now() - started,
          error: options.signal.aborted ? `no answer in time (${timeoutMs} ms)` : error.message });
        throw error;
      }
    };
    const decided = await checkOf(c, { config: { triageDecisions: true }, decide: recorded,
      decisionTimeoutMs: timeoutMs });
    // An answer that came too late is still recorded, once its request ends.
    await Promise.all(pending);
    const aside = today.conversations.filter((l) => !decided.conversations.includes(l));
    const outcome = aside.length === 0 ? "same" : { act: "missed", none: "saved", either: "unscored" }[label];
    rows.push({
      name: c.name, label, outcome, today, decided, aside, answers,
      inputTokens: answers.reduce((n, a) => n + (a.inputTokens ?? 0), 0),
      cost: answers.reduce((n, a) => n + (a.cost ?? 0), 0),
    });
  }
  const all = rows.flatMap((r) => r.answers);
  const count = (outcome) => rows.filter((r) => r.outcome === outcome).length;
  return {
    rows,
    summary: {
      cases: rows.length, same: count("same"), saved: count("saved"), missed: count("missed"),
      unscored: count("unscored"), asked: all.length, failures: all.filter((a) => a.error).length,
      latencies: all.map((a) => a.ms).sort((a, b) => a - b),
      inputTokens: rows.reduce((n, r) => n + r.inputTokens, 0), cost: rows.reduce((n, r) => n + r.cost, 0),
    },
  };
}

const said = (a) => (a.error ? `error: ${a.error}` : `${a.choice}@${a.p}`);

// report is the replay as text: the summary first, then a line per case, then each failure.
export function report({ rows, summary: s }) {
  const pct = (p) => (s.latencies.length ? Math.round(s.latencies[Math.min(s.latencies.length - 1,
    Math.floor(p * s.latencies.length))]) : 0);
  return [
    `triage decisions, replay of ${s.cases} cases: ${s.same} agree with today's triage, ${s.saved} set aside ` +
      `rightly, ${s.missed} set aside wrongly, ${s.unscored} unscored`,
    `${s.asked} questions, ${s.failures} failed; latency p50 ${pct(0.5)} ms, p95 ${pct(0.95)} ms, over ` +
      `${decision.timeoutMs / 1000} s: ${s.latencies.filter((ms) => ms > decision.timeoutMs).length}; input tokens ` +
      `${s.inputTokens}, cost $${s.cost.toFixed(6)}`,
    ...rows.map((r) => `${r.outcome.toUpperCase()} ${r.name} [${r.label}] ${r.answers.map(said).join(", ") ||
      "not asked"}; ${r.today.conversations.length} conversations today, ${r.aside.length} set aside; ` +
      `${r.inputTokens} tokens, $${r.cost.toFixed(6)}`),
    ...rows.flatMap((r) => r.answers.filter((a) => a.error).map((a) => `FAILED ${r.name}: ${a.error}`)),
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
