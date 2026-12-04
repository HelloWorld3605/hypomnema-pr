import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #1270: which chats the secretary reads. The gear on the Inbox page opens a tab per account with its counts,
// the default for new chats, a search, the kind and state filters and a switch per chat with why it is in that state;
// the owner switches a chat off, on a phone and a computer, in light and dark. Every name and id is made up.

// Capture native scrollbars as they appear in a desktop browser.
test.use({ launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] } })

type Chat = {
  id: string
  name: string
  kind: "direct" | "group" | "bot"
  reads: boolean
  set_by: "default" | "owner"
  set_at?: string
  last_message_at?: string
}

const fixtures: Record<string, Chat[]> = {
  "zalo/main": [
    { id: "1001", name: "Lan Anh", kind: "direct", reads: true, set_by: "default" },
    { id: "2002", name: "Team Alpha", kind: "group", reads: true, set_by: "default" },
    {
      id: "2003",
      name: "Gia đình",
      kind: "group",
      reads: false,
      set_by: "owner",
      set_at: "2026-11-26T08:00:00Z",
    },
    { id: "3003", name: "Zalo Pay", kind: "bot", reads: false, set_by: "default" },
    { id: "4004", name: "Shop ABC OA", kind: "bot", reads: false, set_by: "default" },
  ],
  "whatsapp/me": [
    {
      id: "8490000001@s.whatsapp.net",
      name: "Kai",
      kind: "direct",
      reads: true,
      set_by: "default",
    },
    {
      id: "120363000000000001@g.us",
      name: "Family",
      kind: "group",
      reads: true,
      set_by: "default",
    },
  ],
  "lark/me": [
    { id: "oc_aaa", name: "Minh", kind: "direct", reads: true, set_by: "default" },
    { id: "oc_bbb", name: "Design review", kind: "group", reads: true, set_by: "default" },
  ],
  // Issue #1532: a Telegram chat the owner never set is skipped, whatever its kind; he switched one on.
  "telegram/main": [
    {
      id: "user:5001",
      name: "Mira Okafor",
      kind: "direct",
      reads: true,
      set_by: "owner",
      set_at: "2026-11-28T08:00:00Z",
    },
    { id: "user:5003", name: "Sam Carter", kind: "direct", reads: false, set_by: "default" },
    { id: "chat:6001", name: "Book Club", kind: "group", reads: false, set_by: "default" },
    { id: "user:5002", name: "Shop Deals Bot", kind: "bot", reads: false, set_by: "default" },
    { id: "channel:7002", name: "City News", kind: "bot", reads: false, set_by: "default" },
  ],
}

// The defaults as the control plane gives them since issue #1532: each source's own, and Telegram reads none.
const kindDefaults = { direct: true, group: true, bot: false }

const countOf = (chats: Chat[]) => ({
  all: chats.length,
  read: chats.filter((c) => c.reads).length,
  skipped: chats.filter((c) => !c.reads).length,
  direct: chats.filter((c) => c.kind === "direct").length,
  group: chats.filter((c) => c.kind === "group").length,
  bot: chats.filter((c) => c.kind === "bot").length,
})

// serve answers as the control plane, keeping the switches it is sent.
async function serve(page: Page) {
  const chats = structuredClone(fixtures)
  const set: { path: string; body: unknown }[] = []

  await page.context().route("**/api/v1/**", async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/inbox/chat-sources") {
      return json({
        data: [
          {
            integration: "zalo",
            label: "main",
            account: "Alex Demo",
            counts: countOf(chats["zalo/main"]),
          },
          {
            integration: "whatsapp",
            label: "me",
            account: "+84 90 000 0000",
            counts: countOf(chats["whatsapp/me"]),
          },
          { integration: "lark", label: "me", account: "", counts: countOf(chats["lark/me"]) },
          {
            integration: "telegram",
            label: "main",
            account: "+999 66 1 2345",
            counts: countOf(chats["telegram/main"]),
          },
        ],
        defaults: {
          ...kindDefaults,
          bot_patterns: ["\\bOA\\b"],
          sources: {
            zalo: kindDefaults,
            whatsapp: kindDefaults,
            lark: kindDefaults,
            telegram: { direct: false, group: false, bot: false },
          },
        },
      })
    }
    const one = path.match(/^\/inbox\/chat-sources\/(\w+)\/(\w+)(?:\/(.+))?$/)
    if (one) {
      const key = `${one[1]}/${one[2]}`
      if (request.method() === "POST" && one[3]?.startsWith("bulk")) {
        type Choice = Pick<Chat, "reads" | "set_at">
        const body = request.postDataJSON()
        set.push({ path, body })
        if (one[3] === "bulk/undo") {
          for (const change of body.changes as { chat: string; previous?: Choice }[]) {
            const original = fixtures[key].find((chat) => chat.id === change.chat)!
            chats[key] = chats[key].map((chat) =>
              chat.id === change.chat ? { ...original, ...change.previous } : chat,
            )
          }
          return route.fulfill({ status: 204 })
        }
        const changes = []
        for (const chat of chats[key]) {
          if (!body.chat_ids.includes(chat.id) || chat.reads === body.reads) continue
          const previous =
            chat.set_by === "owner" ? { reads: chat.reads, set_at: chat.set_at } : undefined
          const set_at = new Date().toISOString()
          changes.push({ chat: chat.id, reads: body.reads, set_at, previous })
          Object.assign(chat, { reads: body.reads, set_by: "owner", set_at })
        }
        return json({ changes })
      }
      if (request.method() === "PUT") {
        const body = request.postDataJSON() as { reads: boolean }
        const id = decodeURIComponent(one[3])
        set.push({ path, body })
        chats[key] = chats[key].map((c) =>
          c.id === id
            ? { ...c, reads: body.reads, set_by: "owner", set_at: new Date().toISOString() }
            : c,
        )
        return json({ integration: one[1], label: one[2], chat: id, reads: body.reads, set_at: "" })
      }
      const q = (url.searchParams.get("q") ?? "").toLowerCase()
      const kind = url.searchParams.get("kind")
      const state = url.searchParams.get("state")
      const searched = chats[key].filter(
        (c) => c.name.toLowerCase().includes(q) || c.id.includes(q),
      )
      const kept = searched.filter(
        (c) => (!kind || c.kind === kind) && (!state || (state === "read") === c.reads),
      )
      return json({
        data: kept,
        counts: countOf(chats[key]),
        ...(q ? { search_counts: countOf(searched) } : {}),
        matched: kept.length,
      })
    }

    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/inbox":
        return json({ data: [], total: 0 })
      case "/inbox/needs-you":
        return json({ count: 0 })
      case "/inbox/settings":
        return json({
          first_look_back_minutes: 60,
          no_reply: ["no-?reply"],
          gmail_query: "-category:promotions",
          list_headers: ["List-Unsubscribe"],
          per_source: 200,
          lark_chats: 300,
          lark_messages: 3000,
          drop_lark_apps: true,
          lark_idle_stop: 10,
          lark_search_pages: 20,
          scan_messages: 5000,
          print_bytes: 14000,
          per_run: 15,
          owner_names: [],
          triage_decisions: false,
        })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return set
}

const chatRow = (page: Page, name: string) =>
  page.getByTestId("secretary-chat").filter({ hasText: name })

for (const theme of ["light", "dark"] as const) {
  test(`the Inbox source tabs fit without scroll controls in ${theme} mode`, async ({
    page,
    isMobile,
  }) => {
    if (!isMobile) await page.setViewportSize({ width: 1490, height: 900 })
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    await serve(page)
    await page.goto("/inbox/chats")
    if (isMobile) await page.keyboard.press("Escape")

    const tabs = page.getByRole("tablist")
    await expect(tabs.getByRole("tab")).toHaveCount(4)
    await tabs.getByRole("tab", { name: /Lark/ }).click()
    await expect(chatRow(page, "Minh")).toBeVisible()
    await shot(page, `inbox-source-tabs-${theme}`)

    if (!isMobile) {
      const scrollControls = await page.evaluate(`(() => {
        const controls = []
        for (
          let element = document.querySelector('main [role="tablist"]');
          element && !element.querySelector('[role="tabpanel"]');
          element = element.parentElement
        ) {
          const { overflowX, overflowY, scrollbarWidth } = getComputedStyle(element)
          if (scrollbarWidth === "none") continue
          if (
            overflowX === "scroll" ||
            (overflowX === "auto" && element.scrollWidth > element.clientWidth)
          )
            controls.push("horizontal")
          if (
            overflowY === "scroll" ||
            (overflowY === "auto" && element.scrollHeight > element.clientHeight)
          )
            controls.push("vertical")
        }
        return controls
      })()`)
      expect(scrollControls).toEqual([])
    }
  })

  // Scenario: the owner opens the gear of his Inbox, finds his chat with Lan Anh by a part of her name and switches
  // it off; it then says he skipped it, and the counts follow. The skipped filter lists it with the bots.
  test(`the owner switches a chat off from the Inbox's gear in ${theme} mode`, async ({
    page,
    isMobile,
  }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    const set = await serve(page)
    await page.goto("/inbox")
    if (isMobile) await page.keyboard.press("Escape")

    const gear = page.getByRole("link", { name: "Chats the secretary reads" })
    await expect(gear).toBeVisible()
    await shot(page, `inbox-gear-${theme}`)
    await gear.click()
    await expect(page).toHaveURL(/\/inbox\/chats$/)
    await expect(page.getByRole("heading", { name: "Chats the secretary reads" })).toBeVisible()
    await expect(page.getByTestId("chat-defaults")).toHaveText(
      "New chats: direct chats and groups are read; bots and official accounts are skipped.",
    )
    await expect(page.getByRole("tab", { name: /Zalo\s*5/ })).toBeVisible()
    await expect(page.getByRole("tab", { name: /WhatsApp\s*2/ })).toBeVisible()
    await expect(chatRow(page, "Gia đình")).toContainText(/Skipped · Set by you/)
    await expect(chatRow(page, "Zalo Pay")).toContainText("Bot · Skipped · Default for bots")
    await shot(page, `inbox-chats-${theme}`)

    await page.getByRole("searchbox", { name: "Search the chats of Zalo" }).fill("lan")
    await expect(page.getByTestId("secretary-chat")).toHaveCount(1)
    const lan = chatRow(page, "Lan Anh")
    await expect(lan).toContainText("Direct · Read · Default")
    await lan.getByRole("switch", { name: "The secretary reads Lan Anh" }).click()

    await expect
      .poll(() => set)
      .toEqual([{ path: "/inbox/chat-sources/zalo/main/1001", body: { reads: false } }])
    await expect(lan).toContainText(/Direct · Skipped · Set by you/)
    await expect(lan.getByRole("switch")).not.toBeChecked()
    await expect(
      page.getByRole("group", { name: "State" }).getByRole("button", { name: /Skipped\s*1$/ }),
    ).toBeVisible()
    await shot(page, `inbox-chats-switched-${theme}`)

    await page.getByRole("searchbox", { name: "Search the chats of Zalo" }).fill("")
    await page
      .getByRole("group", { name: "State" })
      .getByRole("button", { name: /Skipped/ })
      .click()
    await expect(page.getByTestId("secretary-chat")).toHaveText([
      /Lan Anh/,
      /Gia đình/,
      /Zalo Pay/,
      /Shop ABC OA/,
    ])
    await expect(
      page.getByRole("group", { name: "State" }).getByRole("button", { name: /Skipped/ }),
    ).toContainText("4")

    await page.getByRole("tab", { name: /WhatsApp/ }).click()
    await expect(chatRow(page, "Kai")).toContainText("Direct · Read · Default")
  })

  // Scenario: issue #1532. On his Telegram tab, the line about new chats says they are skipped until he switches
  // them on, and every chat he never set, a person's, a group's, a bot's or a channel's, is skipped by default; the
  // one he switched on is read. Back on Zalo, the line is Zalo's: direct chats and groups read, bots skipped.
  test(`the Telegram tab says new chats are skipped until switched on in ${theme} mode`, async ({
    page,
    isMobile,
  }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    await serve(page)
    await page.goto("/inbox/chats")
    if (isMobile) await page.keyboard.press("Escape")

    await page.getByRole("tab", { name: /Telegram\s*5/ }).click()
    await expect(page.getByTestId("chat-defaults")).toHaveText(
      "New chats are skipped until you switch them on.",
    )
    await expect(chatRow(page, "Mira Okafor")).toContainText("Direct · Read · Set by you")
    await expect(chatRow(page, "Sam Carter")).toContainText("Direct · Skipped · Default")
    await expect(chatRow(page, "Book Club")).toContainText("Group · Skipped · Default")
    await expect(chatRow(page, "Shop Deals Bot")).toContainText("Bot · Skipped · Default")
    await expect(chatRow(page, "Shop Deals Bot")).not.toContainText("Default for bots")
    await expect(chatRow(page, "Sam Carter").getByRole("switch")).not.toBeChecked()
    await shot(page, `inbox-chats-telegram-${theme}`)

    await page.getByRole("tab", { name: /Zalo/ }).click()
    await expect(page.getByTestId("chat-defaults")).toHaveText(
      "New chats: direct chats and groups are read; bots and official accounts are skipped.",
    )
    await expect(chatRow(page, "Zalo Pay")).toContainText("Bot · Skipped · Default for bots")
    await shot(page, `inbox-chats-zalo-${theme}`)
  })
}

test("bulk chat actions confirm the shown count and let the owner undo", async ({
  page,
  isMobile,
}) => {
  if (!isMobile) await page.setViewportSize({ width: 1490, height: 900 })
  const requests = await serve(page)
  await page.goto("/inbox/chats")
  if (isMobile) await page.keyboard.press("Escape")

  await page.getByRole("searchbox").fill("a")
  await page.getByRole("group", { name: "Kind" }).getByRole("button", { name: /Group/ }).click()
  await expect(page.getByTestId("secretary-chat")).toHaveCount(2)
  await shot(page, "inbox-bulk-controls")

  await page.getByRole("button", { name: "Skip all shown" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toHaveAccessibleName("Skip 2 chats?")
  await shot(page, "inbox-bulk-confirmation")
  await confirm.getByRole("button", { name: "Skip", exact: true }).click()
  await expect(chatRow(page, "Team Alpha")).toContainText("Skipped · Set by you")
  expect(requests[0]).toEqual({
    path: "/inbox/chat-sources/zalo/main/bulk",
    body: { chat_ids: ["2002", "2003"], reads: false },
  })
  await page
    .getByRole("dialog", { name: "Skipped 1 chat", exact: true })
    .getByRole("button", { name: "Undo", exact: true })
    .click()
  await expect(chatRow(page, "Team Alpha")).toContainText("Read · Default")

  await page
    .getByRole("group", { name: "State" })
    .getByRole("button", { name: /Skipped/ })
    .click()
  await expect(page.getByTestId("secretary-chat")).toHaveCount(1)
  await page.getByRole("button", { name: "Read all shown" }).click()
  await expect(confirm).toHaveAccessibleName("Read 1 chat?")
  await page.addStyleTag({
    content: '[role="alertdialog"][data-closed] { animation-duration: 1000ms !important; }',
  })
  await confirm.getByRole("button", { name: "Read", exact: true }).click()
  await expect(page.locator('[role="alertdialog"][data-closed]')).toContainText("Read 1 chat?")
  await expect(page.getByText("No chat matches.")).toBeVisible()
  expect(requests[2]).toEqual({
    path: "/inbox/chat-sources/zalo/main/bulk",
    body: { chat_ids: ["2003"], reads: true },
  })
  await page
    .getByRole("dialog", { name: "Switched on 1 chat", exact: true })
    .getByRole("button", { name: "Undo", exact: true })
    .click()
  await expect(chatRow(page, "Gia đình")).toContainText("Skipped · Set by you")
  expect(requests.map((r) => r.path)).toEqual([
    "/inbox/chat-sources/zalo/main/bulk",
    "/inbox/chat-sources/zalo/main/bulk/undo",
    "/inbox/chat-sources/zalo/main/bulk",
    "/inbox/chat-sources/zalo/main/bulk/undo",
  ])
})

// Review of #1270, round 1: at 1280 px the gear pushed the Inbox's search over its title. The title, the search,
// the filters and the gear each keep their own room.
test("the Inbox's title, search and gear do not overlap on a computer", async ({
  page,
  isMobile,
}) => {
  test.skip(isMobile, "a phone wraps the actions under the title")
  await serve(page)
  await page.goto("/inbox")

  const title = await page.getByRole("heading", { name: "Inbox", level: 1 }).boundingBox()
  const search = await page
    .locator("[data-slot=input-group]")
    .filter({ has: page.getByRole("searchbox", { name: "Search the Inbox" }) })
    .boundingBox()
  const gear = await page.getByRole("link", { name: "Chats the secretary reads" }).boundingBox()
  // The title's text, not its box, which fills its grid column.
  const textRight = (await page.evaluate(
    `(() => { const h = [...document.querySelectorAll("h1")].find((e) => e.textContent === "Inbox"); ` +
      `const r = document.createRange(); r.selectNodeContents(h); return r.getBoundingClientRect().right })()`,
  )) as number

  expect(title && search && gear).toBeTruthy()
  expect(textRight).toBeLessThanOrEqual(search!.x - 8)
  expect(gear!.x).toBeGreaterThanOrEqual(search!.x + search!.width)
  await shot(page, "inbox-header")
})
