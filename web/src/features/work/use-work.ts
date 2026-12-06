import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useEffect, useMemo, useRef } from "react"

import "@/api/client"
import {
  diffWorkspaceFileQueryKey,
  getInboxNeedsYouQueryKey,
  getRunOptions,
  getRunQueryKey,
  getTaskOptions,
  listChatWorkspacesQueryKey,
  listNodesOptions,
  listProfilesOptions,
  listQuestionsOptions,
  listQuestionsQueryKey,
  listRunsQueryKey,
  listTasksOptions,
  listTasksQueryKey,
  listWorkspaceChangesQueryKey,
  listWorkspaceDirectoryQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import { streamEvents } from "@/api/generated/sdk.gen"
import { checkSession } from "@/features/auth/session"
import { setLiveConnectionState, useLiveConnection } from "@/lib/live-connection"
import { callsOf } from "@/lib/query-keys"
import {
  createReconnectBackoff,
  isAuthFailure,
  isBrowserOnline,
  waitForReconnect,
} from "@/lib/reconnect-backoff"

import { boardCards } from "./work-state"

// whileWorking is how often the Tasks are read again while a worker runs: what a worker does now changes
// without an event. Relaxed while /events/stream is live (issue #2210).
const whileWorking = 10_000
const whileWorkingLive = 30_000

// useWork reads the work in flight: the Tasks (GET /tasks), the open questions, and the machines and profiles
// that name a card's machine and runtime. LiveUpdates keeps them current, from the cursor this returns as after.
export function useWork() {
  const { live } = useLiveConnection()
  const interval = live ? whileWorkingLive : whileWorking

  const board = useQuery({
    ...listTasksOptions(),
    refetchInterval: (query) =>
      query.state.data?.data.some((t) => t.status === "running") ? interval : false,
  })
  const questions = useQuery({
    ...listQuestionsOptions({ query: { status: "open" } }),
    select: (page) => page.data,
  })
  const nodes = useQuery({ ...listNodesOptions(), select: (page) => page.data })
  const profiles = useQuery({ ...listProfilesOptions(), select: (page) => page.data })

  const cards = useMemo(
    () => (board.data ? boardCards(board.data, questions.data, nodes.data, profiles.data) : []),
    [board.data, questions.data, nodes.data, profiles.data],
  )

  return { cards, after: board.data?.after, loading: board.isPending, error: board.error }
}

// useRun reads one Run with its Tasks; none until its id is known.
export function useRun(runId: string | undefined, enabled = true) {
  return useQuery({
    ...getRunOptions({ path: { run_id: runId ?? "" } }),
    enabled: enabled && runId !== undefined,
  })
}

// useTask reads one Task, for a Task off the board (an old Run's).
export function useTask(taskId: string, enabled: boolean) {
  return useQuery({ ...getTaskOptions({ path: { task_id: taskId } }), enabled })
}

export type InvalidationTopic = "tasks" | "runs" | "questions" | "folders" | "inboxCount"

const taskQueries = callsOf(listTasksQueryKey())
const runQueries = callsOf(listRunsQueryKey(), getRunQueryKey({ path: { run_id: "" } }))
const questionQueries = callsOf(listQuestionsQueryKey())
const inboxCountQueries = callsOf(getInboxNeedsYouQueryKey())

// folderQueries matches every cached read of a chat's folders except a file's own text and bytes
// (readWorkspaceFile, readWorkspaceRaw): the folders, their changes, directories and diffs.
const folder = { chat_id: "", workspace_id: "" }
const folderQueries = callsOf(
  listChatWorkspacesQueryKey({ path: { chat_id: "" } }),
  listWorkspaceChangesQueryKey({ path: folder }),
  listWorkspaceDirectoryQueryKey({ path: folder }),
  diffWorkspaceFileQueryKey({ path: folder }),
)

const topicPredicates: Record<InvalidationTopic, ReturnType<typeof callsOf>> = {
  tasks: taskQueries,
  runs: runQueries,
  questions: questionQueries,
  folders: folderQueries,
  inboxCount: inboxCountQueries,
}

// topicsForEvent maps an /events/stream SSE event kind to only the query families it can change
// (issue #2210), avoiding invalidating all 9 work+folder query families on every unrelated event.
export function topicsForEvent(event: string | undefined): readonly InvalidationTopic[] {
  if (!event) return ["tasks", "runs", "questions"]
  if (event.startsWith("run.")) return ["runs", "tasks"]
  if (event.startsWith("task.") || event.startsWith("dispatch."))
    return ["tasks", "runs", "folders"]
  if (event.startsWith("question.")) return ["questions", "tasks", "inboxCount"]
  if (event === "conversation.closed") return ["tasks", "runs"]
  if (event === "escalation") return ["tasks", "runs", "questions"]
  return ["tasks", "runs", "questions"]
}

// settle gathers a burst of events (a Run's Tasks created together) into one scoped refresh.
const settle = 250

// useLiveUpdates follows GET /events/stream from the Tasks' own cursor, so nothing between the snapshot and the
// stream is missed and no history is replayed (Omnara's agent-event-stream follows the same way), and refreshes
// only what the event's topic may have changed (issue #2210).
export function useLiveUpdates(after: number | undefined) {
  const queryClient = useQueryClient()
  const started = useRef(false)

  useEffect(() => {
    if (after === undefined || started.current) return
    started.current = true

    const controller = new AbortController()
    const backoff = createReconnectBackoff()
    let cursor = after
    let timer: ReturnType<typeof setTimeout> | undefined
    const pendingTopics = new Set<InvalidationTopic>()

    const onOffline = () => {
      if (!controller.signal.aborted) setLiveConnectionState("offline")
    }
    const onOnline = () => {
      if (!controller.signal.aborted) {
        backoff.reset()
        setLiveConnectionState("reconnecting")
      }
    }
    window.addEventListener("offline", onOffline)
    window.addEventListener("online", onOnline)

    if (!isBrowserOnline()) setLiveConnectionState("offline")

    const refresh = (event: string | undefined) => {
      for (const topic of topicsForEvent(event)) pendingTopics.add(topic)
      clearTimeout(timer)
      timer = setTimeout(() => {
        const topics = Array.from(pendingTopics)
        pendingTopics.clear()
        for (const topic of topics) {
          void queryClient.invalidateQueries({ predicate: topicPredicates[topic] })
        }
      }, settle)
    }

    async function follow() {
      while (!controller.signal.aborted) {
        let authFailed = false

        try {
          const { stream } = await streamEvents({
            query: { after: cursor },
            signal: controller.signal,
            sseMaxRetryAttempts: 1,
            onSseError: (err) => {
              if (controller.signal.aborted) return
              if (isAuthFailure(err)) {
                authFailed = true
                setLiveConnectionState("auth-failed")
                void checkSession()
              } else {
                setLiveConnectionState(isBrowserOnline() ? "reconnecting" : "offline")
              }
            },
            onSseEvent: (e) => {
              backoff.reset()
              setLiveConnectionState("connected")
              if (!e.id) return
              cursor = Math.max(cursor, Number(e.id))
              refresh(e.event)
            },
          })

          for await (const _ of stream) {
            // Events are handled in onSseEvent, where their ids and event kinds are known.
          }
        } catch (err) {
          if (!controller.signal.aborted && isAuthFailure(err)) {
            authFailed = true
            setLiveConnectionState("auth-failed")
            void checkSession()
          }
        }

        if (controller.signal.aborted || authFailed) break

        setLiveConnectionState(isBrowserOnline() ? "reconnecting" : "offline")
        const proceed = await waitForReconnect(backoff.nextDelayMs(), controller.signal)
        if (!proceed) break
      }
    }

    void follow()

    return () => {
      started.current = false
      clearTimeout(timer)
      window.removeEventListener("offline", onOffline)
      window.removeEventListener("online", onOnline)
      controller.abort()
    }
  }, [after, queryClient])
}
