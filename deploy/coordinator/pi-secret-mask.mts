// Pi writes the message_end replacement to its session (agent-session.ts). The control plane returns only
// redacted text. Pi can use the original during this turn via its in-memory copy, which never enters the session.
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const PATH_SECRET_MASK = "/agent/v1/secrets/mask";
const UNCHECKED = "[not saved: Hypomnema could not check this message for vault values]";

type Fields = Record<string, unknown>;
type Message = Fields & { content?: unknown; hypomnemaMaskRef?: string };
type Redact = (text: string[]) => Promise<string[]>;

function rewrite(value: unknown, text: (s: string) => string): unknown {
  if (typeof value === "string") return text(value);
  if (Array.isArray(value)) return value.map((v) => rewrite(v, text));
  if (value && typeof value === "object") {
    return Object.fromEntries(Object.entries(value).map(([key, v]) => [key, rewrite(v, text)]));
  }
  return value;
}

// Leave the message envelope and content block discriminators intact, including tool names and call IDs.
function rewriteMessage(message: Message, text: (s: string) => string): Message {
  const out = { ...message };
  if (Array.isArray(out.content)) {
    out.content = out.content.map(({ type, ...fields }) => {
      if (type === "toolCall") {
        const { id, name, ...content } = fields;
        return { type, id, name, ...(rewrite(content, text) as Fields) };
      }
      return { type, ...(rewrite(fields, text) as Fields) };
    });
  } else {
    out.content = rewrite(out.content, text);
  }
  if (out.details !== undefined) out.details = rewrite(out.details, text);
  if (typeof out.errorMessage === "string") out.errorMessage = text(out.errorMessage);
  return out;
}

function unchecked(message: Message): Message {
  const out: Message = { ...message, content: [{ type: "text", text: UNCHECKED }] };
  delete out.details;
  if (typeof out.errorMessage === "string") out.errorMessage = UNCHECKED;
  return out;
}

export async function redactSessionText(text: string[]): Promise<string[]> {
  const { url, token } = JSON.parse(readFileSync(join(homedir(), ".hypomnema", "client.json"), "utf8"));
  const res = await fetch(url.replace(/\/+$/, "") + PATH_SECRET_MASK, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({ text }),
    signal: AbortSignal.timeout(5000),
    redirect: "error",
  });
  if (!res.ok) throw new Error(`session redaction answered ${res.status}`);
  const answer = (await res.json()).text;
  if (!Array.isArray(answer) || answer.length !== text.length || answer.some((item) => typeof item !== "string")) {
    throw new Error("invalid session redaction response");
  }
  return answer;
}

export default function secretMask(pi: ExtensionAPI, redact: Redact = redactSessionText): void {
  const originalMessages = new Map<string, Message>();
  const originalArgs = new Map<string, Fields>();
  const clear = () => {
    originalMessages.clear();
    originalArgs.clear();
  };

  pi.on("session_start", clear);
  pi.on("agent_settled", clear);

  pi.on("message_end", async (event) => {
    const message = event.message as Message;
    try {
      const text: string[] = [];
      rewriteMessage(message, (s) => {
        text.push(s);
        return s;
      });
      if (text.length === 0) return;

      const masked = await redact(text);
      if (text.every((s, i) => s === masked[i])) return;

      let i = 0;
      const kept = rewriteMessage(message, () => masked[i++]);
      const ref = randomUUID();
      kept.hypomnemaMaskRef = ref;
      // Pi changes the original message object in place, so hold a separate copy for context.
      originalMessages.set(ref, { ...message });

      if (message.role === "assistant" && Array.isArray(message.content) && Array.isArray(kept.content)) {
        for (const [index, block] of message.content.entries()) {
          if (block.type !== "toolCall") continue;
          const maskedArgs = kept.content[index].arguments;
          const restore = Object.fromEntries(
            Object.entries(block.arguments as Fields).filter(([key, value]) =>
              JSON.stringify(value) !== JSON.stringify(maskedArgs[key])),
          );
          if (Object.keys(restore).length > 0) originalArgs.set(block.id, restore);
        }
      }

      return { message: kept as typeof event.message };
    } catch {
      return { message: unchecked(message) as typeof event.message };
    }
  });

  pi.on("context", (event) => {
    if (originalMessages.size === 0) return;
    return {
      messages: event.messages.map((message) => {
        const ref = (message as Message).hypomnemaMaskRef;
        const original = ref ? originalMessages.get(ref) : undefined;
        return (original as typeof message | undefined) ?? message;
      }),
    };
  });

  pi.on("tool_call", (event) => {
    const args = originalArgs.get(event.toolCallId);
    if (!args) return;
    originalArgs.delete(event.toolCallId);
    Object.assign(event.input, args);
  });
}
