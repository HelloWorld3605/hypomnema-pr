import { act, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { Approval, Bot, Chat, Dispatch, Node } from "@/api/generated/types.gen"
import { board, run, task } from "@/features/work/fixtures"
import { boardCards, type Card } from "@/features/work/work-state"

import * as teamMap from "./team-map"
import { TeamScreen } from "./team-screen"

const useBotsMock =
  vi.fn<() => { data: Bot[]; isPending: boolean; error: null; refetch: () => Promise<void> }>()
const useChatsMock = vi.fn<(opts?: unknown) => { data: Chat[] }>()
const usePendingMock = vi.fn<() => { data: Approval[] }>()
const useMachinesMock = vi.fn<() => { data: Node[] }>()
const useWorkMock = vi.fn<() => { cards: Card[] }>()

const navigateMock = vi.fn<(opts: unknown) => void>()

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => navigateMock,
}))

vi.mock("@/components/page-header", () => ({
  PageHeader: () => null,
  PageHeading: ({ title }: { title: string }) => <h1>{title}</h1>,
}))

vi.mock("@/features/bots/use-bots", () => ({
  useBots: () => useBotsMock(),
}))

vi.mock("@/features/shell/chats", () => ({
  useChats: (opts?: unknown) => useChatsMock(opts),
}))

vi.mock("@/features/approvals/use-approvals", () => ({
  usePending: () => usePendingMock(),
}))

vi.mock("@/features/machines/use-machines", () => ({
  useMachines: () => useMachinesMock(),
}))

vi.mock("@/features/work/use-work", () => ({
  useWork: () => useWorkMock(),
}))

const baseNow = Date.parse("2026-11-13T12:00:00Z")

const bot = (id: string): Bot => ({
  id,
  name: id,
  position: 0,
  main: true,
  instructions: "",
  memory: "",
  memory_limit: 2200,
  fallbacks: [],
  skills: [],
  skills_off: [],
  preset: "full",
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  scopes: {},
  tool_display: "on",
  guaranteed_dispatches: 4,
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
})

const chat = (id: string, botId: string): Chat => ({
  id,
  title: `chat ${id}`,
  bot: botId,
  working: false,
  coordinator: true,
  routine: false,
  channel: false,
  created_at: "2026-11-13T09:00:00Z",
  updated_at: "2026-11-13T09:00:00Z",
})

const node = (id: string): Node => ({
  id,
  name: id,
  status: "active",
  max_dispatches: 2,
  reserved: { cpu_millis: 0, memory_bytes: 0 },
  allocatable: { cpu_millis: 0, memory_bytes: 0 },
  requested: { cpu_millis: 0, memory_bytes: 0 },
  runtimes: [],
  connected: true,
  active: 1,
  created_at: "2026-11-01T00:00:00Z",
})

const dispatch = (nodeId: string, m: Partial<Dispatch> = {}): Dispatch => ({
  id: `dsp_${nodeId}`,
  task_id: "",
  node_id: nodeId,
  status: "running",
  epoch: 1,
  created_at: "2026-11-13T11:59:40Z",
  updated_at: "2026-11-13T11:59:40Z",
  started_at: "2026-11-13T11:59:40Z",
  ...m,
})

class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(baseNow)
  vi.stubGlobal("ResizeObserver", ResizeObserverStub)
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

// Scenario: TeamScreen stays idle across 1 Hz timer ticks while leaf elapsed timers on a waiting machine
// line and a running handoff row still advance every second, and Handoffs refreshes its 24 h edge cutoff
// only on its coarse 30 s tick.
test("does not re-render TeamScreen every second while leaf elapsed timers tick", () => {
  const botsData = [bot("coordinator")]
  const chatsData = [chat("c1", "coordinator")]
  const machinesData = [node("builder")]
  const cards = boardCards(
    board(
      [
        task("t1", "r1", {
          status: "running",
          profile: "codex",
          spec: "Fix team timer",
          latest_dispatch: dispatch("builder", {
            task_id: "t1",
            started_at: "2026-11-13T11:59:40Z",
            waiting_since: "2026-11-13T11:59:50Z",
          }),
        }),
      ],
      [run("r1", { bot: "coordinator", chat_id: "c1", objective: "Ship fix" })],
    ),
  )

  useBotsMock.mockReturnValue({
    data: botsData,
    isPending: false,
    error: null,
    refetch: vi.fn<() => Promise<void>>(),
  })
  useChatsMock.mockReturnValue({ data: chatsData })
  usePendingMock.mockReturnValue({ data: [] })
  useMachinesMock.mockReturnValue({ data: machinesData })
  useWorkMock.mockReturnValue({ cards })

  const snapshotSpy = vi.spyOn(teamMap, "teamMapSnapshot")
  const edgesSpy = vi.spyOn(teamMap, "buildTeamMapEdges")

  render(<TeamScreen onOpenTask={vi.fn<(taskId: string) => void>()} />)

  const initialScreenRenders = useBotsMock.mock.calls.length
  const initialSnapshotCalls = snapshotSpy.mock.calls.length
  const initialEdgesCalls = edgesSpy.mock.calls.length

  expect(screen.getByTestId("team-work")).toHaveTextContent("Waiting for an answer · 10s")
  expect(screen.getByTestId("team-handoff")).toHaveTextContent("20s")

  // Advance 5 seconds: 5 ticks of the 1 s leaf timers.
  act(() => {
    vi.advanceTimersByTime(5_000)
  })

  // Leaf elapsed displays updated to the second.
  expect(screen.getByTestId("team-work")).toHaveTextContent("Waiting for an answer · 15s")
  expect(screen.getByTestId("team-handoff")).toHaveTextContent("25s")

  // TeamScreen did not re-render and edges did not recompute on the 1 s ticks.
  expect(useBotsMock).toHaveBeenCalledTimes(initialScreenRenders)
  expect(snapshotSpy).toHaveBeenCalledTimes(initialSnapshotCalls)
  expect(edgesSpy).toHaveBeenCalledTimes(initialEdgesCalls)

  // Advance another 25 seconds (30 s total): coarse Handoffs refresh runs once, TeamScreen still does not re-render.
  act(() => {
    vi.advanceTimersByTime(25_000)
  })

  expect(screen.getByTestId("team-work")).toHaveTextContent("Waiting for an answer · 40s")
  expect(screen.getByTestId("team-handoff")).toHaveTextContent("50s")
  expect(useBotsMock).toHaveBeenCalledTimes(initialScreenRenders)
  expect(snapshotSpy).toHaveBeenCalledTimes(initialSnapshotCalls + 1)
  expect(edgesSpy).toHaveBeenCalledTimes(initialEdgesCalls + 1)
})

// Scenario (issue #2027 P1 2): 12 failed Tasks of the same Bot and profile live in their own Failed section
// and must not crowd out a Queued handoff row in "Who hands work to whom".
test("keeps Queued handoff rows visible when 12 Tasks have failed", () => {
  const botsData = [bot("pilot")]
  const chatsData = [chat("c1", "pilot")]
  const failedTasks = Array.from({ length: 12 }, (_, i) =>
    task(`f${i + 1}`, "r1", {
      status: "failed",
      profile: "implementer",
      spec: `Failed task ${i + 1}`,
      updated_at: `2026-11-13T11:${String(59 - i).padStart(2, "0")}:00Z`,
    }),
  )
  const queuedTask = task("q1", "r1", {
    status: "ready",
    profile: "reviewer",
    spec: "Queued review",
    updated_at: "2026-11-13T11:59:30Z",
  })
  const cards = boardCards(
    board(
      [...failedTasks, queuedTask],
      [run("r1", { bot: "pilot", chat_id: "c1", objective: "Ship fix" })],
    ),
  )

  useBotsMock.mockReturnValue({
    data: botsData,
    isPending: false,
    error: null,
    refetch: vi.fn<() => Promise<void>>(),
  })
  useChatsMock.mockReturnValue({ data: chatsData })
  usePendingMock.mockReturnValue({ data: [] })
  useMachinesMock.mockReturnValue({ data: [] })
  useWorkMock.mockReturnValue({ cards })

  render(<TeamScreen onOpenTask={vi.fn<(taskId: string) => void>()} />)

  const handoffs = screen.getByRole("list", { name: "Who hands work to whom" })
  expect(within(handoffs).getByText("reviewer")).toBeInTheDocument()
  expect(within(handoffs).getByText("Queued")).toBeInTheDocument()

  const failedList = screen.getByRole("list", { name: "Failed Tasks" })
  expect(within(failedList).getAllByTestId("team-failed")).toHaveLength(12)
})

test("TeamScreen renders layout-matched Skeletons while loading and an actionable New Bot CTA when empty", () => {
  navigateMock.mockReset()
  useChatsMock.mockReturnValue({ data: [] })
  usePendingMock.mockReturnValue({ data: [] })
  useMachinesMock.mockReturnValue({ data: [] })
  useWorkMock.mockReturnValue({ cards: [] })

  useBotsMock.mockReturnValue({
    data: [],
    isPending: true,
    error: null,
    refetch: vi.fn<() => Promise<void>>(),
  })
  const { container, rerender } = render(
    <TeamScreen onOpenTask={vi.fn<(taskId: string) => void>()} />,
  )
  const skeletons = container.querySelectorAll('[data-slot="skeleton"]')
  expect(skeletons.length).toBeGreaterThan(0)
  expect(skeletons[0]?.className).toContain("motion-reduce:animate-none")

  useBotsMock.mockReturnValue({
    data: [],
    isPending: false,
    error: null,
    refetch: vi.fn<() => Promise<void>>(),
  })
  rerender(<TeamScreen onOpenTask={vi.fn<(taskId: string) => void>()} />)

  const cta = screen.getByRole("button", { name: "New Bot" })
  cta.click()
  expect(navigateMock).toHaveBeenCalledWith({ to: "/bots/new" })
})
