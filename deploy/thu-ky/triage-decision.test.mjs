// The triage's decision seam and its replay, without a model (issue #1216, decisions 8 and 9): the check
// (new-messages.mjs) may ask the decision model one choice question per conversation, behind a setting that is off,
// and the replay of issue #1206's cases runs today's triage and the decision's, each scored as triage.eval.mjs scores
// a run, with triage-fake-claude.mjs in place of the model. The gateway's Go test
// (internal/controlplane/modelgateway/systemone_triage_test.go) runs the whole replay through the real
// POST /v1/systemone; triage-decision.eval.mjs runs it against the real models, only when asked.
import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { check, decision, defaults, keyOf, sources, triageInstructions, triageOptions, triageRequest }
  from "./new-messages.mjs";
import { labelOf, replay, report } from "./triage-decision-replay.mjs";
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

// fakeClaude is the stand-in of Claude Code the replay runs today's triage with in CI: it adds one proposed item for
// each conversation the check names (triage-fake-claude.mjs), so a case that expects nothing fails with it, and a
// case that expects one item with no other condition passes.
const fakeClaude = join(here, "triage-fake-claude.mjs");

// scripted is a decide that answers each case's conversations as script says for the case being replayed, by its
// number, else "reply" at 0.9; current is set by the replay's before.
function scripted(script) {
  let current;
  const decide = async (_body, { signal }) => {
    const said = script[Number(current.name.split(".")[0])] ?? { choice: "reply", p: 0.9 };
    if (said.delay) await new Promise((resolve) => setTimeout(resolve, said.delay));
    if (said.error) throw new Error(said.error);
    if (signal.aborted) throw new Error("aborted");
    return answer(said.choice, said.p);
  };
  return { decide, before: (c) => {
    current = c;
  } };
}

test("the replay runs today's triage and the decision's through the triage's own run, and scores both", async () => {
  const picked = [3, 4, 7, 23].map(caseOf);
  const { decide, before } = scripted({
    3: { choice: "skip", p: 0.9 },
    7: { error: "the gateway answered 429" },
    23: { choice: "skip", p: 0.8 },
  });
  const result = await replay(picked, { decide, before, claude: fakeClaude });
  const row = (n) => result.rows.find((r) => r.name.startsWith(`${n}. `));

  // Case 3 expects nothing: today's run adds an item and fails; set aside, the Bot is not woken and nothing is added.
  assert.equal(row(3).today.run, "ran");
  assert.equal(row(3).today.passed, false, row(3).today.failures.join("\n"));
  assert.equal(row(3).decided.run, "not woken");
  assert.equal(row(3).decided.passed, true, row(3).decided.failures.join("\n"));
  assert.equal(row(3).outcome, "better");
  // Case 23 expects one item: today's run passes; set aside wrongly, nothing is added and it fails.
  assert.equal(row(23).today.passed, true, row(23).today.failures.join("\n"));
  assert.equal(row(23).decided.passed, false);
  assert.equal(row(23).outcome, "worse");
  assert.deepEqual(row(23).aside.length, 1);
  // Case 4 is kept: the decision's check is today's, so today's run is its run.
  assert.equal(row(4).decided.run, "same as today's");
  assert.equal(row(4).outcome, "agree");
  // Case 7's question failed: today's check, today's run.
  assert.equal(row(7).outcome, "agree");
  assert.match(row(7).answers[0].error, /429/);

  const s = result.summary;
  assert.equal(s.triageRuns, 4, "today's run of each case; the decision's check was today's or woke no one");
  assert.equal(s.agree + s.better + s.worse + s.unscored, picked.length);
  assert.equal(s.failures, 1);
  assert.ok(row(3).decisionCost > 0 && row(3).triageCost === 0, "cost per case: the decision's and the triage's");
  const text = report(result);
  assert.match(text, /^triage decisions, replay of 4 cases against today's triage: 2 agree, 1 better, 1 worse, 0 unscored/);
  assert.match(text, /\nWORSE 23\. .*today passes, with the decision fails/);
  assert.match(text, /\nFAILED 7\. .*429/);
});

test("an answer after 4 s is scored as the check takes it: the conversation is kept, whatever the wait", async () => {
  const { decide, before } = scripted({ 3: { choice: "skip", p: 0.9, delay: 120 } });
  const { rows: [row], summary } = await replay([caseOf(3)], { decide, before, claude: fakeClaude, deadlineMs: 60,
    waitMs: 1_000 });
  assert.equal(row.answers[0].choice, "skip", "measured within the wait");
  assert.equal(row.answers[0].late, true);
  assert.equal(row.aside.length, 0, "the check at its deadline keeps it");
  assert.equal(row.outcome, "agree");
  assert.equal(summary.late, 1);
  assert.equal(summary.failures, 0, "late is not a failure of the request");
});

test("a conversation set aside from those waiting for the next check counts", async () => {
  const chats = Array.from({ length: 16 }, (_, i) => ({ service: "zalo", id: `g_${i}`, name: `G${i}`, kind: "group" }));
  const c = {
    name: "40. sixteen groups", since: "2026-11-25T00:00:00Z", chats,
    messages: chats.map((x, i) => ({ Chat: x.id, ID: `m${i}`, At: `2026-11-25T01:${String(i).padStart(2, "0")}:00Z`,
      SenderName: "A", Text: `hello ${i}` })),
    expect: { adds: [0, 20] },
  };
  let asked = 0;
  const decide = async () => {
    asked += 1;
    return asked === 16 ? answer("skip", 0.9) : answer("reply", 0.9);
  };
  const { rows: [row] } = await replay([c], { decide: async (b, o) => decide(b, o), claude: fakeClaude });
  assert.equal(row.today.conversations, 16, "15 told and 1 waiting");
  assert.equal(row.aside.length, 1, "the one waiting was set aside");
});

test("a case that allows an item or none is never scored, in either branch", async () => {
  const { decide, before } = scripted({});
  const { rows, summary } = await replay([30, 37, 39].map(caseOf), { decide, before, claude: fakeClaude });
  assert.deepEqual(rows.map((r) => r.outcome), ["unscored", "unscored", "unscored"]);
  assert.equal(summary.agree, 0);
  assert.equal(summary.unscored, 3);
});

test("a sticker or other media keeps its mark in the question", async () => {
  const bodies = [];
  await run(caseOf(8), { config: { triageDecisions: true }, decide: async (body) => {
    bodies.push(body);
    return answer("reply", 0.9);
  } });
  assert.deepEqual(bodies[0].state.messages.at(-1), { from: "owner", text: "[sticker]" });
});

test("a mail thread longer than the window gives its latest 50 mails", async () => {
  const mails = Array.from({ length: 51 }, (_, i) => ({ id: `m${i}`, threadId: "t1", labelIds: ["INBOX"],
    internalDate: String(1795740000000 + i * 1000), snippet: `mail ${i}`,
    payload: { headers: [{ name: "From", value: "Lan <lan@example.com>" }, { name: "Subject", value: "Q" }] } }));
  const call = async (name, args) => {
    const path = args.path.split("?")[0];
    if (path === "/gmail/v1/users/me/messages") return { status: 200, records: { messages: [{ id: "m50" }] } };
    if (path.startsWith("/gmail/v1/users/me/messages/")) return { status: 200, records: mails[50] };
    return { status: 200, records: { id: "t1", messages: mails } };
  };
  const tools = [{ name: "account_read", description: "Read a connected account. Use the account name (google:me)." }];
  const bodies = [];
  await check({ tools, call, state: { sources: { "google:me": "2026-11-25T00:00:00Z" } }, now: new Date(1795741000000),
    config: { triageDecisions: true }, decide: async (body) => {
      bodies.push(body);
      return answer("reply", 0.9);
    } });
  const { messages } = bodies[0].state;
  assert.equal(messages.length, decision.read);
  assert.equal(messages[0].text, "mail 1");
  assert.equal(messages.at(-1).text, "mail 50");
});
