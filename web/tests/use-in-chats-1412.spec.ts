import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #1412: every connect dialog asks "Use in chats" before it finishes, and says which Bots may then use the
// account. A new Telegram, the owner's own account, starts on; a new Google account starts off; linking an account
// again shows the switch it kept. On a phone and a computer, in light and dark. Every name and number is made up.

const now = new Date().toISOString()

const telegramMain = (chats: boolean) => ({
  integration: "telegram",
  label: "main",
  account: "+999 66 1 2345",
  services: [],
  sign_in_required: false,
  chats,
  cannot: [],
  session: { state: "connected" },
  created_at: now,
  updated_at: now,
})

// serve answers as the control plane: Telegram, linked or not, Google with its client and no account, and two Bots,
// Hypo with no limit on its Connections and Report limited to its list. begun gets each sign-in's start.
async function serve(page: Page, linked: boolean, begun: (body: unknown) => void = () => {}) {
  const services = [
    {
      id: "telegram",
      name: "Telegram",
      kind: "device",
      services: [],
      connections: linked ? [telegramMain(false)] : [],
    },
    {
      id: "google",
      name: "Google",
      kind: "oauth",
      client_id: "1234.apps.example",
      services: ["gmail", "calendar", "drive"],
      connections: [],
    },
  ]

  const step = () => ({
    id: "signin-1",
    url: "",
    expires_in_seconds: 900,
    qr_code: "tg://login?token=AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA",
    qr_expires_at: new Date(Date.now() + 30_000).toISOString(),
  })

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
        return json({ data: services })
      case "GET /bots":
        return json({
          data: [
            {
              id: "bot_main",
              name: "Hypo",
              main: true,
              connections: { limited: false, names: [] },
            },
            {
              id: "bot_report",
              name: "Report",
              main: false,
              connections: { limited: true, names: ["google:team"] },
            },
          ],
        })
      case "POST /integrations/telegram/sign-ins":
        begun(request.postDataJSON())
        return json(step())
      case "GET /integrations/telegram/sign-ins/signin-1":
        return json(step())
      case "POST /integrations/telegram/sign-ins/signin-1":
        // Completing waits until the account is linked, longer than these tests.
        return new Promise(() => {})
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
}

async function cardOf(page: Page, isMobile: boolean, name: string) {
  await page.goto("/settings/integrations")
  if (isMobile) await page.keyboard.press("Escape")
  const card = page.getByTestId("integration-card").filter({ hasText: name })
  await expect(card).toBeVisible()

  return card
}

for (const theme of ["light", "dark"] as const) {
  test.describe(`${theme} mode`, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    })

    test(`a new Telegram starts on for chats and names Hypo (${theme})`, async ({
      page,
      isMobile,
    }) => {
      const bodies: unknown[] = []
      await serve(page, false, (body) => bodies.push(body))
      const card = await cardOf(page, isMobile, "Telegram")
      await card.getByRole("button", { name: "Link phone" }).click()

      const dialog = page.getByRole("dialog")
      await expect(dialog.getByRole("switch", { name: "Use in chats" })).toBeChecked()
      await expect(dialog).toContainText(
        "Hypo may use it, only when you ask it yourself. A Bot with a limited list also needs it on that list.",
      )
      await shot(page, `telegram-new-on-${theme}`)

      await dialog.getByRole("button", { name: "Show the code" }).click()
      await expect(dialog.getByAltText("QR code to link Telegram")).toBeVisible()
      expect(bodies).toEqual([{ label: "main" }])
    })

    test(`a new Google account starts off for chats (${theme})`, async ({ page, isMobile }) => {
      await serve(page, false)
      const card = await cardOf(page, isMobile, "Google")
      await card.getByRole("button", { name: "Add account" }).click()

      const dialog = page.getByRole("dialog")
      await dialog.getByLabel("Name").fill("work")
      await expect(dialog.getByRole("switch", { name: "Use in chats" })).not.toBeChecked()
      await expect(dialog).toContainText("No Bot may use it until you switch it on.")
      await dialog.getByRole("switch", { name: "Use in chats" }).scrollIntoViewIfNeeded()
      await shot(page, `google-new-off-${theme}`)
    })

    test(`linking Telegram again shows the switch it kept (${theme})`, async ({
      page,
      isMobile,
    }) => {
      const bodies: unknown[] = []
      await serve(page, true, (body) => bodies.push(body))
      await cardOf(page, isMobile, "Telegram")
      await page
        .getByLabel("Telegram account main")
        .getByRole("button", { name: "Link again" })
        .click()

      const dialog = page.getByRole("dialog")
      await expect(dialog.getByRole("switch", { name: "Use in chats" })).not.toBeChecked()
      await expect(dialog).toContainText("No Bot may use it until you switch it on.")
      await shot(page, `telegram-again-kept-${theme}`)

      await dialog.getByRole("button", { name: "Show the code" }).click()
      await expect(dialog.getByAltText("QR code to link Telegram")).toBeVisible()
      // The switch untouched, nothing of it is sent.
      expect(bodies).toEqual([{ label: "main" }])
    })
  })
}
