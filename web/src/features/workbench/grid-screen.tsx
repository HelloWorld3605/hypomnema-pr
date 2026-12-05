import { useNavigate } from "@tanstack/react-router"
import { Maximize2, Minimize2, X } from "lucide-react"
import { useState } from "react"

import "@/api/client"
import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { AppSidebar } from "@/features/shell/app-shell"
import { useChat } from "@/features/shell/chats"
import { PageHeader } from "@/components/page-header"
import { cn } from "@/lib/utils"

import { GridDrop } from "./grid-drop"
import { gridAreas, gridPanes } from "./grid-layout"
import { alone, dropTab, openAllBeside, withoutPane, type Bench } from "./moves"
import { BackToMainChat } from "./back-to-main"
import { frontChat, frontOf, hasTab, openTab, tabKey, type Pane } from "./pane"
import { PaneView, type Beside } from "./pane-view"
import {
  latestBench,
  newPaneId,
  setBench,
  setPane,
  soloId,
  useBench,
  useGridOffered,
} from "./use-grid"

// GridScreen is several panes on one screen (issue #235), as Omnigent's grid of sessions (web/src/grid, Apache
// License 2.0): up to four, two rows by two columns. A pane is a group of tabs, as in Orca: a tab dropped on a
// pane's side makes a new pane there, one dropped in its middle joins it, and a pane left with no tab leaves the
// grid. A pane can fill the screen for a while, or leave the grid. With one pane left that has a chat, there is no
// grid any more, and that chat's page shows the pane. The grid is kept in this browser, and is not offered on a
// phone.
export function GridScreen() {
  const bench = useBench()
  const offered = useGridOffered()
  const navigate = useNavigate()
  const [full, setFull] = useState<string | null>(null)
  // The pane the owner last pointed at or moved the focus into (issue #923): the chat in front of it is the one
  // being viewed, which the sidebar's Set as main chat acts on; the first pane until then.
  const [used, setUsed] = useState<string | null>(null)

  if (!offered || bench === null) {
    return (
      <>
        <AppSidebar />
        <main className="flex min-w-0 flex-1 flex-col">
          <PageHeader title="Grid" />
          <p className="m-auto max-w-sm px-6 text-center text-sm text-muted-foreground">
            {offered
              ? "No grid is kept in this browser. Open a chat and drag another chat from the sidebar onto it."
              : "The grid needs a desktop's screen. Open a chat from the menu."}
          </p>
        </main>
      </>
    )
  }

  // commit keeps what a change made of the grid. One pane with a chat is not a grid: it is that chat's page.
  const commit = (next: Bench | null) => {
    if (full !== null && !(next && gridPanes(next.layout).includes(full))) setFull(null)
    if (next === null) {
      setBench(null)
      void navigate({ to: "/" })

      return
    }

    const chat = alone(next)
    if (chat === null) {
      setBench(next)

      return
    }

    setPane(soloId(chat), next.panes[next.layout as string] ?? null)
    setBench(null)
    void navigate({ to: "/chats/$chatId", params: { chatId: chat } })
  }

  // The panes are one list keyed by their ids, each in its place of the grid, as Omnigent's: a pane added or taken
  // off moves the others without making them again, so that a phone or a browser watched in one stays connected
  // (issue #597).
  const draw = ({ pane: node, area }: { pane: string; area: string }) => (
    <GridPane
      key={node}
      id={node}
      area={area}
      pane={bench.panes[node] ?? { tabs: [], active: "" }}
      full={full === node}
      onUse={() => setUsed(node)}
      onFull={() => setFull(full === node ? null : node)}
      onRemove={() => commit(withoutPane(bench, node))}
      beside={{
        open: (...tabs) => {
          const last = tabs.at(-1)
          if (last === undefined) return

          // From the grid as kept now: another pane may have opened a tab beside it in this same update.
          const next = openAllBeside(latestBench() ?? bench, node, tabs, newPaneId)
          // A pane filling the screen gives way to the pane the tab opened in, so that it is seen.
          const at = gridPanes(next.layout).find((id) => next.panes[id]?.active === tabKey(last))
          if (full !== null && at !== full) setFull(null)
          commit(next)
        },
        has: (key) =>
          gridPanes(bench.layout).some((id) => {
            const pane = bench.panes[id]

            return pane !== undefined && hasTab(pane, key)
          }),
      }}
      onChange={(next) =>
        commit(
          next === null
            ? withoutPane(bench, node)
            : { ...bench, panes: { ...bench.panes, [node]: next } },
        )
      }
      drop={
        <GridDrop
          takes={(dragged, zone) => dropTab(bench, node, zone, dragged, "new") !== null}
          onDrop={(dragged, zone) => {
            const next = dropTab(bench, node, zone, dragged, newPaneId())
            if (next !== null) commit(next)
          }}
        />
      }
    />
  )

  const placed = gridPanes(bench.layout)
  const usedPane = bench.panes[used !== null && placed.includes(used) ? used : (placed[0] ?? "")]
  const viewed = usedPane ? frontChat(usedPane) : null

  return (
    <>
      <AppSidebar currentChat={viewed ?? undefined} />
      <main
        aria-label="Grid of chats"
        className="relative grid min-w-0 flex-1 grid-cols-2 grid-rows-2 gap-1.5 p-1.5"
      >
        {gridAreas(bench.layout).map(draw)}
      </main>
    </>
  )
}

function GridPane({
  id,
  area,
  pane,
  full,
  onUse,
  onFull,
  onRemove,
  onChange,
  beside,
  drop,
}: {
  id: string
  area: string
  pane: Pane
  full: boolean
  onUse: () => void
  onFull: () => void
  onRemove: () => void
  onChange: (next: Pane | null) => void
  beside: Beside
  drop: React.ReactNode
}) {
  // The pane is named by its tab in front.
  const front = frontOf(pane)
  const chat = front?.kind === "chat" ? front.chat : null
  const info = useChat(chat)
  const title =
    front?.kind === "chat"
      ? (info.data?.title ?? "Chat")
      : front?.kind === "draft"
        ? "New chat"
        : front?.kind === "phone"
          ? "Phone"
          : "Browser"

  return (
    <section
      aria-label={title}
      className={cn(
        "relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-lg border bg-background",
        // A pane alone on the screen lies over the others, which stay as they are underneath.
        full && "absolute inset-1.5 z-20",
      )}
      // A pane filling the screen is placed by the grid's padding, not its area.
      style={full ? undefined : { gridArea: area }}
      onPointerDownCapture={onUse}
      onFocusCapture={onUse}
    >
      <PanelErrorBoundary name={title} resetKey={pane.active}>
        <PaneView
          id={id}
          pane={pane}
          onChange={onChange}
          beside={beside}
          end={
            <>
              {/* Back to main chat opens the main chat of the Bot of the chat in front in this pane (issue #923). */}
              <BackToMainChat
                chatId={chat}
                onBack={(main) => onChange(openTab(pane, { kind: "chat", chat: main }))}
              />
              <PaneButton label={full ? "Back to the grid" : "Full screen"} onClick={onFull}>
                {full ? <Minimize2 /> : <Maximize2 />}
              </PaneButton>
              <PaneButton label="Remove from the grid" onClick={onRemove}>
                <X />
              </PaneButton>
            </>
          }
        />
      </PanelErrorBoundary>
      {drop}
    </section>
  )
}

function PaneButton({
  label,
  onClick,
  children,
}: {
  label: string
  onClick: () => void
  children: React.ReactNode
}) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={<Button variant="ghost" size="icon-xs" aria-label={label} onClick={onClick} />}
      >
        {children}
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  )
}
