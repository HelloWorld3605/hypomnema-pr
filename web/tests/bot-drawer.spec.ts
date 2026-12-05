import { expect, test, type Page } from "@playwright/test"

// Inline Bot inspector drawer in chat (issue #2180): clicking the active Bot chip in the chat header opens the
// drawer beside the conversation without leaving /chats/$chatId, and Escape closes it and returns focus.

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

const bots = [
  {
    id: "coordinator",
    main_chat: "cht_1",
    main: true,
    name: "coordinator",
    position: 0,
    instructions: "",
    memory: "",
    memory_limit: 2200,
    skills: [],
    skills_off: [],
    tools: [],
    tools_off: [],
    connections: { limited: false, names: [] },
    workers: { limited: false, names: [] },
    scopes: {},
    repos: [],
    created_at: ago(86400),
    updated_at: ago(86400),
  },
  {
    id: "researcher",
    main_chat: "cht_3",
    main: false,
    name: "researcher",
    position: 1,
    model: "gpt-luna",
    provider: "gateway",
    instructions: "Answer briefly with sources.",
    memory: "",
    memory_limit: 2200,
    skills: [],
    skills_off: [],
    tools: [],
    tools_off: [],
    connections: { limited: false, names: [] },
    workers: { limited: false, names: [] },
    scopes: {},
    repos: ["kl3inIT/hypomnema"],
    created_at: ago(86400),
    updated_at: ago(86400),
  },
]

const chats = [
  {
    id: "cht_1",
    title: "Add a /health page",
    bot: "coordinator",
    working: false,
    coordinator: true,
    created_at: ago(60),
    updated_at: ago(60),
  },
  {
    id: "cht_3",
    title: "Weekly usage summary",
    bot: "researcher",
    working: false,
    coordinator: false,
    created_at: ago(3600),
    updated_at: ago(3600),
  },
]

async function fakeServer(page: Page) {
  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const stream = chats.find((c) => path === `/chats/${c.id}/stream`)
    if (stream) {
      const message = {
        seq: 1,
        chat_id: stream.id,
        role: "owner",
        text: `about ${stream.title}`,
        created_at: stream.created_at,
      }
      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: `id: 1\nevent: message\ndata: ${JSON.stringify(message)}\n\n`,
      })
    }

    const openedChat = chats.find((c) => path === `/chats/${c.id}`)
    if (openedChat) return json(openedChat)

    const openedBot = bots.find((b) => path === `/bots/${b.id}`)
    if (openedBot) return json(openedBot)

    switch (path) {
      case "/me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "/bots":
        return json({ data: bots })
      case "/chats":
        return json({ data: chats })
      case "/models":
        return json({
          data: [{ provider: "gateway", name: "gpt-luna", kind: "model_gateway", hidden: false }],
        })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      case "/browser":
        return json({ code: "unavailable", message: "this control plane has no browser" }, 503)
      default:
        return json({ data: [] })
    }
  })
}

test("clicking active Bot header opens inline Bot drawer and Escape closes it", async ({
  page,
}) => {
  await fakeServer(page)
  await page.goto("/chats/cht_3")

  const trigger = page.getByRole("button", { name: "researcher settings" })
  await expect(trigger).toBeVisible()
  await expect(trigger).toHaveAttribute("aria-expanded", "false")

  await trigger.click()
  await expect(page).toHaveURL(/\/chats\/cht_3$/)
  await expect(trigger).toHaveAttribute("aria-expanded", "true")

  const dialog = page.getByRole("dialog", { name: "researcher" })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByRole("link", { name: /open full page/i })).toHaveAttribute(
    "href",
    "/bots/researcher",
  )

  // Overview shows instructions; Repos tab shows owned repository.
  await expect(dialog.getByLabel("Instructions")).toHaveValue("Answer briefly with sources.")
  await dialog.getByRole("tab", { name: "Repos" }).click()
  await expect(dialog.getByText("kl3inIT/hypomnema")).toBeVisible()

  // Escape closes the drawer without leaving the chat and returns focus to the trigger.
  await page.keyboard.press("Escape")
  await expect(dialog).toBeHidden()
  await expect(page).toHaveURL(/\/chats\/cht_3$/)
  await expect(trigger).toHaveAttribute("aria-expanded", "false")
  await expect(trigger).toBeFocused()
})
