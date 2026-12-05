import { useState } from "react"

import type { Chat } from "@/api/generated/types.gen"
import { AgentAvatar } from "@/components/agent-avatar"
import { useBotName, useMainBot } from "@/features/bots/use-bots"
import { AttachDrop } from "@/features/chat/attach-drop"
import { useAttachments } from "@/features/chat/attachments"
import { ChatBackground } from "@/features/chat/chat-background"
import { ChatModelControls } from "@/features/chat/chat-model-picker"
import { useDraftChoice } from "@/features/chat/chat-model-state"
import { newChatId } from "@/features/chat/chat-id"
import { Composer } from "@/features/chat/composer"
import { readDraft, tabDraft } from "@/features/chat/drafts"
import { useStartChat } from "@/features/chat/start-chat"
import { useComposerCatalog } from "@/features/chat/use-composer-triggers"

// DraftChat is a new chat in a pane's tab (issue #235): the composer of the New chat page, with the Bot picked
// from "+". Its first message makes the chat, which then takes this tab's place. As the New chat page, it chooses
// its chat's id when it opens and takes files before the chat is made (issue #357). Its draft is kept by the tab's
// id, with the chat's id, as the New chat page keeps its own (issue #433).
export function DraftChat({
  id,
  bot,
  onStarted,
}: {
  id: string
  bot: string
  onStarted: (chat: string) => void
}) {
  const key = tabDraft(id)
  const [saved] = useState(() => readDraft(key))
  const [chatId] = useState(() => saved.chat ?? newChatId())
  const main = useMainBot()
  const of = bot || main
  const name = useBotName(of)
  const attachments = useAttachments(chatId, of, saved)
  const [model, setModel] = useDraftChoice(of)
  const catalog = useComposerCatalog()
  const start = useStartChat(
    chatId,
    () => bot || undefined,
    model,
    (chat: Chat) => onStarted(chat.id),
  )

  return (
    <div className="chat-background-surface relative isolate flex min-h-0 flex-1 flex-col bg-background">
      <ChatBackground />
      <AttachDrop
        attachments={attachments}
        className="flex min-h-0 flex-1 flex-col overflow-y-auto px-3"
      >
        <div className="mx-auto flex w-full flex-1 flex-col items-center justify-center gap-5 py-6">
          <p className="flex items-center gap-2 text-sm text-muted-foreground">
            <AgentAvatar name={name} className="size-5" />
            A new chat with {name}
          </p>
          <Composer
            botName={name}
            onSend={start.send}
            ready={start.ready}
            onStop={() => {}}
            working={false}
            attachments={attachments}
            skills={catalog.skills}
            mentions={catalog.mentions}
            draft={{ key, chat: chatId, bot: of }}
            controls={<ChatModelControls bot={of} choice={model} onChange={setModel} />}
          />
        </div>
      </AttachDrop>
    </div>
  )
}
