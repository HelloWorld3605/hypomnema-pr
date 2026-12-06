import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { GatewayTaskUsage } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"
import { TooltipProvider } from "@/components/ui/tooltip"

import { UsageScreen } from "./usage-screen"

beforeEach(() => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const sampleUsage = {
  since: "2026-12-04T16:00:00Z",
  until: "2026-12-05T16:00:00Z",
  bucket_seconds: 3600,
  ledger: false,
  totals: {
    requests: 6,
    failed: 1,
    prompt_tokens: 8300,
    measured_prompt_tokens: 8300,
    estimated_requests: 0,
    estimated_prompt_tokens: 0,
    cached_tokens: 2950,
    completion_tokens: 1700,
    reasoning_tokens: 430,
    cost_micros: 2650,
    unpriced: 0,
    web_searches: 0,
    audio_seconds: 0,
    characters: 0,
    images: 0,
  },
  buckets: [],
  by_model: [
    {
      id: "claude-opus-5-5",
      name: "claude-opus-5-5",
      counts: {
        requests: 3,
        failed: 1,
        prompt_tokens: 3000,
        measured_prompt_tokens: 3000,
        estimated_requests: 0,
        estimated_prompt_tokens: 0,
        cached_tokens: 700,
        completion_tokens: 600,
        reasoning_tokens: 100,
        cost_micros: 1300,
        unpriced: 0,
        web_searches: 0,
        audio_seconds: 0,
        characters: 0,
        images: 0,
      },
    },
  ],
  by_key: [],
  by_account: [
    {
      id: "acc_fake_1",
      name: "work@example.com",
      runtime: "claude",
      counts: {
        requests: 5,
        failed: 1,
        prompt_tokens: 4300,
        measured_prompt_tokens: 4300,
        estimated_requests: 0,
        estimated_prompt_tokens: 0,
        cached_tokens: 950,
        completion_tokens: 900,
        reasoning_tokens: 130,
        cost_micros: 1750,
        unpriced: 0,
        web_searches: 0,
        audio_seconds: 0,
        characters: 0,
        images: 0,
      },
    },
  ],
  by_provider: [],
  speed_by_account: [],
}

const sampleTaskRows: GatewayTaskUsage[] = [
  {
    id: "dispatch:dsp_fake_running",
    kind: "dispatch",
    task_id: "tsk_fake_running",
    task_title: "Add exponential backoff to charge retries",
    repository: "acme/payments",
    runtime: "claude",
    model: "claude-opus-5-5",
    model_count: 2,
    provider: "claude-subscription",
    account_id: "acc_fake_1",
    account_label: "work@example.com",
    account_runtime: "claude",
    account_count: 1,
    started_at: "2026-12-05T14:00:00Z",
    last_active_at: "2026-12-05T15:50:00Z",
    duration_ms: 6_600_000,
    requests: 3,
    gateway_requests: 3,
    worker_turns: 0,
    failed: 1,
    prompt_tokens: 3000,
    cached_tokens: 700,
    cache_write_tokens: 250,
    completion_tokens: 600,
    reasoning_tokens: 100,
    cost_micros: 1300,
    unpriced: 0,
    running: true,
  },
  {
    id: "dispatch:dsp_fake_worker",
    kind: "dispatch",
    task_id: "tsk_fake_worker",
    task_title: "Verify HMAC header before JSON decode",
    repository: "acme/checkout",
    runtime: "agy",
    model: "antigravity/gemini-4-neon",
    model_count: 1,
    provider: "antigravity",
    account_id: "acc_fake_2",
    account_label: "neon@example.com",
    account_runtime: "agy",
    account_count: 1,
    started_at: "2026-12-05T15:30:00Z",
    last_active_at: "2026-12-05T15:30:45Z",
    duration_ms: 45_000,
    requests: 1,
    gateway_requests: 0,
    worker_turns: 1,
    failed: 0,
    prompt_tokens: 4000,
    cached_tokens: 2000,
    cache_write_tokens: 250,
    completion_tokens: 800,
    reasoning_tokens: 300,
    cost_micros: 900,
    unpriced: 0,
    running: false,
  },
  {
    id: "chat:cht_fake_deploy",
    kind: "chat",
    chat_id: "cht_fake_deploy",
    chat_title: "Deploy checklist",
    bot_name: "Ops Assistant",
    runtime: "pi",
    model: "claude-sonnet-5-5",
    model_count: 1,
    provider: "claude-subscription",
    account_id: "acc_fake_1",
    account_label: "work@example.com",
    account_runtime: "claude",
    account_count: 1,
    started_at: "2026-12-05T15:00:00Z",
    last_active_at: "2026-12-05T15:15:00Z",
    duration_ms: 900_000,
    requests: 2,
    gateway_requests: 2,
    worker_turns: 0,
    failed: 0,
    prompt_tokens: 1300,
    cached_tokens: 250,
    cache_write_tokens: 75,
    completion_tokens: 300,
    reasoning_tokens: 30,
    cost_micros: 450,
    unpriced: 0,
    running: false,
  },
  {
    id: "dispatch:dispatch-eeeeeeeeeeeeeeeeeeeeeeeeee",
    kind: "dispatch",
    task_title: "A removed Task",
    runtime: "claude",
    model: "claude-opus-5-5",
    model_count: 1,
    provider: "claude-subscription",
    account_count: 0,
    started_at: "2026-12-05T12:00:00Z",
    last_active_at: "2026-12-05T12:05:00Z",
    duration_ms: 300_000,
    requests: 1,
    gateway_requests: 1,
    worker_turns: 0,
    failed: 0,
    prompt_tokens: 800,
    cached_tokens: 50,
    cache_write_tokens: 0,
    completion_tokens: 90,
    reasoning_tokens: 0,
    cost_micros: 150,
    unpriced: 0,
    running: false,
  },
]

function renderUsage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRootRoute({ component: () => <Outlet /> })
  const usageRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/usage",
    component: UsageScreen,
  })
  const gridRoute = createRoute({
    getParentRoute: () => root,
    path: "/grid",
    component: () => <div>Grid</div>,
  })
  const chatRoute = createRoute({
    getParentRoute: () => root,
    path: "/chats/$chatId",
    component: () => <div>Chat</div>,
  })
  const router = createRouter({
    routeTree: root.addChildren([usageRoute, gridRoute, chatRoute]),
    history: createMemoryHistory({ initialEntries: ["/settings/usage"] }),
  })
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <SidebarProvider>
          <RouterProvider router={router} />
        </SidebarProvider>
      </TooltipProvider>
    </QueryClientProvider>,
  )
}

test("By Task view renders running mark, chat row, worker turns, links, and no bare ids", async () => {
  const user = userEvent.setup()
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
    if (url.includes("/api/v1/gateway/usage/requests")) {
      return json({ data: [], has_more: false })
    }
    if (url.includes("/api/v1/gateway/usage/tasks")) {
      return json({ data: sampleTaskRows, has_more: false })
    }
    if (url.includes("/api/v1/gateway/usage")) {
      return json(sampleUsage)
    }
    return json({}, 404)
  })

  renderUsage()

  const byTaskTab = await screen.findByRole("tab", { name: "By Task" })
  await user.click(byTaskTab)

  const table = await screen.findByRole("table", { name: "Usage by Task" })
  const rows = within(table).getAllByRole("row").slice(1)
  expect(rows).toHaveLength(4)
  const [runningRow, workerRow, chatRow, removedRow] = rows
  if (!runningRow || !workerRow || !chatRow || !removedRow) throw new Error("expected 4 rows")

  // Row 0: Running Dispatch with Task link, repository, Running badge, gateway requests.
  const taskLink = within(runningRow).getByRole("link", {
    name: "Add exponential backoff to charge retries",
  })
  expect(taskLink.getAttribute("href")).toBe("/grid?task=tsk_fake_running")
  expect(within(runningRow).getByText("Running")).toBeTruthy()
  expect(within(runningRow).getByText("acme/payments")).toBeTruthy()
  expect(within(runningRow).getByText("3 req")).toBeTruthy()
  expect(within(runningRow).getByText("1 failed")).toBeTruthy()

  // Row 1: Finished worker Dispatch (native agy) shows 1 turn and no Running badge.
  expect(within(workerRow).queryByText("Running")).toBeNull()
  expect(within(workerRow).getByText("1 turn")).toBeTruthy()
  expect(within(workerRow).getByText("Antigravity")).toBeTruthy()

  // Row 2: Chat row shows Bot name and chat link, no Running badge.
  expect(within(chatRow).getByText("Ops Assistant")).toBeTruthy()
  const chatLink = within(chatRow).getByRole("link", { name: "Deploy checklist" })
  expect(chatLink.getAttribute("href")).toBe("/chats/cht_fake_deploy")
  expect(within(chatRow).queryByText("Running")).toBeNull()

  // Row 3: Removed Task shows fallback text, never a bare id.
  expect(within(removedRow).getByText("A removed Task")).toBeTruthy()

  // Visible text of the entire table and phone cards must never contain bare internal IDs.
  const visible = table.textContent ?? ""
  for (const bareId of [
    "dsp_fake_running",
    "dsp_fake_worker",
    "tsk_fake_running",
    "tsk_fake_worker",
    "cht_fake_deploy",
    "acc_fake_1",
    "acc_fake_2",
    "dispatch-eeeeeeeeeeeeeeeeeeeeeeeeee",
  ]) {
    expect(visible).not.toContain(bareId)
  }

  // Phone cards show both started_at and last_active_at (matching desktop RowTiming).
  const cardsContainer = screen.getByLabelText("Usage by Task cards")
  const cards = cardsContainer.querySelectorAll("article")
  expect(cards).toHaveLength(4)
  const runningCard = cards[0]
  if (!runningCard) throw new Error("expected running card")
  const runningTimes = Array.from(runningCard.querySelectorAll("time")).map((el) =>
    el.getAttribute("datetime"),
  )
  expect(runningTimes).toContain(sampleTaskRows[0]?.started_at)
  expect(runningTimes).toContain(sampleTaskRows[0]?.last_active_at)
})

test("Requests filter is preserved when switching to By Task and back", async () => {
  const user = userEvent.setup()
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
    if (url.includes("/api/v1/gateway/usage/requests")) {
      return json({ data: [], has_more: false })
    }
    if (url.includes("/api/v1/gateway/usage/tasks")) {
      return json({ data: sampleTaskRows, has_more: false })
    }
    if (url.includes("/api/v1/gateway/usage")) {
      return json(sampleUsage)
    }
    return json({}, 404)
  })

  renderUsage()

  const search = await screen.findByRole("searchbox", { name: "Search requests" })
  await user.type(search, "timeout")
  await user.click(screen.getByRole("button", { name: "Failed" }))
  expect(screen.getByRole("button", { name: "Clear filters (2)" })).toBeTruthy()

  // Switch to By Task and back to Requests.
  await user.click(screen.getByRole("tab", { name: "By Task" }))
  await screen.findByRole("table", { name: "Usage by Task" })
  await user.click(screen.getByRole("tab", { name: "Requests" }))

  const searchAfter = await screen.findByRole("searchbox", { name: "Search requests" })
  expect((searchAfter as HTMLInputElement).value).toBe("timeout")
  expect(screen.getByRole("button", { name: "Clear filters (2)" })).toBeTruthy()
})
