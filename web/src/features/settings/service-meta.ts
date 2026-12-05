import type { ComponentType, SVGProps } from "react"
import { z } from "zod"

import type { DeviceSession, Integration, PhoneSync } from "@/api/generated/types.gen"
import {
  GmailIcon,
  GoogleCalendarIcon,
  GoogleDocsIcon,
  GoogleDriveIcon,
  GoogleSearchConsoleIcon,
  GoogleSheetsIcon,
} from "@/components/icons/brand-icons"

type Mark = ComponentType<SVGProps<SVGSVGElement>>

// Each service of an Integration as a person knows it: its name, its mark, and what it holds.
export const about: Record<string, { name: string; holds: string; Mark: Mark }> = {
  gmail: { name: "Gmail", holds: "Mail, drafts and labels", Mark: GmailIcon },
  calendar: { name: "Calendar", holds: "Events and calendars", Mark: GoogleCalendarIcon },
  drive: { name: "Drive", holds: "Files and folders", Mark: GoogleDriveIcon },
  docs: { name: "Docs", holds: "Documents", Mark: GoogleDocsIcon },
  sheets: { name: "Sheets", holds: "Spreadsheets", Mark: GoogleSheetsIcon },
  searchconsole: {
    name: "Search Console",
    holds: "Sites, sitemaps, search performance and indexing",
    Mark: GoogleSearchConsoleIcon,
  },
}

export const serviceName = (id: string) => about[id]?.name ?? id

export const labelSchema = z
  .string()
  .regex(/^[a-z0-9][a-z0-9-]{0,30}$/, "Lower-case letters, digits and dashes, such as work.")

// keptChats is the "Use in chats" a label already has, which connecting it again keeps unless the owner moves the
// switch (issue #1412); undefined for a new label, which starts as its kind does.
export function keptChats(service: Integration, label: string): boolean | undefined {
  return service.connections.find((c) => c.label === label.trim())?.chats
}

// sessionSays is a linked account's session in a few words, as MemoryOS's runbook explains each state
// (docs/runbooks/whatsapp-bot.md, "When it stops").
export function sessionSays(session: DeviceSession, name: string): string {
  switch (session.state) {
    case "connected":
      return "Connected"
    case "connecting":
      return "Connecting"
    case "disconnected":
      return "Disconnected; it reconnects by itself"
    case "logged_out":
      return "Logged out on the phone; link it again"
    case "banned":
      return session.until
        ? `Banned by ${name} until ${new Date(session.until).toLocaleString()}`
        : `Banned by ${name} for a while`
    case "replaced":
      return "Another client opened this session"
    case "outdated":
      return `${name} refuses this version; update Hypomnema`
  }
}

// phoneSyncs are the services whose past comes from the owner's phone in one sync: Zalo's servers keep none of it
// for a web session (issue #697), so it is asked of the phone as Zalo PC's "Sync messages" asks.
export const phoneSyncs = new Set(["zalo"])

// phoneSyncSays is the last sync from the phone in a few words.
export function phoneSyncSays(sync: PhoneSync): string {
  switch (sync.stage) {
    case "asking":
      return "Confirm the sync on your phone"
    case "sending":
      return sync.reason
        ? `Your phone is sending its messages: ${sync.reason}`
        : "Your phone is sending its messages"
    case "importing":
      return sync.messages
        ? `Keeping the messages from your phone: ${sync.messages.toLocaleString()} so far, in ${sync.chats.toLocaleString()} chats`
        : "Keeping the messages from your phone"
    case "done":
      return `${sync.messages.toLocaleString()} messages from your phone kept, in ${sync.chats.toLocaleString()} chats${sync.skipped ? `; ${sync.skipped} chats could not be read` : ""}`
    case "failed":
      return `The sync from your phone failed: ${sync.reason ?? "no reason given"}`
  }
}

// forgetHow says what disconnecting does, for a service whose phone cannot be told to drop the login: Zalo has no
// call for it (issue #657).
export const forgetHow: Record<string, string> = {
  zalo: "Hypomnema forgets the session and the chats it kept. Zalo cannot be told to end the login: remove it on your phone in Zalo › Settings › Account and security › Login devices.",
}
