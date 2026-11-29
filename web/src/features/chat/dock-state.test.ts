import { describe, expect, test } from "vitest"

import type { ChatMessage, Question, RunDetail, TaskDetail } from "@/api/generated/types.gen"

import {
  askingTasks,
  attentionFirst,
  canStop,
  docked,
  dockSummary,
  liveLine,
  newestActivity,
  progress,
  runState,
  startOpen,
  taskState,
  wakeCount,
} from "./dock-state"

const task = (id: string, status: TaskDetail["status"], more: Partial<TaskDetail> = {}) =>
  ({
    id,
    run_id: "run_1",
    position: 1,
    profile: "implementer",
    spec: id,
    status,
    failure_count: 0,
    created_at: "2026-11-13T10:00:00Z",
    updated_at: "2026-11-13T10:00:00Z",
    ...more,
  }) as TaskDetail

const run = (id: string, tasks: TaskDetail[], more: Partial<RunDetail> = {}) =>
  ({
    id,
    objective: id,
    status: "open",
    created_by: "pi",
    chat_id: "cht_1",
    created_at: "2026-11-13T10:00:00Z",
    updated_at: "2026-11-13T10:00:00Z",
    tasks,
    ...more,
  }) as RunDetail

describe("a docked Run", () => {
  // Scenario: the owner glances at the strip. It says how far the Run is in words, and what most needs him wins
  // over work going on: a question, then a failure, then a worker running; with every Task ended it can be finished.
  test("says where it stands, what needs the owner first", () => {
    const working = run("r", [task("a", "succeeded"), task("b", "running"), task("c", "pending")])
    expect(progress(working)).toBe("1 of 3 Tasks done")
    expect(runState(working, new Set()).word).toBe("Working")
    expect(runState(working, new Set(["c"])).word).toBe("Needs you")

    const failed = run("r", [task("a", "failed"), task("b", "running")])
    expect(runState(failed, new Set()).word).toBe("Failed")

    const ended = run("r", [task("a", "succeeded"), task("b", "canceled")])
    expect(runState(ended, new Set())).toMatchObject({ word: "Ready to finish", tone: "done" })
    expect(progress(run("r", [task("a", "succeeded")]))).toBe("1 of 1 Task done")
    expect(runState(run("r", []), new Set()).word).toBe("No Tasks yet")
    expect(runState(run("r", [], { status: "finished" }), new Set()).word).toBe("Finished")
  })

  // Scenario: each Task row says its status in words; a block on a failed dependency waits on that Task, any
  // other block waits for the owner, as on the Team page.
  test("says a Task's status in the Team page's words", () => {
    expect(taskState(task("a", "ready")).word).toBe("Queued")
    expect(taskState(task("a", "running"), true).word).toBe("Waiting for you")
    expect(taskState(task("a", "blocked", { blocked_reason: "gate" })).tone).toBe("needs-you")
    expect(taskState(task("a", "blocked", { blocked_reason: "dependency_failed" })).tone).toBe(
      "quiet",
    )
  })
})

describe("a docked Task at work", () => {
  const now = Date.parse("2026-11-17T10:03:12Z")
  const working = (id: string, position: number, activity: string, progressAt: string) =>
    task(id, "running", {
      position,
      latest_dispatch: {
        id: `dsp_${id}`,
        task_id: id,
        node_id: "n1",
        status: "running",
        epoch: 1,
        created_at: "2026-11-17T10:00:00Z",
        updated_at: progressAt,
        started_at: "2026-11-17T10:00:00Z",
        progress_at: progressAt,
        activity,
      },
    })

  // Scenario: the owner follows a Run from its chat (issue #687). A running Task's row says how long its worker
  // has run, by the page's clock, and the newest thing it did, folded onto one line; the strip's head says the
  // newest activity of its running Tasks, naming the Task when more than one runs.
  test("says how long it runs and what its worker does", () => {
    const a = working("a", 1, "Bash: go test\n  ./...", "2026-11-17T10:03:00Z")
    expect(liveLine(a, now)).toBe("Running 3m 12s · Bash: go test ./...")
    expect(liveLine(task("q", "ready"), now)).toBeUndefined()
    expect(newestActivity(run("r", [a, task("q", "ready")]))).toBe("Bash: go test ./...")

    const b = working("b", 2, "Edit: web/src/app.tsx", "2026-11-17T10:03:10Z")
    expect(newestActivity(run("r", [a, b]))).toBe("Task 2: Edit: web/src/app.tsx")
    expect(newestActivity(run("r", [task("q", "ready")]))).toBeUndefined()
  })

  // Scenario: the owner stops a Task from its row. Stop is offered on a running or queued Task only; once asked,
  // the row says "Stopping" with how long since, until the Task ends, and offers Stop no more.
  test("offers Stop, then says it is stopping until it ends", () => {
    expect(canStop(task("a", "running"))).toBe(true)
    expect(canStop(task("a", "ready"))).toBe(true)
    expect(canStop(task("a", "blocked"))).toBe(false)
    expect(canStop(task("a", "succeeded"))).toBe(false)

    const asked = { cancel_requested_at: "2026-11-17T10:03:08Z" }
    const stopping = working("a", 1, "Bash: go test", "2026-11-17T10:03:00Z")
    Object.assign(stopping, asked)
    expect(canStop(stopping)).toBe(false)
    expect(taskState(stopping)).toMatchObject({ word: "Stopping", icon: "stopping" })
    expect(liveLine(stopping, now)).toBe("Stopping · 4s")
    expect(newestActivity(run("r", [stopping]))).toBeUndefined()
    expect(taskState(task("a", "canceled", asked)).word).toBe("Canceled")
    expect(liveLine(task("a", "canceled", asked), now)).toBeUndefined()
  })
})

describe("which strips start open", () => {
  const small = run("r1", [task("a", "running"), task("b", "pending")])

  // Scenario: one Run with a few Tasks on a tall window opens by itself; on a short window, with several Runs, or
  // with cards that wait above the composer it starts closed, so the conversation keeps the screen.
  test("one Run opens when it fits, otherwise every strip starts closed", () => {
    expect(startOpen([small], {}, { height: 900, waiting: 0 })).toEqual({ r1: true })
    expect(startOpen([small], {}, { height: 400, waiting: 0 })).toEqual({ r1: false })
    expect(startOpen([small], {}, { height: 900, waiting: 1 })).toEqual({ r1: false })
    expect(startOpen([small, run("r2", [])], {}, { height: 1400, waiting: 0 })).toEqual({
      r1: false,
      r2: false,
    })
  })

  // Scenario: the owner closed the strip; the next read of the Runs does not open it again, and a Run that comes
  // later starts closed beside it.
  test("is decided once a Run, then left to the owner", () => {
    expect(startOpen([small], { r1: false }, { height: 900, waiting: 0 })).toEqual({})
    expect(startOpen([small, run("r2", [])], { r1: true }, { height: 900, waiting: 0 })).toEqual({
      r2: false,
    })
  })
})

describe("the Runs a chat docks", () => {
  // Scenario: a wake-up's chip asks to see a Run that has finished; it stays docked. A Run of another chat is
  // never docked, so its chip links to that Run's chat.
  test("are the chat's open Runs and the ended ones a chip asked for", () => {
    const open = run("r1", [])
    const finished = run("r2", [], { status: "finished" })
    const other = run("r3", [], { chat_id: "cht_2" })

    expect(docked([open, finished, other], "cht_1", []).runs.map((r) => r.id)).toEqual(["r1"])

    const shown = docked([open, finished, other], "cht_1", ["r2", "r3"])
    expect(shown.runs.map((r) => r.id)).toEqual(["r1", "r2"])
    expect([...shown.foreign]).toEqual(["r3"])
  })
})

describe("the row that folds the docked Runs", () => {
  const summary = (runs: RunDetail[], asking: string[] = []) =>
    dockSummary(attentionFirst(runs, new Set(asking)).map((r) => r.state))

  // Scenario: the owner glances at the closed list (issue #1408). The row counts the Runs, then those that need
  // him, an open question or a review waiting for him, and those that failed, after Orca's worker dock summary.
  test("counts the Runs that need the owner and those that failed", () => {
    const asking = run("r1", [task("a", "running")])
    const review = run("r2", [task("b", "succeeded")], {
      review_stall: {
        task_id: "b",
        pull_request: "https://github.com/owner/repo/pull/1",
        verdict: "incorrect",
        merge_state: "BLOCKED",
        mergeable: "MERGEABLE",
        checks: "PASSING",
        waiting_for_owner: true,
      },
    })
    const failed = run("r3", [task("c", "failed")])
    const working = run("r4", [task("d", "running")])

    expect(summary([asking, review, working], ["a"])).toEqual(["3 Runs", "2 need you"])
    expect(summary([failed, working])).toEqual(["2 Runs", "1 failed"])
    expect(summary([asking, failed, working], ["a"])).toEqual(["3 Runs", "1 needs you", "1 failed"])
  })

  // Scenario: nothing needs the owner. The row says how many run only when some but not all do.
  test("says how many run only when nothing needs the owner and some do not run", () => {
    const working = run("r1", [task("a", "running")])
    const queued = run("r2", [task("b", "ready")])

    expect(summary([working, queued, run("r3", [])])).toEqual(["3 Runs", "1 running"])
    expect(summary([working, run("r2", [task("b", "running")])])).toEqual(["2 Runs"])
    expect(summary([queued, run("r3", [])])).toEqual(["2 Runs"])
  })

  // Scenario: the list opens. Runs that need the owner or failed come first, after Orca's attention-first rule;
  // the others keep their order.
  test("puts the Runs that need the owner or failed first, the others in their order", () => {
    const runs = [
      run("r1", [task("a", "running")]),
      run("r2", [task("b", "failed")]),
      run("r3", [task("c", "ready")]),
      run("r4", [task("d", "running")]),
      run("r5", [task("e", "succeeded")]),
    ]

    expect(attentionFirst(runs, new Set(["d"])).map((r) => r.run.id)).toEqual([
      "r2",
      "r4",
      "r1",
      "r3",
      "r5",
    ])
    expect(attentionFirst(runs, new Set(["d"]))[0]?.state).toMatchObject({ tone: "failed" })
  })
})

describe("what the dock reads", () => {
  // Scenario: only questions to the owner that are still open mark a Task as waiting for him; only wake-up rows
  // count as news of the Runs.
  test("open questions to the owner and wake-up rows", () => {
    const q = (id: string, more: Partial<Question>) =>
      ({ id, task_id: id, status: "open", addressed_to: "owner", ...more }) as Question
    expect([
      ...askingTasks([
        q("a", {}),
        q("b", { addressed_to: "coordinator" }),
        q("c", { status: "answered" }),
      ]),
    ]).toEqual(["a"])

    const m = (seq: number, more: Partial<ChatMessage>) =>
      ({ seq, chat_id: "c", role: "system", text: "", created_at: "", ...more }) as ChatMessage
    expect(
      wakeCount([m(1, { kind: "wake" }), m(2, { kind: "failed" }), m(3, { role: "owner" })]),
    ).toBe(1)
  })
})
