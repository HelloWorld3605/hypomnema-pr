import type {
  InboxChat,
  InboxChatDefaults,
  InboxChatSource,
  InboxChatSourceDefaults,
} from "@/api/generated/types.gen"

// What the screen of the chats the secretary reads (issue #1270) says, kept apart from its components so that it is
// tested alone.

// serviceNames are the sources whose chats the triage reads, by their Integration.
const serviceNames: Record<string, string> = {
  zalo: "Zalo",
  whatsapp: "WhatsApp",
  lark: "Lark",
  telegram: "Telegram",
}

// sourceKey is a source's account, <integration>:<label>.
export const sourceKey = (s: Pick<InboxChatSource, "integration" | "label">) =>
  `${s.integration}:${s.label}`

// sourceTitle names a source's tab: its service, and its label when the owner has two accounts of that service.
export function sourceTitle(s: InboxChatSource, all: InboxChatSource[]) {
  const name = serviceNames[s.integration] ?? s.integration
  const twins = all.filter((o) => o.integration === s.integration).length

  return twins > 1 ? `${name} · ${s.label}` : name
}

// kindNames name the kinds of chat.
export const kindNames: Record<InboxChat["kind"], string> = {
  direct: "Direct",
  group: "Group",
  bot: "Bot",
}

// defaultsOf are what a chat of that source the owner never set takes, by kind (issue #1532: each source has its
// own); a source the server does not name takes the defaults of Zalo, WhatsApp and Lark.
export const defaultsOf = (
  d: InboxChatDefaults,
  integration: string | undefined,
): InboxChatSourceDefaults => (integration ? d.sources?.[integration] : undefined) ?? d

// why says why a chat is in its state: its source's default (for a bot, its kind's when a bot's differs from a
// person's), or the owner's choice and when.
export function why(chat: InboxChat, d?: InboxChatSourceDefaults) {
  if (chat.set_by === "owner") {
    const day = chat.set_at
      ? new Date(chat.set_at).toLocaleDateString(undefined, { day: "numeric", month: "short" })
      : ""

    return day ? `Set by you, ${day}` : "Set by you"
  }

  return chat.kind === "bot" && (!d || d.bot !== d.direct) ? "Default for bots" : "Default"
}

// defaultsLine says what a chat of the selected source the owner never set takes, by kind; on a source that reads
// none of them (Telegram, issue #1532), that new chats wait for him to switch them on.
export function defaultsLine(d: InboxChatSourceDefaults) {
  if (!d.direct && !d.group && !d.bot) return "New chats are skipped until you switch them on."
  const read = [
    d.direct && "direct chats",
    d.group && "groups",
    d.bot && "bots and official accounts",
  ]
  const skipped = [
    !d.direct && "direct chats",
    !d.group && "groups",
    !d.bot && "bots and official accounts",
  ]
  const list = (xs: (string | false)[]) => xs.filter(Boolean).join(" and ")
  const parts = [
    list(read) && `${list(read)} are read`,
    list(skipped) && `${list(skipped)} are skipped`,
  ]

  return `New chats: ${parts.filter(Boolean).join("; ")}.`
}
