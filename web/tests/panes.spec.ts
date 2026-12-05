import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// A pane's tabs, built, against a fake client API: a new chat opened from "+" beside the chat on screen.

const at = "2026-11-09T10:00:00Z"
const chat = (id: string, title: string, bot = "coordinator") => ({
  id,
  title,
  bot,
  working: false,
  coordinator: true,
  created_at: at,
  updated_at: at,
})
// Each Bot has a main chat (issue #471), so New chat makes another: POST /chats.
const bot = (name: string) => ({
  id: name,
  main: name === "coordinator",
  main_chat: `cht_main_${name}`,
  name,
  model: "",
  instructions: "",
  memory: "",
  updated_at: at,
})

async function fakeServer(page: Page, bots: string[]) {
  const calls: { call: string; body?: unknown }[] = []
  const chats = [chat("cht_1", "health page")]

  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (request.method() === "POST") calls.push({ call, body: request.postDataJSON() })

    const one = /^GET \/chats\/(cht_\w+)(\/stream)?$/.exec(call)
    if (one) {
      const found = chats.find((c) => c.id === one[1])
      if (!found) return json({ code: "not_found", message: "no such chat" }, 404)
      if (!one[2]) return json(found)

      const said = {
        seq: 1,
        chat_id: found.id,
        role: "owner",
        text: `about the ${found.title}`,
        created_at: at,
      }

      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: `id: 1\nevent: message\ndata: ${JSON.stringify(said)}\n\n`,
      })
    }

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /bots":
        return json({ data: bots.map(bot) })
      case "GET /chats":
        return json({ data: chats })
      case "POST /chats": {
        const made = request.postDataJSON() as { title: string; bot?: string }
        const started = chat("cht_2", made.title, made.bot)
        chats.push(started)

        return json(started, 201)
      }
      case "POST /chats/cht_2/messages":
        return json({ seq: 1, chat_id: "cht_2", role: "owner", text: "x", created_at: at }, 201)
      case "GET /browser":
        return json({ code: "unavailable", message: "this control plane has no browser" }, 503)
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  return calls
}

// Scenario: a pane's tabs close one by one (issue #681): closing the page's own chat leaves the next tab open,
// and closing the last tab falls back to the main Bot's chat. The pane's "+" menu no longer offers New chat
// (issue #2156).
test("closing pane tabs advances to the remaining tab and + offers no New chat", async ({
  page,
}) => {
  await fakeServer(page, ["coordinator"])
  await page.addInitScript({
    content: `if (!localStorage.getItem('hypomnema.panes')) localStorage.setItem('hypomnema.panes', ${JSON.stringify(
      JSON.stringify({
        "chat-cht_1": {
          tabs: [
            { kind: "chat", chat: "cht_1" },
            { kind: "draft", id: "d1", bot: "coordinator" },
          ],
          active: "draft:d1",
        },
      }),
    )})`,
  })
  await page.goto("/chats/cht_1")

  await expect(page.getByRole("button", { name: "Open new" })).toHaveCount(0)
  await expect(page.getByRole("tab", { name: "New chat" })).toHaveAttribute("aria-selected", "true")
  await expect(page.getByText("A new chat with coordinator")).toBeVisible()
  await shot(page, "pane-new-chat")

  const composer = page.getByRole("textbox", { name: "Message" }).filter({ visible: true })
  await composer.fill("a login button")
  await composer.press("Enter")

  await expect(page.getByRole("tab", { name: "a login button" })).toHaveAttribute(
    "aria-selected",
    "true",
  )
  await expect(page).toHaveURL(/\/chats\/cht_1$/)
  await expect(page.getByRole("tab")).toHaveText(["health page", "a login button"])

  await page.reload()
  await expect(page.getByRole("tab")).toHaveText(["health page", "a login button"])
  await shot(page, "pane-chat-tab-closes")
  await page.getByRole("button", { name: "Close health page" }).click()
  await expect(page).toHaveURL(/\/chats\/cht_2$/)
  await expect(page.getByRole("tab")).toHaveText(["a login button"])
  await expect(page.getByRole("tab", { name: "a login button" })).toHaveAttribute(
    "aria-selected",
    "true",
  )
  await shot(page, "pane-chat-tab-closed")
})
