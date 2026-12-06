import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// The Decisions page of Settings → Gateway (issue #1751), built, against a fake client API, on a phone and a desktop.
// No real decision is asked: the fake answers "Try" itself.

type Tally = { answered: number; failed: number }
type Link = {
  model: string
  model_name?: string
  provider: string
  provider_kind?: string
  provider_name?: string
  free: boolean
  state: "ready" | "resting" | "not_set_up" | "unavailable"
  resting_until?: string
  cooling_code?: "usage_limit" | "rate_limit" | "billing" | "auth" | "overloaded" | "unknown"
  cooling_reason?: string
  accounts?: number
  usage: { today: Tally; month: Tally; month_dollars?: number }
}

const rest = new Date(Date.now() + 20 * 60_000).toISOString()

// The default order: OpenCode's free Jev, resting after its free tier's limit; OpenRouter's free Perplexity
// decider on the one OpenRouter key; TypeSafe's paid Jev on the same key, which cost something this month.
function start(): Link[] {
  return [
    {
      model: "opencode-free/jev-1.13-free",
      model_name: "Jev 1.13 Free",
      provider: "opencode-free",
      provider_kind: "opencode_free",
      provider_name: "OpenCode Free",
      free: true,
      state: "resting",
      resting_until: rest,
      cooling_code: "rate_limit",
      cooling_reason: "Rate limit exceeded. Please try again later.",
      usage: { today: { answered: 4, failed: 1 }, month: { answered: 31, failed: 2 } },
    },
    {
      model: "openrouter/perplexity/pplx-decider-v1.3:free",
      model_name: "Perplexity: Decider V1.3 (free)",
      provider: "openrouter",
      provider_kind: "openrouter",
      provider_name: "OpenRouter",
      free: true,
      state: "ready",
      accounts: 1,
      usage: { today: { answered: 2, failed: 0 }, month: { answered: 12, failed: 0 } },
    },
    {
      model: "openrouter/typesafe/jev-1.13",
      model_name: "TypeSafe: Jev 1.13",
      provider: "openrouter",
      provider_kind: "openrouter",
      provider_name: "OpenRouter",
      free: false,
      state: "ready",
      accounts: 1,
      usage: {
        today: { answered: 1, failed: 0 },
        month: { answered: 7, failed: 0 },
        month_dollars: 0.0021,
      },
    },
  ]
}

// The answer of the free Jev, as OpenCode gave it in the design's live check (issue #1216).
const answer = {
  model: "jev-1.13-free",
  answers: {
    status: {
      choice: "needs_reply",
      probabilities: { needs_reply: 0.91, done: 0.09 },
      confidence: 0.91,
    },
  },
  usage: { input_tokens: 374, output_tokens: 48, cost: 0 },
}

async function fakeServer(
  page: Page,
  tried: { status: number; body: unknown } = { status: 200, body: answer },
) {
  const world = { models: start() }
  const calls: string[] = []
  const asked: unknown[] = []
  const decisions = () => ({ models: world.models })

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /gateway/decisions":
        return json(decisions())
      case "PUT /gateway/decisions/order": {
        const { models } = request.postDataJSON() as { models: string[] }
        calls.push(`${call} ${models.join(",")}`)
        world.models = models.map((m) => world.models.find((l) => l.model === m)!)

        return json(decisions())
      }
      case "POST /gateway/decisions/try":
        calls.push(call)
        asked.push(request.postDataJSON())

        return json(tried.body, tried.status)
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return { calls, asked, world }
}

const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

const row = (page: Page, label: string) => page.getByLabel(label, { exact: true })

// A mark is known by its drawing: the first command of its path, as lobe-icons and the runtime marks draw them.
const marks = {
  typesafe: 'svg path[d^="M16.512 2.928"]',
  perplexity: 'svg path[d^="M19.785 0v7.272"]',
  openrouter: 'svg path[d^="M18.654 3.87"]',
  opencode: 'svg path[d^="M16 6H8v12h8V6z"]',
}

// light shows the page in the light theme without reading it again, so what the page holds stays.
async function light(page: Page) {
  await page.evaluate(
    `localStorage.setItem("theme", "light"); document.documentElement.classList.remove("dark")`,
  )
  await expect(page.locator("html")).not.toHaveClass(/dark/)
}

// Scenario: the owner opens Decisions from Settings, beside Images and Audio. The models come in the order a request
// without a model asks them, each with its maker's mark and full name, its provider's mark and name, what it is
// asked with and what it answered; the free Jev rests after its free tier's limit, until the time OpenCode named,
// with OpenCode's words when pointed at. Nothing is asked on the page's opening. The page fits a phone, and reads on
// the light theme as on the dark.
test("the owner sees the decision models in their order", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/settings")
  await page.getByRole("link", { name: "Models" }).first().click()
  await page.getByRole("link", { name: "Decisions" }).first().click()

  await expect(page.getByRole("heading", { name: "Decisions", level: 1 })).toBeVisible()

  const jev = row(page, "Jev 1.13 Free")
  await expect(jev).toContainText("#1")
  await expect(jev).toContainText("Free")
  await expect(jev).toContainText("Rate limited until")
  await expect(jev.getByText("Rate limited until")).toHaveAttribute(
    "title",
    "Rate limit exceeded. Please try again later.",
  )
  await expect(jev).toContainText("OpenCode Free")
  await expect(jev).toContainText("opencode-free/jev-1.13-free")
  await expect(jev).toContainText("No key needed")
  await expect(jev).toContainText("Today 4 (+1 failed) · this month 31 (+2 failed)")
  await expect(jev.locator(marks.typesafe)).toHaveCount(1)
  await expect(jev.locator(marks.opencode)).toHaveCount(1)

  const pplx = row(page, "Perplexity: Decider V1.3 (free)")
  await expect(pplx).toContainText("#2")
  await expect(pplx).toContainText("Ready")
  await expect(pplx).toContainText("OpenRouter")
  await expect(pplx).toContainText("1 account")
  await expect(pplx.locator(marks.perplexity)).toHaveCount(1)
  await expect(pplx.locator(marks.openrouter)).toHaveCount(1)

  const paid = row(page, "TypeSafe: Jev 1.13")
  await expect(paid).toContainText("#3")
  await expect(paid).not.toContainText("Free")
  await expect(paid).toContainText("this month 7 · $0.0021")
  await expect(paid.locator(marks.typesafe)).toHaveCount(1)

  // The example is shown, and nothing was sent.
  await expect(page.getByText("curl -X POST", { exact: false })).toBeVisible()
  expect(calls).toEqual([])

  expect(await fits(page)).toBe(true)
  await shot(page, "decisions-list")

  await light(page)
  await shot(page, "decisions-list-light")
})

// Scenario: the owner changes the example's conversation and presses Try. The page sends the System One request the
// curl shows, with his words and no model, and shows the answer: the choice, each option's probability, how sure the
// model is, the model that answered and the cost, Free here.
test("the owner tries the example and sees the answer", async ({ page }) => {
  const { calls, asked } = await fakeServer(page)
  await page.goto("/settings/decisions")
  await expect(row(page, "Jev 1.13 Free")).toBeVisible()

  const state = page.getByLabel("State")
  await state.fill("Customer: can you send the invoice today? Owner: (no answer yet)")
  await expect(
    page.getByText(`"state": "Customer: can you send the invoice today?`, { exact: false }),
  ).toBeVisible()
  expect(calls).toEqual([])

  await page.getByRole("button", { name: "Try" }).click()

  const shown = page.getByLabel("The answer", { exact: true })
  await expect(shown).toContainText("status")
  await expect(shown).toContainText("needs_reply")
  await expect(shown).toContainText("91% confident")
  await expect(shown).toContainText("needs_reply 91%")
  await expect(shown).toContainText("done 9%")
  await expect(shown).toContainText("jev-1.13-free")
  await expect(shown).toContainText("Free")
  await expect(shown.locator(marks.typesafe)).toHaveCount(1)

  expect(calls).toEqual(["POST /gateway/decisions/try"])
  expect(asked[0]).toMatchObject({
    state: "Customer: can you send the invoice today? Owner: (no answer yet)",
    questions: { status: { type: "choice" } },
  })
  expect(asked[0]).not.toHaveProperty("model")

  expect(await fits(page)).toBe(true)
  await shown.scrollIntoViewIfNeeded()
  await shot(page, "decisions-answer")

  await light(page)
  await shot(page, "decisions-answer-light")
})

// Scenario: every model of the order is limited: the Try says so in OpenRouter's words, and shows no answer.
test("a refused try says why", async ({ page }) => {
  await fakeServer(page, {
    status: 429,
    body: { code: "rate_limited", message: "Rate limit exceeded: free-models-per-day." },
  })
  await page.goto("/settings/decisions")

  await page.getByRole("button", { name: "Try" }).click()

  await expect(page.getByText("Rate limit exceeded: free-models-per-day.")).toBeVisible()
  await expect(page.getByLabel("The answer", { exact: true })).toHaveCount(0)
  await page.getByText("Rate limit exceeded: free-models-per-day.").scrollIntoViewIfNeeded()
  await shot(page, "decisions-refused")
})

// Scenario: on a desktop the owner drags the paid Jev by its handle onto the free Jev: the new order is sent, the paid
// Jev is #1 and a toast says so. A phone has no drag; the order is set there with `hypomnema decisions order`.
test("the owner drags a model to the top", async ({ page, isMobile }) => {
  test.skip(isMobile, "a touch screen does not drag")

  const { calls } = await fakeServer(page)
  await page.goto("/settings/decisions")

  await page
    .getByLabel("Drag TypeSafe: Jev 1.13 to change the order")
    .dragTo(row(page, "Jev 1.13 Free"))

  await expect(row(page, "TypeSafe: Jev 1.13")).toContainText("#1")
  await expect(row(page, "Jev 1.13 Free")).toContainText("#2")
  await expect(row(page, "Perplexity: Decider V1.3 (free)")).toContainText("#3")
  await expect(page.getByText("TypeSafe: Jev 1.13 is asked first")).toBeVisible()
  expect(calls).toContain(
    "PUT /gateway/decisions/order openrouter/typesafe/jev-1.13,opencode-free/jev-1.13-free,openrouter/perplexity/pplx-decider-v1.3:free",
  )
  await shot(page, "decisions-reordered")

  await light(page)
  await shot(page, "decisions-reordered-light")
})
