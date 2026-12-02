// Tests of OpenCode Free's relay (issue #1706), deploy/controlplane/opencode-free-relay.ts, against a local stand-in
// for opencode.ai: the path, the headers and the event stream go through unchanged, and the relay listens on loopback
// only. Node 24 runs them without a build (make pi-extension-check); where Bun is installed (BUN names it, else `bun`
// on PATH), the relay is also started for real under Bun, as its unit starts it.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import http from "node:http";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";

const relayPath = path.join(path.dirname(fileURLToPath(import.meta.url)), "opencode-free-relay.ts");

// What the stand-in for opencode.ai was sent.
const seen = [];
let release;
const released = new Promise((resolve) => {
  release = resolve;
});

const upstream = http.createServer(async (req, res) => {
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  seen.push({ method: req.method, url: req.url, headers: req.headers, body: Buffer.concat(chunks).toString() });
  if (req.url.startsWith("/refused")) {
    res.writeHead(429, { "content-type": "application/json", "retry-after": "30" });
    res.end('{"type":"error","error":{"type":"FreeUsageLimitError","message":"Free models work in OpenCode"}}');
    return;
  }
  res.writeHead(200, { "content-type": "text/event-stream", "x-upstream": "yes" });
  res.write('data: {"choices":[{"delta":{"content":"o"}}]}\n\n');
  // The rest waits until the test has read the first event through the relay: an answer it buffered would never
  // reach the test, so the test would time out.
  await released;
  res.end('data: {"choices":[{"delta":{"content":"k"},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n');
});

let relay;

before(async () => {
  upstream.listen(0, "127.0.0.1");
  await once(upstream, "listening");
  process.env.OPENCODE_FREE_RELAY_UPSTREAM = `http://127.0.0.1:${upstream.address().port}/`;
  relay = await import(relayPath);
});

after(() => {
  release();
  upstream.close();
});

const handler = () => relay.createHandler({ token: "", exposed: false, proxyAllowlist: [] });

test("a POST goes to opencode.ai's same path with its headers and body, and the stream comes back as it is sent", { timeout: 10_000 }, async () => {
  const body = JSON.stringify({ model: "hy4-flash-free", stream: true, messages: [] });
  const res = await handler()(
    new Request("http://127.0.0.1:20199/inference/v1/chat/completions?trace=1", {
      method: "POST",
      headers: {
        authorization: "Bearer public",
        "user-agent": "opencode/1.18.31",
        "x-opencode-client": "desktop",
        "x-opencode-project": "global",
        "x-opencode-session": "ses_fff0123456789abcdefABCDEFGH",
        "x-opencode-request": "msg_0123456789abcdefABCDEFGHIJ",
        "x-opencode-relay-auth": "not for opencode",
        accept: "text/event-stream",
        "content-type": "application/json",
      },
      body,
    }),
  );

  assert.equal(res.status, 200);
  assert.equal(res.headers.get("content-type"), "text/event-stream");
  assert.equal(res.headers.get("x-upstream"), "yes");

  const reader = res.body.getReader();
  const first = new TextDecoder().decode((await reader.read()).value);
  assert.match(first, /"content":"o"/, "the first event comes before the upstream has ended");
  release();

  let rest = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    rest += new TextDecoder().decode(value);
  }
  assert.match(rest, /"finish_reason":"stop"/);
  assert.match(rest, /data: \[DONE\]/);

  const got = seen.at(-1);
  assert.equal(got.method, "POST");
  assert.equal(got.url, "/inference/v1/chat/completions?trace=1", "the path and query are kept");
  assert.equal(got.body, body, "the body is not touched");
  for (const [name, value] of Object.entries({
    authorization: "Bearer public",
    "user-agent": "opencode/1.18.31",
    "x-opencode-client": "desktop",
    "x-opencode-project": "global",
    "x-opencode-session": "ses_fff0123456789abcdefABCDEFGH",
    "x-opencode-request": "msg_0123456789abcdefABCDEFGHIJ",
    accept: "text/event-stream",
  })) {
    assert.equal(got.headers[name], value, name);
  }
  assert.equal(got.headers["x-opencode-relay-auth"], undefined, "the relay's own header stays with it");
});

test("a refusal comes back with its status, its headers and its body", async () => {
  const res = await handler()(
    new Request("http://127.0.0.1:20199/refused", { method: "POST", body: "{}" }),
  );
  assert.equal(res.status, 429);
  assert.equal(res.headers.get("retry-after"), "30");
  assert.match(await res.text(), /FreeUsageLimitError/);
});

test("GET /health answers, and only POST is relayed", async () => {
  const health = await handler()(new Request("http://127.0.0.1:20199/health"));
  assert.equal(health.status, 200);
  assert.equal((await health.json()).ok, true);

  const other = await handler()(new Request("http://127.0.0.1:20199/inference/v1/models"));
  assert.equal(other.status, 405);
});

test("only a loopback bind starts without a token", () => {
  for (const host of ["127.0.0.1", "127.5.0.1", "localhost", "::1", "[::1]"]) {
    assert.equal(relay.isLoopbackHost(host), true, host);
    assert.doesNotThrow(() => relay.assertSafeBind(relay.guardFromEnv({ OPENCODE_FREE_RELAY_HOST: host })));
  }
  for (const host of ["0.0.0.0", "::", "10.0.0.5", "127.example.com"]) {
    assert.equal(relay.isLoopbackHost(host), false, host);
    assert.throws(() => relay.assertSafeBind(relay.guardFromEnv({ OPENCODE_FREE_RELAY_HOST: host })), /not loopback/);
  }
  assert.equal(relay.guardFromEnv({}).exposed, false, "the default host is 127.0.0.1");
  assert.throws(() => relay.assertSafeUpstream("http://opencode.ai"), /https/);
});

// Review of PR #1711 (the relay's options): the copied relay can bind off loopback with a token, take another upstream
// and use a proxy a caller names. The unit setup-controlplane.sh writes pins the loopback host and the port the
// gateway calls, and clears the variables that would open the other paths, whatever its user's environment holds.
test("the relay's unit binds 127.0.0.1:20199 and clears the token, the proxy list and the upstream", async () => {
  const { readFile } = await import("node:fs/promises");
  const setup = await readFile(path.join(path.dirname(relayPath), "setup-controlplane.sh"), "utf8");
  const unit = /hypomnema-opencode-relay\.service" >\/dev\/null <<'UNIT'\n([\s\S]*?)\nUNIT\n/.exec(setup)?.[1];
  assert.ok(unit, "setup-controlplane.sh writes the relay's unit");
  assert.match(unit, /^Environment=OPENCODE_FREE_RELAY_HOST=127\.0\.0\.1$/m);
  assert.match(unit, /^Environment=OPENCODE_FREE_RELAY_PORT=20199$/m);
  assert.match(
    unit,
    /^UnsetEnvironment=OPENCODE_FREE_RELAY_TOKEN OPENCODE_FREE_RELAY_PROXY_ALLOWLIST OPENCODE_FREE_RELAY_UPSTREAM$/m,
  );
  assert.match(unit, /^ExecStart=%h\/\.local\/bin\/bun \/usr\/local\/lib\/hypomnema\/opencode-free-relay\.ts$/m);
});

// Bun, when the machine has it: the relay the unit starts.
const bun = process.env.BUN || "bun";
const hasBun = spawnSync(bun, ["--version"], { encoding: "utf8" }).status === 0;

async function freePort() {
  const server = net.createServer().listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address();
  server.close();
  return port;
}

// An address of this machine that is not loopback, to show the relay is not listening there.
function outsideAddress() {
  for (const list of Object.values(os.networkInterfaces())) {
    for (const a of list ?? []) if (a.family === "IPv4" && !a.internal) return a.address;
  }
  return "";
}

test("under Bun the relay listens on 127.0.0.1 only and refuses another bind", { skip: !hasBun && "no bun" }, async () => {
  const port = await freePort();
  const env = { ...process.env, OPENCODE_FREE_RELAY_PORT: String(port) };
  delete env.OPENCODE_FREE_RELAY_HOST;
  const child = spawn(bun, [relayPath], { env, stdio: ["ignore", "pipe", "pipe"] });
  try {
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    for (let i = 0; i < 100 && !out.includes("listening"); i++) await new Promise((r) => setTimeout(r, 50));
    assert.match(out, new RegExp(`listening on http://127\\.0\\.0\\.1:${port}`));

    const health = await fetch(`http://127.0.0.1:${port}/health`);
    assert.equal(health.status, 200);
    assert.match((await health.json()).runtime, /^bun /);

    const res = await fetch(`http://127.0.0.1:${port}/inference/v1/chat/completions`, {
      method: "POST",
      headers: { authorization: "Bearer public" },
      body: "{}",
    });
    assert.equal(res.status, 200);
    assert.match(await res.text(), /data: \[DONE\]/);
    assert.equal(seen.at(-1).url, "/inference/v1/chat/completions");

    const outside = outsideAddress();
    if (outside) {
      await assert.rejects(fetch(`http://${outside}:${port}/health`), "nothing listens off loopback");
    }
  } finally {
    child.kill();
  }

  const exposed = spawnSync(bun, [relayPath], {
    env: { ...process.env, OPENCODE_FREE_RELAY_PORT: String(await freePort()), OPENCODE_FREE_RELAY_HOST: "0.0.0.0" },
    encoding: "utf8",
    timeout: 10_000,
  });
  assert.notEqual(exposed.status, 0, "a bind off loopback with no token does not start");
  assert.match(exposed.stderr, /not loopback/);
});
