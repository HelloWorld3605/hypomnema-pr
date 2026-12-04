import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"

import type { InboxTriageSettings, InboxTriageSettingsInput } from "@/api/generated/types.gen"

import { TriageSettingsCard } from "./triage-settings-card"

afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const defaultSettings: InboxTriageSettings = {
  first_look_back_minutes: 60,
  no_reply: ["no-?reply", "mailer-daemon"],
  gmail_query: "-category:promotions",
  list_headers: ["List-Unsubscribe", "List-Id"],
  per_source: 200,
  lark_chats: 300,
  lark_messages: 3000,
  drop_lark_apps: true,
  lark_idle_stop: 10,
  lark_search_pages: 20,
  scan_messages: 5000,
  print_bytes: 14000,
  per_run: 15,
  owner_names: ["anh Dat"],
  triage_decisions: false,
}

test("loads triage settings and saves edits", async () => {
  let saved: InboxTriageSettingsInput | undefined

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const req = input as Request
    const url = new URL(req.url)
    const path = url.pathname.replace("/api/v1", "")

    if (path === "/inbox/settings" && req.method === "GET") {
      return json(saved ? { ...saved, updated_at: "2026-12-04T04:00:00Z" } : defaultSettings)
    }
    if (path === "/inbox/settings" && req.method === "PUT") {
      saved = (await req.clone().json()) as InboxTriageSettingsInput
      return json({ ...saved, updated_at: "2026-12-04T04:00:00Z" })
    }
    return new Response("not found", { status: 404 })
  })

  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <TriageSettingsCard />
    </QueryClientProvider>,
  )

  const ownerNames = await screen.findByLabelText(/Owner names/i)
  expect(ownerNames).toHaveValue("anh Dat")

  const user = userEvent.setup()
  await user.clear(ownerNames)
  await user.type(ownerNames, "Đạt{enter}anh Dat")

  const perRun = screen.getByLabelText(/Conversations per run/i)
  await user.clear(perRun)
  await user.type(perRun, "10")

  await user.click(screen.getByRole("button", { name: /Save filters/i }))

  await waitFor(() => {
    expect(saved).toBeDefined()
  })
  expect(saved?.owner_names).toEqual(["Đạt", "anh Dat"])
  expect(saved?.per_run).toBe(10)
  expect(saved?.triage_decisions).toBe(false)
})
