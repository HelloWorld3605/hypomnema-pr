import { expect, test, type Page } from "@playwright/test"
import { shot } from "./shot.js"
import { stubPush } from "./push-stub.js"
import type { PushSubscription } from "../src/api/generated/types.gen.js"

// The Notifications page (issue #1047), built, against a fake client API and a stubbed Push API, on a phone and a
// desktop. A real push service and a real device are what the Go tests' fake push service and the owner's own
// iPhone prove.

const iPhone =
  "Mozilla/5.0 (iPhone; CPU iPhone OS 18_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.4 Mobile/15E148 Safari/604.1"

const now = new Date().toISOString()
const ownerMemory = Array.from({ length: 11 }, (_, i) => `Standing rule ${i + 1}.`).join("\n")
const publicKey =
  "BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM"

async function fakeServer(page: Page, start: PushSubscription[] = []) {
  let devices = start
  const calls: string[] = []

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/me") return json({ id: "tok_1", name: "web", kind: "owner" })
    // About you, above Notifications on General (issue #1377), answers late and long, so the page grows above
    // Notifications after it opened.
    if (path === "/owner-memory") {
      await new Promise((resolve) => setTimeout(resolve, 500))

      return json({ memory: ownerMemory, memory_limit: 1375 })
    }

    if (path.startsWith("/push/")) {
      calls.push(call)

      if (call === "GET /push/subscriptions") return json({ public_key: publicKey, data: devices })

      if (call === "PUT /push/subscriptions") {
        const body = request.postDataJSON() as {
          endpoint: string
          label: string
          keys: { p256dh: string; auth: string }
        }
        calls.push(`  ${body.endpoint} ${body.keys.p256dh} ${body.keys.auth} ${body.label}`)
        const kept: PushSubscription = {
          id: "psb_this",
          endpoint: body.endpoint,
          label: body.label,
          created_at: now,
          updated_at: now,
        }
        devices = [...devices.filter((d) => d.endpoint !== body.endpoint), kept]

        return json(kept)
      }

      const [, , , id, sub] = path.split("/")
      if (request.method() === "DELETE") devices = devices.filter((d) => d.id !== id)
      if (request.method() === "DELETE" || sub === "test") return route.fulfill({ status: 204 })
    }

    switch (call) {
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return calls
}

const laptop: PushSubscription = {
  id: "psb_laptop",
  endpoint: "https://fcm.googleapis.com/fcm/send/laptop",
  label: "Mac · Chrome",
  created_at: "2026-11-20T08:00:00Z",
  updated_at: "2026-11-20T08:00:00Z",
}

const card = (page: Page) => page.locator("[data-slot=card]").filter({ hasText: "This device" })
const device = (page: Page, name: string) => page.getByRole("listitem", { name, exact: true })

// Scenario: the owner opens General from Settings on a browser that is not told yet: his laptop is listed. He
// turns notifications on: the browser asks its permission only then, subscribes with the control plane's key, and
// the subscription is kept with this device's name, which the list marks as this device. He sends it a test, then
// removes it, which drops the browser's subscription too.
test("the owner turns notifications on here, tests and removes the device", async ({ page }) => {
  await page.addInitScript(stubPush)
  const calls = await fakeServer(page, [laptop])
  await page.goto("/settings")
  await page.getByRole("link", { name: "General" }).click()

  await expect(page.getByRole("heading", { name: "Notifications" })).toBeVisible()
  await expect(card(page)).toContainText("This device is not told yet.")
  await expect(device(page, "Mac · Chrome")).toBeVisible()
  expect(await page.evaluate("window.pushCalls")).toEqual([])
  await shot(page, "notifications-off")

  await page.getByRole("button", { name: "Turn on notifications" }).click()
  await expect(card(page)).toContainText("This device is told when something waits on you.")
  expect(await page.evaluate("window.pushCalls")).toEqual(["requestPermission", "subscribe"])
  // Dismiss confirmation toasts so the fixed bottom-right toast stack never covers the bottom Remove button (#1992).
  const enabledToast = page.locator("[data-slot=toast]", {
    hasText: "Notifications turned on on this device",
  })
  await expect(enabledToast).toBeVisible()
  await enabledToast.locator("[data-slot=toast-close]").click()
  await expect(enabledToast).toHaveCount(0)

  // The page names this device from its user agent: Pixel 7's says Android, Desktop Chrome's Windows.
  const label = await page.evaluate(
    `navigator.userAgent.includes("Android") ? "Android · Chrome" : "Windows · Chrome"`,
  )
  const here = device(page, label as string)
  await expect(here).toContainText("This device")
  await expect(device(page, "Mac · Chrome")).not.toContainText("This device")
  await shot(page, "notifications-on")

  await card(page).getByRole("button", { name: "Send a test" }).click()
  const sentToast = page.locator("[data-slot=toast]", {
    hasText: `Test notification sent to ${label}`,
  })
  await expect(sentToast).toBeVisible()
  await sentToast.locator("[data-slot=toast-close]").click()
  await expect(page.locator("[data-slot=toast]")).toHaveCount(0)

  await here.getByRole("button", { name: `Remove ${label}` }).click()
  await expect(here).toHaveCount(0)
  await expect(card(page)).toContainText("This device is not told yet.")
  expect(await page.evaluate("window.pushCalls")).toEqual([
    "requestPermission",
    "subscribe",
    "unsubscribe",
  ])

  expect(calls.filter((c) => !c.startsWith("GET"))).toEqual([
    "PUT /push/subscriptions",
    `  https://push.example/this-browser BUserKey authSecret ${label}`,
    "POST /push/subscriptions/psb_this/test",
    "DELETE /push/subscriptions/psb_this",
  ])
})

for (const state of ["blocked", "unsupported"] as const) {
  test(`This device has no empty content area when notifications are ${state}`, async ({
    page,
  }) => {
    await page.addInitScript(
      state === "blocked"
        ? `${stubPush}
Object.defineProperty(Notification, "permission", { value: "denied" })`
        : "delete window.PushManager",
    )
    await fakeServer(page)
    await page.goto("/settings/general")

    await expect(card(page)).toContainText(
      state === "blocked" ? "Notifications are blocked" : "This browser cannot show notifications.",
    )
    await expect(card(page).locator("[data-slot=card-content]")).toHaveCount(0)
  })
}

test("This device still shows the error after notification permission is denied", async ({
  page,
}) => {
  await page.addInitScript(`${stubPush}
    Notification.requestPermission = async () => {
      Object.defineProperty(Notification, "permission", { value: "denied" })
      return "denied"
    }
  `)
  await fakeServer(page)
  await page.goto("/settings/general")
  await card(page).getByRole("button", { name: "Turn on notifications" }).click()

  await expect(card(page)).toContainText("Notifications are blocked")
  await expect(card(page).getByRole("alert")).toBeVisible()
  await expect(card(page).getByRole("button", { name: "Turn on notifications" })).toHaveCount(0)
})

// pushTo hands the page's real service worker (web/public/sw.js) a push for a page, as the browser does when one
// arrives, and returns the titles it showed with the page a click opens. Showing is recorded instead of drawn.
async function pushTo(page: Page, path: string, title: string) {
  const context = page.context()
  const worker = context.serviceWorkers()[0] ?? (await context.waitForEvent("serviceworker"))
  await page.evaluate("navigator.serviceWorker.ready")
  const push = JSON.stringify({
    web_push: 8030,
    notification: { title, body: "b", navigate: new URL(path, page.url()).href, tag: title },
  })

  return worker.evaluate(`(async () => {
    const shown = []
    self.registration.showNotification = async (title, options) => { shown.push({ title, url: options.data.url }) }
    const event = new PushEvent("push", { data: ${JSON.stringify(push)} })
    let done = Promise.resolve()
    event.waitUntil = (p) => { done = p }
    self.dispatchEvent(event)
    await done
    return shown
  })()`) as Promise<{ title: string; url: string }[]>
}

// Scenario: the owner presses Send a test on General, which the test push opens at Notifications (review of #1050,
// issue #1377). The push shows although that page has the focus: only a push for the chat he is reading is not
// shown, as Coder hides one for the chat in view (site/src/serviceWorker.ts:25-79).
test("a test push shows on the page it opens; a push for the chat in view does not", async ({
  page,
}) => {
  await fakeServer(page, [laptop])
  await page.goto("/settings/general")
  await page.bringToFront()

  expect(await pushTo(page, "/settings/general#notifications", "Notifications work")).toEqual([
    { title: "Notifications work", url: "/settings/general#notifications" },
  ])

  await page.goto("/chats/cht_1")
  await page.bringToFront()
  expect(await pushTo(page, "/chats/cht_1", "hr asks")).toEqual([])
  expect(await pushTo(page, "/chats/cht_2", "writer asks")).toEqual([
    { title: "writer asks", url: "/chats/cht_2" },
  ])
})

// Scenario: the owner opens the test push: General opens with Notifications in view, although About you, above it,
// grows once its memory is read (issue #1377).
test("the page the test push opens shows Notifications", async ({ page }) => {
  await fakeServer(page, [laptop])
  await page.goto("/settings/general#notifications")

  await expect(page.getByRole("textbox", { name: "Memory" })).toHaveValue(ownerMemory)
  await expect(card(page)).toBeInViewport({ ratio: 1 })
  await shot(page, "general-notifications")
})

// clickIn hands the page's real service worker a click on a notification that opens path, as the browser does when the
// owner clicks one, and waits for what the click does. A click from a script may not focus a window, which a real one
// may: that refusal is not what is tested.
async function clickIn(page: Page, path: string) {
  const context = page.context()
  const worker = context.serviceWorkers()[0] ?? (await context.waitForEvent("serviceworker"))

  await worker.evaluate(`(async () => {
    const event = new Event("notificationclick")
    Object.defineProperty(event, "notification", {
      value: { close: () => {}, data: { url: ${JSON.stringify(path)} } },
    })
    let done = Promise.resolve()
    event.waitUntil = (p) => { done = p }
    self.dispatchEvent(event)
    await done.catch(() => {})
  })()`)
}

// keep marks the document in the tab, so that a test can tell the tab kept it from one that loaded the page again.
const keep = (page: Page) => page.evaluate("window.kept = true")
const kept = (page: Page) => page.evaluate("window.kept === true")

// Scenario: General is open at its top in a tab, with an edit to About you not saved yet, when the owner clicks the
// test push (review of PR #1384): the click takes that tab to Notifications, in view, as OpenClaw's click takes the
// tab it reuses to the push's page (ui/public/sw.js:654-725). The page scrolls there itself, so the edit stays.
test("a click on the test push takes an open General to Notifications", async ({ page }) => {
  await fakeServer(page, [laptop])
  await page.goto("/settings/general")
  await page.evaluate("navigator.serviceWorker.ready")
  // The page loaded before the worker took over; a reload is under it, as an app opened later is.
  await page.reload()
  await expect.poll(() => page.evaluate("!!navigator.serviceWorker.controller")).toBe(true)
  const field = page.getByRole("textbox", { name: "Memory" })
  await expect(field).toHaveValue(ownerMemory)
  await field.fill(`${ownerMemory}\nA rule not saved yet.`)
  await page.getByRole("heading", { name: "General", level: 1 }).scrollIntoViewIfNeeded()
  await expect(card(page)).not.toBeInViewport({ ratio: 1 })
  await keep(page)

  await clickIn(page, "/settings/general#notifications")

  await expect(page).toHaveURL(/\/settings\/general#notifications$/)
  await expect(card(page)).toBeInViewport({ ratio: 1 })
  await expect(field).toHaveValue(`${ownerMemory}\nA rule not saved yet.`)
  expect(await kept(page)).toBe(true)
})

// Scenario: General is already at Notifications in a tab, scrolled back to its top with an edit to About you not
// saved yet, when the owner clicks a test push again (review of PR #1384): the click brings Notifications back into
// view in the open page, without loading it again, so the edit stays.
test("a click on the test push scrolls a General already at Notifications", async ({ page }) => {
  await fakeServer(page, [laptop])
  await page.goto("/settings/general#notifications")
  const field = page.getByRole("textbox", { name: "Memory" })
  await expect(field).toHaveValue(ownerMemory)
  await field.fill(`${ownerMemory}\nA rule not saved yet.`)
  await page.getByRole("heading", { name: "General", level: 1 }).scrollIntoViewIfNeeded()
  await expect(card(page)).not.toBeInViewport({ ratio: 1 })
  await keep(page)

  await clickIn(page, "/settings/general#notifications")

  await expect(card(page)).toBeInViewport({ ratio: 1 })
  await expect(page).toHaveURL(/\/settings\/general#notifications$/)
  await expect(field).toHaveValue(`${ownerMemory}\nA rule not saved yet.`)
  expect(await kept(page)).toBe(true)
})

// Scenario: a chat is open in a tab with a Task of it open beside it (?task=), as when the owner types an answer to
// a worker, and he clicks a push for that chat (review of PR #1384): the tab is only brought forward, as Coder's
// click focuses a tab already on its page (site/src/serviceWorker.ts:146-150); it keeps its address and its page.
test("a click on a push for the chat in a tab keeps that tab as it is", async ({ page }) => {
  await fakeServer(page, [laptop])
  await page.goto("/chats/cht_1?task=tsk_3")
  await page.evaluate("navigator.serviceWorker.ready")
  await page.reload()
  await expect.poll(() => page.evaluate("!!navigator.serviceWorker.controller")).toBe(true)
  const address = page.url()
  expect(address).toContain("/chats/cht_1?task=tsk_3")
  await keep(page)

  await clickIn(page, "/chats/cht_1")

  // Whatever the click does, it has done by now: the worker's handler has run to its end.
  expect(page.url()).toBe(address)
  expect(await kept(page)).toBe(true)
})

// Scenario: the owner opens Settings, goes to General from its menu, types in About you, and clicks the test push
// twice (review of PR #1384, issue #1393). The tab came to General inside the app, so the browser may still give the
// worker the address it loaded (Chromium's WindowClient.url stays /settings, as OpenClaw's sw.js:698 notes): each
// click still finds that tab on General and scrolls it to Notifications, without loading it again, so the edit stays.
test("a click on the test push finds a General opened from the Settings menu", async ({ page }) => {
  await fakeServer(page, [laptop])
  await page.goto("/settings")
  await page.evaluate("navigator.serviceWorker.ready")
  await page.reload()
  await expect.poll(() => page.evaluate("!!navigator.serviceWorker.controller")).toBe(true)
  await page.getByRole("link", { name: "General", exact: true }).click()
  await expect(page).toHaveURL(/\/settings\/general$/)
  const field = page.getByRole("textbox", { name: "Memory" })
  await expect(field).toHaveValue(ownerMemory)
  await field.fill(`${ownerMemory}\nA rule not saved yet.`)
  await keep(page)

  for (let i = 0; i < 2; i++) {
    await page.getByRole("heading", { name: "General", level: 1 }).scrollIntoViewIfNeeded()
    await expect(card(page)).not.toBeInViewport({ ratio: 1 })

    await clickIn(page, "/settings/general#notifications")

    await expect(page).toHaveURL(/\/settings\/general#notifications$/)
    await expect(card(page)).toBeInViewport({ ratio: 1 })
    await expect(field).toHaveValue(`${ownerMemory}\nA rule not saved yet.`)
    expect(await kept(page)).toBe(true)
  }
  await shot(page, "general-from-menu")
})

// Scenario: the owner went from Team to a chat with a Task open beside it inside the app, and another tab on Team is
// in front when he clicks a push for that chat (review of PR #1384, issue #1393): the tab on the chat is the one on
// its page, though the browser may still give the worker the address it loaded; the Team tab stays where it is.
test("a click on a push for a chat finds the tab that went there inside the app", async ({
  page,
}) => {
  await fakeServer(page, [laptop])
  await page.goto("/team")
  await page.evaluate("navigator.serviceWorker.ready")
  await page.reload()
  await expect.poll(() => page.evaluate("!!navigator.serviceWorker.controller")).toBe(true)
  // The app goes to the chat as its links do, through the history, without loading the page again.
  await page.evaluate(
    "history.pushState(history.state, '', '/chats/cht_1?task=tsk_3'); dispatchEvent(new PopStateEvent('popstate', { state: history.state }))",
  )
  await expect(page).toHaveURL(/\/chats\/cht_1\?task=tsk_3$/)
  const address = page.url()
  await keep(page)

  const other = await page.context().newPage()
  await other.goto("/team")
  await expect.poll(() => other.evaluate("!!navigator.serviceWorker.controller")).toBe(true)
  await other.bringToFront()
  const otherAddress = other.url()
  await keep(other)

  await clickIn(page, "/chats/cht_1")

  expect(page.url()).toBe(address)
  expect(await kept(page)).toBe(true)
  expect(other.url()).toBe(otherAddress)
  expect(await kept(other)).toBe(true)
})

test.describe("renewal against the control plane", () => {
  test.use({ baseURL: "http://127.0.0.1:4180" })

  for (const removeFirst of [true, false]) {
    const order = removeFirst ? "removal before the renewal write" : "renewal before removal"
    test(order, async ({ page }) => {
      const login = await page.request.post("/api/v1/session", {
        data: { username: "owner", password: "browser tests" },
      })
      expect(login.status()).toBe(204)

      const path = "/api/v1/push/subscriptions"
      const endpoint = `https://push.example/${crypto.randomUUID()}`
      const old = `${endpoint}/old`
      const next = `${endpoint}/new`
      const label = "iPhone · Safari"
      const added = await page.request.put(path, {
        data: { endpoint: old, label, keys: { p256dh: "oldKey", auth: "oldAuth" } },
      })
      expect(added.status()).toBe(200)
      const { id } = (await added.json()) as PushSubscription
      const removePath = `${path}/${id}`

      await page.goto("/settings/general")
      const context = page.context()
      const worker = context.serviceWorkers()[0] ?? (await context.waitForEvent("serviceworker"))
      await page.evaluate("navigator.serviceWorker.ready")

      // Hold the renewal write while the owner removes the device. On the old worker this is
      // after it has already read the device list. Every request still goes to the real API.
      const result = (await worker.evaluate(`(async () => {
        const { path, removePath, old, next, removeFirst } =
          ${JSON.stringify({ path, removePath, old, next, removeFirst })}
        const fetch = self.fetch.bind(self)
        const result = {}
        self.fetch = async (url, init) => {
          if (url !== path || init?.method !== "PUT") return fetch(url, init)
          if (removeFirst) {
            result.removal = (await fetch(removePath, { method: "DELETE" })).status
          }
          const response = await fetch(url, init)
          result.renewal = response.status
          return response
        }
        const sub = (endpoint) => ({
          endpoint,
          options: { applicationServerKey: new Uint8Array(65).buffer },
          toJSON: () => ({ endpoint, keys: { p256dh: "newKey", auth: "newAuth" } }),
        })
        const event = new Event("pushsubscriptionchange")
        Object.defineProperty(event, "oldSubscription", { value: sub(old) })
        Object.defineProperty(event, "newSubscription", { value: sub(next) })
        let done = Promise.resolve()
        event.waitUntil = (promise) => { done = promise }
        try {
          self.dispatchEvent(event)
          await done
          return result
        } finally {
          self.fetch = fetch
        }
      })()`)) as { removal?: number; renewal?: number }

      const devices = async () => {
        const response = await page.request.get(path)
        expect(response.status()).toBe(200)
        const { data } = (await response.json()) as { data: PushSubscription[] }
        return data.filter((d) => d.endpoint === old || d.endpoint === next)
      }

      if (removeFirst) {
        expect(result.removal).toBe(204)
        expect(await devices()).toEqual([])
        expect(result.renewal).toBe(404)
      } else {
        expect(result.renewal).toBe(200)
        expect(await devices()).toEqual([expect.objectContaining({ id, endpoint: next, label })])
        expect((await page.request.delete(removePath)).status()).toBe(204)
        expect(await devices()).toEqual([])
      }
    })
  }
})

test.describe("on an iPhone in Safari", () => {
  test.use({ userAgent: iPhone })

  // Scenario: the owner opens General in Safari on his iPhone, not from the Home Screen. Safari gives no push
  // there, so the page shows the steps to add Hypomnema to the Home Screen instead of a button, and asks nothing.
  test("the page shows the steps to add the app to the Home Screen", async ({ page }) => {
    await page.addInitScript(stubPush)
    await fakeServer(page, [laptop])
    await page.goto("/settings/general")

    const steps = page.getByRole("list", { name: "Add Hypomnema to the Home Screen" })
    await expect(steps).toContainText("Add to Home Screen")
    await expect(card(page)).toContainText("opened from the Home Screen")
    await expect(page.getByRole("button", { name: "Turn on notifications" })).toHaveCount(0)
    expect(await page.evaluate("window.pushCalls")).toEqual([])
    await shot(page, "notifications-ios-install")
  })
})
