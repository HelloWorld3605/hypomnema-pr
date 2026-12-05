import { Link } from "@tanstack/react-router"
import { CircleDashed } from "lucide-react"
import { type DragEvent, type ReactNode, useState } from "react"

import "@/api/client"
import type { Chat } from "@/api/generated/types.gen"
import { usePending } from "@/features/approvals/use-approvals"
import { usePendingConnectionRequests } from "@/features/approvals/use-connection-requests"
import { AgentAvatar } from "@/components/agent-avatar"
import { useBotName, useBots, useReorderBots } from "@/features/bots/use-bots"
import {
  useCreateDepartment,
  useDepartments,
  useReorderDepartments,
} from "@/features/bots/use-departments"
import { setDragged, tabDrag } from "@/features/workbench/use-grid"
import { useWork } from "@/features/work/use-work"
import { useIsMobile } from "@/hooks/use-mobile"
import { since } from "@/lib/time"
import { said } from "@/lib/said"
import { cn } from "@/lib/utils"

import { BotMenu, MoveItem, SetMainItem } from "./bot-menu"
import { type BotRow, botSections, type DepartmentRows, opensTo, rowChat } from "./bot-rows"
import { ChatMenu } from "./chat-menu"
import { useChat, useChats } from "./chats"
import { useCollapsedDepartments } from "./collapsed-departments"
import { type DepartmentAttention, DepartmentHeader } from "./department-header"
import { DepartmentNameDialog } from "./department-name-dialog"
import { ReorderableList, RowGrab } from "./reorderable-list"
import { SidebarBotThreadsPeek } from "./sidebar-bot-threads-peek"
import { SidebarWorkingStep } from "./sidebar-working-step"
import { workingThreadId } from "./sidebar-working-step-state"
import { type SortableBindings, useSortableBindings } from "./use-sortable-bindings"

// BotList is the sidebar's Bots (issue #361): a row a Bot, which opens its one main chat (issue #471), as
// OpenMausBot's sidebar with its threads hidden (Apache License 2.0, https://github.com/milind-soni/OpenMausBot;
// src/components/Sidebar.tsx BotListItem; src/lib/thread-preferences.ts, showThreads off) and Hermes Desktop's
// Bot Chat. A Bot's other chats are not listed: they open from their cards, questions, approvals and links, and from
// the Bot's page. Every Bot is listed, in the one order the owner sets by dragging its avatar (issue #470), with the
// main Bot first, then each department with its Bots under its header, then the Bots in none, as OpenMausBot's
// sidebar lists its departments (issue #471; src/components/Sidebar.tsx with SidebarSectionHeader). A department
// folds, in this browser only, and moves by its grabber; a Bot moves between departments from its menu. A drag
// stays in its section; a phone shows the order without dragging. Left out of OpenMausBot's: dragging a Bot into
// another department, pausing a department, unread marks and a queued state. A Bot opens
// its main chat, or with none its latest chat (issue #923, bot-rows.ts opensTo); the row's menu makes the chat being
// viewed, when it is the Bot's, its main chat (SetMainItem).
export function BotList({ current }: { current?: string }) {
  const chats = useChats()
  const bots = useBots()
  // The chat being viewed, which may be older than the chats read: the row of its Bot offers to make it the main one.
  const viewed = useChat(current ?? null).data
  // A chat in which pi asked for an approval, or its Bot for a Connection (issue #471, part D), says so here: the
  // owner may not have it open.
  const pending = usePending()
  const requests = usePendingConnectionRequests()
  const waiting = new Set([
    ...(pending.data?.flatMap((a) => (a.chat_id ? [a.chat_id] : [])) ?? []),
    ...(requests.data?.map((r) => r.chat_id) ?? []),
  ])
  const reorder = useReorderBots()
  const departments = useDepartments()
  const reorderDepartments = useReorderDepartments()
  const create = useCreateDepartment()
  const { collapsed, toggle } = useCollapsedDepartments()
  // The Bot whose "New department…" was chosen, which the new department is made with.
  const [newFor, setNewFor] = useState<string | null>(null)
  const phone = useIsMobile()

  const { cards } = useWork()
  const runningPhraseByBot = new Map<string, string>()
  const runningPhraseByChat = new Map<string, string>()
  for (const card of cards) {
    if (card.task.status !== "running") continue
    const line = (card.task.spec.split("\n")[0] ?? "").trim() || card.run.objective.trim()
    if (!line) continue
    if (card.run.chat_id && !runningPhraseByChat.has(card.run.chat_id)) {
      runningPhraseByChat.set(card.run.chat_id, line)
    }
    if (card.run.bot && !runningPhraseByBot.has(card.run.bot)) {
      runningPhraseByBot.set(card.run.bot, line)
    }
  }

  const departmentOf = new Map(bots.data?.map((bot) => [bot.id, bot.department] as const))
  const sections = chats.data && botSections(bots.data ?? [], chats.data, departments.data)

  const item = (row: BotRow, main: boolean, sortable?: SortableBindings) => {
    const busyChat = workingThreadId(opensTo(row.mainChat, row.chats), row.chats)
    const livePhrase =
      (busyChat ? runningPhraseByChat.get(busyChat) : undefined) ?? runningPhraseByBot.get(row.bot)
    return (
      <BotItem
        key={row.bot}
        row={row}
        main={main}
        department={departmentOf.get(row.bot)}
        onNewDepartment={setNewFor}
        sortable={sortable}
        current={current}
        viewed={viewed?.bot === row.bot ? viewed : undefined}
        waiting={waiting}
        livePhrase={livePhrase}
      />
    )
  }

  const section = (rows: BotRow[]) => (
    <ReorderableList ids={rows.map((row) => row.bot)} onReorder={(ids) => reorder.mutate(ids)}>
      {rows.map((row) => (
        <SortableBot key={row.bot} id={row.bot} phone={phone}>
          {(sortable) => item(row, false, sortable)}
        </SortableBot>
      ))}
    </ReorderableList>
  )

  return (
    <nav aria-label="Bots" className="-mx-2 min-h-0 flex-1 overflow-y-auto px-2">
      <p className="px-2.5 pt-2 pb-1 text-xs font-medium text-muted-foreground">Bots</p>
      {sections && (
        <div className="flex flex-col gap-px">
          {sections.main && item(sections.main, true)}
          <ReorderableList
            ids={sections.departments.map((d) => d.department.id)}
            onReorder={(ids) => reorderDepartments.mutate(ids)}
          >
            {sections.departments.map((d) => (
              <SortableBot key={d.department.id} id={d.department.id} phone={phone}>
                {(sortable) => (
                  <section
                    ref={sortable.ref}
                    style={sortable.style}
                    aria-label={d.department.name}
                    className={cn(
                      "flex flex-col gap-px",
                      sortable.dragging && "relative z-10 rounded-md bg-sidebar shadow-md",
                    )}
                  >
                    <DepartmentHeader
                      department={d.department}
                      collapsed={collapsed.has(d.department.id)}
                      attention={attentionOf(d, waiting)}
                      onToggle={() => toggle(d.department.id)}
                      sortable={sortable}
                    />
                    {!collapsed.has(d.department.id) && section(d.rows)}
                  </section>
                )}
              </SortableBot>
            ))}
          </ReorderableList>
          {sections.departments.length > 0 && sections.rest.length > 0 && (
            <hr className="mx-2.5 my-1.5 border-sidebar-border" />
          )}
          {section(sections.rest)}
        </div>
      )}
      {newFor !== null && (
        <DepartmentNameDialog
          title="New department"
          action="Make"
          pending={create.isPending}
          error={create.error}
          onSave={(name) =>
            create.mutate(
              { name, bots: [newFor] },
              {
                onSuccess: () => {
                  setNewFor(null)
                  said("Department made")
                },
              },
            )
          }
          onClose={() => {
            setNewFor(null)
            create.reset()
          }}
        />
      )}
    </nav>
  )
}

// attentionOf is what a folded department's header shows of its Bots: how many have a chat that waits on the owner,
// and whether one works.
function attentionOf(d: DepartmentRows, waiting: ReadonlySet<string>): DepartmentAttention {
  return {
    needsYou: d.rows.filter((row) => row.chats.some((c) => waiting.has(c.id))).length,
    working: d.rows.some((row) => row.chats.some((c) => c.working)),
  }
}

// SortableBot ties a Bot's row, or a department, to its list's order; a phone shows the order without dragging.
function SortableBot({
  id,
  phone,
  children,
}: {
  id: string
  phone: boolean
  children: (sortable: SortableBindings) => ReactNode
}) {
  return children(useSortableBindings(id, phone))
}

function BotItem({
  row,
  main,
  department,
  onNewDepartment,
  sortable,
  current,
  viewed,
  waiting,
  livePhrase,
}: {
  row: BotRow
  main: boolean
  department?: string
  onNewDepartment: (bot: string) => void
  sortable?: SortableBindings
  current?: string
  // The chat being viewed, when it is this Bot's.
  viewed?: Chat
  waiting: Set<string>
  livePhrase?: string
}) {
  const { bot, chats } = row
  // The row is the Bot's id; it is shown by its name, which may change (issue #466).
  const name = useBotName(bot)
  // The chat the Bot opens to: its main chat, or with none its latest (bot-rows.ts opensTo).
  const home = opensTo(row.mainChat, chats)
  const homeChat = chats.find((c) => c.id === home)
  // That chat, or the chat that waits on the owner when it does not (bot-rows.ts rowChat).
  const target = rowChat(row, waiting)
  const needsYou = chats.some((c) => waiting.has(c.id))
  const working = chats.some((c) => c.working)
  const workingChatId = workingThreadId(home, chats)
  // The Bot's row stands for every chat of the Bot that is open, as OpenMausBot's aria-current.
  const here =
    current !== undefined &&
    (current === row.mainChat || current === viewed?.id || chats.some((c) => c.id === current))
  // Set as main chat, on the chat being viewed (issue #923), as OpenMausBot's Bot menu offers it on the thread open
  // (src/components/SidebarBotMenu.tsx setMain): none on a Routine's chat or a Lark chat, which are never a main chat.
  const setMain = viewed && !viewed.routine && !viewed.channel && (
    <SetMainItem bot={bot} chat={viewed.id} isMain={viewed.id === row.mainChat} />
  )
  // Every Bot but the main one has a menu, to move it between departments; a Bot with a chat it opens to has that chat's too, and a Bot
  // whose chat is viewed has Set as main chat.
  const hasMenu = Boolean(homeChat) || !main || Boolean(setMain)
  const rowActionReveal =
    "transition-opacity motion-reduce:transition-none md:pointer-events-none md:opacity-0 md:group-focus-within/bot:pointer-events-auto md:group-focus-within/bot:opacity-100 md:group-hover/bot:pointer-events-auto md:group-hover/bot:opacity-100 md:has-[[data-popup-open]]:pointer-events-auto md:has-[[data-popup-open]]:opacity-100"
  const menuPlace = cn("absolute end-1 top-2", rowActionReveal)
  const peekPlace = cn("absolute top-2", hasMenu ? "end-7 max-md:end-8" : "end-1", rowActionReveal)

  const face = (
    <span className="relative flex">
      <AgentAvatar name={name} working={working} className="size-9" />
      {/* OpenMausBot's status dots, at the avatar's foot: needs you before working (L744-761). */}
      {needsYou ? (
        <span
          data-testid="needs-you-dot"
          className="absolute -right-0.5 -bottom-0.5 flex size-4 items-center justify-center rounded-full border-2 border-sidebar bg-needs-you text-[10px] leading-none font-black text-sidebar"
          aria-hidden
        >
          !
        </span>
      ) : working ? (
        <span
          data-testid="working-dot"
          className="absolute -right-0.5 -bottom-0.5 size-2.5 rounded-full border-2 border-sidebar bg-running"
          aria-hidden
        />
      ) : null}
    </span>
  )

  return (
    <div
      ref={sortable?.ref}
      style={sortable?.style}
      className={cn(sortable?.dragging && "relative z-10 rounded-md bg-sidebar shadow-md")}
    >
      <div className="group/bot relative">
        <Link
          {...(target
            ? { to: "/chats/$chatId", params: { chatId: target } }
            : { to: "/", search: { bot } })}
          // The row carries the chat it opens to the grid (issue #235).
          {...(home ? chatDrag(home) : { draggable: false })}
          aria-current={here ? "page" : undefined}
          className={cn(
            "flex min-h-[52px] w-full items-center gap-3 rounded-lg px-2.5 py-1.5 text-left outline-none select-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
            here
              ? "bg-sidebar-row-active [:root:not(.dark)_&]:ring-1 [:root:not(.dark)_&]:ring-sidebar-border/70 [:root:not(.dark)_&]:ring-inset"
              : "group-hover/bot:bg-sidebar-row-hover",
            sortable?.dragging && "bg-sidebar-row-hover",
            // Room for the row's peek trigger and menu, always shown on a phone (issue #503, #2187).
            hasMenu ? "max-md:pe-16" : "max-md:pe-9",
          )}
        >
          {/* The avatar's place: the avatar is drawn over it, outside the link, so that it can be the handle that
              moves the Bot while the row keeps its own drag to the grid (issue #470). */}
          <span className="size-9 shrink-0" aria-hidden />
          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span className="flex items-center gap-2">
              <span
                className={cn(
                  "min-w-0 flex-1 truncate text-sm leading-5 text-foreground",
                  needsYou ? "font-semibold" : "font-medium",
                )}
              >
                {name}
              </span>
              <span className="flex shrink-0 items-center gap-1.5 text-xs text-secondary-label tabular-nums transition-opacity motion-reduce:transition-none md:group-focus-within/bot:opacity-0 md:group-hover/bot:opacity-0 md:group-has-[[data-popup-open]]/bot:opacity-0">
                {homeChat ? since(homeChat.updated_at) : null}
                {needsYou && (
                  <span
                    data-testid="attention-dot"
                    aria-hidden
                    className="size-2 shrink-0 rounded-full bg-needs-you"
                  />
                )}
              </span>
            </span>
            <span className="truncate text-xs leading-4 text-muted-foreground">
              <RowStatus
                chat={homeChat}
                hasHome={Boolean(home)}
                needsYou={needsYou}
                working={working}
                workingChatId={workingChatId}
                livePhrase={livePhrase}
              />
            </span>
          </span>
        </Link>
        {/* Hermes's avatar that turns into a grabber when pointed at or focused (chrome.tsx SidebarRowGrab); the
            main Bot, always first, and a phone have none, and their avatar lets a press through to the row. */}
        {sortable && !sortable.disabled ? (
          <RowGrab
            ariaLabel={`Move ${name}`}
            dragging={sortable.dragging}
            dragHandleProps={sortable.dragHandleProps}
            className="absolute start-2.5 top-1/2 size-9 -translate-y-1/2"
          >
            {face}
          </RowGrab>
        ) : (
          <span className="pointer-events-none absolute start-2.5 top-1/2 flex -translate-y-1/2">
            {face}
          </span>
        )}
        {/* Click-only 3-thread peek popover (issue #2187), after OpenMausBot's SidebarBotThreadsPeek. */}
        <SidebarBotThreadsPeek
          bot={bot}
          name={name}
          row={row}
          current={current}
          waiting={waiting}
          className={peekPlace}
        />
        {/* The row's menu, as OpenMausBot's Bot row has an actions button: Set as main chat (issue #923), Move to
            department (issue #471), and, on a Bot with a chat it opens to, that chat's Delete (issue #503). Shown on hover
            or focus, always on a phone. */}
        {homeChat ? (
          <ChatMenu
            chat={homeChat}
            current={homeChat.id === current}
            label={`Actions for ${name}`}
            className={menuPlace}
          >
            {(setMain || !main) && (
              <>
                {setMain}
                {!main && (
                  <MoveItem bot={bot} department={department} onNewDepartment={onNewDepartment} />
                )}
              </>
            )}
          </ChatMenu>
        ) : (
          hasMenu && (
            <BotMenu name={name} className={menuPlace}>
              {setMain}
              {!main && (
                <MoveItem bot={bot} department={department} onNewDepartment={onNewDepartment} />
              )}
            </BotMenu>
          )
        )}
      </div>
    </div>
  )
}

// RowStatus is line 2 of a Bot's row (Rakazo sidebar-roster.tsx:459-533): live status when the Bot needs the owner
// or is actively working (with OpenMausBot's 5s anti-flicker SidebarWorkingStep), reverting to its main chat's
// last-message preview when idle.
function RowStatus({
  chat,
  hasHome,
  needsYou,
  working,
  workingChatId,
  livePhrase,
}: {
  chat?: Chat
  hasHome: boolean
  needsYou: boolean
  working: boolean
  workingChatId?: string
  livePhrase?: string
}) {
  if (needsYou) return <span className="font-semibold text-needs-you">Needs you</span>
  if (working) {
    return (
      <span className="inline-flex max-w-full min-w-0 items-center gap-1 font-semibold text-running">
        <CircleDashed
          className="size-3 shrink-0 animate-spin [animation-duration:3s] motion-reduce:animate-none"
          aria-hidden
        />
        <SidebarWorkingStep
          chatId={workingChatId}
          working={working}
          phrase={livePhrase}
          fallback="Working…"
        />
      </span>
    )
  }

  return chat ? chat.last_line || chat.title : hasHome ? null : "No chat yet"
}

// A chat is dragged onto an open chat, or a pane of the grid, to be shown beside it (issue #235).
function chatDrag(chat: string) {
  return {
    onDragStart: (event: DragEvent<HTMLAnchorElement>) => {
      event.dataTransfer.effectAllowed = "move"
      event.dataTransfer.setData(tabDrag, `chat:${chat}`)
      setDragged({ tab: { kind: "chat", chat }, from: null })
    },
    onDragEnd: () => setDragged(null),
  }
}
