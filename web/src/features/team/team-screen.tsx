import { useNavigate } from "@tanstack/react-router"
import { ArrowRight, ChevronRight, UsersRound } from "lucide-react"
import { useMemo, useState, type ReactNode } from "react"

import type { Chat } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { RuntimeMark } from "@/components/icons/runtime-mark"
import { usePending } from "@/features/approvals/use-approvals"
import { useBots } from "@/features/bots/use-bots"
import { useMachines } from "@/features/machines/use-machines"
import { PageHeader, PageHeading } from "@/components/page-header"
import { useChats } from "@/features/shell/chats"
import { useWork } from "@/features/work/use-work"
import type { Card } from "@/features/work/work-state"
import { useNow } from "@/hooks/use-now"
import { elapsed, since } from "@/lib/time"

import { TeamCanvas } from "./team-canvas"
import {
  botOf,
  buildTeamMapEdges,
  failedTasks,
  listRows,
  ownerQuestions,
  teamBots,
  teamLinks,
  teamMachines,
  teamMapSnapshot,
  type FailedTask,
  type OwnerQuestion,
  type TeamBot,
} from "./team-map"

// TeamScreen is the Team page (issue #262), adapted from OpenMausBot's TeamMapPage (Apache License 2.0, Copyright
// 2026 Milind Soni and OpenMausBot contributors, https://github.com/milind-soni/OpenMausBot at 1a4e4da9f,
// src/components/TeamMapPage.tsx; see web/THIRD_PARTY_NOTICES.md): the map, and under it a collapsible "Who hands
// work to whom" of up to twelve rows (EdgeRow), a row opening the work's thread; the chats read every 3 s while the
// page is visible. Changed: no /team-map endpoint, as every link here is a record the server already serves (the
// Bots, chats, pending Approvals, Tasks with their Runs and questions, machines), kept live by the event stream;
// the questions to the owner come first in the list; a row says its state in words with the duration or the time;
// no composer, departments, Add menu, "Show computers" switch or computers' panel.
export function TeamScreen({
  task,
  onOpenTask,
}: {
  task?: string
  onOpenTask: (taskId: string) => void
}) {
  const navigate = useNavigate()
  const bots = useBots()
  const chats = useChats({ every: 3000 })
  const pending = usePending()
  const machines = useMachines()
  const { cards } = useWork()

  const list = useMemo(() => bots.data ?? [], [bots.data])
  const chatList = useMemo(() => chats.data ?? [], [chats.data])
  const team = useMemo(
    () => teamBots({ bots: list, chats: chatList, approvals: pending.data ?? [], cards }),
    [list, chatList, pending.data, cards],
  )
  const work = useMemo(
    () => teamMachines(machines.data ?? [], cards, chatList),
    [machines.data, cards, chatList],
  )
  const names = useMemo(() => list.map((b) => b.id), [list])
  const links = useMemo(() => teamLinks(work, names), [work, names])
  const questions = useMemo(() => ownerQuestions(cards), [cards])
  const failed = useMemo(() => failedTasks(cards), [cards])
  const reviews = useMemo(
    () =>
      cards.filter(
        (card) =>
          card.run.review_stall?.waiting_for_owner &&
          card.run.review_stall.task_id === card.task.id,
      ),
    [cards],
  )
  const selected = useMemo(() => {
    if (!task) return undefined

    const card = cards.find((c) => c.task.id === task)
    const byId = new Map(chatList.map((c) => [c.id, c]))

    return {
      task,
      bot: card ? botOf(card, byId) : undefined,
      node: card?.task.latest_dispatch?.node_id,
    }
  }, [task, cards, chatList])

  // A Bot opens its main chat (issue #471), else a new chat with it (OpenMausBot's openBot).
  const openBot = (bot: TeamBot) =>
    bot.chat
      ? void navigate({ to: "/chats/$chatId", params: { chatId: bot.chat } })
      : void navigate({ to: "/", search: { bot: bot.id } })
  // A row opens the chat its Run came from, where the work is; a Run with no chat opens the Task.
  const openWork = (chatId: string | undefined, taskId: string) =>
    chatId ? void navigate({ to: "/chats/$chatId", params: { chatId } }) : onOpenTask(taskId)

  return (
    <main className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
      <PageHeader />
      <div className="shrink-0 px-3 pt-1 sm:px-5">
        <PageHeading
          title="Team"
          description="Your Bots and the machines their work runs on. A Bot opens its chat; a Task on a machine opens its details."
        />
      </div>
      {bots.error ? (
        <div className="flex flex-col items-center gap-3 py-10 text-sm text-muted-foreground">
          <p>Couldn&apos;t load the team.</p>
          <Button variant="outline" size="sm" onClick={() => void bots.refetch()}>
            Retry
          </Button>
        </div>
      ) : bots.isPending ? (
        <output
          aria-label="Loading"
          className="m-3 grid flex-1 auto-rows-min grid-cols-1 gap-4 sm:m-5 sm:grid-cols-2 lg:grid-cols-3"
        >
          <span className="sr-only">Loading team</span>
          {[0, 1, 2].map((idx) => (
            <div key={idx} className="flex flex-col gap-3 rounded-xl border bg-card p-4">
              <div className="flex items-center gap-3">
                <div className="flex size-9 shrink-0 overflow-hidden rounded-full">
                  <Skeleton style={{ flex: 1 }} />
                </div>
                <div className="flex flex-1 flex-col gap-1.5">
                  <div className="flex h-4 w-28">
                    <Skeleton style={{ flex: 1 }} />
                  </div>
                  <div className="flex h-3 w-20">
                    <Skeleton style={{ flex: 1 }} />
                  </div>
                </div>
              </div>
              <div className="flex h-3.5 w-full">
                <Skeleton style={{ flex: 1 }} />
              </div>
              <div className="flex h-3.5 w-4/5">
                <Skeleton style={{ flex: 1 }} />
              </div>
            </div>
          ))}
        </output>
      ) : list.length === 0 ? (
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <UsersRound />
            </EmptyMedia>
            <EmptyTitle>No Bots yet</EmptyTitle>
            <EmptyDescription>
              A Bot talks with you in chats and hands work to workers on your machines. Make one on
              the Bots page.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button onClick={() => void navigate({ to: "/bots/new" })}>New Bot</Button>
          </EmptyContent>
        </Empty>
      ) : (
        <>
          <div className="flex min-h-88 flex-1 flex-col">
            <TeamCanvas
              bots={team}
              machines={work}
              links={links}
              selected={selected}
              onOpenBot={openBot}
              onOpenTask={onOpenTask}
            />
          </div>
          <FailedTasks failed={failed} onOpenTask={onOpenTask} />
          <Handoffs
            names={names}
            cards={cards}
            chats={chatList}
            questions={questions}
            reviews={reviews}
            onOpen={openWork}
            onOpenTask={onOpenTask}
          />
        </>
      )}
    </main>
  )
}

const edgeRefreshMs = 30_000

// FailedTasks shows failed Tasks of open Runs in their own collapsible section, separate from "Who hands work
// to whom" so failures are visible in red without crowding out Queued/Running handoffs (issue #2027; Orca
// agent-list-status.ts:21-33; t3code Sidebar.logic.ts:1341-1345).
function FailedTasks({
  failed,
  onOpenTask,
}: {
  failed: FailedTask[]
  onOpenTask: (taskId: string) => void
}) {
  const [open, setOpen] = useState(true)
  if (failed.length === 0) return null

  return (
    <details
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
      className="group shrink-0 border-t px-3 py-2.5 sm:px-5"
    >
      <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 rounded-md py-1 text-sm font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
        <ChevronRight
          className="size-4 text-muted-foreground transition-transform group-open:rotate-90 motion-reduce:transition-none"
          aria-hidden
        />
        Failed
        <Badge variant="destructive">
          <span className="tabular-nums">{failed.length}</span>
        </Badge>
      </summary>
      <ul aria-label="Failed Tasks" className="mt-1.5 max-h-44 overflow-y-auto">
        {failed.map((f) => (
          <Row
            key={f.id}
            testId="team-failed"
            state={<Badge variant="destructive">Failed</Badge>}
            onOpen={() => onOpenTask(f.id)}
            trailing={f.at ? <EdgeSince at={f.at} /> : "–"}
          >
            <RuntimeMark runtime={f.runtime} className="size-4.5" />
            <span className="shrink-0 font-medium">{f.agent}</span>
            <span className="truncate text-muted-foreground" title={f.reason}>
              · {f.title}
              {f.reason ? ` — ${f.reason}` : ""}
            </span>
          </Row>
        ))}
      </ul>
    </details>
  )
}

// Handoffs is OpenMausBot's "Who hands work to whom": what waits on the owner first, then a row per Bot and
// agent pair, up to twelve rows.
function Handoffs({
  names,
  cards,
  chats,
  questions,
  reviews,
  onOpen,
  onOpenTask,
}: {
  names: string[]
  cards: Card[]
  chats: Chat[]
  questions: OwnerQuestion[]
  reviews: Card[]
  onOpen: (chatId: string | undefined, taskId: string) => void
  onOpenTask: (taskId: string) => void
}) {
  // Completed handoffs expire after 24 h; a coarse tick keeps the cutoff fresh without re-rendering TeamScreen.
  const snapshotNow = useNow(cards.length > 0, edgeRefreshMs)
  const edges = useMemo(
    () => buildTeamMapEdges(names, teamMapSnapshot(cards, chats, snapshotNow)),
    [names, cards, chats, snapshotNow],
  )
  const count = questions.length + reviews.length + edges.length
  if (count === 0) return null

  const shownQuestions = questions.slice(0, listRows)
  const shownReviews = reviews.slice(0, listRows - shownQuestions.length)
  const shownEdges = edges.slice(0, listRows - shownQuestions.length - shownReviews.length)

  return (
    // OpenMausBot's own <details>, closed at first so the map has the height: it opens and closes with no state
    // to keep.
    <details className="group shrink-0 border-t px-3 py-2.5 sm:px-5">
      <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 rounded-md py-1 text-sm font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
        <ChevronRight
          className="size-4 text-muted-foreground transition-transform group-open:rotate-90 motion-reduce:transition-none"
          aria-hidden
        />
        Who hands work to whom · <span className="tabular-nums">{count}</span>
      </summary>
      <ul aria-label="Who hands work to whom" className="mt-1.5 max-h-56 overflow-y-auto">
        {shownQuestions.map((q) => (
          <Row
            key={q.id}
            state={<Badge variant="warning">Needs you</Badge>}
            onOpen={() => onOpen(q.chatId, q.taskId)}
            trailing={
              <span className="inline-flex items-center gap-1">
                Answer
                <ArrowRight className="size-3.5" aria-hidden />
              </span>
            }
          >
            <RuntimeMark runtime={q.runtime} className="size-4.5" />
            <span className="shrink-0 font-medium">{q.agent} asks:</span>
            <span className="truncate text-muted-foreground">“{q.text}”</span>
          </Row>
        ))}
        {shownReviews.map(({ run, task, runtime }) => (
          <Row
            key={task.id}
            state={<Badge variant="warning">Waiting for you</Badge>}
            onOpen={() => onOpenTask(task.id)}
            trailing="Review findings"
          >
            <RuntimeMark runtime={runtime} className="size-4.5" />
            <span className="truncate text-muted-foreground" title={task.result}>
              {run.objective} · Review: {run.review_stall?.verdict}
            </span>
          </Row>
        ))}
        {shownEdges.map((edge) => (
          <Row
            key={`${edge.sourceBot}:${edge.targetAgent}`}
            state={
              edge.state === "running" ? (
                <Badge variant="running">Running</Badge>
              ) : edge.state === "queued" ? (
                <Badge variant="outline">Queued</Badge>
              ) : (
                <Badge variant="secondary">Done</Badge>
              )
            }
            onOpen={() => onOpen(edge.chatId, edge.taskId)}
            trailing={
              edge.state === "running" ? (
                edge.since ? (
                  <EdgeElapsed from={edge.since} />
                ) : (
                  "–"
                )
              ) : edge.state === "connected" && edge.lastAt ? (
                <EdgeSince at={edge.lastAt} />
              ) : (
                "–"
              )
            }
          >
            <span className="shrink-0 font-medium">{edge.sourceBot}</span>
            <ArrowRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            <RuntimeMark runtime={edge.runtime} className="size-4.5" />
            <span className="shrink-0 font-medium">{edge.targetAgent}</span>
            <span className="truncate text-muted-foreground">· {edge.objective}</span>
          </Row>
        ))}
      </ul>
    </details>
  )
}

function EdgeElapsed({ from }: { from: string }) {
  const now = useNow()

  return <>{elapsed(from, now)}</>
}

function EdgeSince({ at }: { at: number }) {
  const now = useNow(true, edgeRefreshMs)

  return <>{since(new Date(at).toISOString(), now)}</>
}

// Row is a line of the list that opens what it is about; it is its own design, as a row that opens
// (docs/conventions.md, web client).
function Row({
  testId = "team-handoff",
  state,
  trailing,
  onOpen,
  children,
}: {
  testId?: string
  state: ReactNode
  trailing: ReactNode
  onOpen: () => void
  children: ReactNode
}) {
  return (
    <li className="border-t border-border/60 first:border-t-0">
      <button
        type="button"
        data-testid={testId}
        onClick={onOpen}
        className="grid w-full grid-cols-[6.5rem_minmax(0,1fr)_auto] items-center gap-3 rounded-md px-1 py-2 text-left text-sm outline-none hover:bg-accent/50 focus-visible:ring-2 focus-visible:ring-ring max-sm:grid-cols-[5.5rem_minmax(0,1fr)]"
      >
        <span>{state}</span>
        <span className="flex min-w-0 items-center gap-1.5">{children}</span>
        <span className="text-xs whitespace-nowrap text-muted-foreground tabular-nums max-sm:col-start-2">
          {trailing}
        </span>
      </button>
    </li>
  )
}
