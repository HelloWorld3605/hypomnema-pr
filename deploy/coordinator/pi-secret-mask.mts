// A pi extension that keeps the vault's values a Bot read out of its session file (issue #1785; review round 1 of
// PR #1789), while the Bot still uses them. Installed root-owned by setup-coordinator.sh and given to every chat's pi
// by hypomnema-pi with --extension.
//
// A Bot reads a secret with secret_read or `hypomnema secret get` (the control plane records it), and pi keeps every
// message in the chat's session file (session-manager.ts), which outlives the turn. So:
//
// - On `message_end`, whose replacement pi puts in the agent's state and then writes to the session file
//   (agent-session.ts:1212-1230, 1399-1416), every value this chat read is replaced by a placeholder that names it,
//   «secret <name> v<version>»: the reply, a tool's result, a tool call's arguments. The values are what the control
//   plane answers on agenttool.PathSecretMask with pi's own token: those read in this chat, at the version read.
// - On `context`, which changes a copy of the messages for one request and never the file (extensions/types.ts,
//   ContextEvent; the image extension relies on the same), the placeholders become the values again, so the model
//   reads the key as it was given. This is OpenClaw's sentinel, a placeholder replaced at the last step before the
//   provider (docs/gateway/secrets/runtime-model.md:42-49), with the replacement done on the request rather than in
//   an egress proxy.
// - On `tool_call`, whose input is pi's own copy of the arguments (ai/src/utils/validation.ts:58-59) and which an
//   extension changes in place (ToolCallEventResult), the placeholders become the values again, so a command the
//   model wrote with the key runs with it.
//
// A compaction's summary is written from the messages as kept, placeholders and all: pi's summarizer does not go
// through `context` (compaction/*.ts). The list is asked again after a tool ran, the only way a read happens. When it
// cannot be asked, the message is not kept as it was but as a line saying so (fail closed); the control plane's model
// gateway is the same server, so a turn fails then anyway.
import { readFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const PATH_SECRET_MASK = "/agent/v1/secrets/mask";

/** What a message is kept as when the values to keep out of it could not be known. */
export const UNCHECKED = "[not kept: Hypomnema could not check this message for vault values]";

/** One string kept out of the session file, and the placeholder kept in its place. */
export type Form = { placeholder: string; text: string };

/**
 * swap replaces, in one pass, each occurrence of a `from` with its `to`: at each place the longest `from` that starts
 * there wins, and what was put in is never looked at again, so a one-letter value cannot reach into a placeholder.
 */
export function swap(s: string, pairs: Array<[string, string]>): string {
  if (!s || pairs.length === 0) return s;
  const byFirst = new Map<string, Array<[string, string]>>();
  for (const pair of pairs) {
    if (!pair[0]) continue;
    const list = byFirst.get(pair[0][0]) ?? [];
    list.push(pair);
    byFirst.set(pair[0][0], list);
  }
  for (const list of byFirst.values()) list.sort((a, b) => b[0].length - a[0].length);

  let out = "";
  let i = 0;
  let changed = false;
  while (i < s.length) {
    const hit = byFirst.get(s[i])?.find(([from]) => s.startsWith(from, i));
    if (hit) {
      out += hit[1];
      i += hit[0].length;
      changed = true;
      continue;
    }
    out += s[i];
    i++;
  }
  return changed ? out : s;
}

/** walk is v with fn applied to each string in it, map keys left as they are; a new value where one changed. */
export function walk(v: unknown, fn: (s: string) => string): unknown {
  if (typeof v === "string") return fn(v);
  if (Array.isArray(v)) {
    let changed = false;
    const out = v.map((e) => {
      const w = walk(e, fn);
      changed ||= w !== e;
      return w;
    });
    return changed ? out : v;
  }
  if (v && typeof v === "object") {
    let changed = false;
    const out: Record<string, unknown> = {};
    for (const [k, e] of Object.entries(v)) {
      const w = walk(e, fn);
      changed ||= w !== e;
      out[k] = w;
    }
    return changed ? out : v;
  }
  return v;
}

export const mask = (v: unknown, forms: Form[]) => walk(v, (s) => swap(s, forms.map((f) => [f.text, f.placeholder])));
export const restore = (v: unknown, forms: Form[]) => walk(v, (s) => swap(s, forms.map((f) => [f.placeholder, f.text])));

/** restoreInPlace puts the values back into an object pi gave to be changed in place. */
export function restoreInPlace(target: Record<string, unknown>, forms: Form[]): void {
  for (const [k, v] of Object.entries(target)) target[k] = restore(v, forms);
}

/** unchecked is a message with every string replaced by UNCHECKED, its shape kept. */
export const unchecked = (message: unknown) => walk(message, (s) => (s ? UNCHECKED : s));

type Client = { url: string; token: string };

function client(): Client {
  const raw = JSON.parse(readFileSync(join(homedir(), ".hypomnema", "client.json"), "utf8"));
  if (typeof raw?.url !== "string" || typeof raw?.token !== "string") throw new Error("client.json has no url and token");
  return { url: raw.url.replace(/\/+$/, ""), token: raw.token };
}

/** fetchForms asks the control plane for the values this chat read; a control plane without the route read none. */
export async function fetchForms(c: Client = client()): Promise<Form[]> {
  const res = await fetch(c.url + PATH_SECRET_MASK, { headers: { Authorization: `Bearer ${c.token}` } });
  if (res.status === 404) return [];
  if (!res.ok) throw new Error(`the control plane answered ${res.status}`);
  const body = (await res.json()) as { forms?: Form[] };
  return (body.forms ?? []).filter((f) => typeof f?.text === "string" && f.text && typeof f.placeholder === "string");
}

type Messages = { messages: unknown[] };

export default function secretMask(pi: ExtensionAPI, ask: () => Promise<Form[]> = () => fetchForms()) {
  let forms: Form[] = [];
  let stale = true;

  pi.on("session_start", () => {
    stale = true;
  });
  pi.on("tool_execution_end", () => {
    stale = true;
  });

  pi.on("message_end", async (event) => {
    if (stale) {
      try {
        forms = await ask();
        stale = false;
      } catch {
        return { message: unchecked(event.message) as typeof event.message };
      }
    }
    if (forms.length === 0) return;
    const masked = mask(event.message, forms);
    if (masked === event.message) return;
    return { message: masked as typeof event.message };
  });

  pi.on("context", (event) => {
    if (forms.length === 0) return;
    const restored = restore((event as Messages).messages, forms);
    if (restored === (event as Messages).messages) return;
    return { messages: restored as typeof event.messages };
  });

  pi.on("tool_call", (event) => {
    if (forms.length === 0) return;
    restoreInPlace(event.input as Record<string, unknown>, forms);
  });
}
