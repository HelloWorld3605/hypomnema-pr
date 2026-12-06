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
import type { ReactNode } from "react"
import { afterEach, expect, test, vi } from "vitest"

import type { ConnectionRequest } from "@/api/generated/types.gen"

import { GrantRequestCard, PendingConnectionRequests } from "./connection-request-card"

afterEach(() => vi.restoreAllMocks())

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })
}

function makeRequest(over: Partial<ConnectionRequest> = {}): ConnectionRequest {
  const kind = over.kind ?? "connection"
  const integration = over.integration ?? (kind === "connection" ? "telegram" : "")
  const label = over.label ?? (kind === "connection" ? "me" : "")
  const target =
    over.target ??
    (kind === "connection"
      ? `${integration}:${label}`
      : kind === "skill"
        ? "code-review"
        : "hypomnema")

  return {
    id: "cnr_1",
    bot: "bot_1",
    chat_id: "cht_1",
    kind,
    target,
    integration,
    label,
    reason: "Read your latest Telegram messages",
    state: "pending",
    created_at: "2026-12-06T05:00:00Z",
    ...over,
  }
}

function mockServer(waiting: ConnectionRequest[], refuse?: string) {
  const calls: { call: string; body: unknown }[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const url = new URL(request.url)
    const call = `${request.method} ${url.pathname.replace("/api/v1", "")}`

    if (call === "GET /bots") {
      return json({ data: [{ id: "bot_1", name: "Assistant" }] })
    }

    if (call === "GET /connection-requests") {
      return json({ data: waiting })
    }

    if (call === "GET /repos") {
      return json({ data: [] })
    }

    const body = await request.clone().json()
    calls.push({ call, body })

    if (refuse) {
      return json({ code: "conflict", message: refuse }, 409)
    }

    const id = url.pathname.split("/").at(-2)
    const answered = waiting.find((r) => r.id === id)
    waiting = waiting.filter((r) => r.id !== id)

    return json({
      ...answered,
      state: (body as { decision: string }).decision === "grant" ? "granted" : "declined",
    })
  })

  return calls
}

function renderWithRouter(ui: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRootRoute({ component: Outlet })
  const index = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <>{ui}</>,
  })
  const botPage = createRoute({
    getParentRoute: () => root,
    path: "/bots/$id",
    component: () => <div>Bot page</div>,
  })
  const router = createRouter({
    routeTree: root.addChildren([index, botPage]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })

  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

function renderCard(chatId = "cht_1") {
  return renderWithRouter(<PendingConnectionRequests chatId={chatId} />)
}

test.each(["telegram", "whatsapp", "zalo"] as const)(
  "shows the personal-account safety note and Manage link for %s requests",
  async (integration) => {
    const user = userEvent.setup()
    const calls = mockServer([makeRequest({ integration, label: "me" })])
    renderCard()

    const card = within(
      await screen.findByRole("region", { name: `Connection asked for: ${integration}:me` }),
    )
    expect(card.getByText("Waits for you")).toBeInTheDocument()
    expect(card.getByText("Access")).toBeInTheDocument()
    expect(
      card.getByText(
        "Personal account: reads run only on your turn; sending messages still asks your approval.",
      ),
    ).toBeInTheDocument()
    expect(await card.findByRole("link", { name: "Manage on Assistant's page" })).toHaveAttribute(
      "href",
      "/bots/bot_1",
    )

    await user.click(card.getByRole("button", { name: "Always for this Bot" }))
    await waitFor(() => expect(screen.queryByRole("region")).not.toBeInTheDocument())
    expect(calls).toContainEqual({
      call: "POST /connection-requests/cnr_1/decision",
      body: { decision: "grant" },
    })
  },
)

test("omits the personal-account safety note for non-personal connections", async () => {
  const user = userEvent.setup()
  const calls = mockServer([makeRequest({ integration: "google", label: "team" })])
  renderCard()

  const card = within(
    await screen.findByRole("region", { name: "Connection asked for: google:team" }),
  )
  expect(card.queryByText(/Personal account:/)).not.toBeInTheDocument()

  await user.click(card.getByRole("button", { name: "Decline" }))
  await waitFor(() => expect(screen.queryByRole("region")).not.toBeInTheDocument())
  expect(calls).toContainEqual({
    call: "POST /connection-requests/cnr_1/decision",
    body: { decision: "decline" },
  })
})

test("renders and grants a skill request with Skill details and no personal-account note", async () => {
  const user = userEvent.setup()
  const calls = mockServer([
    makeRequest({
      id: "cnr_skill",
      kind: "skill",
      target: "code-review",
      reason: "Review pull requests with the team checklist.",
    }),
  ])
  renderCard()

  const card = within(await screen.findByRole("region", { name: "Skill asked for: code-review" }))
  expect(
    await card.findByRole("heading", { name: "Assistant asks for code-review" }),
  ).toBeInTheDocument()
  expect(card.getByText("Skill")).toBeInTheDocument()
  expect(card.getByText("code-review")).toBeInTheDocument()
  expect(card.getByText("Review pull requests with the team checklist.")).toBeInTheDocument()
  expect(card.queryByText(/Personal account:/)).not.toBeInTheDocument()

  await user.click(card.getByRole("button", { name: "Always for this Bot" }))
  await waitFor(() => expect(screen.queryByRole("region")).not.toBeInTheDocument())
  expect(calls).toContainEqual({
    call: "POST /connection-requests/cnr_skill/decision",
    body: { decision: "grant" },
  })
})

test("renders and declines a repo request showing its display_label slug", async () => {
  const user = userEvent.setup()
  const calls = mockServer([
    makeRequest({
      id: "cnr_repo",
      kind: "repo",
      target: "hypomnema",
      display_label: "github.com/kl3inIT/hypomnema",
      reason: "Open a pull request with the fix.",
    }),
  ])
  renderCard()

  const card = within(
    await screen.findByRole("region", {
      name: "Repository asked for: github.com/kl3inIT/hypomnema",
    }),
  )
  expect(
    await card.findByRole("heading", { name: "Assistant asks for github.com/kl3inIT/hypomnema" }),
  ).toBeInTheDocument()
  expect(card.getByText("Repository")).toBeInTheDocument()
  expect(card.getByText("github.com/kl3inIT/hypomnema")).toBeInTheDocument()
  expect(card.getByText("Open a pull request with the fix.")).toBeInTheDocument()
  expect(card.queryByText(/Personal account:/)).not.toBeInTheDocument()

  await user.click(card.getByRole("button", { name: "Decline" }))
  await waitFor(() => expect(screen.queryByRole("region")).not.toBeInTheDocument())
  expect(calls).toContainEqual({
    call: "POST /connection-requests/cnr_repo/decision",
    body: { decision: "decline" },
  })
})

test("shows server error text on GrantRequestCard when deciding fails", async () => {
  const user = userEvent.setup()
  const request = makeRequest({
    id: "cnr_err",
    kind: "skill",
    target: "deploy-checks",
    reason: "Run release checks.",
  })
  mockServer([request], "request cnr_err was already answered")
  renderWithRouter(<GrantRequestCard request={request} />)

  const card = within(await screen.findByRole("region", { name: "Skill asked for: deploy-checks" }))
  await user.click(card.getByRole("button", { name: "Always for this Bot" }))

  expect(await card.findByRole("alert")).toHaveTextContent(
    "Not answered: request cnr_err was already answered",
  )
})

test("answering a grant card hands focus to the next pending card, then to the composer", async () => {
  const user = userEvent.setup()
  mockServer([
    makeRequest({
      id: "cnr_first",
      kind: "skill",
      target: "code-review",
      reason: "Check PRs.",
    }),
    makeRequest({
      id: "cnr_second",
      kind: "repo",
      target: "hypomnema",
      display_label: "kl3inIT/hypomnema",
      reason: "Land the patch.",
    }),
  ])
  renderWithRouter(
    <>
      <PendingConnectionRequests chatId="cht_1" />
      <textarea aria-label="Message" />
    </>,
  )

  const first = within(await screen.findByRole("region", { name: "Skill asked for: code-review" }))
  const second = await screen.findByRole("region", {
    name: "Repository asked for: kl3inIT/hypomnema",
  })

  await user.click(first.getByRole("button", { name: "Always for this Bot" }))
  await waitFor(() =>
    expect(
      screen.queryByRole("region", { name: "Skill asked for: code-review" }),
    ).not.toBeInTheDocument(),
  )
  expect(second.contains(document.activeElement)).toBe(true)

  await user.click(within(second).getByRole("button", { name: "Decline" }))
  await waitFor(() => expect(screen.queryByRole("region")).not.toBeInTheDocument())
  expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Message" }))
})
