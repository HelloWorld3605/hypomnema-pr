// Issue #1410: the check reads the owner's Telegram as it reads his WhatsApp, through telegram_messages, with the
// same marks, gaps and caps and his own messages counted apart; only the chats he switched on, by inbox_chats
// (issue #1532: a Telegram chat he never set is skipped, whatever its kind). Every person, chat and message here is
// made up.
import assert from "node:assert/strict";
import { test } from "node:test";

import { check as checkBatch, sources } from "./new-messages.mjs";

// Every conversation is printed: these tests are about reading Telegram, not the batch of a run (issue #1101).
const check = (args) => checkBatch({ ...args, config: { perRun: Infinity, ...args.config } });

const at = (seconds) => new Date(Date.parse("2026-11-29T01:00:00Z") + seconds * 1000).toISOString();
const mark = at(0);
const now = new Date(at(600));

// The owner's made-up Telegram account main: a person, a group, a forum, a shop's bot and a news channel, with the
// kinds messaging/telegram gives them (kinds.go: dm, group, bot, broadcast). The group's name looks like a newsletter
// and the person's like an official account: a Telegram chat is never sorted by its name.
const kept = [
  { ID: "user:5550001", Kind: "dm", Name: "Mira OA Okafor" },
  { ID: "chat:6660001", Kind: "group", Name: "Venue Newsletter crew" },
  { ID: "channel:7770001", Kind: "group", Name: "Festival forum" },
  { ID: "user:5550099", Kind: "bot", Name: "Shop Deals Bot" },
  { ID: "channel:7770002", Kind: "broadcast", Name: "City News" },
];

const tool = (labels) => [
  { name: "telegram_chats", inputSchema: { properties: { account: { enum: labels } } } },
  { name: "telegram_messages" }, { name: "inbox_chats" },
];

// on is the owner's choice to read each of those chats of an account.
const on = (account, ...ids) => ids.map((chat) => ({ account, chat, reads: true, set_at: mark }));

// switchedOn are the chats the owner switched on in these tests unless one says otherwise: the person, the group
// and the forum of main, and the person of work.
const switchedOn = [
  ...on("telegram:main", "user:5550001", "chat:6660001", "channel:7770001"),
  ...on("telegram:work", "user:5550001"),
];

// answerDefaults are inbox_chats' defaults as the control plane gives them since issue #1532: Zalo's, WhatsApp's and
// Lark's by kind, and Telegram's none; the fields before it stay for the check installed before it.
const answerDefaults = {
  direct: true, group: true, bot: false, bot_patterns: ["^Zalo ", "\\bOA\\b", "newsletter"],
  sources: {
    zalo: { direct: true, group: true, bot: false },
    whatsapp: { direct: true, group: true, bot: false },
    lark: { direct: true, group: true, bot: false },
    telegram: { direct: false, group: false, bot: false },
  },
};

// telegramWorld keeps messages as messaging/telegram/store.go does (in seconds, the latest first, a page by limit and
// offset before a time), per account; down names an account whose session is not open, whose reads fail; defaults
// are inbox_chats' defaults.
function telegramWorld({
  messages = {}, chats = { main: kept }, choices = switchedOn, defaults = answerDefaults, down = [],
} = {}) {
  const calls = [];
  const call = async (name, args) => {
    calls.push({ name, args });
    const label = args.account ?? "main";
    if (name === "inbox_chats") return { defaults, chats: choices };
    if (down.includes(label)) throw new Error(`telegram:${label} is not connected`);
    if (name === "telegram_chats") return { account: label, chats: chats[label] ?? [] };
    if (name !== "telegram_messages" || args.chat) throw new Error(`no tool ${name}`);
    const list = (messages[label] ?? [])
      .map((m, i) => ({ ...m, i }))
      .filter((m) => !args.before || Math.floor(Date.parse(m.At) / 1000) < Math.floor(Date.parse(args.before) / 1000))
      .sort((a, b) => Date.parse(b.At) - Date.parse(a.At) || b.i - a.i);
    const offset = args.offset ?? 0;
    return { account: label, messages: list.slice(offset, offset + (args.limit ?? 50)) };
  };
  return { call, calls };
}

const said = (chat, id, seconds, more = {}) => ({
  Chat: chat, ChatName: kept.find((c) => c.ID === chat)?.Name ?? "", ID: String(id), At: at(seconds),
  Sender: "user:5550001", SenderName: "Mira", Text: "Can you send me the venue list?", ...more,
});

const linesOf = (text) => text.split("\n").filter((l) => l.startsWith("- "));

test("each Telegram account the run's tools name is a source, as WhatsApp's are", () => {
  assert.deepEqual(sources(tool(["main", "work"])), [
    { kind: "messaging", service: "telegram", label: "main" },
    { kind: "messaging", service: "telegram", label: "work" },
  ]);
});

test("a direct ask in Telegram wakes the Bot at the direct rank, the chat named by its id", async () => {
  const w = telegramWorld({ messages: { main: [said("user:5550001", 42, 60)] } });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

  assert.equal(got.wake, true, got.text);
  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Mira OA Okafor" (id user:5550001): 1 new from Mira, latest ${at(60)}`,
  ], "a person's chat is read whatever its name says");
  assert.equal(got.state.sources["telegram:main"].mark, now.toISOString());
});

// Issue #1532: a Telegram chat the owner never set is skipped before any model, whatever its kind: a person, a
// group, a bot, a channel and a chat the account's list lacks; a group he switched on is read though its name looks
// like a newsletter's.
test("a Telegram chat he never set is never printed, whatever its kind, listed or not", async () => {
  const w = telegramWorld({
    messages: {
      main: [
        said("user:5550001", 1, 50),
        said("chat:6660001", 2, 55, { SenderName: "Tomas", Sender: "user:5550002" }),
        said("user:5550099", 7, 60, { Sender: "user:5550099", SenderName: "Shop Deals Bot", Text: "50% off today" }),
        said("channel:7770002", 8, 70, { Sender: "channel:7770002", SenderName: "City News", Text: "Rain tomorrow" }),
        said("user:5550777", 9, 80, { ChatName: "Unlisted Person", SenderName: "Unlisted", Sender: "user:5550777" }),
        said("chat:6660999", 10, 90, { ChatName: "Unlisted Group", SenderName: "Ana", Sender: "user:5550003" }),
      ],
    },
    choices: on("telegram:main", "chat:6660001"),
  });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Venue Newsletter crew" (id chat:6660001): 1 new from Tomas, latest ${at(55)}`,
  ]);
  assert.doesNotMatch(got.text, /Mira|50% off|Shop Deals|City News|Unlisted/u, "never reaches the model");
});

test("with no Telegram default in the choices' answer, a chat he never set is skipped", async () => {
  const { sources: _, ...before } = answerDefaults;
  for (const defaults of [before, { ...answerDefaults, sources: { zalo: answerDefaults.sources.zalo } }, {}]) {
    const w = telegramWorld({ messages: { main: [said("user:5550001", 42, 60)] }, choices: [], defaults });
    const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

    assert.equal(got.wake, false, got.text);
    assert.equal(got.state.sources["telegram:main"].mark, now.toISOString(), "read through, nothing to tell");
  }
});

test("a choice is never applied to another Telegram account or chat id", async () => {
  const w = telegramWorld({
    messages: { main: [said("user:5550001", 42, 60), said("user:5550002", 43, 70, { SenderName: "Tomas" })] },
    choices: [...on("telegram:work", "user:5550001"), ...on("telegram:main", "user:55500020", "user:555000")],
  });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

  assert.equal(got.wake, false, got.text);
});

// Issue #1532: what an earlier run carried gets this run's choices too. A Telegram chat carried without a saved
// choice is dropped, whatever the earlier run said of its kind (bot); one he switched on is printed, one he switched
// off is dropped.
test("a carried Telegram chat he never set is dropped, one he switched on is printed", async () => {
  const carry = [
    { where: 'telegram:main chat "Mira OA Okafor" (id user:5550001)', account: "telegram:main", chat: "user:5550001",
      name: "Mira OA Okafor", bot: false, count: 1, from: ["Mira"], latest: at(-60), rank: 0 },
    { where: 'telegram:main chat "Venue Newsletter crew" (id chat:6660001)', count: 1, from: ["Tomas"],
      latest: at(-50), rank: 1 },
    { where: 'telegram:main chat "Unlisted Person" (id user:5550777)', account: "telegram:main", chat: "user:5550777",
      name: "Unlisted Person", bot: false, count: 2, from: ["Unlisted"], latest: at(-40), rank: 0 },
    { where: 'telegram:main chat "Festival forum" (id channel:7770001)', count: 1, from: ["Ana"], latest: at(-30),
      rank: 1 },
  ];
  const w = telegramWorld({
    choices: [...on("telegram:main", "user:5550001"), { account: "telegram:main", chat: "channel:7770001", reads: false }],
  });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark }, carry },
    now });

  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Mira OA Okafor" (id user:5550001): 1 new from Mira, latest ${at(-60)}`,
  ]);
  assert.equal(got.state.carry, undefined, "the others are dropped from the queue");
});

test("a chat the owner switched off is skipped before any model, a bot he switched on is read", async () => {
  const w = telegramWorld({
    messages: {
      main: [
        said("user:5550001", 42, 60),
        said("user:5550099", 7, 70, { Sender: "user:5550099", SenderName: "Shop Deals Bot" }),
      ],
    },
    choices: [
      { account: "telegram:main", chat: "user:5550001", reads: false },
      { account: "telegram:main", chat: "user:5550099", reads: true },
    ],
  });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Shop Deals Bot" (id user:5550099): 1 new from Shop Deals Bot, latest ${at(70)}`,
  ]);
});

test("a forum is one chat, whatever topic each message is in", async () => {
  const w = telegramWorld({
    messages: {
      main: [
        said("channel:7770001", 100, 60, { SenderName: "Tomas", Sender: "user:5550002", Text: "Tickets topic" }),
        said("channel:7770001", 101, 70, { SenderName: "Ana", Sender: "user:5550003", Text: "Food topic" }),
      ],
    },
  });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Festival forum" (id channel:7770001): 2 new from Ana, Tomas, latest ${at(70)}`,
  ]);
});

test("his own Telegram answer wakes the Bot, counted apart, and his taken-back message is not", async () => {
  const w = telegramWorld({
    messages: {
      main: [
        said("user:5550001", 43, 60, { FromMe: true, Sender: "user:5550009", SenderName: "", Text: "Sent it" }),
        said("user:5550001", 44, 70, { FromMe: true, Revoked: true, Text: "oops" }),
      ],
    },
  });
  const got = await check({ tools: tool(["main"]), call: w.call, state: { sources: { "telegram:main": mark } }, now });

  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Mira OA Okafor" (id user:5550001): 1 of his own, latest ${at(60)}`,
  ]);
});

test("two Telegram accounts are read apart, each with its own mark", async () => {
  const w = telegramWorld({
    messages: { main: [said("user:5550001", 42, 60)], work: [said("user:5550001", 42, 90, { SenderName: "Lee", ChatName: "Lee Park" })] },
    chats: { main: kept, work: [{ ID: "user:5550001", Kind: "dm", Name: "Lee Park" }] },
  });
  const got = await check({
    tools: tool(["main", "work"]), call: w.call, now,
    state: { sources: { "telegram:main": mark, "telegram:work": mark } },
  });

  assert.deepEqual(linesOf(got.text), [
    `- telegram:main chat "Mira OA Okafor" (id user:5550001): 1 new from Mira, latest ${at(60)}`,
    `- telegram:work chat "Lee Park" (id user:5550001): 1 new from Lee, latest ${at(90)}`,
  ], "the same chat id of two accounts is two chats");
  assert.equal(got.state.sources["telegram:work"].mark, now.toISOString());
});

test("a Telegram session not open is named and keeps its mark; the other account is read", async () => {
  const w = telegramWorld({ messages: { main: [said("user:5550001", 42, 60)] }, down: ["work"] });
  const got = await check({
    tools: tool(["main", "work"]), call: w.call, now,
    state: { sources: { "telegram:main": mark, "telegram:work": mark } },
  });

  assert.equal(linesOf(got.text).length, 1, got.text);
  assert.match(got.text, /could not read telegram:work: telegram:work is not connected/u);
  assert.deepEqual(got.state.sources["telegram:work"], { mark }, "nothing it held is missed");
});

test("past its cap Telegram keeps where it stopped and reads on next run", async () => {
  const messages = Array.from({ length: 30 }, (_, i) => said("chat:6660001", i + 1, 10 + i, { SenderName: `P${i}` }));
  const w = telegramWorld({ messages: { main: messages } });
  const config = { scanMessages: 20 };
  const first = await check({ tools: tool(["main"]), call: w.call, config, now,
    state: { sources: { "telegram:main": mark } } });

  assert.match(first.text, /: 20 new from/u);
  assert.match(first.text, /more than 20 new messages; the rest are read next time/u);
  assert.equal(first.state.sources["telegram:main"].gaps.length, 1);

  const second = await check({ tools: tool(["main"]), call: w.call, config, state: first.state,
    now: new Date(at(660)) });
  assert.match(second.text, /: 10 new from/u, second.text);
  assert.deepEqual(second.state.sources["telegram:main"].gaps, []);
});

test("linking Telegram turns no older message into a conversation: a first read looks back an hour", async () => {
  const w = telegramWorld({
    messages: { main: [said("user:5550001", 41, -7200, { Text: "Old ask" }), said("chat:6660001", 42, 300)] },
  });
  const got = await check({ tools: tool(["main"]), call: w.call, now });

  assert.equal(linesOf(got.text).length, 1, got.text);
  assert.match(got.text, /Venue Newsletter crew/u);
  assert.doesNotMatch(got.text, /Mira OA/u);
});
