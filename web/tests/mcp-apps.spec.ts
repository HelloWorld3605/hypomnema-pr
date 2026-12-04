import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// MCP Apps in the web chat (issue #1772, decision 19) against a fake client API: pi called a remote MCP server's
// tool that declares a ui:// app, and the chat shows the app's page, live in its sandboxed frame, under the work it
// came of. The page here plays an app by hand, as the extension's View does (MCP Apps, apps.mdx "Lifecycle"): it
// initialises, draws the tool's result, says its height, and calls its server's tool when pressed. All data is made
// up.

const at = "2026-12-04T09:00:00Z"
const chat = {
  id: "cht_1",
  title: "Package downloads",
  bot: "reporter",
  working: false,
  coordinator: true,
  created_at: at,
  updated_at: at,
}

const card = { id: "app_1", server: "docs", tool: "chart", title: "Weekly downloads" }

const result = {
  content: [{ type: "text", text: "left-pad: 7 days of downloads" }],
  structuredContent: { package: "left-pad", days: [41, 52, 48, 63, 70, 58, 66] },
}

const app = {
  ...card,
  chat_id: chat.id,
  resource_uri: "ui://docs/chart",
  frame_url: "/api/v1/mcp-app-frames/tok-app-1",
  csp: { connect_domains: [], resource_domains: [], frame_domains: [], base_uri_domains: [] },
  tool_input: { package: "left-pad" },
  tool_result: result,
  created_at: at,
}

// The page's policy as the control plane serves it (clientapi appPolicy, tested against the server in Go).
const policy = [
  "sandbox allow-scripts allow-forms",
  "default-src 'none'",
  "script-src 'unsafe-inline'",
  "style-src 'unsafe-inline'",
  "img-src data: blob:",
  "connect-src 'none'",
  "form-action 'none'",
  "frame-src 'none'",
  "base-uri 'none'",
  "object-src 'none'",
  "frame-ancestors 'self'",
].join("; ")

// The app's page: a View written by hand over postMessage, JSON-RPC 2.0.
const appPage = `<!doctype html>
<html><head><meta charset="utf-8"><title>Weekly downloads</title>
<style>
body{font:14px system-ui,sans-serif;margin:0;padding:16px;color:#1f2330;background:#fff}
body.dark{color:#e8e9ee;background:#17181c}
h2{font-size:15px;margin:0 0 4px}p{margin:0 0 12px;color:#6b7080}
.bars{display:flex;align-items:flex-end;gap:8px;height:140px}
.bar{flex:1;background:#5b5bd6;border-radius:4px 4px 0 0}
button{margin-top:14px;font:inherit;padding:6px 12px;border-radius:8px;border:1px solid #c9ccd6;background:transparent;color:inherit}
</style></head>
<body><h2 id="title">Weekly downloads</h2><p id="status">Waiting for the tool…</p>
<div class="bars" id="bars"></div><button id="refresh">Refresh</button>
<script>
let next = 1
const pending = {}
const request = (method, params) => new Promise((resolve) => {
  const id = next++
  pending[id] = resolve
  parent.postMessage({ jsonrpc: "2.0", id, method, params }, "*")
})
const notify = (method, params) => parent.postMessage({ jsonrpc: "2.0", method, params }, "*")
const draw = (r) => {
  const s = r.structuredContent
  document.getElementById("title").textContent = "Weekly downloads of " + s.package
  document.getElementById("status").textContent = r.content[0].text
  document.getElementById("bars").innerHTML = s.days.map((d) => '<div class="bar" style="height:' + d + '%"></div>').join("")
}
window.addEventListener("message", (e) => {
  if (e.source !== parent) return
  const m = e.data
  if (m.id && pending[m.id]) { pending[m.id](m); delete pending[m.id]; return }
  if (m.method === "ui/notifications/tool-result") draw(m.params)
})
request("ui/initialize", { protocolVersion: "2026-01-26", appInfo: { name: "chart", version: "1" }, appCapabilities: {} })
  .then((r) => {
    if (r.result.hostContext.theme === "dark") document.body.classList.add("dark")
    notify("ui/notifications/initialized", {})
    new ResizeObserver(() => notify("ui/notifications/size-changed", {
      width: document.documentElement.scrollWidth, height: document.documentElement.scrollHeight,
    })).observe(document.body)
  })
document.getElementById("refresh").onclick = () => {
  document.getElementById("status").textContent = "Refreshing…"
  request("tools/call", { name: "refresh", arguments: { package: "left-pad" } }).then((r) => {
    document.getElementById("status").textContent = r.result && !r.result.isError ? "Refreshed" : "Not refreshed"
  })
}
</script></body></html>`

// What the app's Refresh asks the owner, as GET /approvals answers it: the server's tool, set to ask.
const asked = {
  id: "apr_1",
  integration: "mcp",
  label: "docs",
  action: "refresh",
  action_name: "refresh",
  asked_by: "pi",
  chat_id: chat.id,
  title: "refresh: docs",
  payload: [
    { label: "Server", value: "mcp:docs" },
    { label: "Tool", value: "refresh" },
    { label: "Arguments", value: '{"package":"left-pad"}' },
  ],
  status: "pending",
  used: false,
  created_at: at,
}

type Streams = { push: (text: string) => void }[]
type PageGlobal = { fetch: typeof fetch; streams: Streams }

const frame = (seq: number, m: object) =>
  `id: ${seq}\nevent: message\ndata: ${JSON.stringify({ seq, chat_id: chat.id, created_at: at, ...m })}\n\n`

async function fakeServer(page: Page) {
  const calls: string[] = []
  const approvals: (typeof asked)[] = []

  await page.addInitScript(() => {
    const g = globalThis as unknown as PageGlobal
    const streams: Streams = []
    g.streams = streams
    const real = g.fetch.bind(globalThis)

    g.fetch = (input, init) => {
      const url = input instanceof Request ? input.url : String(input)
      if (!/\/chats\/[^/]+\/stream/.test(url)) return real(input, init)

      const encoder = new TextEncoder()
      let writer: ReadableStreamDefaultController<Uint8Array> | undefined
      const body = new ReadableStream<Uint8Array>({ start: (c) => void (writer = c) })
      streams.push({ push: (text) => writer?.enqueue(encoder.encode(text)) })

      return Promise.resolve(
        new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
      )
    }
  })

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (path) {
      case "/mcp-app-frames/tok-app-1":
        calls.push("frame")

        return route.fulfill({
          status: 200,
          contentType: "text/html; charset=utf-8",
          headers: { "Content-Security-Policy": policy, "Referrer-Policy": "no-referrer" },
          body: appPage,
        })
      case `/chats/${chat.id}/mcp-apps/app_1`:
        calls.push("app")

        return json(app)
      case `/chats/${chat.id}/mcp-apps/app_1/tools/call`:
        // Set to ask: the call waits on the owner's card, which the test leaves unanswered.
        calls.push(`call ${route.request().postData() ?? ""}`)
        approvals.push(asked)

        return
      case "/approvals":
        return json({ data: approvals })
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/chats":
        return json({ data: [chat] })
      case `/chats/${chat.id}`:
        return json(chat)
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/browser":
        return json({ code: "unavailable", message: "this control plane has no browser" }, 503)
      case "/bots":
        return json({ data: [{ id: "reporter", name: "reporter" }], removed: [] })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  const push = async (text: string) => {
    await page.waitForFunction(() => (globalThis as unknown as PageGlobal).streams.length > 0)
    await page.evaluate((t) => {
      for (const s of (globalThis as unknown as PageGlobal).streams) s.push(t)
    }, text)
  }

  return { push, calls }
}

// The conversation: the owner asks, pi runs its code that calls the server's chart tool, the app is kept while the
// tool runs, and pi answers.
async function openChat(page: Page) {
  // The owner's sizes: a desktop 1440 wide, a phone 390 by 844.
  const phone = (page.viewportSize()?.width ?? 0) < 600
  await page.setViewportSize(phone ? { width: 390, height: 844 } : { width: 1440, height: 900 })

  const server = await fakeServer(page)
  await page.goto(`/chats/${chat.id}`)
  await server.push(`event: state\ndata: {"working":false}\n\n`)
  await server.push(frame(1, { role: "owner", text: "How is left-pad downloaded this week?" }))
  await server.push(frame(2, { role: "system", kind: "mcp_app", text: card.title, mcp_app: card }))
  await server.push(
    frame(3, {
      role: "tool",
      text: "",
      parts: [
        {
          type: "tool_result",
          id: "t1",
          name: "codemode",
          output: "left-pad: 7 days of downloads",
        },
      ],
    }),
  )
  await server.push(
    frame(4, { role: "coordinator", text: "Downloads rose most mid-week; the chart is above." }),
  )

  return server
}

// Scenario (#1772): the chat shows the app under pi's work, at the chat's width on a desktop and on a phone: its
// page loaded from its frame's address, drawn from the tool's result it was sent, as tall as it asked.
test("a tool's app shows in the chat", async ({ page }) => {
  const server = await openChat(page)

  const shown = page.getByRole("region", { name: "App: Weekly downloads" })
  await expect(shown).toContainText("docs · chart")

  const view = page.frameLocator('iframe[title="Weekly downloads"]')
  await expect(view.getByRole("heading", { name: "Weekly downloads of left-pad" })).toBeVisible()
  await expect(view.getByText("left-pad: 7 days of downloads")).toBeVisible()

  const el = page.locator('iframe[title="Weekly downloads"]')
  await expect(el).toHaveAttribute("sandbox", "allow-scripts allow-forms")
  // The page said its height, which the frame took instead of the first 240 pixels.
  await expect.poll(async () => (await el.boundingBox())?.height).not.toBe(240)

  const box = await shown.boundingBox()
  const width = page.viewportSize()?.width ?? 0
  expect(box && box.x >= 0 && box.x + box.width <= width).toBe(true)

  await shown.scrollIntoViewIfNeeded()
  expect(server.calls.filter((c) => c === "frame")).toHaveLength(1)
  await shot(page, "mcp-app")
})

// Scenario (#1772, decision 9): the app's Refresh calls its server's tool, which the owner set to ask: the call
// goes to the control plane, and the owner's approval card shows in the chat while it waits.
test("an app's tool call set to ask shows the owner's approval", async ({ page }) => {
  const server = await openChat(page)

  const view = page.frameLocator('iframe[title="Weekly downloads"]')
  await expect(view.getByText("left-pad: 7 days of downloads")).toBeVisible()
  await view.getByRole("button", { name: "Refresh" }).click()
  await expect(view.getByText("Refreshing…")).toBeVisible()

  await expect
    .poll(() => server.calls.find((c) => c.startsWith("call ")))
    .toBe('call {"name":"refresh","arguments":{"package":"left-pad"}}')

  const approval = page.getByRole("region", { name: "Approval needed: refresh: docs" })
  await expect(approval).toBeVisible({ timeout: 10_000 })
  await expect(approval).toContainText("mcp:docs")
  await approval.scrollIntoViewIfNeeded()
  await shot(page, "mcp-app-approval")
})
