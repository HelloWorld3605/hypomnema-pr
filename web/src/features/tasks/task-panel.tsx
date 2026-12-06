import { Dialog } from "@base-ui/react/dialog"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { cn } from "cn"
import { ArrowDown, X } from "lucide-react"
import { lazy, Suspense, useEffect, useRef, useState, type ReactNode } from "react"
import { StickToBottom, useStickToBottomContext } from "use-stick-to-bottom"

import "@/api/client"
import { getTaskDiffOptions } from "@/api/generated/@tanstack/react-query.gen"
import { followUpTask, forwardQuestion, reopenTask } from "@/api/generated/sdk.gen"
import type { Dispatch } from "@/api/generated/types.gen"
import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { useNow } from "@/hooks/use-now"
import { errorText, problemOf } from "@/lib/server-error"
import { humanizeFailureText, humanizeKind } from "@/lib/text"
import { elapsed, since, span } from "@/lib/time"

import { RuntimeMark } from "@/components/icons/runtime-mark"
import { PendingApprovals } from "@/features/approvals/approval-card"
import { ConfirmAction } from "@/features/runs/run-actions"
import { QuestionForm } from "@/features/questions/question-form"
import { workUsage } from "@/features/models/usage-state"
import { PullRequestBadge } from "@/features/work/pull-request-badge"
import { useRun, useTask, useWork } from "@/features/work/use-work"
import { chainWaits, waitingText } from "@/features/work/waiting"
import {
  boardCards,
  evidenceLink,
  pullRequest,
  repoLabel,
  stopping,
  type Card,
} from "@/features/work/work-state"
import { firstLine } from "@/lib/text"

import { LiveMessageComposer } from "./live-message-composer"
import { useCancelTask, useRefreshTasks } from "./task-actions"
import { TaskCheckpoints } from "./task-checkpoints"
import { Transcript } from "./transcript"

// TaskChangesTab pulls in @pierre/diffs; lazy-load it so /chats, /grid, and /team do not pay for it up front.
const TaskChangesTab = lazy(() =>
  import("./task-changes").then((module) => ({ default: module.TaskChangesTab })),
)

type PanelTab = "transcript" | "changes"

// TaskPanel opens one Task over the page it came from, as Omnigent opens a session over its canvas
// (web/src/canvas/CanvasWorkspace.tsx): Escape or the close button returns to the page as it was. The page keeps
// the open Task in its URL, so a link or a reload opens it again.
export function TaskPanel({ taskId, onClose }: { taskId?: string; onClose: () => void }) {
  const [tabState, setTabState] = useState<{ taskId?: string; tab: PanelTab }>({
    taskId,
    tab: "transcript",
  })
  const openerRef = useRef<HTMLElement | null>(null)
  const popupRef = useRef<HTMLDivElement | null>(null)
  const activeTab: PanelTab = tabState.taskId === taskId ? tabState.tab : "transcript"
  const setActiveTab = (tab: PanelTab) => setTabState({ taskId, tab })

  // Capture the opener element while the panel is closed so Escape / Close returns focus to it
  // instead of dropping to document.body (t3code AssistantCitationChip.tsx:325, OpenMausBot PanelShell.tsx:59-63).
  useEffect(() => {
    if (taskId) return
    const capture = (el: EventTarget | null) => {
      if (el instanceof HTMLElement && el !== document.body && !popupRef.current?.contains(el)) {
        openerRef.current = el
      }
    }
    capture(document.activeElement)
    const onFocusIn = (event: FocusEvent) => capture(event.target)
    document.addEventListener("focusin", onFocusIn, true)

    return () => document.removeEventListener("focusin", onFocusIn, true)
  }, [taskId])

  return (
    <Dialog.Root open={!!taskId} onOpenChange={(open) => !open && onClose()}>
      <Dialog.Portal>
        <Dialog.Backdrop className="fixed inset-0 z-40 bg-black/60 transition-opacity data-ending-style:opacity-0 data-starting-style:opacity-0 motion-reduce:transition-none" />
        <Dialog.Popup
          ref={popupRef}
          finalFocus={() => {
            const opener = openerRef.current
            if (opener && opener.isConnected) {
              opener.focus()

              return false
            }

            return undefined
          }}
          className={cn(
            "fixed inset-y-0 right-0 z-50 flex w-full flex-col border-l bg-background transition-transform outline-none data-ending-style:translate-x-8 data-starting-style:translate-x-8 motion-reduce:transition-none max-sm:border-l-0",
            activeTab === "changes" ? "max-w-[68rem]" : "max-w-[46rem]",
          )}
        >
          {taskId && (
            <PanelErrorBoundary name="Task panel" resetKey={taskId}>
              <PanelBody taskId={taskId} activeTab={activeTab} onTabChange={setActiveTab} />
            </PanelErrorBoundary>
          )}
        </Dialog.Popup>
      </Dialog.Portal>
    </Dialog.Root>
  )
}

function useCard(taskId: string): Card | undefined {
  const { cards } = useWork()
  const onBoard = cards.find((c) => c.task.id === taskId)

  // A Task off the board (an old Run's) is read on its own.
  const task = useTask(taskId, !onBoard)
  const run = useRun(task.data?.run_id, !onBoard)

  if (onBoard) return onBoard
  if (!task.data || !run.data) return undefined

  return boardCards({ data: [task.data], runs: [run.data], after: 0 })[0]
}

function PanelBody({
  taskId,
  activeTab,
  onTabChange,
}: {
  taskId: string
  activeTab: PanelTab
  onTabChange: (tab: PanelTab) => void
}) {
  const card = useCard(taskId)
  const hasRepo = Boolean(card?.run.repo)
  const diffMetaQuery = useQuery({
    ...getTaskDiffOptions({
      path: { task_id: taskId },
      query: { scope: "branch", metadata_only: true },
    }),
    enabled: hasRepo,
    retry: false,
  })

  if (!card) {
    return (
      <>
        <Dialog.Title className="sr-only">Task</Dialog.Title>
        <TaskPanelSkeleton />
      </>
    )
  }

  const { task, run } = card
  const waiting =
    task.status === "ready" && !card.question ? waitingText(task.waiting_reason) : undefined
  const chain = waiting ? chainWaits(task.waiting_reason) : []
  const pr = pullRequest(task)
  const dispatch = task.latest_dispatch
  const live = isLive(dispatch)
  const canSendLive =
    run.status === "open" && task.status === "running" && !!dispatch && !stopping(task)
  const effectiveTab: PanelTab = hasRepo ? activeTab : "transcript"
  const changedFileCount = diffMetaQuery.data?.files.length

  return (
    <>
      <header className="flex h-(--workspace-topbar-height) shrink-0 items-center gap-2.5 border-b px-4">
        <RuntimeMark runtime={card.runtime} />
        <Dialog.Title className="min-w-0 flex-1 truncate text-sm font-medium">
          {firstLine(task.spec)}
        </Dialog.Title>
        <Dialog.Close
          aria-label="Close"
          className="flex size-8 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-foreground pointer-coarse:size-10"
        >
          <X className="size-4" />
        </Dialog.Close>
      </header>

      {hasRepo && (
        <div className="shrink-0 border-b px-4 py-1.5">
          <Tabs
            value={effectiveTab}
            onValueChange={(value) => {
              if (value === "transcript" || value === "changes") {
                onTabChange(value)
              }
            }}
          >
            <TabsList variant="line">
              <TabsTrigger value="transcript">Transcript</TabsTrigger>
              <TabsTrigger value="changes">
                <span className="tabular-nums">
                  {changedFileCount !== undefined ? `Changes (${changedFileCount})` : "Changes"}
                </span>
              </TabsTrigger>
            </TabsList>
          </Tabs>
        </div>
      )}

      {effectiveTab === "changes" ? (
        <PanelErrorBoundary name="Changes" resetKey={task.id}>
          <Suspense
            fallback={
              <div className="flex min-h-0 flex-1 items-center justify-center p-6">
                <Spinner />
              </div>
            }
          >
            <TaskChangesTab
              key={task.id}
              taskId={task.id}
              runStatus={run.status}
              taskStatus={task.status}
              canSteerLive={canSendLive}
            />
          </Suspense>
        </PanelErrorBoundary>
      ) : (
        <>
          {/* The panel opens at a running worker's newest step and follows it (Omnigent's Conversation, with
              use-stick-to-bottom); a question or a finished Task opens at the top, where the reader starts. */}
          <StickToBottom
            className="relative min-h-0 flex-1 overflow-y-hidden"
            initial={live && !card.question ? "instant" : false}
            resize="smooth"
          >
            <StickToBottom.Content className="flex flex-col gap-5 px-5 pt-4 pb-8">
              <div className="flex flex-wrap gap-1.5 text-xs text-muted-foreground">
                <Chip>{waiting ?? statusText(card)}</Chip>
                {/* The Run opens in the chat that started it, where it is docked (issue #327); one made from the
                    command line has no chat and is only named. */}
                {run.chat_id ? (
                  <Link
                    to="/chats/$chatId"
                    params={{ chatId: run.chat_id }}
                    aria-label={`Open Run ${firstLine(run.objective, 60)} in its chat`}
                    className="inline-flex h-6 max-w-full items-center truncate rounded-md bg-foreground/5 px-2 hover:text-foreground"
                  >
                    {firstLine(run.objective, 60)}
                  </Link>
                ) : (
                  <Chip>{firstLine(run.objective, 60)}</Chip>
                )}
                {run.repo && <Chip>{repoLabel(run)}</Chip>}
                {card.node && <Chip>{card.node}</Chip>}
                {(dispatch?.model || task.model) && <Chip>{dispatch?.model || task.model}</Chip>}
                <Chip>{task.profile}</Chip>
                {task.kind && <Chip>{task.kind}</Chip>}
                {pr && <PullRequestBadge pr={pr} />}
              </div>

              {/* Why each model of its chain cannot run now, the one it waits on included (issue #1424), one wrapped line
                  each, so a long model name or time is read whole on a phone. */}
              {chain.length > 0 && (
                <Section title="Models of its chain">
                  <ul className="flex flex-col gap-1 text-xs leading-relaxed text-muted-foreground">
                    {chain.map((line) => (
                      <li key={line} className="[overflow-wrap:anywhere]">
                        {line}
                      </li>
                    ))}
                  </ul>
                </Section>
              )}

              <PendingApprovals taskId={task.id} />
              {card.question && <QuestionForm question={card.question} showSummary={false} />}
              {card.piQuestion && <PiQuestion card={card} />}
              <Actions card={card} />

              {(dispatch?.result || task.result) && (
                <Section title="Result">
                  <p className="text-sm leading-relaxed whitespace-pre-wrap text-foreground/88">
                    {humanizeFailureText(dispatch?.result?.summary || task.result || "")}
                  </p>
                  {dispatch?.result?.evidence.map((e) => (
                    <p key={e.kind + e.ref} className="mt-1 truncate text-xs text-muted-foreground">
                      {humanizeKind(e.kind)}:{" "}
                      {evidenceLink(e.kind, e.ref) ? (
                        <a
                          href={evidenceLink(e.kind, e.ref)}
                          target="_blank"
                          rel="noreferrer"
                          className="text-link hover:underline"
                        >
                          {e.ref}
                        </a>
                      ) : (
                        <span className="font-mono">{e.ref}</span>
                      )}
                    </p>
                  ))}
                </Section>
              )}

              <Section title="Task">
                <p className="text-sm leading-relaxed whitespace-pre-wrap text-foreground/88">
                  {task.spec}
                </p>
              </Section>

              <Used taskId={task.id} />

              {task.follow_ups?.map((f) => (
                <Section
                  key={f.id}
                  title={`${f.asked_by === "owner" ? "You asked" : "The Bot asked"} for more · ${since(f.created_at)}`}
                >
                  <p className="text-sm leading-relaxed whitespace-pre-wrap text-foreground/88">
                    {f.note}
                  </p>
                </Section>
              ))}

              <TaskCheckpoints taskId={task.id} active={live} enabled={Boolean(run.repo)} />

              <Section title="Transcript">
                {dispatch ? (
                  <Transcript
                    key={dispatch.id}
                    dispatchId={dispatch.id}
                    live={live}
                    worked={workedFor(dispatch)}
                  />
                ) : (
                  <p className="rounded-lg border border-dashed border-border-strong px-3 py-2.5 text-xs text-muted-foreground">
                    No worker has started on it yet.
                  </p>
                )}
              </Section>
            </StickToBottom.Content>
            <JumpToLatest />
          </StickToBottom>

          {canSendLive && <LiveMessageComposer key={task.id} taskId={task.id} />}
        </>
      )}
    </>
  )
}

// workedFor is how long a worker that succeeded took; its transcript then folds under it. A failed or stopped
// worker's transcript stays open, as t3code leaves an interrupted or failed turn.
function workedFor(dispatch: Dispatch) {
  if (dispatch.status !== "succeeded" || !dispatch.started_at || !dispatch.settled_at)
    return undefined

  return span(dispatch.started_at, new Date(dispatch.settled_at).getTime())
}

// isLive says whether the Dispatch's worker may still be running.
function isLive(dispatch: Dispatch | undefined) {
  return !!dispatch && ["starting", "running", "stopping"].includes(dispatch.status)
}

function JumpToLatest() {
  const { isAtBottom, scrollToBottom } = useStickToBottomContext()
  if (isAtBottom) return null

  return (
    <span className="absolute bottom-3 left-1/2 -translate-x-1/2">
      <Button
        variant="outline"
        size="icon"
        aria-label="Jump to the latest"
        onClick={() => void scrollToBottom()}
      >
        <ArrowDown />
      </Button>
    </span>
  )
}

function statusText(card: Card) {
  if (card.question) return "Waiting for you"
  if (card.run.review_stall?.waiting_for_owner && card.run.review_stall.task_id === card.task.id)
    return "Waiting for you"
  // A cancel asked for and not yet done: the chip says so, as the line under it does (issue #687).
  if (stopping(card.task)) return "Stopping"

  return {
    pending: "Waiting for the Tasks it needs",
    ready: "Ready",
    running: "Working",
    blocked: "Blocked",
    succeeded: "Succeeded",
    failed: "Failed",
    canceled: "Canceled",
  }[card.task.status]
}

// Used says what the Task's workers used and what it would cost at the API (issue #856), read with the Task: the
// board's Tasks do not carry it.
function Used({ taskId }: { taskId: string }) {
  const task = useTask(taskId, true)
  const line = workUsage(task.data?.usage)

  if (!line) return null

  return (
    <Section title="Used">
      <p className="text-sm text-foreground/88 tabular-nums">{line}</p>
    </Section>
  )
}

function TaskPanelSkeleton() {
  return (
    <output className="flex min-h-0 flex-1 flex-col">
      <span className="sr-only">Loading task</span>
      <div className="flex h-(--workspace-topbar-height) shrink-0 items-center gap-2.5 border-b px-4">
        <div className="flex size-5 shrink-0">
          <Skeleton style={{ flex: 1 }} />
        </div>
        <div className="flex h-4 w-2/3">
          <Skeleton style={{ flex: 1 }} />
        </div>
        <div className="ms-auto flex size-8 shrink-0">
          <Skeleton style={{ flex: 1 }} />
        </div>
      </div>
      <div className="flex flex-col gap-5 px-5 pt-4 pb-8">
        <div className="flex flex-wrap gap-1.5">
          <div className="flex h-6 w-20">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-6 w-36">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-6 w-24">
            <Skeleton style={{ flex: 1 }} />
          </div>
        </div>
        <div className="flex flex-col gap-2">
          <div className="flex h-3.5 w-16">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-4 w-full">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-4 w-5/6">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-4 w-3/5">
            <Skeleton style={{ flex: 1 }} />
          </div>
        </div>
        <div className="flex flex-col gap-2">
          <div className="flex h-3.5 w-20">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-7 w-full">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-7 w-11/12">
            <Skeleton style={{ flex: 1 }} />
          </div>
        </div>
      </div>
    </output>
  )
}

function Chip({ children }: { children: ReactNode }) {
  return (
    <span className="inline-flex min-h-6 items-center rounded-md bg-foreground/5 px-2 py-0.5">
      {children}
    </span>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <h3 className="mb-1.5 text-xs font-medium text-muted-foreground">{title}</h3>
      {children}
    </section>
  )
}

// FollowUp asks more of a succeeded Task's worker, which goes on in its own conversation, branch and pull request
// (POST /tasks/{id}/follow-ups), as Orca sends to a finished worker as a follow-up
// (skill-guides/orchestration.md). The server refuses it when the worker's conversation was closed, and its
// message says to start a new Task instead.
function FollowUp({ taskId }: { taskId: string }) {
  const refresh = useRefreshTasks()
  const [open, setOpen] = useState(false)
  const [note, setNote] = useState("")
  const box = useRef<HTMLTextAreaElement>(null)
  const button = useRef<HTMLButtonElement>(null)
  const opened = useRef(false)
  // Opening the box puts the cursor in it, so the owner types straight away; closing it gives focus back to the
  // button that opened it.
  useEffect(() => {
    if (open) box.current?.focus()
    else if (opened.current) button.current?.focus()
    opened.current = open
  }, [open])
  const send = useMutation({
    mutationFn: () => followUpTask({ path: { task_id: taskId }, body: { note: note.trim() } }),
    onSuccess: () => {
      setOpen(false)
      setNote("")
      refresh()
    },
  })

  if (!open) {
    return (
      <Button ref={button} variant="outline" onClick={() => setOpen(true)}>
        Ask for more
      </Button>
    )
  }

  return (
    <form
      aria-label="Ask for more"
      className="flex w-full flex-col gap-2"
      onSubmit={(e) => {
        e.preventDefault()
        if (note.trim() && !send.isPending) send.mutate()
      }}
    >
      <label htmlFor={`follow-up-${taskId}`} className="text-xs font-medium text-muted-foreground">
        What more to ask of the worker
      </label>
      <Textarea
        id={`follow-up-${taskId}`}
        ref={box}
        rows={3}
        value={note}
        placeholder="What to change or add; the worker goes on with its branch and pull request"
        onChange={(e) => setNote(e.target.value)}
        onKeyDown={(e) => {
          // Escape closes the box, keeping the draft, not the whole panel behind it.
          if (e.key === "Escape") {
            e.stopPropagation()
            setOpen(false)
          }
        }}
      />
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="submit"
          focusableWhenDisabled={send.isPending}
          disabled={!note.trim() || send.isPending}
        >
          {send.isPending && <Spinner data-icon="inline-start" />}
          Send to the worker
        </Button>
        <Button type="button" variant="ghost" onClick={() => setOpen(false)}>
          Cancel
        </Button>
        {send.error && (
          <span className="text-xs text-destructive">
            Not sent: {followUpRefusal(send.error, taskId)}
          </span>
        )}
      </div>
    </form>
  )
}

// followUpRefusal says why a follow-up was not sent. The one refusal a person meets here, a worker whose
// conversation was closed, is said in plain words; any other is the server's own message.
function followUpRefusal(error: unknown, taskId: string): ReactNode {
  const { code, message } = problemOf(error)
  if (code === "conflict" && message.includes("no open conversation")) {
    return (
      <>
        this worker can no longer go on, as its conversation was closed. Start a new Task from the
        branch <code className="font-mono">hyp/{taskId}</code>
      </>
    )
  }

  return errorText(error)
}

// PiQuestion shows a question the worker put to pi. pi answers it; the owner can take it over, which hands it to the
// owner (POST /questions/{id}/forward), as a coordinator passes a question on.
function PiQuestion({ card }: { card: Card }) {
  const refresh = useRefreshTasks()
  const take = useMutation({
    mutationFn: () => forwardQuestion({ path: { question_id: card.piQuestion?.id ?? "" } }),
    onSuccess: refresh,
  })

  return (
    <div className="rounded-xl border px-4 py-3">
      <p className="text-xs text-muted-foreground">
        Asked pi · {since(card.piQuestion?.created_at ?? "")}
      </p>
      <p className="my-1.5 text-sm leading-relaxed whitespace-pre-wrap">{card.piQuestion?.text}</p>
      <Button
        variant="outline"
        onClick={() => take.mutate()}
        focusableWhenDisabled={take.isPending}
        disabled={take.isPending}
      >
        {take.isPending && <Spinner data-icon="inline-start" />}
        Answer it myself
      </Button>
    </div>
  )
}

// Stopping says the worker is being stopped, with how long since the owner asked, where Cancel Task was, as t3code
// says "Stopping" with a timer until its provider stops (ThreadActivityBanners.tsx, runStopNowItem).
function Stopping({ since }: { since: string }) {
  const now = useNow()

  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
      <Spinner aria-hidden />
      <span className="tabular-nums">Stopping · {elapsed(since, now)}</span>
    </span>
  )
}

// Actions are what the owner can do to a Task in its state: start a failed or blocked one again, ask more of a
// succeeded one (issue #666), or cancel one that has not ended, asking first as the row's Stop does (issue #695);
// one asked to stop says so until it ends (issue #687).
function Actions({ card }: { card: Card }) {
  const refresh = useRefreshTasks()
  const { task } = card
  const reopen = useMutation({
    mutationFn: () => reopenTask({ path: { task_id: task.id } }),
    onSuccess: refresh,
  })
  const cancel = useCancelTask(task.id)

  // The web is the owner's: a Task its provider refused for its safety policy reopens only for the owner (issue #1413).
  const canReopen =
    card.run.status === "open" &&
    (task.status === "failed" ||
      (task.status === "blocked" &&
        (task.blocked_reason === "needs_auth" || task.blocked_reason === "policy_refusal")))
  const canCancel =
    !["succeeded", "failed", "canceled"].includes(task.status) && !task.cancel_requested_at
  // The cancel's own error shows in its dialog, as the row's Stop shows it.
  const error = reopen.error
  const running = task.status === "running"

  const canFollowUp = card.run.status === "open" && task.status === "succeeded"
  const isStopping = stopping(task)

  if (!canReopen && !canCancel && !canFollowUp && !isStopping) return null

  return (
    <div className="flex flex-wrap items-center gap-2">
      {canFollowUp && <FollowUp taskId={task.id} />}
      {canReopen && (
        <Button
          onClick={() => reopen.mutate()}
          focusableWhenDisabled={reopen.isPending}
          disabled={reopen.isPending}
        >
          {reopen.isPending && <Spinner data-icon="inline-start" />}
          Start again
        </Button>
      )}
      {canCancel && (
        <ConfirmAction
          trigger={<Button variant="destructive">Cancel Task</Button>}
          title={`Cancel the Task "${firstLine(task.spec, 80)}"?`}
          consequence={
            running
              ? "Its worker is stopped and the Task is canceled. This cannot be undone."
              : "The Task is canceled before a worker starts on it. This cannot be undone."
          }
          action="Cancel Task"
          keep={running ? "Keep it running" : "Keep it queued"}
          destructive
          mutation={cancel}
        />
      )}
      {isStopping && <Stopping since={task.cancel_requested_at ?? ""} />}
      {error && <span className="text-xs text-destructive">Not done: try again.</span>}
    </div>
  )
}
