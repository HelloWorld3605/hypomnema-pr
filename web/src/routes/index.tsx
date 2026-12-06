import { createFileRoute, redirect } from "@tanstack/react-router"

import "@/api/client"
import { listBots } from "@/api/generated/sdk.gen"
import { ChatScreen } from "@/features/chat/chat-screen"
import { placeToResume } from "@/features/shell/last-place"

type Search = { bot?: string }

// A Bot-scoped New chat (?bot=<id>) starts a separate chat with that Bot (issue #2156).
// Opening `/` without a Bot resumes where the owner last was (last-place.ts), or opens the main Bot's main chat
// (falling back to /?bot=<main> when the main Bot has no main chat yet, as clicking its row does).
export const Route = createFileRoute("/")({
  validateSearch: (s: Record<string, unknown>): Search => ({
    bot: typeof s.bot === "string" && s.bot ? s.bot : undefined,
  }),
  beforeLoad: async ({ search }) => {
    if (search.bot) return
    const place = await placeToResume()
    if (place?.kind === "chat") {
      throw redirect({ to: "/chats/$chatId", params: { chatId: place.chat }, replace: true })
    }
    if (place?.kind === "grid") throw redirect({ to: "/grid", replace: true })

    try {
      const { data } = await listBots()
      const main = data.data.find((b) => b.main) ?? data.data[0]
      if (main?.main_chat) {
        throw redirect({ to: "/chats/$chatId", params: { chatId: main.main_chat }, replace: true })
      }
      if (main) {
        throw redirect({ to: "/", search: { bot: main.id }, replace: true })
      }
    } catch (err) {
      if (err && typeof err === "object" && "options" in err) throw err
    }
  },
  component: StartRoute,
})

function StartRoute() {
  const { bot } = Route.useSearch()

  return <ChatScreen key={bot} bot={bot} />
}
