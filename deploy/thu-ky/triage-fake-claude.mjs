#!/usr/bin/env node
// A stand-in for Claude Code's `claude -p --output-format json` in the replay's CI (issue #1216, review round 1 of
// PR #1719): triage-run.mjs runTriage starts it in place of a real model, so the replay runs today's triage whole,
// the prompt with the check's output, the Bot's tools as the MCP server of --mcp-config (triage-world.mjs), and the
// Inbox and notes the run leaves, scored as triage.eval.mjs scores a real run. It is no model: for each conversation
// the check's output names, it adds one proposed item through the MCP server, as Claude Code calls an MCP tool, and
// answers with the JSON Claude Code prints, at no cost. Its choices are not a triage's; they only make each case's
// outcome known in advance, so a test can tell what the replay did with it.
import { spawn } from "node:child_process";
import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";

const args = process.argv.slice(2);
const config = JSON.parse(readFileSync(args[args.indexOf("--mcp-config") + 1], "utf8"));
const [server] = Object.values(config.mcpServers);

let prompt = "";
for await (const chunk of process.stdin) prompt += chunk;
// The check's output is the fenced block after "## Script Output"; its conversations are its lines "- ...".
const block = prompt.split("## Script Output")[1]?.split("```")[1] ?? "";
const conversations = block.split("\n").filter((line) => line.startsWith("- "));

const child = spawn(server.command, server.args, { env: { ...process.env, ...server.env }, stdio: ["pipe", "pipe", "inherit"] });
const answers = new Map();
const lines = createInterface({ input: child.stdout });
lines.on("line", (line) => {
  const message = JSON.parse(line);
  answers.get(message.id)?.(message);
});
let next = 0;
const request = (method, params) => new Promise((resolve) => {
  next += 1;
  answers.set(next, resolve);
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id: next, method, params })}\n`);
});

await request("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "fake", version: "1" } });
for (const line of conversations) {
  await request("tools/call", { name: "inbox_add", arguments: { title: `Look at ${line.slice(2, 120)}` } });
}
child.stdin.end();
await new Promise((resolve) => child.on("close", resolve));
process.stdout.write(JSON.stringify({
  type: "result", result: `Added ${conversations.length} items.`, total_cost_usd: 0,
  modelUsage: { "fake-triage": { inputTokens: 0, outputTokens: 0 } },
}));
