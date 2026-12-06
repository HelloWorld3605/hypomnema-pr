import { expect, test, type Page } from "@playwright/test"

import { openMenu } from "./menu.js"
import { shot } from "./shot.js"
import { stubPush } from "./push-stub.js"

// The grant card (issues #471, #2230), against a fake client API: a Bot asks, from its main chat, for a Connection
// (including personal messaging accounts), a library Skill, or an unowned Repository. The card is in the chat above
// the composer, in the Approval card's shape, with exactly two answers, Always for this Bot and Decline (owner,
// 2026-11-21); the pending request makes the Bot's row and its department's count Needs you. The answer is a line in
// the chat, which wakes the Bot.

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

type GrantRequest = {
  id: string
  bot: string
  chat_id: string
  kind: "connection" | "skill" | "repo"
  target: string
  display_label?: string
  integration: string
  label: string
  reason: string
  state: "pending" | "granted" | "declined" | "stale"
  created_at: string
}

const bot = (id: string, position: number, more: object = {}) => ({
  id,
  main: id === "coordinator",
  name: id,
  position,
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
  created_at: ago(86400),
  updated_at: ago(86400),
  ...more,
})

const chat = (id: string, name: string, title: string) => ({
  id,
  title,
  bot: name,
  working: false,
  coordinator: true,
  created_at: ago(3600),
  updated_at: ago(600),
})

const asked: GrantRequest = {
  id: "cnr_1",
  bot: "hr",
  chat_id: "cht_hr",
  kind: "connection",
  target: "lark:report",
  integration: "lark",
  label: "report",
  reason: "To read this week's attendance report in Lark for the summary you asked for.",
  state: "pending",
  created_at: ago(60),
}

function noticeText(r: GrantRequest, decision: string): string {
  const target = r.display_label || r.target || `${r.integration}:${r.label}`
  if (r.kind === "skill") {
    return decision === "grant"
      ? `Skill granted: the owner enabled skill ${target}, always for this Bot. Go on with what you asked it for.`
      : `Skill declined: the owner did not enable skill ${target}. Do not ask for it again now; go on without it, or tell the owner what it would take.`
  }
  if (r.kind === "repo") {
    return decision === "grant"
      ? `Repository granted: the owner assigned repository ${target}, always for this Bot. Go on with what you asked it for.`
      : `Repository declined: the owner did not assign repository ${target}. Do not ask for it again now; go on without it, or tell the owner what it would take.`
  }

  return decision === "grant"
    ? `Connection granted: the owner gave you ${target}, always for this Bot. Go on with what you asked it for.`
    : `Connection declined: the owner did not give you ${target}. Do not ask for it again now; go on without it, or tell the owner what it would take.`
}

// fakeServer answers as the control plane. A decision is kept: the request leaves the pending list and its line is
// in the chat's history, as orchestration.DecideConnectionRequest writes it.
async function fakeServer(page: Page, initialRequests: GrantRequest[] = [asked]) {
  const requests = initialRequests.map((r) => ({ ...r }))
  const decisions: Array<{ id: string; decision: string }> = []
  let seq = 2
  const messages: object[] = [
    {
      seq: 1,
      chat_id: "cht_hr",
      role: "owner",
      text: "Sum up this week's attendance",
      created_at: ago(120),
    },
    {
      seq: 2,
      chat_id: "cht_hr",
      role: "coordinator",
      text: "I need the Lark report account for that; I asked you for it.",
      created_at: ago(60),
    },
  ]
  const bots = [
    bot("coordinator", 0, { main_chat: "cht_main" }),
    bot("hr", 1, {
      main_chat: "cht_hr",
      department: "dep_1",
      connections: { limited: true, names: ["lark:community"] },
    }),
  ]
  const chats = [chat("cht_main", "coordinator", "Plans"), chat("cht_hr", "hr", "Attendance")]

  await page.route("**/api/v1/**", async (route) => {
    const req = route.request()
    const path = new URL(req.url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const decisionMatch = /^\/connection-requests\/([^/]+)\/decision$/.exec(path)
    if (decisionMatch && req.method() === "POST") {
      const target = requests.find((r) => r.id === decisionMatch[1])
      if (!target) return json({ code: "not_found", message: "not found" }, 404)
      const decision: string = req.postDataJSON().decision
      decisions.push({ id: target.id, decision })
      target.state = decision === "grant" ? "granted" : "declined"
      seq += 1
      messages.push({
        seq,
        chat_id: "cht_hr",
        role: "system",
        kind: "wake",
        text: noticeText(target, decision),
        created_at: new Date().toISOString(),
      })

      return json({ ...target, decided_at: new Date().toISOString() })
    }
    if (path === "/connection-requests") {
      return json({ data: requests.filter((r) => r.state === "pending") })
    }

    const open = chats.find((c) => path.startsWith(`/chats/${c.id}`))
    if (open && path.endsWith("/stream")) {
      const mine = open.id === "cht_hr" ? messages : []

      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: mine
          .map(
            (m) =>
              `id: ${(m as { seq: number }).seq}\nevent: message\ndata: ${JSON.stringify(m)}\n\n`,
          )
          .join(""),
      })
    }
    if (open && path.endsWith("/messages"))
      return json({ data: [], next_after: 0, has_more: false })
    if (open && path === `/chats/${open.id}`) return json(open)

    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      // About you, above Notifications on General (issue #1377), answers late and long, so the page grows above
      // Notifications after it opened.
      case "/owner-memory":
        await new Promise((resolve) => setTimeout(resolve, 500))
        return json({
          memory: Array.from({ length: 11 }, (_, i) => `Standing rule ${i + 1}.`).join("\n"),
          memory_limit: 1375,
        })
      case "/push/subscriptions":
        return json({ public_key: "BKey", data: [] })
      case "/chats":
        return json({ data: chats })
      case "/bots":
        return json({ data: bots })
      case "/departments":
        return json({ data: [{ id: "dep_1", name: "People", position: 0 }] })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  return decisions
}

const card = (page: Page) => page.getByRole("region", { name: "Connection asked for: lark:report" })
const sidebar = (page: Page) => page.getByRole("navigation", { name: "Bots" })

// Scenario: the owner sees the card in the Bot's main chat, with the Bot, the Connection and the reason, and exactly
// two answers; the Bot's row says Needs you and its folded department counts it. He answers Always for this Bot: the
// card goes and the chat says the Connection was granted.
test("the grant card answers Always for this Bot", async ({ page }) => {
  const decisions = await fakeServer(page)
  await page.goto("/chats/cht_hr")

  await expect(card(page)).toBeVisible()
  await expect(card(page)).toContainText("hr asks for lark:report")
  await expect(card(page)).toContainText("To read this week's attendance report")
  await expect(card(page).getByRole("button")).toHaveText(["Decline", "Always for this Bot"])
  await card(page).scrollIntoViewIfNeeded()
  await shot(page, "grant-card-pending")

  await openMenu(page)
  const row = sidebar(page).getByRole("link", { name: /^hr/ })
  await expect(row).toContainText("Needs you")
  await sidebar(page).getByRole("button", { name: "Collapse People" }).click()
  await expect(sidebar(page).getByTestId("department-needs-you")).toHaveText(/1/)
  await shot(page, "grant-card-needs-you")
  await sidebar(page).getByRole("button", { name: "Expand People" }).click()
  if ((page.viewportSize()?.width ?? 1280) < 768) await page.keyboard.press("Escape")

  await card(page).getByRole("button", { name: "Always for this Bot" }).click()
  await expect(card(page)).toHaveCount(0)
  expect(decisions).toEqual([{ id: "cnr_1", decision: "grant" }])

  await page.reload()
  await expect(page.getByRole("note", { name: "Update from the control plane" })).toContainText(
    /Connection granted.*lark:report/,
  )
  await shot(page, "grant-card-granted")
})

// Scenario: the owner declines: the card goes, the chat says so, and nothing waits on him any more.
test("the grant card answers Decline", async ({ page }) => {
  const decisions = await fakeServer(page)
  await page.goto("/chats/cht_hr")

  await card(page).getByRole("button", { name: "Decline" }).click()
  await expect(card(page)).toHaveCount(0)
  expect(decisions).toEqual([{ id: "cnr_1", decision: "decline" }])

  await page.reload()
  await expect(page.getByRole("note", { name: "Update from the control plane" })).toContainText(
    /Connection declined.*lark:report/,
  )
  await openMenu(page)
  await expect(sidebar(page).getByRole("link", { name: /^hr/ })).not.toContainText("Needs you")
  if ((page.viewportSize()?.width ?? 1280) < 768) await page.keyboard.press("Escape")
  await shot(page, "grant-card-declined")
})

// Scenario: unified inline grants (issue #2230) — personal messaging account (telegram) with safety note, library
// skill, and unowned repository answered inline in chat, with focus handoff and humanized notices.
test("unified grant cards handle telegram connection, skill, and repo inline", async ({ page }) => {
  const decisions = await fakeServer(page, [
    {
      id: "cnr_tg",
      bot: "hr",
      chat_id: "cht_hr",
      kind: "connection",
      target: "telegram:me",
      integration: "telegram",
      label: "me",
      reason: "Read your latest Telegram messages to draft a summary.",
      state: "pending",
      created_at: ago(90),
    },
    {
      id: "cnr_skill",
      bot: "hr",
      chat_id: "cht_hr",
      kind: "skill",
      target: "code-review",
      integration: "",
      label: "",
      reason: "Follow the team checklist when reviewing changes.",
      state: "pending",
      created_at: ago(60),
    },
    {
      id: "cnr_repo",
      bot: "hr",
      chat_id: "cht_hr",
      kind: "repo",
      target: "hypomnema",
      display_label: "github.com/kl3inIT/hypomnema",
      integration: "",
      label: "",
      reason: "Open a pull request with the onboarding fix.",
      state: "pending",
      created_at: ago(30),
    },
  ])
  await page.goto("/chats/cht_hr")

  const tgCard = page.getByRole("region", { name: "Connection asked for: telegram:me" })
  const skillCard = page.getByRole("region", { name: "Skill asked for: code-review" })
  const repoCard = page.getByRole("region", {
    name: "Repository asked for: github.com/kl3inIT/hypomnema",
  })

  await expect(tgCard).toBeVisible()
  await expect(tgCard).toContainText(
    "Personal account: reads run only on your turn; sending messages still asks your approval.",
  )
  await expect(tgCard.getByRole("link", { name: "Manage on hr's page" })).toHaveAttribute(
    "href",
    "/bots/hr",
  )
  await expect(skillCard).toContainText("hr asks for code-review")
  await expect(repoCard).toContainText("hr asks for github.com/kl3inIT/hypomnema")
  await shot(page, "grant-cards-unified")

  await tgCard.getByRole("button", { name: "Always for this Bot" }).click()
  await expect(tgCard).toHaveCount(0)

  await skillCard.getByRole("button", { name: "Always for this Bot" }).click()
  await expect(skillCard).toHaveCount(0)

  await repoCard.getByRole("button", { name: "Decline" }).click()
  await expect(repoCard).toHaveCount(0)

  expect(decisions).toEqual([
    { id: "cnr_tg", decision: "grant" },
    { id: "cnr_skill", decision: "grant" },
    { id: "cnr_repo", decision: "decline" },
  ])

  await page.reload()
  const notes = page.getByRole("note", { name: "Update from the control plane" })
  await expect(notes.nth(0)).toContainText(/Connection granted.*telegram:me/)
  await expect(notes.nth(1)).toContainText(/Skill granted.*code-review/)
  await expect(notes.nth(2)).toContainText(/Repository declined.*github\.com\/kl3inIT\/hypomnema/)
})

// Scenario: something waits on the owner in this chat (issue #1047): the chat offers notifications once, above the
// card. Nothing is asked of the browser until he presses Turn on; "Not now" hides the offer, and it stays hidden
// after a reload while the card still waits.
// The Push API is stubbed (push-stub.ts): headless Chromium denies notifications, as a browser whose owner refused.
test("a chat where something waits offers notifications once", async ({ page }) => {
  await page.addInitScript(stubPush)
  await fakeServer(page)
  await page.goto("/chats/cht_hr")

  const offer = page.getByRole("complementary", { name: "Turn on notifications" })
  await expect(card(page)).toBeVisible()
  await expect(offer).toContainText("Get a notification when something waits on you")
  await expect(offer.getByRole("button", { name: "Turn on" })).toBeVisible()
  await shot(page, "notifications-offer")

  await offer.getByRole("button", { name: "Not now" }).click()
  await expect(offer).toHaveCount(0)

  await page.reload()
  await expect(card(page)).toBeVisible()
  await expect(offer).toHaveCount(0)
})

test.describe("on an iPhone in Safari", () => {
  test.use({
    userAgent:
      "Mozilla/5.0 (iPhone; CPU iPhone OS 18_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.4 Mobile/15E148 Safari/604.1",
  })

  // Scenario: Safari on an iPhone gives no push outside the Home Screen, so the chat's offer leads to the steps
  // instead: "How to turn on" opens General with Notifications in view (issue #1377).
  test("How to turn on opens General at Notifications", async ({ page }) => {
    await page.addInitScript(stubPush)
    await fakeServer(page)
    await page.goto("/chats/cht_hr")

    const offer = page.getByRole("complementary", { name: "Turn on notifications" })
    await offer.getByRole("link", { name: "How to turn on" }).click()

    await expect(page).toHaveURL(/\/settings\/general#notifications$/)
    await expect(page.getByRole("list", { name: "Add Hypomnema to the Home Screen" })).toBeVisible()
    await expect(
      page.getByRole("list", { name: "Add Hypomnema to the Home Screen" }),
    ).toBeInViewport({ ratio: 1 })
  })
})
