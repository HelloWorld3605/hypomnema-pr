import { Link } from "@tanstack/react-router"
import {
  defaultRangeExtractor,
  observeElementRect,
  useVirtualizer,
  type Range,
} from "@tanstack/react-virtual"
import { CircleCheck, ChevronRight, Inbox, Search, Settings } from "lucide-react"
import {
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type RefObject,
} from "react"

import { ErrorAlert } from "@/components/error-alert"
import { PageHeader, PageHeading } from "@/components/page-header"
import { Button, buttonVariants } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Kbd } from "@/components/ui/kbd"
import { Spinner } from "@/components/ui/spinner"
import { mainBotOf } from "@/features/bots/bots-state"
import { useBotNames, useBots } from "@/features/bots/use-bots"
import { useIsMobile } from "@/hooks/use-mobile"
import { cn } from "@/lib/utils"

import { CommandMenu } from "./command-menu"
import { InboxDetail } from "./inbox-detail"
import { FilterChips, InboxFilterButton } from "./inbox-filter"
import { InboxRow } from "./inbox-row"
import { useSeen } from "./inbox-seen"
import { ScanNow } from "./scan-now"
import {
  actionsOf,
  firstWaiting,
  fold,
  foldedByDefault,
  fromText,
  groupIds,
  groupNames,
  groupOf,
  groupRows,
  matches,
  nextAfter,
  noFilter,
  noProject,
  projectOfRow,
  sourceOf,
  todayCounts,
  type Filter,
  type GroupId,
  type Row,
} from "./inbox-state"
import { ProjectFilter } from "./project-filter"
import { useInbox, useProjects } from "./use-inbox"
import { useKeptChats, type KeptChats } from "./use-origin"
import { useRowActions } from "./use-row-actions"

// tick is how often the page's own clock moves, for due dates, snoozes coming back and "5m ago".
const tick = 30_000

// Virtualize the inbox list when more than 40 rows are visible across open groups, keeping small lists zero-overhead
// while bounding DOM size for large inboxes (issue #2229; Orca's activity-thread-list-pane.tsx:35-38,200-243).
const inboxVirtualizeThreshold = 40
const inboxFallbackViewport = { width: 520, height: 600 }

const observeInboxListRect: typeof observeElementRect = (instance, cb) =>
  observeElementRect(instance, (rect) => {
    cb(rect.height > 0 ? rect : inboxFallbackViewport)
  })

type VirtualInboxEntry =
  | { kind: "header"; key: string; group: GroupId }
  | { kind: "row"; key: string; group: GroupId; row: Row }
  | { kind: "more"; key: string; group: GroupId; hidden: number; open: boolean }

function findRowTrigger(container: HTMLElement, key: string): HTMLButtonElement | null {
  for (const el of container.querySelectorAll<HTMLElement>("[data-key]")) {
    if (el.dataset.key === key) {
      return el.querySelector<HTMLButtonElement>("[data-inbox-row-trigger]")
    }
  }

  return null
}

function useClock() {
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), tick)

    return () => window.clearInterval(timer)
  }, [])

  return now
}

// editable says a key goes to a field, a menu or a dialog, not to the list's keys.
function editable(target: EventTarget | null) {
  return (
    target instanceof HTMLElement &&
    (target.isContentEditable ||
      ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName) ||
      !!target.closest("[role=dialog],[role=menu],[role=alertdialog]"))
  )
}

// chatOf is the kept chat's name a row's Zalo, WhatsApp or Telegram source is in, for the search.
function chatOf(row: Row, chats: KeptChats) {
  if (row.kind !== "todo" || !row.todo.source.id) return undefined

  return chats.get(`${sourceOf(row)}:${row.todo.source.id}`)?.name
}

// InboxScreen is the Inbox (issue #1093): on a computer the list on the left and the selected item on the right, as
// Chatwoot's conversation list beside the open conversation (ConversationView.vue), the first item of Needs you open
// when none is chosen (issue #1110); on a phone one pane at a time, the item full screen with a way back. The list is in groups, Needs you first, each folding, after Orca's Items
// tab. j and k move, e marks done and c copies the draft, after Orca's item chords (use-bot-item-chords.ts: step
// to the previous or next item, never from a field); Escape goes back to the list on a phone. ⌘K or Ctrl+K opens the
// command menu on the selected item (issue #1157).
export function InboxScreen({
  selected: chosen,
  onSelect,
}: {
  selected?: string
  onSelect: (key: string | undefined) => void
}) {
  const now = useClock()
  const phone = useIsMobile()
  const { rows, loading, error } = useInbox(now)
  const bots = useBots()
  const botName = useBotNames()
  const chats = useKeptChats()
  const projectList = useProjects().data
  const projects = projectList ?? []
  const { unread, markSeen } = useSeen()
  const [wanted, setFilter] = useState<Filter>(noFilter)
  // A department removed in the sidebar while the Inbox shows it is no project any more: every project is shown.
  const filter = useMemo(() => {
    const p = wanted.project
    const gone =
      !!projectList && p !== null && p !== noProject && !projectList.some((d) => d.id === p)

    return gone ? { ...wanted, project: null } : wanted
  }, [wanted, projectList])
  const [open, setOpen] = useState<Record<GroupId, boolean>>(
    () =>
      Object.fromEntries(groupIds.map((g) => [g, !foldedByDefault.has(g)])) as Record<
        GroupId,
        boolean
      >,
  )
  const [more, setMore] = useState<Partial<Record<GroupId, boolean>>>({})
  const [focusedKey, setFocusedKey] = useState<string | undefined>(undefined)
  const listRef = useRef<HTMLDivElement>(null)
  const scrollToKeyRef = useRef<((key: string) => void) | null>(null)
  const pendingFocusKeyRef = useRef<string | null>(null)

  const shown = useMemo(
    () => rows.filter((r) => matches(r, filter, fromText(r, { chat: chatOf(r, chats) }, botName))),
    [rows, filter, botName, chats],
  )
  const groups = useMemo(() => groupRows(shown, now), [shown, now])
  // How many rows each project has, and how many have none, for the project filter.
  const counts = useMemo(() => {
    const n: Record<string, number> = {}
    for (const r of rows) {
      const p = projectOfRow(r) ?? noProject
      n[p] = (n[p] ?? 0) + 1
    }

    return n
  }, [rows])
  const mainBot = mainBotOf(bots.data)
  // On a computer, the first item of Needs you is open when none is chosen, as OpenMausBot's InboxPanel keeps an item
  // open (InboxPanel.tsx:47-56); a phone shows the list first.
  const selected = chosen ?? (phone ? undefined : firstWaiting(groups))
  const folds = useMemo(
    () =>
      Object.fromEntries(
        groupIds.map((g) => [g, fold(groups[g], { open: !!more[g], selected })]),
      ) as Record<GroupId, ReturnType<typeof fold>>,
    [groups, more, selected],
  )
  // order is every row on screen, top to bottom: what j and k step through and where the selection moves on to.
  const order = groupIds.flatMap((g) => (open[g] ? folds[g].visible.map((r) => r.key) : []))
  const virtualize = order.length > inboxVirtualizeThreshold
  // Roving tabindex: a single Tab stop for the inbox list (rakazo sidebar-roster.tsx, t3code ComposerModelEffort.tsx).
  const activeKey =
    focusedKey && order.includes(focusedKey)
      ? focusedKey
      : selected && order.includes(selected)
        ? selected
        : order[0]

  useLayoutEffect(() => {
    const pending = pendingFocusKeyRef.current
    const container = listRef.current
    if (!pending || !container) return
    const next = findRowTrigger(container, pending)
    if (!next) return
    pendingFocusKeyRef.current = null
    next.focus()
  }, [activeKey, virtualize])

  const handleRowKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") return
    const container = listRef.current
    if (!container || order.length === 0) return
    const currentKey = e.currentTarget.closest<HTMLElement>("[data-key]")?.dataset.key
    const idx = currentKey ? order.indexOf(currentKey) : -1
    if (idx < 0) return
    let nextIdx = idx
    if (e.key === "ArrowDown") nextIdx = Math.min(order.length - 1, idx + 1)
    else if (e.key === "ArrowUp") nextIdx = Math.max(0, idx - 1)
    else if (e.key === "Home") nextIdx = 0
    else if (e.key === "End") nextIdx = order.length - 1
    const nextKey = order[nextIdx]
    if (!nextKey) return
    e.preventDefault()
    setFocusedKey(nextKey)
    if (virtualize) {
      scrollToKeyRef.current?.(nextKey)
      const next = findRowTrigger(container, nextKey)
      if (next) {
        pendingFocusKeyRef.current = null
        next.focus()
      } else {
        pendingFocusKeyRef.current = nextKey
      }
      return
    }
    const next = findRowTrigger(container, nextKey)
    if (!next) return
    next.focus()
    next.scrollIntoView({ block: "nearest" })
  }
  const current = rows.find((r) => r.key === selected)
  const group = current ? groupOf(current, now) : undefined
  const at = current && group ? groups[group].findIndex((r) => r.key === current.key) : -1
  const position =
    current && group && at >= 0 ? { index: at, count: groups[group].length, group } : null

  useEffect(() => {
    if (current) markSeen(current)
  }, [current, markSeen])

  const select = (key: string | undefined) => onSelect(key)

  // An open item that leaves the list, an Approval or a question answered here or at its source, gives way to the
  // next one in the list as it was, as OpenMausBot's InboxPanel moves on from a line once it is answered
  // (InboxPanel.tsx:47-56, its order ref).
  const was = useRef<string[]>([])
  useEffect(() => {
    if (selected && order.includes(selected)) {
      was.current = order
    } else if (selected && !loading && !current && was.current.includes(selected)) {
      const left = was.current.filter((k) => k === selected || order.includes(k))
      was.current = []
      onSelect(nextAfter(left, selected))
    }
  })
  const actions = useRowActions({
    // After an action on the open item, the next one opens, from the list as it was when the action began.
    after: (row) => {
      if (row.key === selected) select(nextAfter(order, row.key))
    },
    open: (row) => select(row.key),
  })

  const step = (by: -1 | 1) => {
    if (!current || !group) {
      select(order[0])

      return
    }
    const list = groups[group]
    const next = list[at + by]
    if (next) {
      select(next.key)

      return
    }
    // Past a group's end, the next group's first row on screen.
    const i = order.indexOf(current.key)
    const beyond = i >= 0 ? order[i + by] : undefined
    if (beyond) select(beyond)
  }

  const onKeyDown = useEffectEvent((e: KeyboardEvent) => {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || editable(e.target)) return

    switch (e.key) {
      case "j":
        e.preventDefault()
        step(1)
        break
      case "k":
        e.preventDefault()
        step(-1)
        break
      case "e":
        if (current && actionsOf(current, now).includes("done")) {
          e.preventDefault()
          actions.run(current, "done")
        }
        break
      case "c":
        if (current?.kind === "todo" && current.todo.draft) {
          e.preventDefault()
          actions.run(current, "copy")
        }
        break
      case "Escape":
        if (phone && current) {
          e.preventDefault()
          select(undefined)
        }
        break
    }
  })

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => onKeyDown(e)
    window.addEventListener("keydown", onKey)

    return () => window.removeEventListener("keydown", onKey)
  }, [])

  const list = (
    <section
      aria-label="Inbox list"
      className={cn(
        "flex min-h-0 min-w-0 flex-col md:w-[520px] md:shrink-0 md:border-r",
        phone && current ? "hidden" : "flex-1 md:flex-none",
      )}
    >
      <PageHeader className="inbox-topbar" />
      <div className="flex flex-col gap-3 px-3 pt-1 pb-3 sm:px-5">
        {/* The title keeps its width and the search gives way to the filters and the gear (review of #1270:
            at 1280 px the gear pushed the search over the title). */}
        <PageHeading title="Inbox" className="pb-3 md:grid-cols-[auto_minmax(0,1fr)] md:pt-4">
          <div className="flex min-w-0 items-center gap-2">
            <div className="w-52 max-md:flex-1 md:min-w-28">
              <InputGroup>
                <InputGroupAddon>
                  <Search />
                </InputGroupAddon>
                <InputGroupInput
                  type="search"
                  aria-label="Search the Inbox"
                  placeholder="Search…"
                  value={filter.query}
                  onChange={(e) => setFilter({ ...filter, query: e.target.value })}
                />
              </InputGroup>
            </div>
            <InboxFilterButton filter={filter} onFilter={setFilter} />
            <ProjectFilter
              projects={projects}
              counts={counts}
              value={filter.project}
              onChange={(project) => setFilter({ ...filter, project })}
            />
            <ChatsLink />
          </div>
        </PageHeading>
        <ScanNow now={now} />
        <FilterChips filter={filter} onFilter={setFilter} />
      </div>
      <div ref={listRef} className="min-h-0 flex-1 overflow-y-auto px-2 pb-8 sm:px-3">
        {error ? (
          <div className="px-2">
            <ErrorAlert error={error} />
          </div>
        ) : loading ? (
          <div className="flex justify-center py-10">
            <Spinner />
          </div>
        ) : !rows.length ? (
          <Empty>
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <Inbox />
              </EmptyMedia>
              <EmptyTitle>Nothing in the Inbox</EmptyTitle>
              <EmptyDescription>
                What a Bot finds in your messages, what it asks you and what you write down shows
                here.
              </EmptyDescription>
            </EmptyHeader>
          </Empty>
        ) : !shown.length ? (
          <div className="py-8">
            <Empty>
              <EmptyHeader>
                <EmptyTitle>Nothing matches.</EmptyTitle>
                <EmptyDescription>No items match your current search or filters.</EmptyDescription>
              </EmptyHeader>
              <EmptyContent>
                <Button variant="outline" size="sm" onClick={() => setFilter(noFilter)}>
                  Clear filters
                </Button>
              </EmptyContent>
            </Empty>
          </div>
        ) : virtualize ? (
          <VirtualizedInboxList
            scrollRef={listRef}
            scrollToKeyRef={scrollToKeyRef}
            groups={groups}
            open={open}
            folds={folds}
            more={more}
            chats={chats}
            botName={botName}
            now={now}
            selected={selected}
            activeKey={activeKey}
            unread={unread}
            projects={projects}
            onToggleGroup={(g) => setOpen({ ...open, [g]: !open[g] })}
            onToggleMore={(g) => setMore({ ...more, [g]: !more[g] })}
            onSelect={select}
            onAction={(row, action, until) => actions.run(row, action, until)}
            onPriority={(row, priority) => actions.setPriority(row, priority)}
            onFocusKey={setFocusedKey}
            onRowKeyDown={handleRowKeyDown}
          />
        ) : (
          groupIds.map((g) =>
            groups[g].length ? (
              <section key={g} aria-label={groupNames[g]} className="mb-2">
                <button
                  type="button"
                  aria-expanded={open[g]}
                  onClick={() => setOpen({ ...open, [g]: !open[g] })}
                  className="flex w-full items-center gap-1.5 rounded-md px-2 py-1.5 text-xs font-medium text-muted-foreground hover:text-foreground"
                >
                  <ChevronRight
                    className={cn(
                      "size-3.5 transition-transform motion-reduce:transition-none",
                      open[g] && "rotate-90",
                    )}
                    aria-hidden
                  />
                  <span className={cn(g === "needs_you" && "text-needs-you")}>{groupNames[g]}</span>
                  <span className="tabular-nums">{groups[g].length}</span>
                </button>
                {open[g] && (
                  <>
                    <ul className="flex flex-col gap-px">
                      {folds[g].visible.map((row: Row) => (
                        <InboxRow
                          key={row.key}
                          row={row}
                          chats={chats}
                          botName={botName}
                          now={now}
                          selected={row.key === selected}
                          unread={unread(row)}
                          projects={projects}
                          onOpen={() => select(row.key)}
                          onAction={(action, until) => actions.run(row, action, until)}
                          onPriority={(priority) => actions.setPriority(row, priority)}
                          tabIndex={row.key === activeKey ? 0 : -1}
                          onFocus={() => setFocusedKey(row.key)}
                          onKeyDown={handleRowKeyDown}
                        />
                      ))}
                    </ul>
                    {folds[g].folds && (
                      <button
                        type="button"
                        onClick={() => setMore({ ...more, [g]: !more[g] })}
                        className="px-2 py-1.5 text-xs text-link hover:underline"
                      >
                        {more[g] ? "Show less" : `Show ${folds[g].hidden} more`}
                      </button>
                    )}
                  </>
                )}
              </section>
            ) : null,
          )
        )}
      </div>
    </section>
  )

  return (
    <main className="flex min-w-0 flex-1">
      {list}
      {current ? (
        <InboxDetail
          key={current.key}
          row={current}
          now={now}
          position={position}
          phone={phone}
          pending={actions.pending}
          botName={botName}
          mainBot={mainBot}
          chats={chats}
          projects={projects}
          onPriority={(priority) => actions.setPriority(current, priority)}
          onProject={(project) =>
            actions.setProject(
              current,
              project ?? "",
              projects.find((p) => p.id === project)?.name ?? "",
            )
          }
          onBack={() => select(undefined)}
          onStep={step}
          onAction={(action, until) => actions.run(current, action, until)}
          onAnswered={() => {
            if (current.key === selected) select(nextAfter(order, current.key))
          }}
          onSaveDraft={(draft, onSaved) => actions.saveDraft(current, draft, onSaved)}
        />
      ) : (
        !phone && <NothingWaits rows={rows} now={now} loading={loading} />
      )}
      <CommandMenu
        item={current}
        rows={rows}
        projects={projects}
        handName={mainBot ? botName(mainBot) : "Hypo"}
        now={now}
        commands={{
          priority: actions.setPriority,
          project: actions.setProject,
          hand: (row) => actions.hand(row, mainBot, mainBot ? botName(mainBot) : "Hypo"),
          action: actions.run,
          jump: (key) => select(key),
        }}
      />
    </main>
  )
}

// VirtualizedInboxList flattens group headers, visible rows, and "Show more" buttons into one TanStack Virtual list
// when the visible row count exceeds inboxVirtualizeThreshold, keeping the focused and selected rows mounted in
// rangeExtractor so keyboard navigation never loses focus (issue #2229; Orca activity-thread-list-pane.tsx:200-243).
function VirtualizedInboxList({
  scrollRef,
  scrollToKeyRef,
  groups,
  open,
  folds,
  more,
  chats,
  botName,
  now,
  selected,
  activeKey,
  unread,
  projects,
  onToggleGroup,
  onToggleMore,
  onSelect,
  onAction,
  onPriority,
  onFocusKey,
  onRowKeyDown,
}: {
  scrollRef: RefObject<HTMLDivElement | null>
  scrollToKeyRef: RefObject<((key: string) => void) | null>
  groups: Record<GroupId, Row[]>
  open: Record<GroupId, boolean>
  folds: Record<GroupId, ReturnType<typeof fold>>
  more: Partial<Record<GroupId, boolean>>
  chats: KeptChats
  botName: (id: string) => string
  now: number
  selected: string | undefined
  activeKey: string | undefined
  unread: (row: Row) => boolean
  projects: { id: string; name: string }[]
  onToggleGroup: (g: GroupId) => void
  onToggleMore: (g: GroupId) => void
  onSelect: (key: string) => void
  onAction: (
    row: Row,
    action: Parameters<typeof InboxRow>[0]["onAction"] extends (a: infer A, u?: number) => void
      ? A
      : never,
    until?: number,
  ) => void
  onPriority: (row: Row, priority: number) => void
  onFocusKey: (key: string) => void
  onRowKeyDown: (e: React.KeyboardEvent<HTMLButtonElement>) => void
}) {
  const entries = useMemo<VirtualInboxEntry[]>(() => {
    const list: VirtualInboxEntry[] = []
    for (const g of groupIds) {
      if (!groups[g].length) continue
      list.push({ kind: "header", key: `header:${g}`, group: g })
      if (!open[g]) continue
      for (const row of folds[g].visible) {
        list.push({ kind: "row", key: row.key, group: g, row })
      }
      if (folds[g].folds) {
        list.push({
          kind: "more",
          key: `more:${g}`,
          group: g,
          hidden: folds[g].hidden,
          open: !!more[g],
        })
      }
    }

    return list
  }, [groups, open, folds, more])

  const activeItemIndex = useMemo(
    () => (activeKey ? entries.findIndex((e) => e.kind === "row" && e.row.key === activeKey) : -1),
    [entries, activeKey],
  )
  const selectedItemIndex = useMemo(
    () => (selected ? entries.findIndex((e) => e.kind === "row" && e.row.key === selected) : -1),
    [entries, selected],
  )

  const getItemKey = useCallback(
    (index: number) => entries[index]?.key ?? `__stale_${index}`,
    [entries],
  )
  const estimateSize = useCallback(
    (index: number) => (entries[index]?.kind === "row" ? 64 : 32),
    [entries],
  )
  const rangeExtractor = useCallback(
    (range: Range) => {
      const indexes = new Set(defaultRangeExtractor(range))
      if (activeItemIndex >= 0) indexes.add(activeItemIndex)
      if (selectedItemIndex >= 0) indexes.add(selectedItemIndex)

      return Array.from(indexes).sort((a, b) => a - b)
    },
    [activeItemIndex, selectedItemIndex],
  )

  // TanStack Virtual hands back functions the React Compiler cannot memoize.
  // oxlint-disable-next-line react/incompatible-library
  const virtualizer = useVirtualizer({
    count: entries.length,
    getScrollElement: () => scrollRef.current,
    estimateSize,
    getItemKey,
    initialRect: inboxFallbackViewport,
    measureElement: (element) => {
      const height = element.getBoundingClientRect().height
      if (height > 0) return height
      const index = Number.parseInt(element.getAttribute("data-index") ?? "", 10)

      return estimateSize(Number.isNaN(index) ? -1 : index)
    },
    rangeExtractor,
    overscan: 8,
    observeElementRect: observeInboxListRect,
  })

  useLayoutEffect(() => {
    scrollToKeyRef.current = (key: string) => {
      const index = entries.findIndex((entry) => entry.kind === "row" && entry.row.key === key)
      if (index >= 0) virtualizer.scrollToIndex(index, { align: "auto" })
    }

    return () => {
      scrollToKeyRef.current = null
    }
  }, [entries, scrollToKeyRef, virtualizer])

  const lastScrolledSelected = useRef<string | undefined>(undefined)
  useEffect(() => {
    if (!selected || selected === lastScrolledSelected.current) return
    lastScrolledSelected.current = selected
    if (selectedItemIndex >= 0) {
      virtualizer.scrollToIndex(selectedItemIndex, { align: "auto" })
    }
  }, [selected, selectedItemIndex, virtualizer])

  return (
    <div
      data-virtualized="true"
      className="relative w-full"
      style={{ height: virtualizer.getTotalSize() }}
    >
      {virtualizer.getVirtualItems().map((vi) => {
        const entry = entries[vi.index]
        if (!entry) return null

        return (
          <div
            key={entry.key}
            data-index={vi.index}
            ref={virtualizer.measureElement}
            className="absolute inset-x-0 top-0"
            style={{ transform: `translateY(${vi.start}px)` }}
          >
            {entry.kind === "header" ? (
              <button
                type="button"
                aria-expanded={open[entry.group]}
                onClick={() => onToggleGroup(entry.group)}
                className="flex w-full items-center gap-1.5 rounded-md px-2 py-1.5 text-xs font-medium text-muted-foreground hover:text-foreground"
              >
                <ChevronRight
                  className={cn(
                    "size-3.5 transition-transform motion-reduce:transition-none",
                    open[entry.group] && "rotate-90",
                  )}
                  aria-hidden
                />
                <span className={cn(entry.group === "needs_you" && "text-needs-you")}>
                  {groupNames[entry.group]}
                </span>
                <span className="tabular-nums">{groups[entry.group].length}</span>
              </button>
            ) : entry.kind === "more" ? (
              <button
                type="button"
                onClick={() => onToggleMore(entry.group)}
                className="px-2 py-1.5 text-xs text-link hover:underline"
              >
                {entry.open ? "Show less" : `Show ${entry.hidden} more`}
              </button>
            ) : (
              <ul className="flex flex-col pb-px">
                <InboxRow
                  row={entry.row}
                  chats={chats}
                  botName={botName}
                  now={now}
                  selected={entry.row.key === selected}
                  unread={unread(entry.row)}
                  projects={projects}
                  onOpen={() => onSelect(entry.row.key)}
                  onAction={(action, until) => onAction(entry.row, action, until)}
                  onPriority={(priority) => onPriority(entry.row, priority)}
                  tabIndex={entry.row.key === activeKey ? 0 : -1}
                  onFocus={() => onFocusKey(entry.row.key)}
                  onKeyDown={onRowKeyDown}
                />
              </ul>
            )}
          </div>
        )
      })}
    </div>
  )
}

// NothingWaits is the right pane when nothing waits on the owner: it says so, with what the Inbox did today, and the
// keys that move through the list.
function NothingWaits({ rows, now, loading }: { rows: Row[]; now: number; loading: boolean }) {
  if (loading) return <div className="flex-1" />

  const today = todayCounts(rows, now)

  return (
    <div className="flex min-w-0 flex-1 items-center justify-center p-6">
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <CircleCheck />
          </EmptyMedia>
          <EmptyTitle>Nothing waits on you</EmptyTitle>
          <EmptyDescription>
            Today: {today.added} added, {today.closed} closed.
          </EmptyDescription>
          <EmptyDescription>
            <Kbd>j</Kbd> and <Kbd>k</Kbd> move, <Kbd>e</Kbd> marks done, <Kbd>c</Kbd> copies the
            draft, <Kbd>⌘K</Kbd> opens the commands.
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    </div>
  )
}

// ChatsLink is the gear that opens which chats the secretary reads (issue #1270), as the Meetings page's gear opens
// the meetings' settings (#1121; meetings-screen.tsx SettingsLink).
function ChatsLink() {
  return (
    <Link
      to="/inbox/chats"
      aria-label="Chats the secretary reads"
      title="Chats the secretary reads"
      className={buttonVariants({ variant: "outline", size: "icon" })}
    >
      <Settings aria-hidden />
    </Link>
  )
}
