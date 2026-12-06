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

const counts = (requests: number, prompt = 1000, completion = 200) => ({
  requests,
  failed: 0,
  prompt_tokens: prompt,
  measured_prompt_tokens: prompt,
  estimated_requests: 0,
  estimated_prompt_tokens: 0,
  cached_tokens: 0,
  completion_tokens: completion,
  reasoning_tokens: 0,
  cost_micros: 0,
  unpriced: 0,
  web_searches: 0,
  audio_seconds: 0,
  characters: 0,
  images: 0,
})

type FakeModelGroup = {
  id: string
  name: string
  base?: string
  effort?: string
  counts: ReturnType<typeof counts>
}

function makeUsage(byModel: FakeModelGroup[]) {
  const totals = byModel.reduce(
    (acc, g) => ({
      ...acc,
      requests: acc.requests + g.counts.requests,
      prompt_tokens: acc.prompt_tokens + g.counts.prompt_tokens,
      measured_prompt_tokens: acc.measured_prompt_tokens + g.counts.measured_prompt_tokens,
      completion_tokens: acc.completion_tokens + g.counts.completion_tokens,
    }),
    counts(0, 0, 0),
  )

  return {
    since: "2026-12-04T16:00:00Z",
    until: "2026-12-05T16:00:00Z",
    bucket_seconds: 3600,
    ledger: false,
    totals,
    buckets: [],
    by_model: byModel,
    by_key: [],
    by_account: [],
    by_provider: [],
    speed_by_account: [],
  }
}

function mockUsageAPI(byModel: FakeModelGroup[]) {
  const usage = makeUsage(byModel)
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
    if (url.includes("/api/v1/gateway/usage/requests")) {
      return json({ data: [], has_more: false })
    }
    if (url.includes("/api/v1/gateway/usage/tasks")) {
      return json({ data: [], has_more: false })
    }
    if (url.includes("/api/v1/gateway/usage")) {
      return json(usage)
    }
    return json({}, 404)
  })
}

function renderUsage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRootRoute({ component: () => <Outlet /> })
  const usageRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/usage",
    component: UsageScreen,
  })
  const router = createRouter({
    routeTree: root.addChildren([usageRoute]),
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

function headerTexts(table: HTMLElement): string[] {
  return within(table)
    .getAllByRole("columnheader")
    .map((h) => h.textContent?.trim() ?? "")
}

function cellText(row: HTMLElement, index: number): string {
  return within(row).getAllByRole("cell")[index]?.textContent?.trim() ?? ""
}

test("groups three Neon variant rows under one Gemini 4 Neon row with Low, Medium and High", async () => {
  const user = userEvent.setup()
  mockUsageAPI([
    {
      id: "antigravity-subscription/gemini-4-neon-low",
      name: "antigravity-subscription/gemini-4-neon-low",
      base: "gemini-4-neon",
      effort: "low",
      counts: counts(2, 2000),
    },
    {
      id: "antigravity-subscription/gemini-4-neon-medium",
      name: "antigravity-subscription/gemini-4-neon-medium",
      base: "gemini-4-neon",
      effort: "medium",
      counts: counts(3, 3000),
    },
    {
      id: "antigravity-subscription/gemini-4-neon-high",
      name: "antigravity-subscription/gemini-4-neon-high",
      base: "gemini-4-neon",
      effort: "high",
      counts: counts(1, 1000),
    },
  ])

  renderUsage()

  const table = await screen.findByRole("table", { name: "Usage by model" })
  const rows = within(table).getAllByRole("row").slice(1)
  expect(rows).toHaveLength(1)

  const headers = headerTexts(table)
  expect(headers).toContain("Effort")
  const effortCol = headers.indexOf("Effort")
  const requestsCol = headers.indexOf("Requests")

  const [neonRow] = rows
  if (!neonRow) throw new Error("expected 1 grouped Neon row")

  expect(cellText(neonRow, 0)).toBe("Gemini 4 Neon")
  expect(cellText(neonRow, effortCol)).toBe("Low, Medium, High")
  expect(cellText(neonRow, requestsCol)).toBe("6")

  await user.click(
    within(neonRow).getByRole("button", { name: /Show the efforts of gemini-4-neon/i }),
  )

  const expandedRows = within(table).getAllByRole("row").slice(1)
  expect(expandedRows).toHaveLength(4)
  expect(expandedRows.slice(1).map((r) => [cellText(r, 0), cellText(r, effortCol)])).toEqual([
    ["antigravity-subscription/gemini-4-neon-low", "Low"],
    ["antigravity-subscription/gemini-4-neon-medium", "Medium"],
    ["antigravity-subscription/gemini-4-neon-high", "High"],
  ])
})

test("shows a Claude row with its request effort", async () => {
  mockUsageAPI([
    {
      id: "claude-opus-5-5",
      name: "claude-opus-5-5",
      base: "claude-opus-5-5",
      effort: "high",
      counts: counts(4, 4000),
    },
  ])

  renderUsage()

  const table = await screen.findByRole("table", { name: "Usage by model" })
  const headers = headerTexts(table)
  expect(headers).toContain("Effort")
  const effortCol = headers.indexOf("Effort")

  const rows = within(table).getAllByRole("row").slice(1)
  expect(rows).toHaveLength(1)
  const [claudeRow] = rows
  if (!claudeRow) throw new Error("expected 1 Claude row")

  expect(cellText(claudeRow, effortCol)).toBe("High")
})

test("shows a dash for a row with no effort", async () => {
  mockUsageAPI([
    {
      id: "small",
      name: "small",
      base: "small",
      counts: counts(1, 500),
    },
  ])

  renderUsage()

  const table = await screen.findByRole("table", { name: "Usage by model" })
  const headers = headerTexts(table)
  expect(headers).toContain("Effort")
  const effortCol = headers.indexOf("Effort")

  const rows = within(table).getAllByRole("row").slice(1)
  expect(rows).toHaveLength(1)
  const [row] = rows
  if (!row) throw new Error("expected 1 row")

  expect(cellText(row, effortCol)).toBe("—")
})

test("does not group a non-variant model whose name merely contains -high elsewhere", async () => {
  mockUsageAPI([
    {
      id: "my-high-model",
      name: "my-high-model",
      counts: counts(1, 1000),
    },
    {
      id: "antigravity-subscription/gemini-4-neon-low",
      name: "antigravity-subscription/gemini-4-neon-low",
      base: "gemini-4-neon",
      effort: "low",
      counts: counts(1, 1000),
    },
    {
      id: "antigravity-subscription/gemini-4-neon-high",
      name: "antigravity-subscription/gemini-4-neon-high",
      base: "gemini-4-neon",
      effort: "high",
      counts: counts(1, 1000),
    },
    {
      id: "other-high-speed",
      name: "other-high-speed",
      counts: counts(1, 1000),
    },
  ])

  renderUsage()

  const table = await screen.findByRole("table", { name: "Usage by model" })
  const rows = within(table).getAllByRole("row").slice(1)
  expect(rows).toHaveLength(3)

  const headers = headerTexts(table)
  expect(headers).toContain("Effort")
  const effortCol = headers.indexOf("Effort")

  expect(rows.map((r) => [cellText(r, 0), cellText(r, effortCol)])).toEqual([
    ["my-high-model", "—"],
    ["Gemini 4 Neon", "Low, High"],
    ["other-high-speed", "—"],
  ])
})
