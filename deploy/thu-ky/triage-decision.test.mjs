// The triage's decision seam and its replay, without a model (issue #1216, decisions 8 and 9): the check
// (new-messages.mjs) may ask the decision model one choice question per conversation, behind a setting that is off,
// and the replay of issue #1206's cases compares it with today's triage through a fake decision upstream that speaks
// the gateway's POST /v1/systemone. triage-decision.eval.mjs runs the same replay against the real decision models;
// this runs in CI.
import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { check, decision, defaults, keyOf, sources, triageInstructions, triageOptions, triageRequest }
  from "./new-messages.mjs";
import { gatewayDecide, labelOf, replay, report } from "./triage-decision-replay.mjs";
import { fakeWorld, served } from "./triage-fake.mjs";
import { worldOf } from "./triage-run.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const { cases } = JSON.parse(readFileSync(join(here, "triage-cases.json"), "utf8"));
const caseOf = (n) => cases.find((c) => c.name.startsWith(`${n}. `));
const requestFile = join(here, "triage-decision-request.json");

// run is the check over a case's world, as triage-run.mjs checkLines runs it, with every tool call it made.
async function run(c, { config, decide, decisionTimeoutMs } = {}) {
  const fake = fakeWorld(worldOf(c));
  const calls = [];
  const all = Object.fromEntries(sources(served.tools).map((s) => [keyOf(s), c.since]));
  const got = await check({
    tools: served.tools, call: async (name, args) => {
      calls.push({ name, args });
      return fake.call(name, args);
    },
    state: { sources: all, woke: c.since }, now: new Date(fake.latest + 60_000),
    ...(config ? { config } : {}), ...(decide ? { decide } : {}),
    ...(decisionTimeoutMs ? { decisionTimeoutMs } : {}),
  });
  return { ...got, calls };
}

// answer is a decision model's answer to the triage question, as System One gives it (the gateway passes it
// through, issue #1216 decision 1).
const answer = (choice, p, rest = 1 - p) => {
  const others = Object.keys(triageOptions).filter((k) => k !== choice);
  return {
    model: "fake/decider",
    answers: { [decision.question]: { choice, probabilities: Object.fromEntries([[choice, p],
      ...others.map((k, i) => [k, i === 0 ? rest : 0])]), confidence: p } },
    usage: { input_tokens: 300, output_tokens: 2, cost: 0.00001 },
  };
};

test("the setting is off by default, and off the check is today's byte for byte and never asks", async () => {
  assert.equal(defaults.triageDecisions, false);
  for (const c of cases) {
    const today = await run(c);
    let asked = 0;
    const decide = async () => {
      asked += 1;
      return answer("skip", 0.99);
    };
    for (const config of [undefined, {}, { triageDecisions: false }]) {
      const off = await run(c, { config, decide });
      assert.equal(off.text, today.text, c.name);
      assert.equal(off.wake, today.wake, c.name);
      assert.equal(JSON.stringify(off.state), JSON.stringify(today.state), c.name);
      assert.deepEqual(off.calls, today.calls, `${c.name}: no read of its own`);
    }
    assert.equal(asked, 0, `${c.name}: the decision model is never asked`);
  }
});

test("a conversation the model calls skip at 0.6 or more is set aside; it is never told the Bot", async () => {
  const c = caseOf(3);
  const today = await run(c);
  const on = { triageDecisions: true };
  const aside = await run(c, { config: on, decide: async () => answer("skip", 0.6) });
  assert.equal(aside.wake, false, aside.text);
  assert.equal(aside.text, JSON.stringify({ wakeAgent: false }));
  assert.deepEqual(aside.state.sources, today.state.sources, "its messages are read through, as today's run reads them");
  assert.equal(aside.state.carry, undefined, "nor carried");
  assert.equal(aside.state.woke, c.since, "a check that wakes no one keeps when it last woke the Bot");
});

test("below 0.6, another choice, an error, a bad answer or no answer in 4 s, the check is today's", async () => {
  assert.equal(decision.timeoutMs, 4_000, "OpenMausBot INBOX_TRIAGE_TIMEOUT_MS");
  assert.equal(decision.minProbability, 0.6, "OpenMausBot ROOM_ROUTING_MIN_PROBABILITY");
  const on = { triageDecisions: true };
  for (const n of [1, 3, 13]) {
    const c = caseOf(n);
    const today = await run(c);
    const fails = {
      "skip below 0.6": async () => answer("skip", 0.59, 0.41),
      "reply": async () => answer("reply", 0.97),
      "important": async () => answer("important", 0.8),
      "done": async () => answer("done", 0.9),
      "an upstream refusal": async () => {
        throw new Error("the decision model answered 429");
      },
      "a choice not offered": async () => ({ ...answer("skip", 0.9), answers: { [decision.question]:
        { choice: "spam", probabilities: { spam: 0.9, reply: 0.1 } } } }),
      "probabilities that are no distribution": async () => answer("skip", 0.9, 0.9),
      "another question's answer": async () => ({ model: "x",
        answers: { other: answer("skip", 0.9).answers[decision.question] } }),
      "no answer at all": async () => null,
      "no answer in time": (_body, { signal }) => new Promise((resolve) => {
        signal.addEventListener("abort", () => resolve(answer("skip", 0.99)));
      }),
    };
    for (const [why, decide] of Object.entries(fails)) {
      const got = await run(c, { config: on, decide, decisionTimeoutMs: 20 });
      assert.equal(got.text, today.text, `${c.name}: ${why}`);
      assert.equal(JSON.stringify(got.state), JSON.stringify(today.state), `${c.name}: ${why}`);
    }
  }
});

test("on, with no way to reach the decision model, the check says so and is otherwise today's", async () => {
  const c = caseOf(3);
  const today = await run(c);
  const got = await run(c, { config: { triageDecisions: true } });
  assert.equal(JSON.stringify(got.state), JSON.stringify(today.state));
  const lines = got.text.split("\n");
  assert.deepEqual(lines.filter((l) => !today.text.split("\n").includes(l)),
    ["the decision model was not asked: this check has no way to reach it"]);
});

test("one choice question per conversation, the reference's wording, with the latest messages", async () => {
  const bodies = [];
  await run(caseOf(1), { config: { triageDecisions: true }, decide: async (body) => {
    bodies.push(body);
    return answer("reply", 0.9);
  } });
  assert.equal(bodies.length, 1);
  const [body] = bodies;
  assert.deepEqual(Object.keys(body).sort(), ["questions", "state"], "no model: the gateway's own order (decision 8a)");
  assert.deepEqual(Object.keys(body.questions), [decision.question]);
  assert.deepEqual(body.questions[decision.question], {
    type: "choice", instructions: triageInstructions, criteria: triageOptions,
  });
  assert.deepEqual(Object.keys(triageOptions), ["reply", "important", "done", "skip"]);
  // The ask before the window is there: "dạ oki chị" alone says nothing of what he took (issue #1182).
  assert.match(JSON.stringify(body.state.messages), /Metabase/);
  assert.deepEqual(body.state.messages.at(-1), { from: "owner", text: "dạ oki chị" });
  if (process.env.THU_KY_UPDATE === "1") writeFileSync(requestFile, `${JSON.stringify(body, null, 2)}\n`);
  assert.deepEqual(body, JSON.parse(readFileSync(requestFile, "utf8")),
    "triage-decision-request.json, which the gateway's test sends (THU_KY_UPDATE=1 writes it)");
});

test("a Lark thread is asked with its replies, the owner's tag marked", async () => {
  const bodies = [];
  await run(caseOf(13), { config: { triageDecisions: true }, decide: async (body) => {
    bodies.push(body);
    return answer("reply", 0.9);
  } });
  assert.ok(bodies.length >= 1);
  const thread = bodies.find((b) => JSON.stringify(b.state.messages).includes("review"));
  assert.ok(thread, JSON.stringify(bodies));
  assert.deepEqual(thread.state.messages.at(-1), {
    from: "ou_vinh", text: "@_user_1 anh review giúp em PR này trước 5h chiều với ạ", tags_owner: true,
  });
  assert.equal(thread.state.conversation.source, "lark");
});

test("a mail thread is asked with its mails' senders and snippets, the owner's sent ones his", async () => {
  const headers = (from, subject) => [{ name: "From", value: from }, { name: "Subject", value: subject }];
  const mails = [
    { id: "m1", threadId: "t1", labelIds: ["INBOX"], internalDate: "1795740000000", snippet: "Can you send the quote?",
      payload: { headers: headers("Lan <lan@example.com>", "Quote") } },
    { id: "m2", threadId: "t1", labelIds: ["SENT"], internalDate: "1795740600000", snippet: "Tomorrow morning.",
      payload: { headers: headers("me@example.com", "Re: Quote") } },
  ];
  const call = async (name, args) => {
    if (name !== "account_read") return {};
    const path = args.path.split("?")[0];
    if (path === "/gmail/v1/users/me/messages") return { status: 200, records: { messages: mails.map(({ id }) => ({ id })) } };
    if (path.startsWith("/gmail/v1/users/me/messages/")) {
      return { status: 200, records: mails.find((m) => m.id === path.split("/").pop()) };
    }
    if (path === "/gmail/v1/users/me/threads/t1") return { status: 200, records: { id: "t1", messages: mails } };
    return { status: 404, records: {} };
  };
  const tools = [{ name: "account_read", description: "Read a connected account. Use the account name (google:me)." }];
  const bodies = [];
  const got = await check({ tools, call, state: { sources: { "google:me": "2026-11-25T00:00:00Z" } },
    now: new Date(1795741000000), config: { triageDecisions: true }, decide: async (body) => {
      bodies.push(body);
      return answer("skip", 0.9);
    } });
  assert.equal(bodies.length, 1);
  assert.deepEqual(bodies[0].state, {
    conversation: { source: "mail", name: "Quote", direct: false },
    messages: [{ from: "Lan <lan@example.com>", text: "Can you send the quote?" }, { from: "owner", text: "Tomorrow morning." }],
  });
  assert.equal(got.wake, false, "set aside");
});

test("a message's text is clipped and the latest are kept within the budget", () => {
  const long = "x".repeat(decision.line * 2);
  const body = triageRequest({
    conversation: { source: "zalo", name: "n".repeat(200), direct: false },
    messages: Array.from({ length: 40 }, (_, i) => ({ from: `p${i}`, text: `${i} ${long}` })),
  });
  const { messages, conversation } = body.state;
  assert.ok(conversation.name.length <= decision.name);
  assert.ok(messages.every((m) => m.text.length <= decision.line));
  assert.ok(messages.reduce((n, m) => n + m.text.length + m.from.length, 0) <= decision.budget);
  assert.match(messages.at(-1).text, /^39 /, "the newest is kept");
});

test("only conversations new this run are asked, at most a batch of 20, never a carried one or a meeting", async () => {
  const chats = Array.from({ length: 25 }, (_, i) => ({ service: "zalo", id: `g_${i}`, name: `G${i}`, kind: "group" }));
  const c = {
    name: "many", since: "2026-11-25T00:00:00Z", chats,
    messages: chats.map((x, i) => ({ Chat: x.id, ID: `m${i}`, At: `2026-11-25T01:${String(i).padStart(2, "0")}:00Z`,
      SenderName: "A", Text: `hello ${i}` })),
    meetings: [{ id: "mtg_1", title: "Weekly", notes_ready_at: "2026-11-25T01:30:00Z", items: [] }],
    expect: {},
  };
  let asked = 0;
  let most = 0;
  let now = 0;
  await run(c, { config: { triageDecisions: true }, decide: async () => {
    asked += 1;
    now += 1;
    most = Math.max(most, now);
    await new Promise((resolve) => setTimeout(resolve, 5));
    now -= 1;
    return answer("reply", 0.9);
  } });
  assert.equal(asked, decision.batch);
  assert.equal(most, decision.atOnce);

  const carried = { ...c, chats: chats.slice(0, 1), messages: c.messages.slice(0, 1), meetings: [] };
  const fake = fakeWorld(worldOf(carried));
  const all = Object.fromEntries(sources(served.tools).map((s) => [keyOf(s), carried.since]));
  const where = `zalo:main chat "G0" (id g_0)`;
  let again = 0;
  const got = await check({ tools: served.tools, call: async (name, args) => fake.call(name, args),
    state: { sources: all, carry: [{ where, account: "zalo:main", chat: "g_0", name: "G0", count: 1, mine: 0,
      from: ["A"], latest: "2026-11-25T00:30:00Z", rank: 1 }] },
    config: { triageDecisions: true }, now: new Date(fake.latest + 60_000), decide: async () => {
      again += 1;
      return answer("skip", 0.99);
    } });
  assert.equal(again, 0, "a carried conversation was never read whole by the check: it goes to the Bot");
  assert.match(got.text, /G0/);
});

test("the replay's labels follow each case's expectations", () => {
  assert.equal(labelOf(caseOf(1)), "act", "an item added");
  assert.equal(labelOf(caseOf(2)), "none", "nothing to do");
  assert.equal(labelOf(caseOf(4)), "act", "an item closed");
  assert.equal(labelOf(caseOf(5)), "act", "an item changed");
  assert.equal(labelOf(caseOf(7)), "none", "an item left as it was");
  assert.equal(labelOf(caseOf(17)), "act", "a comment");
  assert.equal(labelOf(caseOf(25)), "none", "an item that ends as it began");
  assert.equal(labelOf(caseOf(30)), "either", "an item or none");
  assert.equal(labelOf(caseOf(36)), "act", "a fact the notes must keep");
});

// fakeUpstream speaks the gateway's POST /v1/systemone for the replay, as the gateway passes the decision model's
// answer through (issue #1216 decision 1): a key is required, and the body must be the triage's one choice question.
// It answers what script says for the case being replayed.
function fakeUpstream(script) {
  const seen = [];
  const server = createServer((req, res) => {
    let raw = "";
    req.on("data", (d) => {
      raw += d;
    });
    req.on("end", async () => {
      const body = JSON.parse(raw);
      seen.push({ path: req.url, auth: req.headers.authorization, body });
      const reply = (status, value) => {
        res.writeHead(status, { "content-type": "application/json" });
        res.end(JSON.stringify(value));
      };
      if (req.url !== "/v1/systemone" || req.headers.authorization !== "Bearer hyp_gateway_v1_fake") {
        return reply(401, { error: { message: "unknown or revoked gateway key" } });
      }
      if (body.questions?.[decision.question]?.type !== "choice" || !body.state) {
        return reply(400, { error: { message: "not the triage question" } });
      }
      const said = script(body);
      if (said.delay) await new Promise((resolve) => setTimeout(resolve, said.delay));
      if (said.status) return reply(said.status, { error: { message: "limited" } });
      return reply(200, answer(said.choice, said.p));
    });
  });
  return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve({ server, seen,
    url: `http://127.0.0.1:${server.address().port}` })));
}

test("the replay of the cases through a fake upstream gives agreement, disagreements and cost per case", async () => {
  // What the fake answers, by the case being replayed: its label's choice, sure, but for a few cases that show each
  // way it can end. Case 3 (nothing to do) is set aside; case 1 (an ask) is set aside wrongly; case 2 is skip but
  // unsure; case 7 is refused; case 25 comes too late.
  let current;
  const odd = {
    1: { choice: "skip", p: 0.8 },
    2: { choice: "skip", p: 0.55 },
    7: { status: 429 },
    25: { choice: "skip", p: 0.99, delay: 300 },
  };
  const up = await fakeUpstream(() => {
    const n = Number(current.name.split(".")[0]);
    if (odd[n]) return odd[n];
    const label = labelOf(current);
    return label === "act" ? { choice: "reply", p: 0.9 } : label === "none" ? { choice: "skip", p: 0.9 }
      : { choice: "important", p: 0.7 };
  });
  try {
    const decide = gatewayDecide({ url: up.url, key: "hyp_gateway_v1_fake" });
    const result = await replay(cases, { decide, timeoutMs: 150, before: (c) => {
      current = c;
    } });
    const row = (n) => result.rows.find((r) => r.name.startsWith(`${n}. `));
    assert.equal(result.rows.length, cases.length);
    assert.equal(row(1).outcome, "missed", "an ask set aside");
    assert.equal(row(2).outcome, "same", "unsure: today's");
    assert.equal(row(3).outcome, "saved", "nothing to do, set aside");
    assert.equal(row(7).outcome, "same", "refused: today's");
    assert.match(row(7).answers[0].error, /429/);
    assert.equal(row(25).outcome, "same", "too late: today's");
    assert.match(row(25).answers[0].error, /time/);
    assert.equal(row(4).outcome, "same", "an act case kept");
    assert.equal(row(3).cost, 0.00001);
    assert.equal(row(3).inputTokens, 300);
    const s = result.summary;
    assert.equal(s.cases, cases.length);
    assert.equal(s.missed, 1);
    assert.equal(s.failures, 2);
    assert.equal(s.same + s.saved + s.missed + s.unscored, cases.length);
    assert.ok(s.saved >= 1);
    assert.ok(Math.abs(s.cost - s.asked * 0.00001 + 2 * 0.00001) < 1e-9, "cost of every answer, none for a failure");
    assert.ok(up.seen.every((x) => x.path === "/v1/systemone" && !("model" in x.body)), "the gateway's own order");
    const text = report(result);
    assert.match(text, /^triage decisions, replay of \d+ cases: \d+ agree with today's triage, \d+ set aside rightly, 1 set aside wrongly, \d+ unscored/);
    assert.match(text, /\nMISSED 1\. .* skip@0\.8/);
    assert.match(text, /\nFAILED 7\. .*429/);
  } finally {
    up.server.close();
  }
});
