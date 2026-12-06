import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderHook } from "@testing-library/react"
import type { ReactNode } from "react"
import { afterEach, describe, expect, test, vi } from "vitest"

import { resetLiveConnection, useLiveConnection } from "@/lib/live-connection"

import { topicsForEvent, useLiveUpdates } from "./use-work"

afterEach(() => {
  resetLiveConnection()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe("topicsForEvent", () => {
  test("scopes run events to runs and tasks without touching folders or questions", () => {
    expect(topicsForEvent("run.created")).toEqual(["runs", "tasks"])
    expect(topicsForEvent("run.finished")).toEqual(["runs", "tasks"])
    expect(topicsForEvent("run.canceled")).toEqual(["runs", "tasks"])
  })

  test("scopes task and dispatch events to tasks, runs, and folders", () => {
    expect(topicsForEvent("task.created")).toEqual(["tasks", "runs", "folders"])
    expect(topicsForEvent("task.status")).toEqual(["tasks", "runs", "folders"])
    expect(topicsForEvent("dispatch.created")).toEqual(["tasks", "runs", "folders"])
    expect(topicsForEvent("dispatch.status")).toEqual(["tasks", "runs", "folders"])
  })

  test("scopes question events to questions, tasks, and inboxCount without touching folders or runs", () => {
    expect(topicsForEvent("question.opened")).toEqual(["questions", "tasks", "inboxCount"])
    expect(topicsForEvent("question.answered")).toEqual(["questions", "tasks", "inboxCount"])
    expect(topicsForEvent("question.forwarded")).toEqual(["questions", "tasks", "inboxCount"])
    expect(topicsForEvent("question.canceled")).toEqual(["questions", "tasks", "inboxCount"])
  })

  test("handles conversation.closed, escalation, and unknown events safely", () => {
    expect(topicsForEvent("conversation.closed")).toEqual(["tasks", "runs"])
    expect(topicsForEvent("escalation")).toEqual(["tasks", "runs", "questions"])
    expect(topicsForEvent(undefined)).toEqual(["tasks", "runs", "questions"])
    expect(topicsForEvent("future.event")).toEqual(["tasks", "runs", "questions"])
  })
})

describe("useLiveUpdates", () => {
  test("invalidates only scoped query families for a question.opened SSE event and marks stream live", async () => {
    const encoder = new TextEncoder()
    let pushChunk: ((chunk: string) => void) | undefined

    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        pushChunk = (chunk) => controller.enqueue(encoder.encode(chunk))
      },
    })

    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(body, {
        status: 200,
        headers: { "Content-Type": "text/event-stream" },
      }),
    )

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries")

    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )

    const { result, unmount } = renderHook(
      () => {
        useLiveUpdates(10)
        return useLiveConnection()
      },
      { wrapper },
    )

    // Initial SSE comment marks stream connected without invalidating.
    pushChunk?.(": ok\n\n")
    await vi.waitFor(() => {
      expect(result.current.live).toBe(true)
    })
    expect(invalidateSpy).not.toHaveBeenCalled()

    // Emit question.opened and verify only questions, tasks, and inboxCount predicates run.
    pushChunk?.('id: 11\nevent: question.opened\ndata: {"seq":11}\n\n')

    await vi.waitFor(() => {
      expect(invalidateSpy).toHaveBeenCalledTimes(3)
    })

    const predicates = invalidateSpy.mock.calls.map(
      ([arg]) => (arg as { predicate: (q: { queryKey: readonly unknown[] }) => boolean }).predicate,
    )
    const matches = (id: string) => predicates.some((p) => p({ queryKey: [{ _id: id }] }))

    expect(matches("listQuestions")).toBe(true)
    expect(matches("listTasks")).toBe(true)
    expect(matches("getInboxNeedsYou")).toBe(true)
    expect(matches("listRuns")).toBe(false)
    expect(matches("listWorkspaceChanges")).toBe(false)
    expect(matches("diffWorkspaceFile")).toBe(false)

    unmount()
  })
})
