import { expect, test, type Page, type WebSocketRoute } from "@playwright/test"

import type { Listening, Muse } from "../src/api/generated/types.gen.js"
import { shot } from "./shot.js"

// The dialogs that show the owner's tab of the shared browser for a sign-in (issue #1536): a signed-in listening
// source's and Muse's, built, against a fake client API and a fake view WebSocket. The tab is a local test page with
// made-up words, two buttons, two fields and a tall layout, drawn by this browser at the size the view asks for, as
// the control plane gives it: the box's own size for a sign-in, at least a desktop wide otherwise (fill.go).
// No real site is opened and no real account is used. UI_THEME picks the pictures' theme.

test.beforeEach(async ({ page }) => {
  const theme = process.env.UI_THEME
  if (theme) await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
})

const testPage = `<!doctype html><html><head><meta name="viewport" content="width=device-width">
<style>
  body { margin: 0; font: 16px system-ui, sans-serif; color: #111; background: #f4f4f5 }
  header { height: 56px; background: #18181b; color: #fff; display: flex; align-items: center; padding: 0 16px; font-weight: 600 }
  main { max-width: 400px; margin: 32px auto; padding: 24px; background: #fff; border-radius: 12px; border: 1px solid #e4e4e7 }
  h1 { font-size: 24px; margin: 0 0 16px }
  input, button { display: block; box-sizing: border-box; width: 100%; margin: 12px 0; padding: 12px; font-size: 16px; border-radius: 8px }
  input { border: 1px solid #a1a1aa }
  button { border: 0; background: #e4e4e7 }
  button.primary { background: #18181b; color: #fff }
  .tall { height: 1200px; margin: 24px; border: 2px dashed #a1a1aa; border-radius: 12px; padding: 12px; color: #52525b }
</style></head><body>
<header>Example sign-in (a local test page)</header>
<main><h1>Log in to Example</h1>
<input placeholder="Email or username (made-up)"><input type="password" placeholder="Password">
<button class="primary">Continue with email</button><button>Continue with phone</button></main>
<div class="tall">More of the page, reached by scrolling</div></body></html>`

// fill is the control plane's fillPage: the pane's shape at least a desktop wide, at most twice as tall as wide.
function fill(width: number, height: number) {
  const w = Math.max(Math.round(width), 1280)

  return { width: w, height: Math.min(Math.round((height * w) / width), 2 * w, 3840) }
}

type Size = { width: number; height: number }

// fakeServer answers the API of both pages and plays the owner's tab on the view's WebSocket. As the control plane, it
// holds the tab for the owner from takeControl until releaseControl, whichever view asked, and answers a resize with
// the tab's new size and a frame of the test page at that size. `refuse` answers the first takeControl with the
// agent's control, as a take that was not given.
async function fakeServer(page: Page, options: { refuse?: boolean } = {}) {
  const calls: string[] = []
  const tickets: string[] = []
  const sockets: WebSocketRoute[] = []
  const sent: Record<string, unknown>[] = []
  let held = false
  let refuse = options.refuse ?? false
  let listeningChecks = 0
  let museChecks = 0
  const frames = new Map<string, Buffer>()

  const draw = async (size: Size) => {
    const key = `${size.width}x${size.height}`
    let jpeg = frames.get(key)
    if (!jpeg) {
      // The control plane's frames are in CSS pixels (film.go), whatever the device's pixel ratio.
      const tab = await page
        .context()
        .browser()!
        .newPage({ viewport: size, deviceScaleFactor: 1, isMobile: false })
      await tab.setContent(testPage)
      jpeg = await tab.screenshot({ type: "jpeg", quality: 85 })
      await tab.close()
      frames.set(key, jpeg)
    }

    return jpeg
  }

  const listening: Listening = {
    counts: { working: 0, unverified: 1, broken: 0, could_be_on: 0 },
    sources: [
      {
        name: "x",
        label: "X",
        adds: "Posts on X with their author, date and likes, reposts and replies, searched as your account.",
        on: true,
        group: "unverified",
        regressed: false,
        signed: {
          consent: "Made-up consent words.",
          consented_at: "2026-11-29T10:00:00Z",
          sign_in_url: "https://x.com/i/flow/login",
        },
        backends: [
          { name: "graphql", opt_in: false, state: "ready" },
          { name: "site_search", opt_in: false, state: "ready" },
        ],
      },
    ],
  }
  const muse: Muse = { accounts: [], tools_on: true }

  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (call.includes("sign-in") || call.endsWith("/views")) calls.push(call)
    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /gateway/listening":
        return json(listening)
      case "POST /gateway/listening/sources/x/sign-in":
      case "POST /gateway/muse/sign-in":
        return route.fulfill({ status: 204 })
      case "POST /gateway/listening/sources/x/sign-in/check":
        listeningChecks++
        if (listeningChecks < 2)
          return json({
            done: false,
            waiting: "Sign in to X in the browser; waiting for its session.",
          })
        listening.sources[0]!.signed!.account = {
          label: "secondary",
          state: "signed_in",
          cause: "",
          signed_in_at: new Date().toISOString(),
        }

        return json({ done: true })
      case "GET /gateway/muse":
        return json(muse)
      case "POST /gateway/muse/sign-in/check": {
        museChecks++
        if (museChecks < 3)
          return json({
            done: false,
            waiting: "Sign in to Muse in the browser; waiting for its session.",
          })
        const added = {
          id: "acc_1",
          label: "growth",
          position: 1,
          on: true,
          state: "signed_in" as const,
          resting: false,
          usage: "unknown" as const,
        }
        muse.accounts = [added]

        return json({ done: true, account: added })
      }
      case "POST /browser/tabs/owner/views":
        tickets.push(`ticket-${tickets.length + 1}`)

        return json({ ticket: tickets.at(-1), expires_at: new Date().toISOString() }, 201)
      case "GET /browser":
        return json({ installed: true, running: true, held, tabs: [] })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  const say = (ws: WebSocketRoute, message: object | Buffer) => {
    try {
      ws.send(Buffer.isBuffer(message) ? message : JSON.stringify(message))
    } catch {
      // The view closed meanwhile.
    }
  }
  const control = (ws: WebSocketRoute) =>
    say(ws, { type: "control", controller: held ? "you" : "agent" })

  await page.routeWebSocket(/\/api\/v1\/browser\/views\//, (ws) => {
    sockets.push(ws)
    let latestResize = 0
    ws.onMessage(async (message) => {
      const input = JSON.parse(String(message)) as Record<string, unknown>
      sent.push(input)
      if (input.type === "takeControl") {
        if (refuse) refuse = false
        else held = true
        sockets.forEach(control)
      }
      if (input.type === "releaseControl") {
        held = false
        sockets.forEach(control)
      }
      if (input.type === "resize") {
        const seq = ++latestResize
        const asked = { width: Number(input.width), height: Number(input.height) }
        const size = input.own
          ? { width: Math.round(asked.width), height: Math.round(asked.height) }
          : fill(asked.width, asked.height)
        const jpeg = await draw(size)
        // A newer resize may arrive while draw() renders an uncached size; drop the superseded frame so it cannot
        // overwrite the newer canvas size (issue #1952).
        if (seq !== latestResize) return
        say(ws, { type: "viewport", ...size })
        say(ws, jpeg)
      }
    })
    control(ws)
    say(ws, { type: "url", url: "https://signin.example/login" })
  })

  return {
    calls,
    tickets,
    sent,
    of: (type: string) => sent.filter((m) => m.type === type),
    checks: () => ({ listening: listeningChecks, muse: museChecks }),
    // lose ends the owner's hold, as five minutes without input do.
    lose: () => {
      held = false
      sockets.forEach(control)
    },
    // drop closes the view's WebSocket as a network that went away does; the view connects again.
    drop: () => sockets.at(-1)!.close({ code: 1011, reason: "gone away" }),
  }
}

const picture = (page: Page) => page.getByRole("dialog").locator("canvas")
const painted = (page: Page) =>
  expect
    .poll(() => page.evaluate<number>("document.querySelector('[role=dialog] canvas')?.width ?? 0"))
    .toBeGreaterThan(0)
const focused = (page: Page) =>
  page.evaluate<string | null>("document.activeElement?.getAttribute('aria-label') ?? null")
const controlNote = (page: Page) =>
  page.getByRole("dialog").getByRole("region", { name: "Control of your tab" })
const pasteHint = /(Ctrl\+V|⌘V) pastes/
// fillsItsBox says the view reaches the bottom of the box it is in.
const fillsItsBox = (page: Page) =>
  page.evaluate<boolean>(`(() => {
    const view = document.querySelector("[role=dialog] [data-testid=browser-view]")
    const shown = view.getBoundingClientRect()
    const box = view.parentElement.getBoundingClientRect()
    return Math.abs(shown.bottom - box.bottom) <= 2 && shown.height > 0
  })()`)

async function openListening(page: Page) {
  await page.goto("/settings/social-listening")
  await page
    .getByRole("article", { name: "X", exact: true })
    .getByRole("button", { name: "Sign in", exact: true })
    .click()
  const dialog = page.getByRole("dialog", { name: "Sign X's account in" })
  await dialog.getByLabel("Name").fill("secondary")

  return dialog
}

// the box the tab is drawn in: the canvas's parent.
const box = async (page: Page) => {
  const rect = (await picture(page).locator("..").boundingBox())!

  return { width: Math.round(rect.width), height: Math.round(rect.height) }
}

// settled waits until the view's last resize asked for the box's own size, as the dialog's layout settles, and
// returns that size.
async function settled(page: Page, server: { of: (type: string) => Record<string, unknown>[] }) {
  // The dialog grows to the window in a transition of its own.
  await page.waitForFunction(
    `document.getAnimations().every((a) => a.playState !== "running" || a.effect?.getTiming().iterations === Infinity)`,
  )
  // The box's resize, the server's new frame at that size and its painting follow one another over the socket; a
  // loaded CI runner took more than the default 5 s for them at the Muse dialog (run 47292000244, shard 4/8).
  await expect
    .poll(
      async () => {
        const last = server.of("resize").at(-1)
        const now = await box(page)

        const drawn = await page.evaluate<number[]>(
          "(() => { const c = document.querySelector('[role=dialog] canvas'); return [c.width, c.height] })()",
        )

        return (
          last?.own === true &&
          last.width === now.width &&
          last.height === now.height &&
          drawn[0] === now.width &&
          drawn[1] === now.height
        )
      },
      { timeout: 15_000 },
    )
    .toBe(true)

  return box(page)
}

// Scenario: the owner signs X's account in. Nothing is watched or taken before he opens X; then the dialog takes
// almost the whole window, the tab takes the box's own size, so the page shows at its real size, and control is
// taken once, with the paste key named beside the line. His keys reach the page, Escape included, and the dialog's
// focus trap keeps none of them; Shift+Escape gives the keyboard back to the dialog. "I've signed in" runs one check
// while he keeps control; one not done keeps the dialog open with the reason, and the next closes it, which gives
// control back.
test("a sign-in shows the owner's tab at its own size and takes control once", async ({ page }) => {
  const server = await fakeServer(page)
  const dialog = await openListening(page)
  await expect(dialog).toContainText(
    "Sign in with the secondary account, then press I've signed in.",
  )
  expect(server.tickets).toHaveLength(0)
  expect(server.of("takeControl")).toHaveLength(0)

  await dialog.getByRole("button", { name: "Open X" }).click()
  await painted(page)
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(1)

  // Almost the whole window: a small margin on a desktop, none on a phone. Only the browser scrolls.
  const own = await settled(page, server)
  const window = page.viewportSize()!
  const margin = window.width < 640 ? 0 : 16
  const rect = (await dialog.boundingBox())!
  expect(rect.x).toBeLessThanOrEqual(margin + 1)
  expect(rect.y).toBeLessThanOrEqual(margin + 1)
  expect(rect.width).toBeGreaterThanOrEqual(window.width - 2 * margin - 1)
  expect(rect.height).toBeGreaterThanOrEqual(window.height - 2 * margin - 1)
  expect(
    await page.evaluate(
      `(() => { const d = document.querySelector("[role=dialog]"); return d.scrollHeight <= d.clientHeight })()`,
    ),
  ).toBe(true)
  await expect(picture(page)).toBeInViewport({ ratio: 1 })

  // The view fills the dialog's box: the tab is not shaped by an empty canvas's 300x150 (issue #1536's dark half).
  expect(await fillsItsBox(page)).toBe(true)

  // The tab is the box's own size, and its frame is drawn at its real size.
  await expect
    .poll(() => page.evaluate<number>("document.querySelector('[role=dialog] canvas').width"))
    .toBe(own.width)

  // The page's keys go to the page, and stay with it.
  const middle = (await picture(page).boundingBox())!
  await page.mouse.click(middle.x + middle.width / 2, middle.y + middle.height / 2)
  await expect.poll(() => server.of("mouse").map((m) => m.action)).toEqual(["move", "down", "up"])
  expect(await focused(page)).toBe("Your tab")
  await page.keyboard.type("a")
  await page.keyboard.press("Tab")
  await page.keyboard.press("Escape")
  await expect
    .poll(() =>
      server
        .of("key")
        .filter((k) => k.action === "down")
        .map((k) => k.key),
    )
    .toEqual(["a", "Tab", "Escape"])
  expect(await focused(page)).toBe("Your tab")
  await expect(dialog).toBeVisible()

  // Ctrl+V is not a key for the page: the paste it brings is typed as text.
  await page.keyboard.press("ControlOrMeta+v")
  await page.evaluate(`(() => {
    const data = new DataTransfer()
    data.setData("text/plain", "made-up")
    document.activeElement.dispatchEvent(new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }))
  })()`)
  await expect
    .poll(() =>
      server
        .of("key")
        .filter((k) => k.action === "down" && k.text !== undefined)
        .map((k) => k.text)
        .join(""),
    )
    .toBe("amade-up")
  expect(server.of("key").filter((k) => String(k.key).toLowerCase() === "v")).toHaveLength(0)
  await shot(page, "sign-in-x-live")

  // Shift+Escape leaves the page; Tab then reaches the dialog's own controls.
  await page.keyboard.press("Shift+Escape")
  expect(await focused(page)).not.toBe("Your tab")
  await page.keyboard.press("Tab")
  expect(
    await page.evaluate(`document.querySelector("[role=dialog]").contains(document.activeElement)`),
  ).toBe(true)

  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("waiting for its session")
  expect(server.checks().listening).toBe(1)
  // The check needs no control back (it reads the profile's cookies): the owner keeps his tab.
  expect(server.of("releaseControl")).toHaveLength(0)
  expect(server.of("takeControl")).toHaveLength(1)
  await shot(page, "sign-in-x-not-done")

  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("Signed in")
  await shot(page, "sign-in-x-signed-in")
  await expect(dialog).toHaveCount(0, { timeout: 10_000 })
  expect(server.checks().listening).toBe(2)
  await expect.poll(() => server.of("releaseControl")).toHaveLength(1)
})

// Scenario: the first take is refused; the dialog says so and its Take control takes it. Control is then lost, as
// five minutes without input end the hold, and taken again. The view's WebSocket drops and connects again while the
// owner holds the tab: nothing is taken again. Closing the dialog gives control back.
test("a sign-in says when control was refused or lost, and closing gives it back", async ({
  page,
}) => {
  const server = await fakeServer(page, { refuse: true })
  const dialog = await openListening(page)
  await dialog.getByRole("button", { name: "Open X" }).click()
  await painted(page)

  await expect(controlNote(page)).toContainText("Control could not be taken")
  expect(server.of("takeControl")).toHaveLength(1)
  await controlNote(page).getByRole("button", { name: "Take control" }).click()
  await expect(dialog).toContainText(pasteHint)
  await expect(controlNote(page)).toHaveCount(0)
  expect(server.of("takeControl")).toHaveLength(2)

  server.lose()
  await expect(controlNote(page)).toContainText("You no longer have control")
  await expect(dialog).not.toContainText(pasteHint)
  await shot(page, "sign-in-x-lost")
  await controlNote(page).getByRole("button", { name: "Take control" }).click()
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(3)

  await server.drop()
  await expect.poll(() => server.tickets).toHaveLength(2)
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(3)

  await dialog.getByRole("button", { name: "Cancel" }).click()
  await expect(dialog).toHaveCount(0)
  await expect.poll(() => server.of("releaseControl")).toHaveLength(1)
})

// Scenario: the owner adds a Muse account. The same dialog shows muse.ai's tab at its own size and takes control once
// he opens it; Muse's facts are behind "About this sign-in"; it still checks on its own and closes by itself, which
// gives control back.
test("Muse's sign-in uses the same dialog and still closes by itself", async ({ page }) => {
  const server = await fakeServer(page)
  await page.goto("/settings/muse")
  await page.getByRole("button", { name: "Add account" }).click()
  const dialog = page.getByRole("dialog", { name: "Add a Muse account" })
  await dialog.getByLabel("Name").fill("growth")
  expect(server.tickets).toHaveLength(0)

  await dialog.getByRole("button", { name: "Open muse.ai" }).click()
  await painted(page)
  await expect(dialog).toContainText(pasteHint)
  expect(server.of("takeControl")).toHaveLength(1)
  await settled(page, server)

  await dialog.getByRole("button", { name: "About this sign-in" }).click()
  await expect(page.getByText("sign Facebook out in that tab first")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(dialog).toBeVisible()

  await expect(dialog).toContainText("Signed in", { timeout: 10_000 })
  await expect(dialog).toBeHidden({ timeout: 5_000 })
  expect(server.checks().muse).toBe(3)
  await expect.poll(() => server.of("releaseControl")).toHaveLength(1)
  expect(server.of("takeControl")).toHaveLength(1)
})

// Scenario (issue #1558): a sign-in that closed by itself opens fresh. After X's sign-in and Muse's close on their own,
// "Sign in again" and "Add account" show the dialog's first step, with its fields and Open, not the last browser and
// its "Signed in".
test("a sign-in that closed by itself opens at its first step again", async ({ page }) => {
  const server = await fakeServer(page)
  const dialog = await openListening(page)
  await dialog.getByRole("button", { name: "Open X" }).click()
  await painted(page)
  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("waiting for its session")
  await dialog.getByRole("button", { name: "I've signed in" }).click()
  await expect(dialog).toContainText("Signed in")
  await expect(dialog).toHaveCount(0, { timeout: 10_000 })

  await page
    .getByRole("article", { name: "X", exact: true })
    .getByRole("button", { name: "Sign in again" })
    .click()
  const again = page.getByRole("dialog", { name: "Sign X's account in" })
  await expect(again.getByRole("button", { name: "Open X" })).toBeVisible()
  await expect(again.getByLabel("Name")).toHaveValue("")
  await expect(again).not.toContainText("Signed in")
  await expect(picture(page)).toHaveCount(0)
  await shot(page, "sign-in-x-again")
  await again.getByRole("button", { name: "Cancel" }).click()
  await expect(again).toHaveCount(0)

  await page.goto("/settings/muse")
  await page.getByRole("button", { name: "Add account" }).click()
  const muse = page.getByRole("dialog", { name: "Add a Muse account" })
  await muse.getByLabel("Name").fill("growth")
  await muse.getByRole("button", { name: "Open muse.ai" }).click()
  await painted(page)
  await expect(muse).toContainText("Signed in", { timeout: 10_000 })
  await expect(muse).toBeHidden({ timeout: 5_000 })

  await page.getByRole("button", { name: "Add account" }).click()
  await expect(muse.getByRole("button", { name: "Open muse.ai" })).toBeVisible()
  await expect(muse.getByLabel("Name")).toHaveValue("")
  await expect(muse).not.toContainText("Signed in")
  await expect(picture(page)).toHaveCount(0)
  await shot(page, "sign-in-muse-again")
  expect(server.checks().muse).toBe(3)
})

// The pictures of both dialogs at each size the owner uses (1440x900 and 1024x768 on the desktop, 390x844 on the
// phone): opening, live, lost control, not done and signed in. At each, the dialog fits the window, the tab is drawn
// at its real size, and the test page is not cut: its frame is the box's own size, and the page scrolls in the tab.
for (const size of [
  { width: 1440, height: 900, project: "desktop" },
  { width: 1024, height: 768, project: "desktop" },
  { width: 390, height: 844, project: "phone" },
]) {
  const name = `${size.width}x${size.height}`

  test(`both sign-in dialogs at ${name}`, async ({ page }, info) => {
    test.skip(info.project.name !== size.project, `${name} is the ${size.project}'s`)
    await page.setViewportSize({ width: size.width, height: size.height })
    const server = await fakeServer(page)

    const dialog = await openListening(page)
    await shot(page, `sign-in-x-opening-${name}`)
    await dialog.getByRole("button", { name: "Open X" }).click()
    await painted(page)
    await expect(dialog).toContainText(pasteHint)
    const own = await settled(page, server)
    await expect
      .poll(() => page.evaluate<number>("document.querySelector('[role=dialog] canvas').width"))
      .toBe(own.width)
    await expect(picture(page)).toBeInViewport({ ratio: 1 })
    expect(await fillsItsBox(page)).toBe(true)
    expect(
      await page.evaluate(
        `(() => { const d = document.querySelector("[role=dialog]"); return d.scrollHeight <= d.clientHeight })()`,
      ),
    ).toBe(true)
    await shot(page, `sign-in-x-live-${name}`)

    server.lose()
    await expect(controlNote(page)).toContainText("You no longer have control")
    await settled(page, server)
    await shot(page, `sign-in-x-lost-${name}`)
    await controlNote(page).getByRole("button", { name: "Take control" }).click()
    await expect(dialog).toContainText(pasteHint)

    await dialog.getByRole("button", { name: "I've signed in" }).click()
    await expect(dialog).toContainText("waiting for its session")
    await shot(page, `sign-in-x-not-done-${name}`)
    await dialog.getByRole("button", { name: "I've signed in" }).click()
    await expect(dialog).toContainText("Signed in")
    await shot(page, `sign-in-x-signed-in-${name}`)
    await expect(dialog).toHaveCount(0, { timeout: 10_000 })

    await page.goto("/settings/muse")
    await page.getByRole("button", { name: "Add account" }).click()
    const muse = page.getByRole("dialog", { name: "Add a Muse account" })
    await shot(page, `sign-in-muse-opening-${name}`)
    await muse.getByRole("button", { name: "Open muse.ai" }).click()
    await painted(page)
    await expect(muse).toContainText(pasteHint)
    await expect(picture(page)).toBeInViewport({ ratio: 1 })
    expect(await fillsItsBox(page)).toBe(true)
    await settled(page, server)
    await shot(page, `sign-in-muse-live-${name}`)
    await expect(muse).toContainText("waiting for its session")
    await shot(page, `sign-in-muse-not-done-${name}`)
    server.lose()
    await expect(controlNote(page)).toContainText("You no longer have control")
    await shot(page, `sign-in-muse-lost-${name}`)
    await controlNote(page).getByRole("button", { name: "Take control" }).click()
    await expect(muse).toContainText(pasteHint)
    await expect(muse).toContainText("Signed in", { timeout: 10_000 })
    await shot(page, `sign-in-muse-signed-in-${name}`)
    await expect(muse).toBeHidden({ timeout: 5_000 })
  })
}
