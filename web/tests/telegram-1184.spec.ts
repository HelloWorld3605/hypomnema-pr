import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #1184: the owner's Telegram. Its card on the Integrations page says the api_id is missing until he gives it;
// then he links it by QR code with his two-step password, or by phone number and the code Telegram sent, a wrong code
// asked again; and the Inbox's chats page has a Telegram tab with its counts, bots and channels skipped. On a phone
// and a computer, in light and dark. Every number, code, password and name is made up.

type Ask = { field: "phone" | "code" | "password"; hint?: string; again: boolean }

type Chat = {
  id: string
  name: string
  kind: "direct" | "group" | "bot"
  reads: boolean
  set_by: "default" | "owner"
  set_at?: string
}

// Issue #1532: a Telegram chat the owner never set is skipped, whatever its kind; he switched two on.
const telegramChats: Chat[] = [
  {
    id: "user:5001",
    name: "Minh Anh",
    kind: "direct",
    reads: true,
    set_by: "owner",
    set_at: "2026-11-28T08:00:00Z",
  },
  { id: "chat:6001", name: "Gia đình", kind: "group", reads: false, set_by: "default" },
  { id: "channel:7001", name: "Platform Team", kind: "group", reads: false, set_by: "default" },
  // An ordinary group whose name the Zalo/WhatsApp patterns would take for a newsletter: its kind is a group, by
  // Telegram's flags.
  {
    id: "channel:7003",
    name: "Engineering Newsletter",
    kind: "group",
    reads: true,
    set_by: "owner",
    set_at: "2026-11-28T08:00:00Z",
  },
  { id: "user:5002", name: "BotFather", kind: "bot", reads: false, set_by: "default" },
  { id: "user:777000", name: "Telegram", kind: "bot", reads: false, set_by: "default" },
  { id: "channel:7002", name: "Tech News", kind: "bot", reads: false, set_by: "default" },
]

const countOf = (chats: Chat[]) => ({
  all: chats.length,
  read: chats.filter((c) => c.reads).length,
  skipped: chats.filter((c) => !c.reads).length,
  direct: chats.filter((c) => c.kind === "direct").length,
  group: chats.filter((c) => c.kind === "group").length,
  bot: chats.filter((c) => c.kind === "bot").length,
})

// serve answers as the control plane: Telegram with or without the owner's api_id, a linking whose next step after
// each answer is next's, and the chats the secretary reads.
async function serve(
  page: Page,
  client: boolean,
  next: (answer: string) => Ask = () => ask("code"),
) {
  let step: Record<string, unknown> = { id: "signin-1", url: "", expires_in_seconds: 900 }
  let telegram = {
    id: "telegram",
    name: "Telegram",
    kind: "device",
    services: [],
    connections: [],
    ...(!client && {
      unready:
        "the api_id is missing: make the application at my.telegram.org and keep its api_id and api_hash in the vault as the secrets telegram-api-id and telegram-api-hash",
    }),
  }
  const state = {
    // accept is the phone accepting the QR code of an account with a two-step password.
    accept: () => {
      step = { ...step, qr_code: undefined, ask: ask("password", "the cat") }
    },
  }

  await page.context().route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (call) {
      case "GET /me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "GET /integrations":
        return json({ data: [telegram] })
      case "PUT /integrations/telegram/client": {
        const credentials = request.postDataJSON() as { client_id: string; client_secret: string }
        if (credentials.client_id === "11111111") {
          return json({ code: "invalid_request", message: "Enter a valid Telegram api_id." }, 400)
        }
        expect(credentials).toEqual({
          client_id: "12345678",
          client_secret: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        })
        telegram = { ...telegram, unready: undefined }
        return json(telegram)
      }
      case "POST /integrations/telegram/sign-ins": {
        expect(telegram.unready).toBeUndefined()
        const body = request.postDataJSON() as { flow?: string }
        step =
          body.flow === "phone"
            ? { ...step, ask: ask("phone") }
            : {
                ...step,
                qr_code: "tg://login?token=AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA",
                qr_expires_at: new Date(Date.now() + 30_000).toISOString(),
              }
        return json(step)
      }
      case "GET /integrations/telegram/sign-ins/signin-1":
        return json(step)
      case "POST /integrations/telegram/sign-ins/signin-1/answer": {
        const body = request.postDataJSON() as { value: string }
        step = { id: "signin-1", url: "", expires_in_seconds: 900, ask: next(body.value) }
        return json(step)
      }
      case "POST /integrations/telegram/sign-ins/signin-1":
        // Completing waits until the account is linked, longer than these tests.
        return new Promise(() => {})
      case "GET /inbox/chat-sources":
        return json({
          data: [
            {
              integration: "telegram",
              label: "main",
              account: "+999 66 1 2345",
              counts: countOf(telegramChats),
            },
          ],
          defaults: {
            direct: true,
            group: true,
            bot: false,
            bot_patterns: ["\\bOA\\b"],
            sources: {
              zalo: { direct: true, group: true, bot: false },
              whatsapp: { direct: true, group: true, bot: false },
              lark: { direct: true, group: true, bot: false },
              telegram: { direct: false, group: false, bot: false },
            },
          },
        })
      case "GET /inbox/chat-sources/telegram/main":
        return json({
          data: telegramChats,
          counts: countOf(telegramChats),
          matched: telegramChats.length,
        })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /inbox":
        return json({ data: [], total: 0 })
      case "GET /inbox/needs-you":
        return json({ count: 0 })
      case "GET /git/ssh-key":
        return json({ public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq0Zx4bU3m7 hypomnema" })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return state
}

const ask = (field: Ask["field"], hint?: string, again = false): Ask => ({ field, hint, again })

async function openTelegram(page: Page, isMobile: boolean) {
  await page.goto("/settings/integrations")
  if (isMobile) await page.keyboard.press("Escape")
  const card = page.getByTestId("integration-card").filter({ hasText: "Telegram" })
  await expect(card).toBeVisible()

  return card
}

for (const theme of ["light", "dark"] as const) {
  test.describe(`${theme} mode`, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    })

    test(`the owner sets up Telegram, then scans the QR code (${theme})`, async ({
      page,
      isMobile,
    }) => {
      await serve(page, false)
      const card = await openTelegram(page, isMobile)
      await expect(card).toContainText("Not set up")
      await expect(card.getByRole("button", { name: "Link phone" })).toHaveCount(0)
      await shot(page, `telegram-not-set-up-${theme}`)

      await card.getByRole("button", { name: "Set up" }).click()
      const dialog = page.getByRole("dialog")
      await expect(dialog.getByRole("link", { name: "my.telegram.org" })).toBeVisible()
      await dialog.getByLabel("api_id").fill("11111111")
      await dialog.getByLabel("api_hash").fill("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
      await shot(page, `telegram-setup-${theme}`)
      await dialog.getByRole("button", { name: "Save" }).click()
      await expect(dialog.getByText("Enter a valid Telegram api_id.")).toBeVisible()
      await dialog.getByLabel("api_id").fill("12345678")
      await dialog.getByRole("button", { name: "Save" }).click()
      await expect(dialog.getByAltText("QR code to link Telegram")).toBeVisible()
      await expect(dialog.getByLabel("api_hash")).toHaveCount(0)
      await shot(page, `telegram-setup-qr-${theme}`)
    })

    test(`the owner replaces Telegram credentials (${theme})`, async ({ page, isMobile }) => {
      await serve(page, true)
      const card = await openTelegram(page, isMobile)
      await card.getByRole("button", { name: "Replace credentials" }).click()
      const dialog = page.getByRole("dialog")
      await expect(dialog.getByLabel("api_id")).toBeEmpty()
      await expect(dialog.getByLabel("api_hash")).toBeEmpty()
      await dialog.getByLabel("api_id").fill("12345678")
      await dialog.getByLabel("api_hash").fill("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
      await dialog.getByRole("button", { name: "Save" }).click()
      await expect(dialog.getByAltText("QR code to link Telegram")).toBeVisible()
    })

    // Scenario: the QR code first, then the account's two-step password.
    test(`the owner links Telegram by QR code and password (${theme})`, async ({
      page,
      isMobile,
    }) => {
      // The first password typed is wrong and asked again.
      const server = await serve(page, true, () => ask("password", "the cat", true))
      const card = await openTelegram(page, isMobile)
      await card.getByRole("button", { name: "Link phone" }).click()
      const dialog = page.getByRole("dialog")
      await expect(dialog.getByRole("button", { name: "Use phone number" })).toBeVisible()
      await shot(page, `telegram-link-start-${theme}`)

      await dialog.getByRole("button", { name: "Show the code" }).click()
      await expect(dialog.getByAltText("QR code to link Telegram")).toBeVisible()
      await expect(dialog).toContainText("Link Desktop Device")
      await shot(page, `telegram-link-qr-${theme}`)

      server.accept()
      await expect(dialog.getByLabel("Two-step password")).toBeVisible({ timeout: 5000 })
      await expect(dialog).toContainText("Your hint: the cat")
      await dialog.getByLabel("Two-step password").fill("hunter2")
      await shot(page, `telegram-link-password-${theme}`)

      await dialog.getByRole("button", { name: "Continue" }).click()
      await expect(dialog).toContainText("That password was wrong; type it again.")
      await expect(dialog.getByLabel("Two-step password")).toHaveValue("")
      await shot(page, `telegram-link-password-again-${theme}`)
    })

    // Scenario: the phone number, then the code Telegram sent; a wrong code is asked again.
    test(`the owner links Telegram by phone number and code (${theme})`, async ({
      page,
      isMobile,
    }) => {
      await serve(page, true, (answer) =>
        answer.startsWith("+")
          ? ask("code", "the Telegram app")
          : ask("code", "the Telegram app", answer === "11111"),
      )
      const card = await openTelegram(page, isMobile)
      await card.getByRole("button", { name: "Link phone" }).click()
      const dialog = page.getByRole("dialog")
      await dialog.getByRole("button", { name: "Use phone number" }).click()

      await dialog.getByLabel("Phone number").fill("+9996612345")
      await shot(page, `telegram-link-phone-${theme}`)
      await dialog.getByRole("button", { name: "Continue" }).click()

      await expect(dialog).toContainText("Sent to the Telegram app.")
      await shot(page, `telegram-link-code-${theme}`)
      await dialog.getByLabel("Code").fill("11111")
      await dialog.getByRole("button", { name: "Continue" }).click()
      await expect(dialog).toContainText("That code was wrong; type it again.")
      await shot(page, `telegram-link-code-again-${theme}`)
    })

    // The Inbox's chats page: a Telegram tab with its counts; only the chats the owner switched on are read, and a
    // chat he never set is skipped whatever its kind (issue #1532).
    test(`the Inbox's chats page has a Telegram tab (${theme})`, async ({ page, isMobile }) => {
      await serve(page, true)
      await page.goto("/inbox/chats")
      if (isMobile) await page.keyboard.press("Escape")

      await expect(page.getByRole("tab", { name: /Telegram\s*7/ })).toBeVisible()
      const row = (name: string) => page.getByTestId("secretary-chat").filter({ hasText: name })
      await expect(page.getByTestId("chat-defaults")).toHaveText(
        "New chats are skipped until you switch them on.",
      )
      await expect(row("Minh Anh")).toContainText("Direct · Read · Set by you")
      await expect(row("Platform Team")).toContainText("Group · Skipped · Default")
      await expect(row("Engineering Newsletter")).toContainText("Group · Read · Set by you")
      await expect(row("BotFather")).toContainText("Bot · Skipped · Default")
      await expect(row("BotFather")).not.toContainText("Default for bots")
      await expect(row("Tech News")).toContainText("Bot · Skipped · Default")
      await shot(page, `telegram-chats-${theme}`)
    })
  })
}
