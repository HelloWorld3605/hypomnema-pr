import { useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { Check, ChevronRight, Plus, Star, Trash2 } from "lucide-react"
import { useMemo, useRef, useState } from "react"

import "@/api/client"
import { listChatsQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import { deleteChat } from "@/api/generated/sdk.gen"
import type { Chat } from "@/api/generated/types.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { toast } from "@/components/ui/toast"
import { useRefreshBots } from "@/features/bots/use-bots"
import { everyCall } from "@/lib/query-keys"
import { since } from "@/lib/time"
import { cn } from "@/lib/utils"

import { type BotRow, opensTo } from "./bot-rows"
import { peekThreads } from "./peek-threads"

// Click-only 3-thread peek popover on each Bot row in the sidebar (issue #2187), after OpenMausBot's
// SidebarBotThreadsPeek (Apache License 2.0, https://github.com/milind-soni/OpenMausBot;
// src/components/SidebarBotThreadsPeek.tsx:16-78).
export function SidebarBotThreadsPeek({
  bot,
  name,
  row,
  current,
  waiting,
  className,
}: {
  bot: string
  name: string
  row: Pick<BotRow, "mainChat" | "chats">
  current?: string
  waiting: ReadonlySet<string>
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const [deleting, setDeleting] = useState<Chat | null>(null)
  const left = useRef<string[]>([])
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const refreshBots = useRefreshBots()

  const main = opensTo(row.mainChat, row.chats)
  const threads = useMemo(() => peekThreads(row, current), [row, current])
  const label = `Recent threads for ${name}`

  const goNew = () => {
    setOpen(false)
    void navigate({ to: "/", search: { bot } })
  }

  const goChat = (chatId: string) => {
    setOpen(false)
    void navigate({ to: "/chats/$chatId", params: { chatId } })
  }

  return (
    <>
      <Popover open={open} onOpenChange={setOpen}>
        <span className={cn("flex has-[[data-popup-open]]:opacity-100", className)}>
          <PopoverTrigger
            render={
              <Button
                variant="ghost"
                size="icon-xs"
                data-bot-threads-peek={bot}
                aria-label={label}
                title={open ? undefined : label}
              />
            }
          >
            <ChevronRight className="size-3.5 rtl:-scale-x-100" aria-hidden />
          </PopoverTrigger>
        </span>
        <PopoverContent
          side="right"
          align="start"
          sideOffset={6}
          aria-label={label}
          data-bot-threads-sheet={bot}
        >
          <div className="-m-1 flex flex-col">
            <button
              type="button"
              data-peek-new-chat={bot}
              onClick={goNew}
              className="flex min-h-8 w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs font-medium text-foreground transition-colors hover:bg-accent focus-visible:bg-accent focus-visible:outline-none motion-reduce:transition-none"
            >
              <span className="flex size-4 shrink-0 items-center justify-center">
                <Plus className="size-3.5 text-muted-foreground" aria-hidden />
              </span>
              <span className="min-w-0 flex-1 truncate">New chat</span>
            </button>
            <hr className="my-1 border-border" />
            {threads.length === 0 ? (
              <p className="px-2 py-1.5 text-xs text-muted-foreground">No chats yet</p>
            ) : (
              <div className="flex flex-col gap-0.5">
                {threads.map((chat) => {
                  const isMain = chat.id === main
                  const isCurrent = chat.id === current
                  const needsYou = waiting.has(chat.id)
                  const title = chat.title || "Untitled chat"
                  return (
                    <div
                      key={chat.id}
                      data-peek-row=""
                      className="group/peek relative flex items-center rounded-md focus-within:bg-accent hover:bg-accent"
                    >
                      <button
                        type="button"
                        data-peek-thread={chat.id}
                        aria-current={isCurrent ? "page" : undefined}
                        onClick={() => goChat(chat.id)}
                        className="flex min-h-8 min-w-0 flex-1 items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
                      >
                        <span className="flex size-4 shrink-0 items-center justify-center">
                          {isCurrent ? (
                            <Check className="size-3.5 text-primary" aria-hidden />
                          ) : needsYou ? (
                            <span
                              className="size-1.5 rounded-full bg-needs-you"
                              title="Needs you"
                              aria-hidden
                            />
                          ) : chat.working ? (
                            <span
                              className="size-1.5 rounded-full bg-running"
                              title="Working"
                              aria-hidden
                            />
                          ) : isMain ? (
                            <span title="Main chat" aria-hidden>
                              <Star className="size-3 text-muted-foreground" aria-hidden />
                            </span>
                          ) : null}
                        </span>
                        <span dir="auto" className="min-w-0 flex-1 truncate">
                          {title}
                        </span>
                        <span
                          className={cn(
                            "shrink-0 text-xs text-muted-foreground tabular-nums",
                            !isMain &&
                              "transition-opacity group-focus-within/peek:opacity-0 group-hover/peek:opacity-0 motion-reduce:transition-none max-md:opacity-0",
                          )}
                        >
                          {since(chat.updated_at)}
                        </span>
                      </button>
                      {!isMain && (
                        <button
                          type="button"
                          data-peek-action="delete"
                          aria-label={`Delete ${title}`}
                          title={`Delete ${title}`}
                          disabled={chat.working}
                          onClick={() => {
                            setOpen(false)
                            setDeleting(chat)
                          }}
                          className="pointer-events-none absolute end-1 flex size-6 items-center justify-center rounded-md text-muted-foreground opacity-0 transition-opacity group-focus-within/peek:pointer-events-auto group-focus-within/peek:opacity-100 group-hover/peek:pointer-events-auto group-hover/peek:opacity-100 hover:bg-background/80 hover:text-destructive focus-visible:pointer-events-auto focus-visible:text-destructive focus-visible:opacity-100 focus-visible:outline-none disabled:cursor-default disabled:opacity-40 motion-reduce:transition-none max-md:pointer-events-auto max-md:size-7 max-md:opacity-100"
                        >
                          <Trash2 className="size-3.5" aria-hidden />
                        </button>
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </PopoverContent>
      </Popover>
      {deleting && (
        <ConfirmDialog
          open={deleting !== null}
          onOpenChange={(next) => {
            if (!next) setDeleting(null)
          }}
          title={`Delete “${deleting.title || "Untitled chat"}”?`}
          consequence="This cannot be undone. Runs started here stay."
          action="Delete"
          run={async () => {
            left.current = (await deleteChat({ path: { chat_id: deleting.id } })).data.files_left
          }}
          onDone={async () => {
            const deleted = deleting
            setDeleting(null)
            if (deleted.id === current) await navigate({ to: "/", search: { bot: deleted.bot } })
            void refreshBots()
            await queryClient.invalidateQueries({ queryKey: everyCall(listChatsQueryKey()) })
            if (left.current.length > 0) {
              toast.add({
                type: "warning",
                title: "Some of the chat's files stayed on the server",
                description: left.current.join("\n"),
              })
            }
          }}
          done="Chat deleted"
        />
      )}
    </>
  )
}
