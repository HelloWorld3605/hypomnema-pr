import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useRef, useState } from "react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { Bot, BotSettings, Model } from "@/api/generated/types.gen"

import { BotDrawer } from "./bot-drawer"

beforeEach(() => {
  window.localStorage.clear()
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const sampleBot = (m: Partial<Bot> = {}): Bot => ({
  id: "researcher",
  name: "researcher",
  position: 1,
  main: false,
  model: "gpt-luna",
  provider: "gateway",
  instructions: "Answer with sources.",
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
  repos: ["kl3inIT/hypomnema"],
  tool_display: "on",
  guaranteed_dispatches: 4,
  created_at: new Date(Date.now() - 48 * 3_600_000).toISOString(),
  updated_at: new Date(Date.now() - 2 * 3_600_000).toISOString(),
  ...m,
})

const sampleModels: Model[] = [
  { provider: "gateway", name: "gpt-luna", kind: "model_gateway", hidden: false },
]

function mockApi(initial: Bot = sampleBot()) {
  let current = { ...initial }
  const saved: BotSettings[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
    const path = new URL(url, "http://localhost").pathname.replace("/api/v1", "")
    const method = init?.method ?? (input instanceof Request ? input.method : "GET")

    if (path === "/bots" && method === "GET") return json({ data: [current] })
    if (path === `/bots/${current.id}` && method === "GET") return json(current)
    if (path === `/bots/${current.id}` && method === "PUT") {
      const raw = input instanceof Request ? await input.text() : String(init?.body ?? "{}")
      const body = JSON.parse(raw) as BotSettings
      saved.push(body)
      current = {
        ...current,
        ...body,
        instructions: body.instructions ?? "",
        updated_at: new Date().toISOString(),
      }
      return json(current)
    }
    if (path === "/models") return json({ data: sampleModels })
    if (path === "/skills") return json({ data: [] })
    if (path === "/tools") return json({ data: [] })
    if (path === "/profiles") return json({ data: [] })
    if (path === "/integrations") return json({ data: [] })
    if (path === "/integrations/hosts") return json({ data: [] })
    if (path === "/routines") return json({ data: [] })
    return json({ data: [] })
  })

  return { saved }
}

function Harness({
  botId = "researcher",
  botName = "researcher",
}: {
  botId?: string
  botName?: string
}) {
  const triggerRef = useRef<HTMLButtonElement>(null)
  const [open, setOpen] = useState(false)

  return (
    <div>
      <button
        ref={triggerRef}
        type="button"
        aria-expanded={open}
        aria-label={`${botName} settings`}
        onClick={() => setOpen((was) => !was)}
      >
        {botName}
      </button>
      <BotDrawer
        botId={botId}
        botName={botName}
        open={open}
        onOpenChange={setOpen}
        finalFocus={triggerRef}
      />
    </div>
  )
}

function renderHarness() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const root = createRootRoute({ component: () => <Outlet /> })
  const chatRoute = createRoute({
    getParentRoute: () => root,
    path: "/chats/$chatId",
    component: () => <Harness />,
  })
  const botRoute = createRoute({
    getParentRoute: () => root,
    path: "/bots/$id",
    component: () => <div>Full bot page</div>,
  })
  const router = createRouter({
    routeTree: root.addChildren([chatRoute, botRoute]),
    history: createMemoryHistory({ initialEntries: ["/chats/cht_1"] }),
  })

  return {
    router,
    ...render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  }
}

test("opens BotDrawer with tabs, edits overview instructions, and returns focus on Escape", async () => {
  const user = userEvent.setup()
  const { saved } = mockApi()
  renderHarness()

  const trigger = await screen.findByRole("button", { name: "researcher settings" })
  expect(trigger).toHaveAttribute("aria-expanded", "false")

  await user.click(trigger)
  expect(trigger).toHaveAttribute("aria-expanded", "true")

  const dialog = await screen.findByRole("dialog")
  expect(dialog).toHaveAttribute("data-side", "right")
  expect(dialog.className).toContain("motion-reduce:transition-none")

  // Header shows name, model, and compact link to full page.
  expect(within(dialog).getByRole("heading", { name: "researcher" })).toBeInTheDocument()
  const fullPage = within(dialog).getByRole("link", { name: /open full page/i })
  expect(fullPage).toHaveAttribute("href", "/bots/researcher")

  // Overview tab edits instructions and saves.
  const instructions = await within(dialog).findByLabelText("Instructions")
  expect(instructions).toHaveValue("Answer with sources.")
  await user.clear(instructions)
  await user.type(instructions, "Be concise and cite files.")
  await user.click(within(dialog).getByRole("button", { name: "Save" }))
  await waitFor(() => expect(saved).toHaveLength(1))
  expect(saved[0]?.instructions).toBe("Be concise and cite files.")

  // Switch across Access & Skills, Repos, and Routines tabs.
  await user.click(within(dialog).getByRole("tab", { name: "Access & Skills" }))
  expect(await within(dialog).findByRole("heading", { name: "Connections" })).toBeInTheDocument()

  await user.click(within(dialog).getByRole("tab", { name: "Repos" }))
  expect(await within(dialog).findByText("kl3inIT/hypomnema")).toBeInTheDocument()

  await user.click(within(dialog).getByRole("tab", { name: "Routines" }))
  expect(await within(dialog).findByRole("heading", { name: "Routines" })).toBeInTheDocument()

  // Escape closes the drawer and returns focus to the trigger button.
  await user.keyboard("{Escape}")
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
  expect(trigger).toHaveAttribute("aria-expanded", "false")
  expect(trigger).toHaveFocus()
})

test("opens as a bottom sheet on mobile viewports", async () => {
  const user = userEvent.setup()
  mockApi()
  vi.spyOn(window, "innerWidth", "get").mockReturnValue(390)
  vi.spyOn(window, "matchMedia").mockImplementation(
    (query) =>
      ({
        matches: query.includes("max-width"),
        media: query,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }) as MediaQueryList,
  )

  renderHarness()
  await user.click(await screen.findByRole("button", { name: "researcher settings" }))

  const dialog = await screen.findByRole("dialog")
  expect(dialog).toHaveAttribute("data-side", "bottom")
})
