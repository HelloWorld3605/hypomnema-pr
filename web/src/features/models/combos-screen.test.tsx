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
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { GatewayModel, Provider } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"

import { CombosScreen } from "./combos-screen"

beforeEach(() => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  Element.prototype.scrollIntoView = vi.fn<() => void>()
  if (!("ResizeObserver" in globalThis)) {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    )
  }
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const now = "2026-12-04T00:00:00Z"

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const providers: Provider[] = [
  {
    name: "codex-subscription",
    kind: "codex_subscription",
    models: ["gpt-6.1-sol"],
    hidden_models: [],
    source: "",
    updated_at: now,
  },
  {
    name: "claude-subscription",
    kind: "claude_subscription",
    models: ["claude-sonnet-5-5"],
    hidden_models: [],
    source: "",
    updated_at: now,
  },
]

const initialModels: GatewayModel[] = [
  {
    name: "claude-subscription/claude-sonnet-5-5",
    in_table: false,
    targets: [{ provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" }],
    hidden: false,
    updated_at: now,
    attributes: {
      context_window: { source: "models_dev", value: 200_000 },
      max_output: { source: "models_dev", value: 16_384 },
      input: { source: "models_dev", value: ["text"] },
      reasoning: { source: "models_dev", value: true },
      efforts: { source: "unknown" },
    },
  },
  {
    name: "coding/fast",
    in_table: true,
    targets: [
      { provider: "codex-subscription", upstream_model: "gpt-6.1-sol" },
      { provider: "claude-subscription", upstream_model: "retired-model" },
    ],
    hidden: false,
    updated_at: now,
    attributes: {
      context_window: { source: "set", value: 250_000 },
      max_output: { source: "models_dev", value: 32_000 },
      input: { source: "models_dev", value: ["text"] },
      reasoning: { source: "models_dev", value: true },
      efforts: { source: "unknown" },
    },
  },
]

function renderScreen(models: GatewayModel[]) {
  let current = [...models]
  const sent: { method: string; path: string; body?: unknown }[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const url = new URL(request.url, "http://localhost")
    const path = url.pathname.replace("/api/v1", "")

    if (request.method === "GET" && path === "/gateway/models") {
      return json({ data: current })
    }
    if (request.method === "GET" && path === "/providers") {
      return json({ data: providers })
    }
    if (request.method === "PUT" && path.startsWith("/gateway/models/")) {
      const name = decodeURIComponent(path.slice("/gateway/models/".length))
      const body = (await request.clone().json()) as {
        targets: GatewayModel["targets"]
        attributes?: { context_window?: number; max_output?: number }
      }
      sent.push({ method: "PUT", path, body })
      const saved: GatewayModel = {
        name,
        in_table: true,
        targets: body.targets,
        hidden: false,
        updated_at: now,
        attributes: {
          context_window: body.attributes?.context_window
            ? { source: "set", value: body.attributes.context_window }
            : { source: "models_dev", value: 200_000 },
          max_output: body.attributes?.max_output
            ? { source: "set", value: body.attributes.max_output }
            : { source: "models_dev", value: 16_384 },
          input: { source: "models_dev", value: ["text"] },
          reasoning: { source: "models_dev", value: true },
          efforts: { source: "unknown" },
        },
      }
      current = [...current.filter((m) => m.name !== name), saved]
      return json(saved)
    }
    if (request.method === "DELETE" && path.startsWith("/gateway/models/")) {
      const name = decodeURIComponent(path.slice("/gateway/models/".length))
      sent.push({ method: "DELETE", path })
      current = current.filter((m) => m.name !== name)
      return new Response(null, { status: 204 })
    }

    throw new Error(`unexpected request: ${request.method} ${path}`)
  })

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })

  const rootRoute = createRootRoute({ component: Outlet })
  const combosRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/settings/combos",
    component: CombosScreen,
  })
  const router = createRouter({
    routeTree: rootRoute.addChildren([combosRoute]),
    history: createMemoryHistory({ initialEntries: ["/settings/combos"] }),
  })

  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )

  return { sent }
}

test("lists combos with ordered target pills, stale warning badge, and filters by search", async () => {
  const user = userEvent.setup()
  renderScreen(initialModels)

  const card = await screen.findByTestId("combo-card")
  expect(card).toHaveAttribute("data-combo", "coding/fast")
  expect(within(card).getByTestId("combo-stale-badge")).toHaveTextContent("1 stale target")

  const pills = within(card).getAllByTestId("combo-target-pill")
  expect(pills.map((p) => p.textContent)).toEqual([
    "1.codex-subscription/gpt-6.1-sol",
    "2.claude-subscription/retired-model",
  ])

  // Auto-exposed subscription model is excluded from Combos list.
  expect(screen.queryByText("claude-subscription/claude-sonnet-5-5")).not.toBeInTheDocument()

  // Filtering hides non-matching combos.
  await user.type(screen.getByLabelText("Filter combos"), "nonexistent")
  expect(screen.queryByTestId("combo-card")).not.toBeInTheDocument()
  expect(screen.getByText(/No combos match/)).toBeInTheDocument()
})

test("creates a new combo with reordered targets and optional overrides, then deletes it", async () => {
  const user = userEvent.setup()
  const { sent } = renderScreen([])

  expect(await screen.findByText("No combos yet")).toBeInTheDocument()

  // Open create sheet.
  await user.click(screen.getAllByRole("button", { name: "New combo" })[0]!)
  await user.type(screen.getByLabelText("Model alias / ID"), "team/default")

  // Add first target.
  await user.click(screen.getByRole("button", { name: "Add target" }))
  await user.click(await screen.findByText("codex-subscription/gpt-6.1-sol"))

  // Add second target.
  await user.click(screen.getByRole("button", { name: "Add target" }))
  await user.click(await screen.findByText("claude-subscription/claude-sonnet-5-5"))

  // Move second target up so Claude is priority 1.
  await user.click(
    screen.getByRole("button", { name: "Move claude-subscription/claude-sonnet-5-5 up" }),
  )

  // Set optional context window override.
  await user.type(screen.getByLabelText("Context window (optional)"), "180000")

  // Submit.
  await user.click(screen.getByRole("button", { name: "Create combo" }))

  await waitFor(() => {
    expect(sent).toContainEqual({
      method: "PUT",
      path: "/gateway/models/team%2Fdefault",
      body: {
        targets: [
          { provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" },
          { provider: "codex-subscription", upstream_model: "gpt-6.1-sol" },
        ],
        attributes: { context_window: 180_000 },
      },
    })
  })

  // Delete the created combo with confirmation dialog.
  const deleteBtn = await screen.findByRole("button", { name: "Delete team/default" })
  await user.click(deleteBtn)
  await user.click(await screen.findByRole("button", { name: "Delete combo" }))

  await waitFor(() => {
    expect(sent).toContainEqual({
      method: "DELETE",
      path: "/gateway/models/team%2Fdefault",
    })
  })
})
