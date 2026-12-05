import type { Chat } from "@/api/generated/types.gen"

import { type BotRow, opensTo } from "./bot-rows"

// Thread selection for the click-only 3-thread peek popover on each Bot row (issue #2187), after OpenMausBot's
// SidebarBotThreadsPeek (Apache License 2.0, https://github.com/milind-soni/OpenMausBot;
// src/components/SidebarBotThreadsPeek.tsx:16-31).

export const PEEK_LIMIT = 3

const newest = (a: Chat, b: Chat) => Date.parse(b.updated_at) - Date.parse(a.updated_at)

// peekThreads selects the Bot's main chat plus up to PEEK_LIMIT recent secondary chats (skipping routine runs and
// external channel threads), always including the currently open thread if it belongs to the Bot.
export function peekThreads(row: Pick<BotRow, "mainChat" | "chats">, current?: string): Chat[] {
  const main = opensTo(row.mainChat, row.chats)
  const mainChat = main ? row.chats.find((c) => c.id === main) : undefined
  const others = row.chats.filter((c) => c.id !== main && !c.routine && !c.channel).sort(newest)

  return [
    ...(mainChat ? [mainChat] : []),
    ...others.filter((c, index) => index < PEEK_LIMIT || c.id === current),
  ]
}
