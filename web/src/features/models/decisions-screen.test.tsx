import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import { getDecisionsQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import type { DecisionAnswer, DecisionModelLink } from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"

import { DecisionsScreen } from "./decisions-screen"

beforeEach(() => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const none = { today: { answered: 0, failed: 0 }, month: { answered: 0, failed: 0 } }

const freeJev: DecisionModelLink = {
  model: "opencode-free/jev-1.13-free",
  model_name: "Jev 1.13 Free",
  provider: "opencode-free",
  provider_kind: "opencode_free",
  provider_name: "OpenCode Free",
  free: true,
  state: "ready",
  usage: none,
}

const paidJev: DecisionModelLink = {
  model: "openrouter/typesafe/jev-1.13",
  model_name: "TypeSafe: Jev 1.13",
  provider: "openrouter",
  provider_kind: "openrouter",
  provider_name: "OpenRouter",
  free: false,
  state: "ready",
  accounts: 1,
  usage: none,
}

const sampleAnswer: DecisionAnswer = {
  model: "jev-1.13-free",
  answers: {
    status: {
      choice: "needs_reply",
      probabilities: { needs_reply: 0.91, done: 0.09 },
      confidence: 0.91,
    },
  },
  usage: { input_tokens: 100, output_tokens: 10, cost: 0 },
}

function renderDecisions(
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
) {
  const root = createRootRoute({ component: () => <Outlet /> })
  const decisionsRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/decisions",
    component: DecisionsScreen,
  })
  const modelsRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/models",
    component: () => <div>Models</div>,
  })
  const router = createRouter({
    routeTree: root.addChildren([decisionsRoute, modelsRoute]),
    history: createMemoryHistory({ initialEntries: ["/settings/decisions"] }),
  })

  return {
    client,
    ...render(
      <QueryClientProvider client={client}>
        <SidebarProvider>
          <RouterProvider router={router} />
        </SidebarProvider>
      </QueryClientProvider>,
    ),
  }
}

test("editing the state after Try clears the previous answer", async () => {
  const user = userEvent.setup()

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url =
      typeof input === "string" ? input : input instanceof Request ? input.url : input.toString()
    if (url.endsWith("/gateway/decisions")) return json({ models: [freeJev, paidJev] })
    if (url.endsWith("/gateway/decisions/try")) return json(sampleAnswer)

    return json({})
  })

  renderDecisions()
  await screen.findByLabelText("Jev 1.13 Free")

  await user.click(screen.getByRole("button", { name: "Try" }))
  expect(await screen.findByLabelText("The answer")).toBeInTheDocument()

  const textarea = screen.getByLabelText("State")
  await user.type(textarea, " Follow-up")

  expect(screen.queryByLabelText("The answer")).not.toBeInTheDocument()
})

test("a pending GET does not overwrite a saved reorder", async () => {
  const user = userEvent.setup()
  let getCount = 0
  let resolveStaleGet!: (res: Response) => void

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const req = input instanceof Request ? input : new Request(input, init)
    if (req.url.endsWith("/gateway/decisions") && req.method === "GET") {
      getCount++
      if (getCount === 1) return json({ models: [freeJev, paidJev] })

      return new Promise<Response>((resolve) => {
        resolveStaleGet = resolve
      })
    }
    if (req.url.endsWith("/gateway/decisions/order") && req.method === "PUT") {
      return json({ models: [paidJev, freeJev] })
    }

    return json({})
  })

  const { client } = renderDecisions()
  await screen.findByLabelText("TypeSafe: Jev 1.13")

  // Start a background refetch (simulating the 30s poll) that will resolve after the PUT.
  const stalePoll = client.refetchQueries({ queryKey: getDecisionsQueryKey(), exact: true })

  // Keyboard-reorder TypeSafe: Jev 1.13 up to #1 while the stale GET is still in-flight.
  const handle = screen.getByLabelText("Drag TypeSafe: Jev 1.13 to change the order")
  expect(handle.tabIndex).toBe(0)
  handle.focus()
  await user.keyboard("{ArrowUp}")

  await waitFor(() => {
    expect(screen.getByLabelText("TypeSafe: Jev 1.13")).toHaveTextContent("#1")
  })

  // Now the stale GET resolves with the old order; the UI must keep TypeSafe first.
  resolveStaleGet(json({ models: [freeJev, paidJev] }))
  await stalePoll

  expect(screen.getByLabelText("TypeSafe: Jev 1.13")).toHaveTextContent("#1")
  expect(screen.getByLabelText("Jev 1.13 Free")).toHaveTextContent("#2")
})

test("shows a paid-model warning beside Try when no free model is ready", async () => {
  const restingFree: DecisionModelLink = { ...freeJev, state: "resting" }

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url =
      typeof input === "string" ? input : input instanceof Request ? input.url : input.toString()
    if (url.endsWith("/gateway/decisions")) return json({ models: [restingFree, paidJev] })

    return json({})
  })

  renderDecisions()
  expect(
    await screen.findByText("Will ask paid TypeSafe: Jev 1.13 (no free model is ready)."),
  ).toBeInTheDocument()
})
