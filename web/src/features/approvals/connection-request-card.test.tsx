import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"

import type { ConnectionRequest } from "@/api/generated/types.gen"

import { PendingConnectionRequests } from "./connection-request-card"

afterEach(() => vi.restoreAllMocks())

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })
}

function makeRequest(over: Partial<ConnectionRequest> = {}): ConnectionRequest {
  const integration = over.integration ?? "telegram"
  const label = over.label ?? "me"
  return {
    id: "cnr_1",
    bot: "bot_1",
    chat_id: "cht_1",
    kind: "connection",
    target: `${integration}:${label}`,
    integration,
    label,
    reason: "Read your latest Telegram messages",
    state: "pending",
    created_at: "2026-12-06T05:00:00Z",
    ...over,
  }
}

function mockServer(waiting: ConnectionRequest[]) {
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

    const body = await request.clone().json()
    calls.push({ call, body })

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

function renderCard(chatId = "cht_1") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  return render(
    <QueryClientProvider client={client}>
      <PendingConnectionRequests chatId={chatId} />
    </QueryClientProvider>,
  )
}

test.each(["telegram", "whatsapp", "zalo"] as const)(
  "shows the personal-account safety note for %s requests",
  async (integration) => {
    const user = userEvent.setup()
    const calls = mockServer([makeRequest({ integration, label: "me" })])
    renderCard()

    const card = within(
      await screen.findByRole("region", { name: `Connection asked for: ${integration}:me` }),
    )
    expect(
      card.getByText(
        "Personal account: reads run only on your turn; sending messages still asks your approval.",
      ),
    ).toBeInTheDocument()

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
