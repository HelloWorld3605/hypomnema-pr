import { expect, test, type Page, type WebSocketRoute } from "@playwright/test"
import { join } from "node:path"

// The terminal page, built, against a fake client API and a fake terminal WebSocket.

const now = new Date().toISOString()
const node = {
  id: "nod_1",
  name: "build-1",
  status: "active",
  max_dispatches: 2,
  reserved: { cpu_millis: 0, memory_bytes: 0 },
  allocatable: { cpu_millis: 0, memory_bytes: 0 },
  requested: { cpu_millis: 0, memory_bytes: 0 },
  runtimes: [],
  connected: true,
  terminal: true,
  active: 0,
  created_at: now,
  last_seen_at: now,
}

// fakeServer answers the API and plays the node's shell on the WebSocket. It keeps the session ids tickets were
// asked for, the WebSockets it was given and what the page sent on them.
async function fakeServer(page: Page, refuse?: { status: number; message: string }) {
  const sessions: string[] = []
  const sockets: WebSocketRoute[] = []
  const sent: string[] = []

  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const call = `${request.method()} ${new URL(request.url()).pathname.replace("/api/v1", "")}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /nodes":
        return json({ data: [node] })
      case "POST /nodes/nod_1/terminal": {
        if (refuse) return json({ code: "conflict", message: refuse.message }, refuse.status)

        sessions.push((request.postDataJSON() as { session_id: string }).session_id)

        return json({ ticket: `ticket-${sessions.length}`, expires_at: now }, 201)
      }
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /chats":
      case "GET /questions":
      case "GET /profiles":
        return json({ data: [] })
      default:
        return json({ code: "not_found", message: "not found" }, 404)
    }
  })
  await page.routeWebSocket(/\/api\/v1\/terminals\//, (ws) => {
    sockets.push(ws)
    ws.onMessage((message) => sent.push(String(message)))
    ws.send(Buffer.from(`welcome to shell ${sockets.length}\r\n$ `))
  })

  return { sessions, sockets, sent }
}

const screenText = (page: Page) => page.locator(".xterm-rows")

// Scenario: the owner opens a machine's terminal. The page puts a session id in its address, shows what the shell
// prints and sends what is typed; after a reload it asks for the same session, so the node returns the same shell.
test("a terminal shows the shell, sends what is typed and keeps its session across a reload", async ({
  page,
}) => {
  const server = await fakeServer(page)
  await page.goto("/machines/nod_1/terminal")

  await expect(page).toHaveURL(/reconnect=[0-9a-f-]{36}/)
  await expect(page.getByRole("heading", { name: "build-1" })).toBeVisible()
  await expect(screenText(page)).toContainText("welcome to shell 1")
  await expect(page.getByTestId("terminal-status")).toHaveText("Connected")

  await page.getByRole("application", { name: "Terminal on build-1" }).click()
  await page.keyboard.type("ls")
  await expect
    .poll(() => server.sent.filter((m) => m.includes('"data"')))
    .toEqual(['{"data":"l"}', '{"data":"s"}'])

  // The remote shell gets the same word-movement input from Alt+Left as before xterm 6.
  const mac = await page.evaluate("/^Mac/.test(navigator.platform)")
  await page.keyboard.press("Alt+ArrowLeft")
  await expect
    .poll(() => server.sent.filter((m) => m.includes('"data"')).at(-1))
    .toBe(JSON.stringify({ data: mac ? "\x1bb" : "\x1b[1;5D" }))

  await page.reload()
  await expect(screenText(page)).toContainText("welcome to shell 2")
  expect(server.sessions).toHaveLength(2)
  expect(server.sessions[1]).toBe(server.sessions[0])
})

test("the terminal fits the shell, opens links and copies from scrollback", async ({
  page,
  isMobile,
}, testInfo) => {
  const server = await fakeServer(page)
  const url = "https://example.com/terminal"
  await page.context().route(url, (route) => route.fulfill({ body: "Terminal link destination" }))
  await page.goto("/machines/nod_1/terminal")
  await expect(screenText(page)).toContainText("welcome to shell 1")

  const viewport = page.viewportSize()!
  const initial = new URL(server.sockets[0].url()).searchParams
  const width = Number(initial.get("width"))
  const height = Number(initial.get("height"))
  expect(width).toBeGreaterThan(0)
  expect(height).toBeGreaterThan(0)

  await page.setViewportSize({ width: viewport.width + 100, height: viewport.height + 100 })
  const lastResize = () => {
    const message = server.sent.map((entry) => JSON.parse(entry)).findLast((entry) => entry.width)

    return { width: message?.width ?? 0, height: message?.height ?? 0 }
  }
  await expect.poll(() => lastResize().width).toBeGreaterThan(width)
  await expect.poll(() => lastResize().height).toBeGreaterThan(height)
  await page.setViewportSize(viewport)
  await expect.poll(lastResize).toEqual({ width, height })

  const lines = Array.from({ length: height + 5 }, (_, i) => `output ${i + 1}`)
  server.sockets[0].send(
    Buffer.from(`\x1b[2J\x1b[Hscrollback\r\n${lines.join("\r\n")}\r\n${url}\r\n$ `),
  )
  const link = screenText(page).getByText(url, { exact: true })
  await expect(link).toBeVisible()
  await expect(screenText(page)).not.toContainText("scrollback")

  if (process.env.UI_CHECK) {
    await page.screenshot({ path: join(process.env.UI_CHECK, `${testInfo.project.name}.png`) })
  }

  // xterm 6's screen handles pointer events on behalf of the visual text rows.
  const linkBox = (await link.boundingBox())!
  const opened = page.context().waitForEvent("page")
  if (isMobile) await page.touchscreen.tap(linkBox.x + 15, linkBox.y + 6)
  else await page.mouse.click(linkBox.x + 15, linkBox.y + 6)
  const destination = await opened
  await expect(destination).toHaveURL(url)
  await destination.close()
  await page.bringToFront()

  const terminal = page.getByRole("application", { name: "Terminal on build-1" })
  const bounds = (await terminal.boundingBox())!
  if (isMobile) {
    const touch = await page.context().newCDPSession(page)
    const x = bounds.x + bounds.width / 2
    const y = bounds.y + 50
    await touch.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] })
    for (const distance of [50, 100, 200]) {
      await touch.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        touchPoints: [{ x, y: y + distance }],
      })
    }
    await touch.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] })
    await touch.detach()
  } else {
    await page.mouse.move(linkBox.x + 15, linkBox.y + 6)
    // Chromium sends discrete wheel notches; xterm 6 scrolls a fixed distance per notch.
    for (let notch = 0; notch < 4; notch++) await page.mouse.wheel(0, -120)
  }

  const firstLine = screenText(page).getByText("scrollback", { exact: true })
  await expect(firstLine).toBeVisible()
  const lineBox = (await firstLine.boundingBox())!
  await page.mouse.dblclick(lineBox.x + 15, lineBox.y + 6)
  // Phone emulation has no native copy menu. Invoke the browser's Copy action and read the clipboard.
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"])
  expect(await page.evaluate("document.execCommand('copy')")).toBe(true)
  expect(await page.evaluate("navigator.clipboard.readText()")).toBe("scrollback")
})

// Scenario: the shell exits, and later the connection drops. An ended shell is said so and offers a new session,
// which has a new id; a dropped connection is said so and is tried again by itself, with the same session.
test("an ended shell offers a new session and a dropped connection comes back by itself", async ({
  page,
}) => {
  const server = await fakeServer(page)
  await page.goto("/machines/nod_1/terminal")
  await expect(screenText(page)).toContainText("welcome to shell 1")

  await server.sockets[0].close({ code: 1000, reason: "the shell ended" })
  await expect(page.getByRole("alert")).toContainText("The shell ended.")
  expect(server.sessions).toHaveLength(1)

  await page.getByRole("button", { name: "New session" }).click()
  await expect(screenText(page)).toContainText("welcome to shell 2")
  expect(server.sessions[1]).not.toBe(server.sessions[0])

  await server.sockets[1].close({ code: 1006, reason: "" })
  await expect(page.getByRole("alert")).toContainText("The connection dropped")
  await expect(screenText(page)).toContainText("welcome to shell 3")
  await expect(page.getByRole("alert")).toHaveCount(0)
  expect(server.sessions[2]).toBe(server.sessions[1])
})

// Scenario: the machine's node opens no terminal. The page says why, in the server's words, and does not keep
// trying by itself.
test("a machine without a terminal says why", async ({ page }) => {
  await fakeServer(page, { status: 409, message: "node build-1 opens no terminal" })
  await page.goto("/machines/nod_1/terminal")

  await expect(page.getByRole("alert")).toContainText("node build-1 opens no terminal")
  await expect(page.getByRole("button", { name: "Try again" })).toBeVisible()
})
