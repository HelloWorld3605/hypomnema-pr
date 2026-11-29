import { queryOptions } from "@tanstack/react-query"

import "@/api/client"
import { getChatBackground } from "@/api/generated/sdk.gen"
import type { PutChatBackgroundData } from "@/api/generated/types.gen"
import { useSessionVersion } from "@/features/auth/session"

type BackgroundId = PutChatBackgroundData["body"]["id"]

export const chatBackgrounds = [
  { id: "none", name: "None" },
  { id: "misty-lake", name: "Misty lake" },
  { id: "pine-forest", name: "Pine forest" },
  { id: "sand-dunes", name: "Sand dunes" },
  { id: "quiet-coast", name: "Quiet coast" },
  { id: "moonlit-hills", name: "Moonlit hills" },
] as const satisfies readonly { id: BackgroundId; name: string }[]

export function chatBackgroundOf(id: string | undefined) {
  return chatBackgrounds.find((choice) => choice.id === id) ?? chatBackgrounds[0]
}

export function useChatBackgroundOptions() {
  const version = useSessionVersion()

  return queryOptions({
    queryKey: ["chat-background", version],
    queryFn: async ({ signal }) => (await getChatBackground({ signal })).data,
    retry: false,
  })
}
