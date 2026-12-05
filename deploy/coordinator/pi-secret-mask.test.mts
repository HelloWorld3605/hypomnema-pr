import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { once } from "node:events";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test, type TestContext } from "node:test";

import { SessionManager } from "@earendil-works/pi-coding-agent";

import secretMask, { redactSessionText } from "./pi-secret-mask.mts";

// Made-up values only: none is a real credential.
const KEY = "sk-fake-pi-0123456789";
/** pi stands for pi's extension API: it keeps the handlers and calls them as pi does. */
function fakePi() {
  const handlers = new Map<string, (event: any) => any>();
  return {
    on: (name: string, fn: (event: any) => any) => handlers.set(name, fn),
    emit: async (name: string, event: any) => handlers.get(name)?.(event),
  };
}

// Scenario (review round 1 of PR #1789): the Bot reads a key; pi's session file, written by pi's own SessionManager
// from the message message_end gave back, never holds it, and opened again it still does not. The request to the
// model has the key back, and so does a command the model wrote with it.
test("the session file never holds a value the Bot read, and the model and its commands still get it", async (t: TestContext) => {
  const dir = mkdtempSync(join(tmpdir(), "pi-secret-mask-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));

  const pi = fakePi();
  secretMask(pi as any, async (strings) => strings.map((s) => s.replaceAll(KEY, "***")));
  const session = SessionManager.create(dir, join(dir, "sessions"));

  await pi.emit("session_start", {});
  const user = { role: "user", content: [{ type: "text", text: "read the key" }], timestamp: 1 };
  session.appendMessage((await pi.emit("message_end", { message: user }))?.message ?? user);

  await pi.emit("tool_execution_end", {});
  const result = {
    role: "toolResult", toolCallId: "c1", toolName: "codemode", isError: false, timestamp: 2,
    content: [{ type: "text", text: KEY }],
  };
  const kept = (await pi.emit("message_end", { message: result }))?.message;
  assert.ok(kept, "the tool's result is replaced");
  session.appendMessage(kept);

  const reply = {
    role: "assistant", stopReason: "toolUse", timestamp: 3, api: "x", provider: "x", model: "x", usage: {},
    content: [{ type: "toolCall", id: "c2", name: "bash", arguments: { command: `curl -H 'Authorization: ${KEY}'` } }],
  };
  session.appendMessage((await pi.emit("message_end", { message: reply }))?.message);

  const files = readdirSync(join(dir, "sessions"));
  assert.equal(files.length, 1);
  const file = readFileSync(join(dir, "sessions", files[0]), "utf8");
  assert.ok(!file.includes(KEY), "the session file holds no value");
  assert.ok(file.includes("***"));
  const reopened = SessionManager.open(join(dir, "sessions", files[0]));
  assert.ok(!JSON.stringify(reopened.getEntries()).includes(KEY), "opened again, it holds none");

  const request = await pi.emit("context", { messages: [kept] });
  assert.equal(request.messages[0].content[0].text, KEY, "the model reads the key");

  const input = { command: "curl -H 'Authorization: ***'" };
  await pi.emit("tool_call", { toolCallId: "c2", input });
  assert.equal(input.command, `curl -H 'Authorization: ${KEY}'`, "the command runs with the key");

  await pi.emit("agent_settled", {});
  assert.equal(await pi.emit("context", { messages: [kept] }), undefined,
    "the value is unavailable from the durable message on a later turn");
});

test("a message whose values cannot be checked is not kept as it was", async () => {
  const pi = fakePi();
  secretMask(pi as any, async () => {
    throw new Error("unreachable");
  });
  const answer = await pi.emit("message_end", { message: { role: "assistant", content: [{ type: "text", text: KEY }] } });
  assert.match(answer.message.content[0].text, /not saved/);
  assert.ok(!JSON.stringify(answer.message).includes(KEY));
});

test("Pi uses its own token to redact content and treats a missing route as failure", async (t: TestContext) => {
  const home = mkdtempSync(join(tmpdir(), "pi-secret-mask-home-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));

  let missing = false;
  const server = createServer(async (req, res) => {
    assert.equal(req.url, "/agent/v1/secrets/mask");
    assert.equal(req.headers.authorization, "Bearer pi-token");
    assert.equal(req.method, "POST");
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString()), { text: [KEY] });
    if (missing) {
      res.writeHead(404).end('{"message":"not found"}');
      return;
    }
    res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({ text: ["***"] }));
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => server.close());
  const { port } = server.address() as { port: number };

  mkdirSync(join(home, ".hypomnema"));
  writeFileSync(join(home, ".hypomnema", "client.json"), JSON.stringify({ url: `http://127.0.0.1:${port}/`, token: "pi-token" }));
  const before = process.env.HOME;
  process.env.HOME = home;
  t.after(() => {
    if (before === undefined) delete process.env.HOME;
    else process.env.HOME = before;
  });

  assert.deepEqual(await redactSessionText([KEY]), ["***"]);
  missing = true;
  await assert.rejects(redactSessionText([KEY]), /answered 404/);
});

test("short matches in session content leave Pi's protocol fields usable", async () => {
  const pi = fakePi();
  secretMask(pi as any, async (strings) => strings.map((s) => s.replaceAll("s", "***")));
  const message = {
    role: "assistant",
    stopReason: "toolUse",
    content: [{ type: "toolCall", id: "cs", name: "bash", arguments: { command: "s" } }],
  };
  const kept = (await pi.emit("message_end", { message })).message;
  assert.equal(kept.role, message.role);
  assert.equal(kept.stopReason, message.stopReason);
  assert.equal(kept.content[0].id, message.content[0].id);
  assert.equal(kept.content[0].name, message.content[0].name);
  assert.notEqual(kept.content[0].arguments.command, "s");
});
