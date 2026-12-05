import { Link } from "@tanstack/react-router"
import { ExternalLink } from "lucide-react"
import type { RefObject } from "react"

import { AgentAvatar } from "@/components/agent-avatar"
import { ModelMark } from "@/components/icons/model-mark"
import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import { buttonVariants } from "@/components/ui/button"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { useModels } from "@/features/agents/use-profiles"
import { BotRoutines } from "@/features/routines/bot-routines"
import { useIsMobile } from "@/hooks/use-mobile"

import { BotAccess } from "./bot-access"
import { BotRepos } from "./bot-repos"
import { BotForm } from "./bot-screen"
import { draftOf, modelLine } from "./bots-state"
import { useBot } from "./use-bots"

// BotDrawer inspects and edits the active Bot inline beside the live chat (issue #2180), without navigating away
// from /chats/$chatId.
// From:
// - Rakazo (apps/web/src/pages/shell/chat/chat-header.tsx:70-99, side-panel.tsx:18-88): right-side Bot settings
//   panel toggled from the chat header, closed on Escape.
// - OpenMausBot (src/components/bot-panel/PanelShell.tsx:24-100): tabbed Bot inspector panel with explicit focus
//   handoff back to its trigger on close.
export function BotDrawer({
  botId,
  botName,
  open,
  onOpenChange,
  finalFocus,
}: {
  botId: string
  botName: string
  open: boolean
  onOpenChange: (open: boolean) => void
  finalFocus?: RefObject<HTMLElement | null>
}) {
  const isMobile = useIsMobile()

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side={isMobile ? "bottom" : "right"} size="lg" finalFocus={finalFocus}>
        <PanelErrorBoundary name="Bot inspector" resetKey={botId}>
          {open ? (
            <BotDrawerBody botId={botId} botName={botName} onClose={() => onOpenChange(false)} />
          ) : (
            <div className="sr-only">
              <SheetHeader>
                <SheetTitle>{botName}</SheetTitle>
                <SheetDescription>Bot profile and settings</SheetDescription>
              </SheetHeader>
            </div>
          )}
        </PanelErrorBoundary>
      </SheetContent>
    </Sheet>
  )
}

function BotDrawerBody({
  botId,
  botName,
  onClose,
}: {
  botId: string
  botName: string
  onClose: () => void
}) {
  const bot = useBot(botId)
  const models = useModels()
  const b = bot.data
  const displayName = b?.name ?? botName

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div className="shrink-0 border-b pe-9">
        <SheetHeader>
          <div className="flex items-center gap-3">
            <AgentAvatar name={displayName} className="size-9 shrink-0" />
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <SheetTitle>
                <span className="block truncate">{displayName}</span>
              </SheetTitle>
              <SheetDescription>
                {b ? (
                  <span className="flex items-center gap-1.5 truncate text-xs">
                    <ModelMark name={b.model ?? ""} className="size-3.5 shrink-0" />
                    <span className="truncate">
                      {modelLine(b, models.data)}
                      {b.provider ? ` (${b.provider})` : ""}
                    </span>
                  </span>
                ) : (
                  "Bot profile and settings"
                )}
              </SheetDescription>
            </div>
            <Link
              to="/bots/$id"
              params={{ id: botId }}
              onClick={onClose}
              className={buttonVariants({ variant: "ghost", size: "xs" })}
            >
              <ExternalLink className="size-3.5" aria-hidden />
              Open full page
            </Link>
          </div>
        </SheetHeader>
      </div>

      {bot.error ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center text-sm text-muted-foreground">
          <p>This Bot could not be read. It may not exist.</p>
          <Link
            to="/bots/$id"
            params={{ id: botId }}
            onClick={onClose}
            className={buttonVariants({ variant: "outline", size: "sm" })}
          >
            Open full page
          </Link>
        </div>
      ) : !b ? (
        <div className="flex flex-1 items-center justify-center gap-2 p-6 text-sm text-muted-foreground">
          <Spinner />
          <span>Loading…</span>
        </div>
      ) : (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <Tabs defaultValue="overview">
            <div className="sticky top-0 z-10 border-b bg-popover px-4 py-2">
              <TabsList>
                <TabsTrigger value="overview">Overview</TabsTrigger>
                <TabsTrigger value="access">Access &amp; Skills</TabsTrigger>
                <TabsTrigger value="repos">Repos</TabsTrigger>
                <TabsTrigger value="routines">Routines</TabsTrigger>
              </TabsList>
            </div>

            <div className="px-4 py-4">
              <TabsContent value="overview">
                <div className="flex flex-col gap-4">
                  <BotForm
                    key={`${b.id}:overview:${b.updated_at}`}
                    start={draftOf(b)}
                    models={models.data ?? []}
                    stored={b}
                    sections="overview"
                    idPrefix="bot-drawer"
                  />
                </div>
              </TabsContent>

              <TabsContent value="access">
                <div className="flex flex-col gap-5">
                  <BotForm
                    key={`${b.id}:capabilities:${b.updated_at}`}
                    start={draftOf(b)}
                    models={models.data ?? []}
                    stored={b}
                    sections="capabilities"
                    idPrefix="bot-drawer"
                  />
                  <BotAccess bot={b} />
                </div>
              </TabsContent>

              <TabsContent value="repos">
                <div className="flex flex-col gap-4">
                  <BotRepos bot={b} />
                </div>
              </TabsContent>

              <TabsContent value="routines">
                <div className="flex flex-col gap-4">
                  <BotRoutines bot={b.id} />
                </div>
              </TabsContent>
            </div>
          </Tabs>
        </div>
      )}
    </div>
  )
}
