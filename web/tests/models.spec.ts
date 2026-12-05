import { expect, test, type Locator, type Page } from "@playwright/test"

import { shot } from "./shot.js"
import type { Account } from "../src/api/generated/types.gen.js"

// The Models page of Settings (issue #199), built, against a fake client API, on a phone and a desktop.

const now = Date.now()
const iso = (ms: number) => new Date(ms).toISOString()
// added is when the fake accounts were added, a month ago (issue #1763).
const added = iso(now - 30 * 86_400_000)

const provider = (name: string, kind: string, models: string[], more: object = {}) => ({
  name,
  kind,
  models,
  hidden_models: [] as string[],
  source: "",
  updated_at: iso(now),
  ...more,
})

const providers = [
  provider("claude-subscription", "claude_subscription", [
    "claude-fable-5-2",
    "claude-opus-5-5",
    "claude-sonnet-5-5",
    "claude-haiku-5-5",
  ]),
  provider("codex-subscription", "codex_subscription", ["gpt-6.1-sol", "gpt-6-luna"]),
  provider("antigravity-subscription", "antigravity_subscription", [
    "claude-sonnet-4-6",
    "gemini-3-flash",
  ]),
  provider("openrouter", "openai_compatible", ["deepseek-v4"], {
    base_url: "https://router.example/api/v1",
    api_key_ref: "vault:openrouter-key",
  }),
  provider("model-gateway", "model_gateway", ["gpt-6.1-sol", "claude-sonnet-5-5"]),
]

type Source = "set" | "models_dev" | "codex" | "unknown"
type Attribute<T> = { value?: T; source: Source; models_dev?: T }
type Attributes = {
  context_window: Attribute<number>
  max_output: Attribute<number>
  input: Attribute<string[]>
  reasoning: Attribute<boolean>
  efforts: Attribute<string[]>
  price?: { input: number; output: number; cache_read?: number; cache_write?: number }
}

const seeded = <T>(v: T): Attribute<T> => ({ value: v, source: "models_dev", models_dev: v })
const unknown = { source: "unknown" as const }

// What the server answers of each model (issue #367): from models.dev for the model of its first target, the
// effort levels those the gateway gives that provider.
const models: {
  name: string
  targets: object[]
  updated_at: string
  hidden: boolean
  attributes: Attributes
}[] = [
  {
    name: "gpt-6.1-sol",
    targets: [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
    updated_at: iso(now),
    hidden: false,
    attributes: {
      // A Codex subscription's window is Codex's own, not the API's that models.dev gives.
      context_window: { value: 272000, source: "codex", models_dev: 1050000 },
      max_output: seeded(128000),
      input: seeded(["text", "image"]),
      reasoning: seeded(true),
      efforts: seeded(["low", "medium", "high", "xhigh"]),
      price: { input: 2, output: 10, cache_read: 0.1 },
    },
  },
  {
    name: "claude-sonnet-5-5",
    targets: [
      { provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" },
      { provider: "openrouter", upstream_model: "deepseek-v4" },
    ],
    updated_at: iso(now),
    hidden: false,
    attributes: {
      context_window: seeded(1000000),
      max_output: seeded(128000),
      input: seeded(["text", "image"]),
      reasoning: seeded(true),
      efforts: seeded(["low", "medium", "high", "xhigh", "max"]),
      price: { input: 2, output: 10, cache_read: 0.1, cache_write: 2.5 },
    },
  },
  {
    name: "deepseek",
    targets: [{ provider: "openrouter", upstream_model: "deepseek-v4" }],
    updated_at: iso(now),
    hidden: false,
    attributes: {
      context_window: unknown,
      max_output: unknown,
      input: unknown,
      reasoning: unknown,
      efforts: unknown,
    },
  },
  // The subscriptions' own models, as the gateway serves them with no row of its table (issue #549).
  ...providers
    .filter((p) => p.kind.endsWith("_subscription"))
    .flatMap((p) =>
      p.models.map((m) => ({
        name: `${p.name}/${m}`,
        targets: [{ provider: p.name, upstream_model: m }],
        updated_at: iso(now),
        hidden: false,
        attributes: {
          context_window: seeded(200000),
          max_output: seeded(64000),
          input: seeded(["text", "image"]),
          reasoning: seeded(true),
          efforts: seeded(["low", "medium", "high"]),
        },
      })),
    ),
]

// defaults are each model's attributes before the owner sets any.
const defaults = structuredClone(models)

// set is what the server makes of a model's settings: each one set wins, the rest are what they were before.
function applySettings(model: (typeof models)[number], body: Record<string, unknown>) {
  const a = model.attributes
  const before = defaults.find((m) => m.name === model.name)!.attributes
  for (const key of ["context_window", "max_output", "input", "reasoning", "efforts"] as const) {
    const attribute = a[key] as Attribute<unknown>
    const value = body[key]
    a[key] = (
      value === undefined ? before[key] : { value, source: "set", models_dev: attribute.models_dev }
    ) as never
  }
}

const verifyLink = "https://accounts.google.com/signin/continue?sarp=1&scc=1&plt=AKgnsbt-example"

// What each account's limits call answers. An account that is not here has a kind that says no limits.
const limits: Record<string, object> = {
  // A Qoder account's credits (issue #1736): 500 of its 2,000 used, ending with the month.
  acc_qoder: {
    windows: [{ name: "credits", used_percent: 25, resets_at: iso(now + 29 * 86_400_000) }],
    read_at: iso(now - 20_000),
  },
  acc_work: {
    windows: [
      { name: "5 hours", used_percent: 38, resets_at: iso(now + 3 * 3600_000) },
      { name: "week", used_percent: 69, resets_at: iso(now + 4 * 86_400_000) },
      { name: "week (Opus)", used_percent: 12, resets_at: iso(now + 4 * 86_400_000) },
    ],
    read_at: iso(now - 20_000),
  },
  acc_spare: {
    windows: [
      { name: "5 hours", used_percent: 100, resets_at: iso(now + 2 * 3600_000) },
      { name: "week", used_percent: 26, resets_at: iso(now + 2 * 86_400_000) },
    ],
    read_at: iso(now - 20_000),
    // Out of its 5 hours, with two ordinary limit resets and one of Fable's (issue #841).
    resets: {
      available: 3,
      expires_at: iso(now + 20 * 86_400_000),
      grants: [
        {
          id: "fable",
          label: "Fable launch",
          available: 1,
          expires_at: iso(now + 23 * 86_400_000),
          clears: ["week (Fable)"],
        },
        {
          id: "ordinary",
          available: 2,
          expires_at: iso(now + 20 * 86_400_000),
          clears: ["5 hours", "week"],
        },
      ],
    },
  },
  acc_main: {
    windows: [
      { name: "5 hours", used_percent: 12, resets_at: iso(now + 4 * 3600_000) },
      { name: "week", used_percent: 45 },
    ],
    read_at: iso(now - 20_000),
  },
  // A subscription's week is used up (review of PR #1829): the bar says which window rests, and its reset.
  acc_week: {
    windows: [
      { name: "5 hours", used_percent: 20, resets_at: iso(now + 2 * 3600_000) },
      { name: "week", used_percent: 100, resets_at: iso(now + 4 * 86_400_000) },
    ],
    read_at: iso(now - 20_000),
  },
  // An Antigravity account counts its quota per group of models, a five-hour and a weekly window each (issue #576).
  acc_trial: {
    windows: [
      { name: "5 hours (Gemini)", used_percent: 100, resets_at: iso(now + 2 * 3600_000) },
      { name: "week (Gemini)", used_percent: 40, resets_at: iso(now + 5 * 86_400_000) },
      { name: "5 hours (Claude & GPT)", used_percent: 15, resets_at: iso(now + 4 * 3600_000) },
      { name: "week (Claude & GPT)", used_percent: 62, resets_at: iso(now + 5 * 86_400_000) },
    ],
    read_at: iso(now - 20_000),
  },
  // Google wants this one verified (issue #822): its limits are not read, and the answer carries Google's link.
  acc_verify: {
    windows: [],
    unavailable: "verification",
    detail: "Google asks for this account to be verified first: Verify your account to continue.",
    verification_url: verifyLink,
  },
  acc_kept: {
    windows: [],
    unavailable: "failed",
    detail:
      "the vendor refused the account's token for its limits (403); sign the account in again",
  },
}

async function fakeServer(page: Page, start?: Account[]) {
  // The Antigravity provider runs agy until the owner switches it (issue #1867).
  let antigravityMode: "agy" | "direct" = "agy"
  let accounts: Account[] = start ?? [
    {
      id: "acc_work",
      runtime: "claude",
      label: "work",
      status: "active",
      position: 1,
      created_at: added,
      email: "owner@example.com",
      plan: "max",
      sign_in: "active",
      egress_node_id: "nod_a",
    },
    {
      id: "acc_spare",
      runtime: "claude",
      label: "spare",
      status: "active",
      position: 2,
      created_at: added,
      email: "second@example.com",
      plan: "pro",
      sign_in: "active",
      egress_node_id: "nod_b",
      cooling_until: iso(now + 2 * 3600_000),
      cooling_reason: "rate limit",
    },
    {
      id: "acc_main",
      runtime: "codex",
      label: "main",
      status: "active",
      position: 1,
      created_at: added,
      email: "owner@example.com",
      plan: "pro",
      sign_in: "active",
    },
    {
      id: "acc_old",
      runtime: "codex",
      label: "old",
      status: "active",
      position: 2,
      created_at: added,
      email: "a-rather-long-address-of-an-old-account@example.com",
      plan: "plus",
      sign_in: "login_required",
    },
    {
      id: "acc_node",
      runtime: "codex",
      label: "example-laptop",
      status: "active",
      position: 3,
      created_at: added,
    },
    {
      id: "acc_kept",
      runtime: "claude",
      label: "kept",
      status: "active",
      position: 3,
      created_at: added,
      email: "third@example.com",
      sign_in: "active",
    },
    {
      id: "acc_trial",
      runtime: "antigravity",
      // Named by its e-mail, as an account signed in without a name is.
      label: "owner@example.com",
      status: "disabled",
      position: 1,
      created_at: added,
      email: "owner@example.com",
      sign_in: "active",
    },
    {
      id: "acc_verify",
      runtime: "antigravity",
      label: "second@gmail.example",
      status: "active",
      position: 2,
      created_at: added,
      email: "second@gmail.example",
      plan: "g1-ultra-tier",
      sign_in: "active",
      verification: {
        url: verifyLink,
        message: "Verify your account to continue.",
        asked_at: iso(now - 25 * 60_000),
        next_try_at: iso(now + 35 * 60_000),
      },
    },
  ]
  const providerList = structuredClone(providers)
  const calls: string[] = []
  let pending: { runtime: string; label: string } | undefined

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = decodeURIComponent(new URL(request.url()).pathname.replace("/api/v1", ""))
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const [, kind, id, action] = path.split("/")

    // A sign-in: claude asks for the code its page shows, codex for the address the browser ends on.
    if (kind === "account-sign-ins") {
      calls.push(call)

      if (!id) {
        const body = request.postDataJSON() as { runtime: string; label?: string }
        pending = { runtime: body.runtime, label: body.label ?? "owner@example.com" }

        return json({
          id: "sgn_1",
          runtime: body.runtime,
          url: `https://${body.runtime}.example/sign-in`,
          paste: true,
          expires_in_seconds: 600,
        })
      }

      const body = request.postDataJSON() as { callback?: string }
      const right =
        pending?.runtime === "claude"
          ? "xyz#abc"
          : "http://localhost:1455/auth/callback?code=xyz&state=abc"
      if (body.callback !== right) {
        return json(
          { code: "invalid", message: "invalid request: the login did not complete: no code" },
          400,
        )
      }

      if (pending?.runtime === "antigravity") {
        const signedIn = accounts.find((account) => account.id === "acc_verify")!
        delete signedIn.verification
        delete limits[signedIn.id]

        return json(signedIn)
      }

      const made: Account = {
        id: `acc_${accounts.length + 1}`,
        runtime: pending?.runtime ?? "claude",
        label: pending?.label ?? "new",
        status: "active",
        position: 9,
        created_at: added,
        email: "new@example.com",
        sign_in: "active",
      }
      accounts = [...accounts, made]

      return json(made)
    }

    // A Claude account from a pasted token, which is never answered.
    if (kind === "accounts" && !id && request.method() === "POST") {
      calls.push(call)

      const body = request.postDataJSON() as { runtime: string; label: string; token: string }
      const made: Account = {
        id: `acc_${accounts.length + 1}`,
        runtime: body.runtime,
        label: body.label,
        status: "active",
        position: 9,
        created_at: added,
        sign_in: "active",
      }
      accounts = [...accounts, made]

      return json(made, 201)
    }

    // A Claude account from Claude Code's .credentials.json (issue #828): its e-mail is the vendor's, not the
    // file's, and the file is never answered.
    if (kind === "account-imports" && request.method() === "POST") {
      calls.push(call)

      const body = request.postDataJSON() as {
        runtime: string
        credentials: string
        label?: string
      }
      const made: Account = {
        id: `acc_${accounts.length + 1}`,
        runtime: body.runtime,
        label: body.label ?? "laptop@example.com",
        status: "active",
        position: 9,
        created_at: added,
        email: "laptop@example.com",
        sign_in: "active",
      }
      accounts = [...accounts, made]

      return json(made, 201)
    }

    if (kind === "accounts" && id && action === "move") {
      calls.push(call)

      const { direction } = request.postDataJSON() as { direction: "up" | "down" }
      const moved = accounts.find((a) => a.id === id)!
      const same = accounts
        .filter((a) => a.runtime === moved.runtime)
        .toSorted((a, b) => a.position - b.position)
      const at = same.indexOf(moved)
      const to = direction === "up" ? at - 1 : at + 1

      if (to >= 0 && to < same.length) [same[at], same[to]] = [same[to]!, same[at]!]
      same.forEach((a, i) => (a.position = i + 1))

      return json(moved)
    }

    // Using a limit reset: the 5 hours start again and one reset fewer is left.
    if (kind === "accounts" && id && action === "limits" && path.endsWith("/reset")) {
      const body = request.postDataJSON() as { request_id: string; grant_id?: string }
      calls.push(
        `${call} ${body.request_id ? "with a request id" : ""} of ${body.grant_id ?? "any"}`,
      )

      const reading = limits[id] as {
        windows: { name: string; used_percent: number }[]
        resets?: { available: number; grants: { id: string; available: number }[] }
      }
      if (!reading?.resets) {
        return json(
          { code: "conflict", message: "conflict: the account has no limit reset to use" },
          409,
        )
      }

      reading.windows[0]!.used_percent = 0
      reading.resets.available -= 1
      const grant = reading.resets.grants.find((g) => g.id === body.grant_id)
      if (grant) grant.available -= 1

      return json(reading)
    }

    // "Check again" on an account of a deactivated workspace (issue #1414): one limits call, nothing turned on.
    if (kind === "accounts" && id && action === "workspace-check") {
      calls.push(call)

      return json({ windows: [], unavailable: "workspace_deactivated" })
    }

    if (kind === "accounts" && id && action === "limits") {
      const fresh = new URL(request.url()).searchParams.get("fresh") === "true"
      if (fresh) calls.push(`${call}?fresh`)

      return json(limits[id] ?? { windows: [], unavailable: "not_given" })
    }

    if (kind === "accounts" && id) {
      calls.push(call)

      const account = accounts.find((a) => a.id === id)
      if (!account) return json({ code: "not_found", message: `not found: account ${id}` }, 404)

      if (request.method() === "DELETE") {
        if (!account.sign_in) {
          return json(
            { code: "conflict", message: "the account was not logged in on the control plane" },
            409,
          )
        }

        accounts = accounts.filter((a) => a.id !== id)

        return route.fulfill({ status: 204 })
      }

      account.status = action === "enable" ? "active" : "disabled"
      // The owner's enable ends why the control plane took it off (issue #1414).
      if (action === "enable") {
        delete account.off_code
        delete account.off_reason
        delete account.off_at
      }

      return json(account)
    }

    // Hiding a model of a provider, or showing it again (issue #1401): the provider's hidden names change, and the
    // gateway marks the model it serves under the provider's name.
    if (kind === "providers" && id && action === "hidden-models") {
      const model = path.split("/")[4]!
      const hidden = request.method() === "PUT"
      calls.push(call)

      const owner = providerList.find((p) => p.name === id)
      if (!owner) return json({ code: "not_found", message: `not found: provider ${id}` }, 404)

      owner.hidden_models = hidden
        ? [...new Set([...owner.hidden_models, model])]
        : owner.hidden_models.filter((m) => m !== model)
      const served = models.find((m) => m.name === `${id}/${model}`)
      if (served) served.hidden = hidden

      return json(owner)
    }

    if (kind === "providers" && id && !action && request.method() === "PUT") {
      const owner = providerList.find((p) => p.name === id)
      if (!owner) return json({ code: "not_found", message: `not found: provider ${id}` }, 404)

      const body = request.postDataJSON() as { source?: string }
      calls.push(`${call} ${JSON.stringify(body)}`)
      const source = body.source ?? ""
      const baseUrl = source.match(/^base_url:\s*"?([^"\n]+)"?$/m)?.[1]
      const keyRef = source.match(/^api_key_ref:\s*"?([^"\n]+)"?$/m)?.[1]
      const modelsMatch = source.match(/^models:\s*\[([^\]]*)\]$/m)?.[1]
      if (baseUrl !== undefined) (owner as { base_url?: string }).base_url = baseUrl
      else delete (owner as { base_url?: string }).base_url
      if (keyRef !== undefined) (owner as { api_key_ref?: string }).api_key_ref = keyRef
      else delete (owner as { api_key_ref?: string }).api_key_ref
      if (modelsMatch !== undefined) {
        owner.models = modelsMatch
          .split(",")
          .map((item) => item.trim().replace(/^"|"$/g, ""))
          .filter(Boolean)
      }
      owner.source = source
      return json(owner)
    }

    if (kind === "gateway" && id === "models" && request.method() === "PUT") {
      const name = path.split("/")[3]
      const model = models.find((m) => m.name === name)
      if (!model) return json({ code: "not_found", message: `not found: model ${name}` }, 404)

      const body = request.postDataJSON() as Record<string, unknown>
      calls.push(`${call} ${JSON.stringify(body)}`)
      applySettings(model, body)

      return json(model)
    }

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /gateway/egress":
        return json({
          providers: providers.map((p) => ({
            provider: p.name,
            enabled: p.name === "claude-subscription" || p.name === "opencode-free",
            ...(p.kind === "antigravity_subscription" ? { antigravity_mode: antigravityMode } : {}),
          })),
          nodes: [
            {
              id: "nod_a",
              name: "workstation",
              in_pool: true,
              active: true,
              connected: true,
              bound: 1,
            },
            { id: "nod_b", name: "laptop", in_pool: true, active: true, connected: true, bound: 1 },
            {
              id: "nod_c",
              name: "old-vm",
              in_pool: false,
              active: true,
              connected: false,
              bound: 0,
            },
          ],
        })
      case "PUT /gateway/egress/providers/antigravity-subscription/antigravity-mode": {
        const body = request.postDataJSON() as { mode: "agy" | "direct" }
        calls.push(`${call} ${JSON.stringify(body)}`)
        antigravityMode = body.mode

        return json({
          providers: providers.map((p) => ({
            provider: p.name,
            enabled: false,
            ...(p.kind === "antigravity_subscription" ? { antigravity_mode: antigravityMode } : {}),
          })),
          nodes: [],
        })
      }
      case "POST /gateway/egress/accounts/acc_work/test":
        return json({ ip: "203.0.113.7", node_id: "nod_a", node: "workstation", elapsed_ms: 42 })
      case "GET /accounts":
        return json({ data: accounts })
      case "GET /providers":
        return json({ data: providerList })
      case "GET /gateway/models":
        return json({ data: models })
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

const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

// row is a provider's card on the overview page (/settings/models), found by its name (issue #1971).
const row = (page: Page, name: string) =>
  page.getByTestId("provider-card").filter({ has: page.getByRole("link", { name, exact: true }) })

// card opens a provider's dedicated detail page (/settings/models/$provider) from the overview grid.
async function card(page: Page, name: string) {
  const onDetail =
    (await page.getByTestId("provider-card").count()) === 0 &&
    (await page.getByRole("link", { name: "Models", exact: true }).count()) > 0
  if (onDetail) {
    const current = page.getByRole("heading", { name, level: 1 })
    if ((await current.count()) > 0 && (await current.isVisible())) {
      return page.locator("main")
    }
    await page.getByRole("link", { name: "Models", exact: true }).first().click()
  }

  const it = row(page, name)
  await expect(it).toBeVisible()
  await it.getByRole("link", { name, exact: true }).click()
  await expect(page.getByRole("heading", { name, level: 1 })).toBeVisible()

  return page.locator("main")
}

async function openModels(provider: Locator) {
  await expect(provider.getByTestId("provider-models")).toBeVisible()
  return provider
}

// The page is dark unless the owner chose light; UI_THEME takes the pictures in either (gateway-keys.spec.ts).
test.beforeEach(async ({ page }) => {
  const theme = process.env.UI_THEME
  if (theme) await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
})

for (const theme of ["light", "dark"] as const) {
  test(`OpenCode Go shows its provider and model marks in ${theme}`, async ({ page }) => {
    const names = [
      "glm-5.3",
      "kimi-k3",
      "deepseek-v4-pro",
      "minimax-m3",
      "qwen3.8-max",
      "mimo-v2.6-pro",
    ]
    await fakeServer(page)
    await page.addInitScript((theme) => localStorage.setItem("theme", theme), theme)
    await page.route("**/api/v1/providers", (route) =>
      route.fulfill({
        json: { data: [provider("opencode-go", "opencode_go", names), ...providers] },
      }),
    )
    await page.goto("/settings/models")

    if (theme === "dark") await expect(page.locator("html")).toHaveClass(/dark/)
    else await expect(page.locator("html")).not.toHaveClass(/dark/)

    const go = await card(page, "OpenCode Go")
    await expect(go.locator("svg:not(.lucide)").first()).toBeVisible()
    await openModels(go)
    for (const name of names) {
      await expect(go.getByLabel(`Model ${name}`).locator("svg:not(.lucide)")).toBeVisible()
    }
    expect(await fits(page)).toBe(true)
    await go.scrollIntoViewIfNeeded()
    await shot(page, `models-opencode-go-${theme}`)
  })
}

// Scenario (issue #1825): a subscription's card carries the egress-pool switch, and each account says the node its
// requests leave through, with a test that answers the address a provider would see.
for (const theme of ["light", "dark"] as const) {
  test(`the egress pool is on the provider card and each account in ${theme}`, async ({ page }) => {
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    await fakeServer(page)
    await page.goto("/settings/models")

    const claude = await card(page, "Claude")
    await expect(claude.getByTestId("egress-control")).toBeVisible()
    const work = claude.getByLabel("Claude account work")
    await expect(work.getByTestId("account-egress")).toContainText("workstation")

    await work.getByRole("button", { name: "Test egress" }).click()
    await expect(work.getByText("IP 203.0.113.7")).toBeVisible()

    expect(await fits(page)).toBe(true)
    await work.scrollIntoViewIfNeeded()
    await shot(page, `models-egress-${theme}`)
  })
}

// Scenario (issue #1867): the Antigravity card says its turns are served by agy on the nodes, the default, and the
// owner switches it to the direct call and back; no other provider has the choice.
for (const theme of ["light", "dark"] as const) {
  test(`the Antigravity card switches between agy and direct in ${theme}`, async ({ page }) => {
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    const calls = await fakeServer(page)
    await page.goto("/settings/models")

    await expect((await card(page, "Claude")).getByTestId("antigravity-mode")).toHaveCount(0)

    const google = await card(page, "Antigravity")
    const mode = google.getByTestId("antigravity-mode")
    const served = mode.getByLabel("Served by")
    await expect(served).toHaveValue("agy")
    await expect(mode).toContainText("agy on the nodes")

    expect(await fits(page)).toBe(true)
    await mode.scrollIntoViewIfNeeded()
    await shot(page, `models-antigravity-agy-${theme}`)

    await served.selectOption("direct")
    await expect(served).toHaveValue("direct")
    expect(calls).toContain(
      'PUT /gateway/egress/providers/antigravity-subscription/antigravity-mode {"mode":"direct"}',
    )
    await shot(page, `models-antigravity-direct-${theme}`)

    await served.selectOption("agy")
    await expect(served).toHaveValue("agy")
  })
}

// Scenario (issue #1305, row 6): the OpenCode Go keys rest, each for its own reason. Each card says why in words,
// with when it ends, and keeps the provider's own words as the badge's title: a 5-hour limit used up is a usage
// limit, never a refused key. A refused key is the owner's to fix and says so louder.
for (const theme of ["light", "dark"] as const) {
  test(`a resting account says why it rests in ${theme}`, async ({ page }) => {
    const resets = new Date(now + 2 * 3600_000 + 15 * 60_000)
    resets.setSeconds(0, 0)
    const at = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(
      resets,
    )
    const sameDay = new Date(now).toDateString() === resets.toDateString()
    const when = sameDay
      ? at
      : `${new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" }).format(resets)}, ${at}`
    const rests = [
      [
        "five-hour",
        "usage_limit",
        "5-hour usage limit reached. Resets in 2hr 15min.",
        `Usage limit, resets ${when}`,
      ],
      ["refused", "auth", "invalid key", `Key refused until ${when}`],
      ["spent", "billing", "Insufficient balance", `Credits spent until ${when}`],
      ["throttled", "rate_limit", "Too many requests", `Rate limited until ${when}`],
      [
        "busy",
        "overloaded",
        "Upstream request failed: overloaded",
        `Provider overloaded until ${when}`,
      ],
      ["older", "unknown", "OpenCode Go refused the key", `Resting until ${when}`],
    ] as const
    const keys: Account[] = rests.map(([label, code, words], i) => ({
      id: `acc_${label}`,
      runtime: "opencode_go",
      label,
      status: "active",
      position: i + 1,
      created_at: added,
      sign_in: "active",
      cooling_until: resets.toISOString(),
      cooling_code: code,
      cooling_reason: words,
    }))

    await fakeServer(page, keys)
    await page.addInitScript((theme) => localStorage.setItem("theme", theme), theme)
    await page.route("**/api/v1/providers", (route) =>
      route.fulfill({
        json: { data: [provider("opencode-go", "opencode_go", ["glm-5.3"]), ...providers] },
      }),
    )
    await page.goto("/settings/models")

    const go = await card(page, "OpenCode Go")
    await expect(go).toContainText("Resting")
    for (const [label, , words, shown] of rests) {
      const badge = go.getByLabel(`OpenCode Go account ${label}`).getByTitle(words)
      await expect(badge).toHaveText(shown)
    }

    expect(await fits(page)).toBe(true)
    await go.scrollIntoViewIfNeeded()
    await shot(page, `models-resting-${theme}`)

    // The last key, whose rest names no code, below the fold on a phone (review of PR #1307).
    await go.getByLabel("OpenCode Go account older").scrollIntoViewIfNeeded()
    await shot(page, `models-resting-unknown-${theme}`)
  })
}

// Scenario (review of PR #1829): a subscription's week is used up and its reset is four days out. The server
// names the reset through the account's ordinary cooling, whose reason says the week; the Models page shows the
// weekly reset and its day, with the week kept as the badge's title.
test("an account waiting for its weekly reset says so", async ({ page }) => {
  const resets = new Date(now + 4 * 86_400_000)
  resets.setSeconds(0, 0)
  const when = `${new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" }).format(resets)}, ${new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(resets)}`

  await fakeServer(page, [
    {
      id: "acc_week",
      runtime: "claude",
      label: "work",
      status: "active",
      position: 1,
      created_at: added,
      email: "owner@example.com",
      plan: "max",
      sign_in: "active",
      cooling_until: resets.toISOString(),
      cooling_code: "usage_limit",
      cooling_reason: "The weekly usage window is used up.",
    },
  ])
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  const work = claude.getByLabel("Claude account work")
  await expect(work.getByTitle("The weekly usage window is used up.")).toHaveText(
    `Usage limit, resets ${when}`,
  )
  // The bar names the window that is used up, so the state says "weekly" on the page itself, not only in the title.
  await expect(work.getByTestId("limits")).toContainText("Week")
  await expect(work.getByTestId("limits")).toContainText(`resets ${when}`)

  expect(await fits(page)).toBe(true)
  await claude.scrollIntoViewIfNeeded()
  await shot(page, "models-weekly-reset")
})

// Scenario: the gateway rests an account whose sign-in was refused, or whose credits are spent, for the usage wait
// (issue #1335, row 4): nothing changes until the owner acts, so its row says what to do, "Sign in again" or "Add
// credits", beside why it rests.
test("an account that only the owner can bring back says what to do", async ({ page }) => {
  const resets = iso(now + 3600_000)
  await fakeServer(page, [
    {
      id: "acc_refused",
      runtime: "claude",
      label: "refused",
      status: "active",
      position: 1,
      created_at: added,
      email: "owner@example.com",
      sign_in: "active",
      cooling_until: resets,
      cooling_code: "auth",
      cooling_reason: "Invalid bearer token",
    },
    {
      id: "acc_spent",
      runtime: "claude",
      label: "spent",
      status: "active",
      position: 2,
      created_at: added,
      sign_in: "active",
      cooling_until: resets,
      cooling_code: "billing",
      cooling_reason: "Your credit balance is too low",
    },
    {
      id: "acc_throttled",
      runtime: "claude",
      label: "throttled",
      status: "active",
      position: 3,
      created_at: added,
      sign_in: "active",
      cooling_until: resets,
      cooling_code: "rate_limit",
      cooling_reason: "Too many requests",
    },
  ])
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  const refused = claude.getByLabel("Claude account refused")
  await expect(refused.getByTestId("rest-action")).toContainText("Sign in again")
  await expect(claude.getByLabel("Claude account spent").getByTestId("rest-action")).toContainText(
    "Add credits",
  )
  // A throttle ends by itself: nothing to do.
  await expect(
    claude.getByLabel("Claude account throttled").getByTestId("rest-action"),
  ).toHaveCount(0)

  expect(await fits(page)).toBe(true)
  await refused.scrollIntoViewIfNeeded()
  await shot(page, "models-rest-action")

  if (process.env.UI_CHECK) {
    await page.evaluate(() => localStorage.setItem("theme", "light"))
    await page.reload()
    await expect(refused.getByTestId("rest-action")).toBeVisible()
    await refused.scrollIntoViewIfNeeded()
    await shot(page, "models-rest-action-light")
  }
})

// Scenario: a Codex account rests on its used-up 5 hours, and its quota came back at the vendor, with a reset used on
// the vendor's site (issue #1438). Its row offers to use it again now; a rest for another reason does not. The server
// reads the limits again first: while the 5 hours are still used up it says so and the account keeps resting; once
// the reading shows quota left, the account is in use again.
test("the owner uses an account again whose quota came back at the vendor", async ({ page }) => {
  const resets = iso(now + 3 * 3600_000)
  const rests = (label: string, position: number, code: "usage_limit" | "rate_limit"): Account => ({
    id: `acc_${label}`,
    runtime: "codex",
    label,
    status: "active",
    position,
    created_at: added,
    email: `${label}@example.com`,
    plan: "pro",
    sign_in: "active",
    cooling_until: resets,
    cooling_code: code,
    cooling_reason:
      code === "usage_limit" ? "The usage limit has been reached" : "Too many requests",
  })
  let accounts = [rests("back", 1, "usage_limit"), rests("throttled", 2, "rate_limit")]
  let used = 100
  const asked: string[] = []

  await fakeServer(page, accounts)
  await page.addInitScript(() => localStorage.setItem("theme", "light"))
  await page.route("**/api/v1/accounts", (route) => route.fulfill({ json: { data: accounts } }))
  for (const id of ["acc_back", "acc_throttled"]) {
    await page.route(`**/api/v1/accounts/${id}/limits*`, (route) =>
      route.fulfill({
        json: {
          windows: [
            { name: "5 hours", used_percent: id === "acc_back" ? used : 20 },
            { name: "week", used_percent: 0 },
          ],
          read_at: iso(Date.now()),
        },
      }),
    )
  }
  await page.route("**/api/v1/accounts/*/limits/back", (route) => {
    asked.push(route.request().url())
    if (used >= 100) {
      return route.fulfill({
        status: 409,
        json: {
          code: "conflict",
          message:
            "conflict: the account's limits do not show its quota back, so it stays out of use: its 5 hours window is used up",
        },
      })
    }

    accounts = accounts.map(({ cooling_until, cooling_code, cooling_reason, ...rest }) =>
      rest.id === "acc_back" ? rest : { ...rest, cooling_until, cooling_code, cooling_reason },
    )

    return route.fulfill({ json: accounts[0] })
  })
  await page.goto("/settings/models")

  const codex = await card(page, "Codex")
  const back = codex.getByLabel("Codex account back")
  const useAgain = back.getByRole("button", { name: "Use back again now" })
  await expect(useAgain).toBeVisible()
  await expect(
    codex.getByLabel("Codex account throttled").getByTestId("use-again"),
    "a throttle ends by itself",
  ).toHaveCount(0)
  expect(await fits(page)).toBe(true)
  await back.scrollIntoViewIfNeeded()
  await shot(page, "models-use-again")

  await useAgain.click()
  await expect(back.getByRole("alert")).toContainText("its 5 hours window is used up")
  await expect(back).toContainText("Usage limit")
  expect(await fits(page)).toBe(true)
  await shot(page, "models-use-again-refused")

  used = 3
  await useAgain.click()
  await expect(back.getByTestId("use-again")).toHaveCount(0)
  await expect(back).not.toContainText("Usage limit")
  await expect(back.getByRole("meter", { name: "5 hours used by back" })).toHaveAttribute(
    "aria-valuenow",
    "3",
  )
  await expect(codex.getByLabel("Codex account throttled")).toContainText("Rate limited")
  expect(asked).toHaveLength(2)
  await shot(page, "models-use-again-done")
})

// Scenario: the owner opens Models from Settings. Each subscription shows whether it serves now and, open, its
// accounts in the order the gateway tries them, each with the one thing wrong with it, and then its models.
test("the owner sees where models come from", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings")
  await page.getByRole("link", { name: "Models" }).first().click()

  await expect(page.getByRole("heading", { name: "Models", level: 1 })).toBeVisible()

  const claude = await card(page, "Claude")
  await expect(claude).toContainText("Claude subscription")

  // An account signed in here shows how much of each window is used and when it starts again.
  const work = claude.getByLabel("Claude account work")
  await expect(work.getByRole("meter", { name: "5 hours used by work" })).toHaveAttribute(
    "aria-valuenow",
    "38",
  )
  await expect(work.getByTestId("limits")).toContainText("Week (Opus)")
  await expect(work.getByTestId("limits")).toContainText("resets")
  // One whose limits cannot be read says so and keeps its row.
  await expect(
    claude.getByLabel("Claude account kept").getByTestId("limits-unavailable"),
  ).toContainText("could not be read")
  await expect(claude).toContainText("Serving")
  await expect(claude.getByLabel("Claude account spare")).toContainText("Resting until")
  await openModels(claude)
  await expect(claude).toContainText("Claude Opus 5.5")
  expect(await fits(page)).toBe(true)
  await shot(page, "models")

  const codex = await card(page, "Codex")
  await expect(codex.getByLabel("Codex account old")).toContainText("Needs sign-in")
  await expect(codex.getByLabel("Codex account example-laptop")).toContainText(
    "Signed in on a machine",
  )
  // A machine's account cannot be asked for its limits from here.
  await expect(codex.getByLabel("Codex account example-laptop").getByTestId("limits")).toHaveCount(
    0,
  )
  // An account that was signed in on a machine is not removed from here.
  await expect(codex.getByRole("button", { name: "Remove example-laptop" })).toHaveCount(0)

  const google = await card(page, "Antigravity")
  await expect(google).toContainText("Off")
  // An account named by its e-mail shows the e-mail once.
  await expect(google.getByText("owner@example.com")).toHaveCount(1)
  // Its limits are its groups' windows, each name whole (issue #576).
  const trial = google.getByLabel("Antigravity account owner@example.com")
  await expect(trial.getByTestId("limits")).toContainText("5 hours (Claude & GPT)")
  await expect(
    trial.getByRole("meter", { name: "5 hours (Gemini) used by owner@example.com" }),
  ).toHaveAttribute("aria-valuenow", "100")
  await trial.scrollIntoViewIfNeeded()
  await shot(page, "models-antigravity-limits")

  const openrouter = await card(page, "openrouter")
  await expect(openrouter).toContainText("vault:openrouter-key")
  await expect(openrouter).toContainText("OpenAI-compatible API")
  await expect(openrouter).toContainText("https://router.example/api/v1")
  expect(await fits(page)).toBe(true)
  await shot(page, "models-api-providers")
})

// Scenario (issue #1198): accounts read once are not read again. Each keeps its last bars and says why beside when
// they were read: the vendor asked to wait, until when; it refused the token, so the owner signs it in again; or
// the call failed, the server's words on hover.
test("an account whose limits could not be read again says why beside its last reading", async ({
  page,
}) => {
  await fakeServer(page)
  const stale = (id: string, more: object) =>
    page.route(`**/api/v1/accounts/${id}/limits*`, (route) =>
      route.fulfill({
        json: { ...(limits[id] as object), read_at: iso(now - 15 * 3600_000), ...more },
      }),
    )
  const retryAt = iso(now + 2 * 60_000)
  await stale("acc_work", {
    unavailable: "refused",
    detail:
      "the vendor refused the account's token for its limits (401): OAuth token has been revoked",
  })
  await stale("acc_spare", { unavailable: "resting", retry_at: retryAt })
  await stale("acc_main", {
    unavailable: "failed",
    detail: "reading the limits: context deadline exceeded",
  })
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  const work = claude.getByLabel("Claude account work")
  await expect(work.getByRole("meter", { name: "5 hours used by work" })).toBeVisible()
  await expect(work.getByTestId("limits")).toContainText(/Used, read 15\s?h/)
  const refused = work.getByTestId("limits-stale")
  await expect(refused).toContainText("refused its token: sign it in again")
  await expect(refused).toHaveAttribute("title", /OAuth token has been revoked/)

  const spare = claude.getByLabel("Claude account spare")
  await expect(spare.getByTestId("limits-stale")).toContainText(
    "The vendor asked to wait: read again at",
  )
  await expect(spare.getByRole("meter", { name: "5 hours used by spare" })).toBeVisible()
  expect(await fits(page)).toBe(true)
  await work.scrollIntoViewIfNeeded()
  await shot(page, "models-limits-stale")

  const main = (await card(page, "Codex")).getByLabel("Codex account main")
  await expect(main.getByTestId("limits-stale")).toContainText("Reading them again failed.")
  await expect(main.getByTestId("limits-stale")).toHaveAttribute("title", /deadline exceeded/)
  await expect(main.getByRole("button", { name: "Read the limits of main again" })).toBeVisible()

  expect(await fits(page)).toBe(true)
  await main.scrollIntoViewIfNeeded()
  await shot(page, "models-limits-stale-failed")
})

// Scenario (issue #822): Google wants an Antigravity account verified. Its row says so, when Google asked and when
// the gateway tries it again, with a Verify button that opens Google's link in a new tab; the owner can still sign
// it in again, take it out of use or remove it. The limits line does not say it twice.
test("the owner sees an Antigravity account Google wants verified", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/models")

  const google = await card(page, "Antigravity")
  const row = google.getByLabel("Antigravity account second@gmail.example")
  await expect(row).toContainText("Needs verification")
  await expect(google).toContainText("Needs verification")

  const note = row.getByTestId("verification")
  await expect(note).toContainText("Google asked to verify it 25m ago")
  await expect(note).toContainText("Next retry")
  await expect(note).not.toContainText("Tried again")

  const verify = row.getByRole("button", { name: "Verify second@gmail.example with Google" })
  await expect(verify).toHaveAttribute("href", verifyLink)
  await expect(verify).toHaveAttribute("target", "_blank")
  await expect(row.getByTestId("limits-unavailable")).toHaveCount(0)

  await expect(row.getByRole("switch", { name: "In use" })).toBeChecked()
  await expect(
    row.getByRole("button", { name: "Sign second@gmail.example in again" }),
  ).toBeVisible()
  await expect(row.getByRole("button", { name: "Remove second@gmail.example" })).toBeVisible()

  expect(await fits(page)).toBe(true)
  await row.scrollIntoViewIfNeeded()
  await shot(page, "models-needs-verification")

  // The page is dark unless the owner chose light; the picture is taken in both.
  if (process.env.UI_CHECK) {
    await page.evaluate(() => localStorage.setItem("theme", "light"))
    await page.reload()
    await expect(row.getByTestId("verification")).toBeVisible()
    await row.scrollIntoViewIfNeeded()
    await shot(page, "models-needs-verification-light")
  }
})

// Scenario (issue #1841): Google suspended an Antigravity account for its terms and gave a link to appeal it. The
// account is off until the owner turns it on again (review of PR #1862: CLIProxyAPI keeps the credential disabled),
// and the row says so with Google's words and offers an Appeal button that opens Google's page; the link is kept on
// the account, not in the words.
test("the owner sees an Antigravity account's appeal link", async ({ page }) => {
  await fakeServer(page, [
    {
      id: "acc_appeal",
      runtime: "antigravity",
      label: "suspended@gmail.example",
      status: "disabled",
      position: 1,
      created_at: added,
      plan: "pro",
      sign_in: "active",
      off_code: "account_refused",
      off_reason: "TOS_VIOLATION: suspended by Google for its terms of service",
      off_at: iso(now - 3600_000),
      appeal_url: "https://forms.gle/appeal",
    },
  ])
  await page.goto("/settings/models")

  const google = await card(page, "Antigravity")
  const row = google.getByLabel("Antigravity account suspended@gmail.example")
  await expect(row.getByTestId("account-off")).toContainText(
    "TOS_VIOLATION: suspended by Google for its terms of service",
  )
  await expect(row.getByTestId("account-off")).not.toContainText("forms.gle")
  const note = row.getByTestId("appeal")
  await expect(note).toContainText("Google suspended it for its terms")

  const appeal = row.getByRole("button", {
    name: "Appeal suspended@gmail.example to Google",
  })
  await expect(appeal).toHaveAttribute("href", "https://forms.gle/appeal")
  await expect(appeal).toHaveAttribute("target", "_blank")

  expect(await fits(page)).toBe(true)
  await row.scrollIntoViewIfNeeded()
  await shot(page, "models-account-appeal")
})

test("an earlier manual limits read cannot restore a Verify link after sign-in", async ({
  page,
}) => {
  await fakeServer(page)
  let releaseOld!: () => void
  const oldReady = new Promise<void>((resolve) => {
    releaseOld = resolve
  })
  await page.route("**/api/v1/accounts/acc_verify/limits*", async (route) => {
    const fresh = new URL(route.request().url()).searchParams.get("fresh") === "true"
    if (fresh) await oldReady
    await route.fulfill({
      json: fresh
        ? { windows: [], unavailable: "verification", verification_url: verifyLink }
        : { windows: [], unavailable: "failed" },
    })
  })

  try {
    await page.goto("/settings/models")
    const row = (await card(page, "Antigravity")).getByLabel(
      "Antigravity account second@gmail.example",
    )
    const read = row.getByRole("button", { name: "Read the limits of second@gmail.example again" })
    const oldRequest = page.waitForRequest("**/api/v1/accounts/acc_verify/limits?fresh=true")
    await read.click()
    await oldRequest
    await row.getByRole("button", { name: "Sign second@gmail.example in again" }).click()
    const dialog = page.getByRole("dialog", { name: /^Sign .* in again$/ })
    await dialog
      .getByLabel("2. Paste what the page gives back")
      .fill("http://localhost:1455/auth/callback?code=xyz&state=abc")
    await dialog.getByRole("button", { name: "Sign in" }).click()
    await expect(dialog).toHaveCount(0)
    await expect(row.getByTestId("verification")).toHaveCount(0)
    releaseOld()
    await expect(read).toBeEnabled()
    await expect(
      row.getByRole("button", { name: "Verify second@gmail.example with Google" }),
    ).toHaveCount(0)
  } finally {
    releaseOld()
  }
})

test("signing Antigravity in again drops the old Verify link without waiting for limits", async ({
  page,
}) => {
  await fakeServer(page)
  let signInComplete = false
  await page.route("**/api/v1/account-sign-ins/*", async (route) => {
    signInComplete = true
    await route.fallback()
  })
  let releaseLimits!: () => void
  const limitsReady = new Promise<void>((resolve) => {
    releaseLimits = resolve
  })
  await page.route("**/api/v1/accounts/acc_verify/limits", async (route) => {
    if (signInComplete) await limitsReady
    await route.fallback()
  })
  const oldLimits = page.waitForResponse("**/api/v1/accounts/acc_verify/limits")
  await page.goto("/settings/models")

  try {
    const row = (await card(page, "Antigravity")).getByLabel(
      "Antigravity account second@gmail.example",
    )
    await oldLimits
    const verify = row.getByRole("button", { name: "Verify second@gmail.example with Google" })
    await expect(verify).toBeVisible()
    await row.getByRole("button", { name: "Sign second@gmail.example in again" }).click()
    const dialog = page.getByRole("dialog", { name: /^Sign .* in again$/ })
    await dialog
      .getByLabel("2. Paste what the page gives back")
      .fill("http://localhost:1455/auth/callback?code=xyz&state=abc")
    const newLimits = page.waitForRequest("**/api/v1/accounts/acc_verify/limits")
    await dialog.getByRole("button", { name: "Sign in" }).click()
    await expect(dialog).toHaveCount(0)
    await expect(row.getByTestId("verification")).toHaveCount(0)
    await expect(verify).toHaveCount(0)
    await newLimits
  } finally {
    releaseLimits()
  }
})

// Scenario: the owner takes an account out of use and puts it back, turns a whole subscription off, and
// removes an account after being told what follows from it.
test("the owner turns accounts off and removes one", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  const codex = await card(page, "Codex")
  const main = codex.getByLabel("Codex account main")

  // The button beside the bars asks the vendor now.
  await main.getByRole("button", { name: "Read the limits of main again" }).click()
  await expect.poll(() => calls).toContain("GET /accounts/acc_main/limits?fresh")

  await main.getByRole("switch", { name: "In use" }).click()
  await expect(main).toContainText("Off")
  await expect(page.getByText("main is out of use")).toBeVisible()
  await shot(page, "models-account-off")

  await main.getByRole("switch", { name: "In use" }).click()
  await expect(main).not.toContainText("Off")

  // The card's switch turns every account of the subscription off at once.
  await codex.getByRole("switch", { name: "In use" }).first().click()
  await expect(codex.getByText("Off", { exact: true })).toHaveCount(4)
  expect(calls.filter((c) => c.endsWith("/disable"))).toHaveLength(4)
  await shot(page, "models-subscription-off")

  await codex.getByRole("button", { name: "Remove old" }).click()
  const dialog = page.getByRole("alertdialog")
  await expect(dialog).toContainText("later work uses the next Codex account")
  await shot(page, "models-remove-confirm")

  await dialog.getByRole("button", { name: "Remove" }).click()
  await expect(codex.getByLabel("Codex account old")).toHaveCount(0)
  expect(calls).toContain("DELETE /accounts/acc_old")
})

// With nothing set up the page says how to begin.
test("an installation with no subscription says how to add one", async ({ page }) => {
  await fakeServer(page, [])
  await page.route("**/api/v1/providers", (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: '{"data":[]}' }),
  )
  await page.route("**/api/v1/gateway/models", (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: '{"data":[]}' }),
  )
  await page.goto("/settings/models")

  await expect(page.getByText("No subscriptions yet")).toBeVisible()
  await expect(page.getByText("hypomnema accounts login claude")).toBeVisible()
  await expect(page.getByRole("button", { name: "Copy" })).toBeVisible()
  await shot(page, "models-empty")
})

// Scenario: the owner adds a Claude account from the page. Opening the dialog starts the sign-in, with no step
// before it: the link to Claude's own page and the field for the code it shows are there at once. A wrong code is
// refused and the owner starts again with a new link; the right one signs the account in, named by its e-mail.
// Signing a Codex account in again asks for the address the browser ends on.
test("the owner signs accounts in from the page", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  await claude.getByRole("button", { name: "Add account" }).click()

  // A toast is a dialog too; the sign-in dialog is found by its title.
  const dialog = page.getByRole("dialog", { name: /^(Add a .* account|Sign .* in again)$/ })
  await expect(dialog).toContainText("Add a Claude account")
  await expect(dialog.getByRole("link", { name: "Open Claude's sign-in page" })).toHaveAttribute(
    "href",
    "https://claude.example/sign-in",
  )
  await expect(dialog.getByLabel("Name")).toHaveCount(0)
  await shot(page, "models-sign-in-start")

  await dialog.getByLabel("2. Paste what the page gives back").fill("no#abc")
  await dialog.getByRole("button", { name: "Sign in" }).click()
  await expect(dialog.getByRole("alert")).toContainText("did not complete")
  await shot(page, "models-sign-in-refused")

  // A refused paste can be corrected and sent again on the same link (issue #749); Start again stays offered.
  await expect(dialog.getByRole("button", { name: "Start again" })).toBeVisible()
  await dialog.getByLabel("2. Paste what the page gives back").fill("xyz#abc")
  await dialog.getByRole("button", { name: "Sign in" }).click()

  await expect(dialog).toHaveCount(0)
  await expect(claude.getByLabel("Claude account owner@example.com")).toBeVisible()
  await expect(page.getByText("Claude account owner@example.com is signed in")).toBeVisible()

  const codex = await card(page, "Codex")
  await codex.getByRole("button", { name: "Sign old in again" }).click()
  await expect(dialog).toContainText("copy the whole address")
  await dialog
    .getByLabel("2. Paste what the page gives back")
    .fill("http://localhost:1455/auth/callback?code=xyz&state=abc")
  await shot(page, "models-sign-in-codex")
  await dialog.getByRole("button", { name: "Sign in" }).click()
  await expect(page.getByText("Codex account owner@example.com is signed in")).toBeVisible()
  await expect(dialog).toHaveCount(0)
  expect(calls.filter((c) => c === "POST /account-sign-ins")).toHaveLength(2)
})

// Scenario: the owner adds a Claude account with the token `claude setup-token` prints, which lasts a year. A token
// names no e-mail, so the name is asked; a token with a space is refused before it is sent.
test("the owner adds a Claude account by pasting a token", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  await claude.getByRole("button", { name: "Add account" }).click()

  const dialog = page.getByRole("dialog", { name: /^(Add a .* account|Sign .* in again)$/ })
  await dialog.getByRole("tab", { name: "Paste a token" }).click()
  await expect(dialog).toContainText("claude setup-token")

  await dialog.getByLabel("Name").fill("personal")
  await dialog.getByLabel("Token").fill("two words")
  await dialog.getByRole("button", { name: "Add account" }).click()
  await expect(dialog).toContainText("one line without spaces")
  await shot(page, "models-paste-token")

  await dialog.getByLabel("Token").fill("sk-ant-oat01-made-up")
  await dialog.getByRole("button", { name: "Add account" }).click()

  await expect(dialog).toHaveCount(0)
  await expect(claude.getByLabel("Claude account personal")).toBeVisible()
  expect(calls).toContain("POST /accounts")
})

// Scenario: the owner brings a Claude Code session from another machine (issue #828): the dialog takes the
// .credentials.json pasted, refuses a file that is not Claude Code's before sending it, and the account takes its
// e-mail when no name is given.
test("the owner imports a Claude account from Claude Code's credentials file", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  await claude.getByRole("button", { name: "Add account" }).click()

  const dialog = page.getByRole("dialog", { name: /^(Add a .* account|Sign .* in again)$/ })
  await dialog.getByRole("tab", { name: "Import a file" }).click()
  await expect(dialog).toContainText(".credentials.json")

  await dialog.getByRole("textbox", { name: ".credentials.json" }).fill('{"token":"x"}')
  await dialog.getByRole("button", { name: "Import account" }).click()
  await expect(dialog).toContainText("not Claude Code's .credentials.json")
  await shot(page, "models-import-file")

  // Choosing the file reads it into the field.
  await dialog.getByLabel("Choose the .credentials.json file").setInputFiles({
    name: ".credentials.json",
    mimeType: "application/json",
    buffer: Buffer.from(
      '{"claudeAiOauth":{"accessToken":"sk-ant-oat01-made-up","refreshToken":"sk-ant-ort01-made-up"}}',
    ),
  })
  await expect(dialog.getByRole("textbox", { name: ".credentials.json" })).toHaveValue(
    /claudeAiOauth/,
  )
  await dialog.getByRole("button", { name: "Import account" }).click()

  await expect(dialog).toHaveCount(0)
  await expect(claude.getByLabel("Claude account laptop@example.com")).toBeVisible()
  expect(calls).toContain("POST /account-imports")
})

// Scenario: the owner changes which account the gateway tries first.
test("the owner moves an account up", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  const rows = claude.locator('[data-slot="item"]')

  await expect(claude.getByRole("button", { name: "Move work up" })).toBeDisabled()
  await expect(claude.getByRole("button", { name: "Move kept down" })).toBeDisabled()

  await claude.getByRole("button", { name: "Move spare up" }).click()
  await expect.poll(() => calls).toContain("POST /accounts/acc_spare/move")
  await expect(rows.first()).toContainText("spare")
  await shot(page, "models-moved")
})

// Scenario: an account is out of its 5 hours and has limit resets, an ordinary grant and Fable's (issue #841). The
// page lists each with what it starts again; the owner uses the ordinary one, is told a reset does not come back,
// and after it the 5 hours start again and one fewer is left.
test("the owner uses a limit reset", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  const spare = (await card(page, "Claude")).getByLabel("Claude account spare")
  await expect(spare.getByTestId("limit-resets")).toContainText("3 limit resets left")
  const grants = spare.getByTestId("reset-grant")
  await expect(grants).toHaveCount(2)
  await expect(grants.first()).toContainText("Fable launch · 1 left · starts Week (Fable) again")
  await expect(grants.last()).toContainText("Limit reset · 2 left · starts 5 hours, Week again")
  // An account with none says nothing of resets.
  await expect(
    (await card(page, "Claude")).getByLabel("Claude account work").getByTestId("limit-resets"),
  ).toHaveCount(0)
  await shot(page, "models-resets")

  await spare.getByRole("button", { name: "Use Limit reset of spare" }).click()
  const dialog = page.getByRole("alertdialog")
  await expect(dialog).toContainText("does not come back")
  await expect(dialog).toContainText("starts 5 hours, Week again now")
  await expect(dialog).toContainText("1 of these will be left")
  await shot(page, "models-reset-confirm")

  await dialog.getByRole("button", { name: "Use a reset" }).click()
  await expect(dialog).toHaveCount(0)
  await expect(spare.getByTestId("limit-resets")).toContainText("2 limit resets left")
  await expect(grants.last()).toContainText("Limit reset · 1 left")
  await expect(spare.getByRole("meter", { name: "5 hours used by spare" })).toHaveAttribute(
    "aria-valuenow",
    "0",
  )
  expect(calls).toContain("POST /accounts/acc_spare/limits/reset with a request id of ordinary")
  await shot(page, "models-reset-used")
})

// Scenario: the owner looks at the gateway's models (issue #367), each inside the provider of its first target
// (issue #1401): each says where it is served from and what a client is told of it, as chips; the Codex model's
// window is Codex's own; one models.dev does not know asks for its window. The owner opens the Codex model, sees the
// default where the field is empty, sets a smaller window and text only, and the row then shows them as set. Put
// back with Default, the window is Codex's again.
test("the owner edits a gateway model", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  // A model with two targets is under its first and shows the whole route.
  await expect(
    (await openModels(await card(page, "Claude"))).getByLabel("Model claude-sonnet-5-5"),
  ).toContainText("claude-subscription · claude-sonnet-5-5, then openrouter · deepseek-v4")
  const deepseek = (await openModels(await card(page, "openrouter"))).getByLabel("Model deepseek", {
    exact: true,
  })
  await expect(deepseek).toContainText("Context not known, set it")
  await expect(deepseek.getByRole("button", { name: "Edit deepseek" })).toBeVisible()

  const codex = await openModels(await card(page, "Codex"))
  const sol = codex.getByLabel("Model gpt-6.1-sol")
  await expect(sol).toContainText("codex-subscription · gpt-6.1-sol")
  await expect(sol).toContainText("custom")
  await expect(sol).toContainText("272K context")
  await expect(sol.locator('[data-source="codex"]')).toHaveCount(1)
  await expect(sol).toContainText("Text and image")
  await expect(sol).toContainText("Reasons: low, medium, high, xhigh")
  await sol.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "models-gateway")

  await sol.getByRole("button", { name: "Edit gpt-6.1-sol" }).click()
  // The toast that says it was saved is a dialog too.
  const dialog = page.getByRole("dialog", { name: "GPT-6.1-Sol", exact: true })
  const window = dialog.getByLabel("Context window (tokens)")
  await expect(window).toHaveValue("")
  await expect(window).toHaveAttribute("placeholder", "272,000")
  await expect(dialog).toContainText("From Codex's own list: 272,000")
  await expect(dialog.getByRole("button", { name: "Use the default context window" })).toHaveCount(
    0,
  )

  await window.fill("200000")
  await dialog.getByRole("combobox", { name: "Input" }).click()
  await page.getByRole("option", { name: "Text only" }).click()
  await expect(dialog.getByRole("button", { name: "Use the default input" })).toBeVisible()
  await shot(page, "models-gateway-edit")

  await dialog.getByRole("button", { name: "Save" }).click()
  await expect(dialog).toHaveCount(0)
  expect(calls).toContain(
    'PUT /gateway/models/gpt-6.1-sol/attributes {"context_window":200000,"input":["text"]}',
  )
  await expect(sol).toContainText("200K context")
  await expect(sol).toContainText("Text only")
  await expect(sol.locator('[data-source="set"]')).toHaveCount(2)
  await shot(page, "models-gateway-set")

  await sol.getByRole("button", { name: "Edit gpt-6.1-sol" }).click()
  await expect(dialog.getByLabel("Context window (tokens)")).toHaveValue("200000")
  await dialog.getByRole("button", { name: "Use the default context window" }).click()
  await expect(dialog.getByLabel("Context window (tokens)")).toHaveValue("")
  await dialog.getByRole("button", { name: "Save" }).click()
  await expect(dialog).toHaveCount(0)
  await expect(sol).toContainText("272K context")
})

// Scenario (issue #1414): ChatGPT deactivated a workspace, and its two Codex accounts are off together. They are one
// group that says so and what the owner can do, with their limits as last read and when; neither "Add credits" nor a
// limit reset is offered. "Check again" makes one call and turns nothing on; the owner's own switch turns one on. A
// Claude account refused 402 with nothing about credits says "Payment or workspace problem", not "Add credits".
test("a deactivated workspace's accounts are one group without Add credits or a reset", async ({
  page,
}) => {
  const off = (id: string, label: string, position: number): Account => ({
    id,
    runtime: "codex",
    label,
    status: "disabled",
    position,
    created_at: added,
    email: `${label}@example.com`,
    plan: "team",
    sign_in: "active",
    off_code: "workspace_deactivated",
    off_reason: "deactivated_workspace",
    off_at: iso(now - 50 * 60_000),
    workspace: "ws-team",
  })
  limits.acc_team_a = {
    windows: [{ name: "5 hours", used_percent: 37, resets_at: iso(now + 3600_000) }],
    read_at: iso(now - 55 * 60_000),
    unavailable: "workspace_deactivated",
    resets: { available: 1, grants: [{ id: "grant", available: 1, clears: ["5 hours"] }] },
  }
  const calls = await fakeServer(page, [
    off("acc_team_a", "team-a", 1),
    off("acc_team_b", "team-b", 2),
    {
      id: "acc_solo",
      runtime: "codex",
      label: "solo",
      status: "active",
      position: 3,
      created_at: added,
      sign_in: "active",
    },
    {
      id: "acc_paid",
      runtime: "claude",
      label: "paid",
      status: "active",
      position: 1,
      created_at: added,
      sign_in: "active",
      cooling_until: iso(now + 3600_000),
      cooling_code: "billing",
      cooling_reason: "Payment Required",
    },
  ])
  await page.goto("/settings/models")

  const claude = await card(page, "Claude")
  await expect(claude.getByLabel("Claude account paid")).toContainText(
    "Payment or workspace problem",
  )
  await expect(claude.getByText("Add credits")).toHaveCount(0)

  const codex = await card(page, "Codex")
  const group = codex.getByTestId("workspace-group")
  await expect(group).toContainText("Workspace deactivated by OpenAI")
  await expect(group).toContainText("Ask the workspace owner to check OpenAI's email and billing")
  await expect(group.getByLabel(/Codex account team-/)).toHaveCount(2)
  await expect(codex.getByLabel("Codex account solo")).toBeVisible()
  await expect(group.getByLabel(/Codex account solo/)).toHaveCount(0)

  const first = group.getByLabel("Codex account team-a")
  await expect(first.getByTestId("limits")).toContainText(/read \d+m ago/)
  await expect(first.getByTestId("limits-stale")).toContainText("Its workspace was deactivated")
  await expect(codex.getByText("Add credits")).toHaveCount(0)
  await expect(codex.getByTestId("limit-resets")).toHaveCount(0)
  await expect(codex.getByRole("button", { name: /Use .* of team-a/ })).toHaveCount(0)
  await expect(first.getByRole("button", { name: /Read the limits of team-a again/ })).toHaveCount(
    0,
  )

  expect(await fits(page)).toBe(true)
  await group.scrollIntoViewIfNeeded()
  await shot(page, "models-workspace-deactivated")
  // Since when each is off and how long it lived, from when it was added (issue #1763).
  await expect(first.getByTestId("account-off")).toContainText("Lived 29d 23h")

  await group.getByRole("button", { name: "Check again" }).click()
  await expect(group.getByTestId("workspace-check")).toHaveText(
    "ChatGPT still refuses this workspace.",
  )
  expect(calls.filter((c) => c.endsWith("/workspace-check"))).toEqual([
    "POST /accounts/acc_team_a/workspace-check",
  ])
  expect(calls.filter((c) => c.endsWith("/enable"))).toEqual([])
  await shot(page, "models-workspace-check-again")

  if (process.env.UI_CHECK) {
    await page.evaluate(() => localStorage.setItem("theme", "light"))
    await page.reload()
    const again = await card(page, "Codex")
    await expect(again.getByTestId("workspace-group")).toBeVisible()
    await again.getByTestId("workspace-group").scrollIntoViewIfNeeded()
    await shot(page, "models-workspace-deactivated-light")
  }

  await (await card(page, "Codex")).getByLabel("Codex account team-a").getByRole("switch").click()
  await expect.poll(() => calls).toContain("POST /accounts/acc_team_a/enable")
})

// Scenario (issue #1763): two Claude accounts, added on different days; Anthropic refused one for good two days and
// four hours after it was added. Each card says when it was added; the refused one says so in its badge, with
// Anthropic's words, since when it is off and how long it lived, from when it was added to when it went off. The
// pictures are taken before the checks, so the same scenario shows the page before the change.
for (const theme of ["light", "dark"] as const) {
  test(`a Claude account refused for good says when it was added and how long it lived in ${theme}`, async ({
    page,
  }) => {
    const minute = (ms: number) => Math.floor(ms / 60_000) * 60_000
    const addedDead = minute(now - 3 * 86_400_000)
    const offAt = addedDead + 52 * 3600_000
    const addedLive = minute(now - 5 * 86_400_000 - 3600_000)
    const reason = "permission_error: This organization has been disabled."
    const when = (ms: number) => {
      const at = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(
        ms,
      )
      return new Date(now).toDateString() === new Date(ms).toDateString()
        ? at
        : `${new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" }).format(ms)}, ${at}`
    }

    await fakeServer(page, [
      {
        id: "acc_live",
        runtime: "claude",
        label: "live@example.com",
        status: "active",
        position: 1,
        sign_in: "active",
        plan: "max",
        created_at: iso(addedLive),
      },
      {
        id: "acc_dead",
        runtime: "claude",
        label: "dead@example.com",
        status: "disabled",
        position: 2,
        sign_in: "active",
        plan: "max",
        created_at: iso(addedDead),
        off_code: "account_refused",
        off_reason: reason,
        off_at: iso(offAt),
      },
    ])
    await page.addInitScript((theme) => localStorage.setItem("theme", theme), theme)
    await page.goto("/settings/models")

    const claude = await card(page, "Claude")
    const dead = claude.getByLabel("Claude account dead@example.com")
    const live = claude.getByLabel("Claude account live@example.com")
    await expect(dead).toBeVisible()
    await claude.scrollIntoViewIfNeeded()
    await shot(page, `models-account-refused-${theme}`)

    await expect(live).toContainText(`Added ${when(addedLive)}`)
    await expect(live.getByTestId("account-off")).toHaveCount(0)

    await expect(dead.getByTitle(reason)).toHaveText("Refused for good")
    await expect(dead).toContainText(`Added ${when(addedDead)}`)
    const off = dead.getByTestId("account-off")
    await expect(off).toContainText(`Off since ${when(offAt)}`)
    await expect(off).toContainText("Lived 2d 4h")
    await expect(off).toContainText(reason)
    // The off note is drawn at full opacity: a dimmed card left its small text below 4.5:1 (review of PR #1768).
    const opacity = await page.evaluate(`(() => {
      let element = document.querySelector('[data-testid="account-off"]'), opacity = 1
      for (; element; element = element.parentElement) opacity *= Number(getComputedStyle(element).opacity)
      return opacity
    })()`)
    expect(opacity).toBe(1)
    expect(await fits(page)).toBe(true)
  })
}

// Scenario (issue #1401): the page opens with one short row per provider. Closed, a row names its account or how
// many, its number of models and one status; the rows whose credential needs the owner, Codex's refused sign-in and
// Antigravity's verification, are open. A click opens and closes any row.
test("each provider is a card in the grid and opens its detail page without reading limits on overview", async ({
  page,
}) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  await expect(row(page, "Claude")).toContainText("3 accounts · 5 models")
  await expect(row(page, "Claude")).toContainText("Serving")
  await expect(row(page, "openrouter")).toContainText("vault:openrouter-key · 2 models")
  await expect(row(page, "Codex")).toContainText("3 accounts · 3 models")
  await expect(row(page, "Codex")).toContainText("Serving")
  await expect(row(page, "Antigravity")).toContainText("Needs verification")
  // Overview does not mount AccountRow or call /limits.
  await expect(page.getByLabel("Claude account work")).toHaveCount(0)
  expect(calls.filter((c) => c.includes("/limits"))).toHaveLength(0)
  expect(await fits(page)).toBe(true)
  await shot(page, "models-rows")

  // Toggling the In use switch on a card does not navigate to the detail page.
  const claudeSwitch = row(page, "Claude").getByRole("switch", { name: "In use: Claude" })
  await expect(claudeSwitch).toBeChecked()
  await claudeSwitch.click()
  await expect(page).toHaveURL(/\/settings\/models\/?$/)
  await expect(claudeSwitch).not.toBeChecked()
  await claudeSwitch.click()
  await expect(claudeSwitch).toBeChecked()

  // Clicking a card navigates to its dedicated detail page with back link and flat sections.
  const codex = await card(page, "Codex")
  await expect(page).toHaveURL(/\/settings\/models\/codex-subscription$/)
  await expect(codex.getByLabel("Codex account old")).toContainText("Needs sign-in")
  await codex.getByLabel("Codex account old").scrollIntoViewIfNeeded()
  await shot(page, "models-needs-fix")

  const claude = await card(page, "Claude")
  await expect(page).toHaveURL(/\/settings\/models\/claude-subscription$/)
  await expect(claude.getByLabel("Claude account work")).toBeVisible()
  await expect(claude.getByText("5 models")).toBeVisible()
  expect(await fits(page)).toBe(true)
  await claude.getByTestId("provider-models").scrollIntoViewIfNeeded()
  await shot(page, "models-open")
})

// Scenario (issue #1401): every model the gateway serves is listed once, inside the provider of its first target,
// with its facts; the section "Gateway models" is gone.
test("every model the gateway serves is listed once, inside its provider", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/models")

  await expect(page.getByTestId("gateway-models")).toHaveCount(0)
  const seen = new Map<string, number>()
  for (const name of ["Claude", "Codex", "Antigravity", "openrouter"]) {
    const detail = await openModels(await card(page, name))
    for (const model of models) {
      const count = await detail.getByLabel(`Model ${model.name}`, { exact: true }).count()
      seen.set(model.name, (seen.get(model.name) ?? 0) + count)
    }
  }
  for (const model of models) {
    expect(seen.get(model.name)).toBe(1)
  }

  const claude = await card(page, "Claude")
  const opus = claude.getByLabel("Model claude-subscription/claude-opus-5-5")
  await expect(opus).toContainText("Claude Opus 5.5")
  await expect(opus).toContainText("200K context")
  // A subscription's own model has no Edit: its attributes are its provider's.
  await expect(opus.getByRole("button", { name: /^Edit/ })).toHaveCount(0)
})

// Scenario (issue #1401): the owner hides Claude Haiku. It stays in Claude's list, dimmed, and after the page is
// opened again it is last, under "Hidden from the pickers"; the overview card counts it. Shown again, it is not.
// A model made in the gateway's table has no switch.
test("the owner hides a model from the pickers and shows it again", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/models")

  let claude = await openModels(await card(page, "Claude"))
  const haiku = () => claude.getByLabel("Model claude-subscription/claude-haiku-5-5")
  const show = () => haiku().getByRole("switch", { name: "Show Claude Haiku 5.5 in the pickers" })
  await expect(claude.getByLabel("Model claude-sonnet-5-5").getByRole("switch")).toHaveCount(0)
  await expect(show()).toBeChecked()

  await show().click()
  await expect(page.getByText("Claude Haiku 5.5 is hidden from the pickers")).toBeVisible()
  expect(calls).toContain("PUT /providers/claude-subscription/hidden-models/claude-haiku-5-5")
  await expect(show()).not.toBeChecked()
  await expect(haiku().locator("xpath=..")).toHaveAttribute("data-hidden", "true")

  await page.goto("/settings/models")
  await expect(row(page, "Claude")).toContainText("5 models · 1 hidden")
  claude = await card(page, "Claude")
  await expect(claude).toContainText("5 models · 1 hidden")
  await openModels(claude)
  const rows = claude.getByTestId("provider-models").locator('[data-slot="item"]')
  await expect(rows.last()).toHaveAttribute(
    "aria-label",
    "Model claude-subscription/claude-haiku-5-5",
  )
  await expect(claude.getByText("Hidden from the pickers")).toBeVisible()
  expect(await fits(page)).toBe(true)
  await haiku().scrollIntoViewIfNeeded()
  await shot(page, "models-hidden")

  await show().click()
  await expect(page.getByText("Claude Haiku 5.5 is shown in the pickers")).toBeVisible()
  expect(calls).toContain("DELETE /providers/claude-subscription/hidden-models/claude-haiku-5-5")
  await expect(show()).toBeChecked()
})

// Scenario (issue #1401): a provider with more than eight models has a filter, as t3code's; Escape clears it.
test("a long list of models has a filter", async ({ page }) => {
  const names = Array.from({ length: 10 }, (_, i) => `glm-5.${i}`).concat(["kimi-k3"])
  await fakeServer(page)
  await page.route("**/api/v1/providers", (route) =>
    route.fulfill({
      json: { data: [provider("opencode-go", "opencode_go", names), ...providers] },
    }),
  )
  await page.goto("/settings/models")

  const go = await card(page, "OpenCode Go")
  const filter = go.getByRole("textbox", { name: "Filter opencode-go's models" })
  await expect(filter).toBeVisible()
  await filter.fill("kimi")
  await expect(go.getByTestId("provider-models").locator('[data-slot="item"]')).toHaveCount(1)
  await expect(go.getByLabel("Model kimi-k3")).toBeVisible()
  await shot(page, "models-filter")

  await filter.press("Escape")
  await expect(filter).toHaveValue("")
  await expect(go.getByTestId("provider-models").locator('[data-slot="item"]')).toHaveCount(11)

  // Only a long list has a filter.
  await expect(
    (await openModels(await card(page, "Claude"))).getByRole("textbox", { name: /^Filter/ }),
  ).toHaveCount(0)
})

for (const theme of ["light", "dark"] as const) {
  test(`an API provider shows its credentials and models flat and can be edited in ${theme}`, async ({
    page,
  }) => {
    const calls = await fakeServer(page)
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    await page.goto("/settings/models")

    const api = await card(page, "openrouter")
    const custom = api.getByLabel("Model deepseek", { exact: true })
    await expect(custom.getByRole("button", { name: "Edit deepseek" })).toBeVisible()
    await expect(api).toContainText("https://router.example/api/v1")
    await expect(api).toContainText("vault:openrouter-key")
    expect(await fits(page)).toBe(true)
    await shot(page, `model-list-open-${theme}`)

    // Edit API provider (#1885) via ApplyProvider.
    await api.getByRole("button", { name: "Edit openrouter" }).click()
    const dialog = page.getByRole("dialog", { name: "Edit openrouter" })
    await dialog.getByLabel("Base URL").fill("https://router.example/api/v2")
    await dialog.getByLabel("Vault key reference").fill("vault:openrouter-v2")
    await dialog.getByRole("button", { name: "Save" }).click()
    await expect(page.getByText("openrouter was saved")).toBeVisible()
    await expect(api).toContainText("https://router.example/api/v2")
    await expect(api).toContainText("vault:openrouter-v2")
    expect(calls.some((c) => c.startsWith("PUT /providers/openrouter "))).toBe(true)
  })
}

// Scenario (issue #1216): OpenRouter, seeded as a built-in provider, is a row of its own whose account is an API key
// pasted as an OpenCode Go key is, in the same place. Its chat models are not switched on, so it lists none; the
// dialog says the key is asked for decision models. The key added is an account of runtime openrouter, under the row.
for (const theme of ["light", "dark"] as const) {
  test(`the owner adds an OpenRouter key on the page in ${theme}`, async ({ page }) => {
    const calls = await fakeServer(page, [])
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    await page.route("**/api/v1/providers", (route) =>
      route.fulfill({
        json: {
          data: [
            ...providers.filter((p) => p.name !== "openrouter"),
            provider("openrouter", "openrouter", []),
          ],
        },
      }),
    )
    // The fixtures' gateway models target an API provider named openrouter; the built-in one serves none.
    await page.route("**/api/v1/gateway/models", (route) => route.fulfill({ json: { data: [] } }))
    await page.goto("/settings/models")

    const router = await card(page, "OpenRouter")
    await expect(router.getByText("OpenRouter key")).toBeVisible()
    expect(await fits(page)).toBe(true)
    await shot(page, `models-openrouter-${theme}`)

    await router.getByRole("button", { name: "Add account" }).click()
    const dialog = page.getByRole("dialog", { name: "Add a OpenRouter account" })
    await expect(dialog).toContainText("OpenRouter's decision models")
    await expect(dialog.getByRole("tab", { name: "Sign in" })).toHaveCount(0)
    await dialog.getByLabel("Name").fill("main")
    await dialog.getByLabel("Key").fill("sk-or-v1-made-up")
    await shot(page, `models-openrouter-key-${theme}`)

    await dialog.getByRole("button", { name: "Add account" }).click()
    await expect(dialog).toHaveCount(0)
    await expect(router.getByLabel("OpenRouter account main")).toBeVisible()
    expect(calls).toContain("POST /accounts")
    expect(calls).not.toContain("POST /account-sign-ins")
  })
}

// Scenario (issue #1736): Qoder is a provider whose account is a Personal Access Token. Its card lists the account's
// own models and the account's credits, used and when they end; adding one asks for a Personal Access Token (pt-…),
// says the models are picked by hand, and sends it as an account of runtime qoder.
for (const theme of ["light", "dark"] as const) {
  test(`Qoder takes a Personal Access Token and shows its credits in ${theme}`, async ({
    page,
  }) => {
    const qoderAccount: Account = {
      id: "acc_qoder",
      runtime: "qoder",
      label: "pro",
      status: "active",
      position: 1,
      created_at: added,
      sign_in: "active",
    }
    const calls = await fakeServer(page, [qoderAccount])
    await page.addInitScript((theme) => localStorage.setItem("theme", theme), theme)
    const qoderModels = ["cmodel", "dfmodel", "qmodel_latest", "smodel"]
    await page.route("**/api/v1/providers", (route) =>
      route.fulfill({ json: { data: [provider("qoder", "qoder", qoderModels), ...providers] } }),
    )
    await page.goto("/settings/models")

    const qoder = await card(page, "Qoder")
    const account = qoder.getByLabel("Qoder account pro")
    await expect(account.getByTestId("limits")).toContainText("Credits")
    await expect(account.getByRole("meter", { name: "Credits used by pro" })).toHaveAttribute(
      "aria-valuenow",
      "25",
    )
    expect(await fits(page)).toBe(true)
    await qoder.scrollIntoViewIfNeeded()
    await shot(page, `models-qoder-${theme}`)

    await openModels(qoder)
    for (const name of qoderModels) await expect(qoder.getByLabel(`Model ${name}`)).toBeVisible()
    await qoder.getByLabel("Model smodel").scrollIntoViewIfNeeded()
    await shot(page, `models-qoder-models-${theme}`)

    await qoder.getByRole("button", { name: "Add account" }).click()
    const dialog = page.getByRole("dialog", { name: "Add a Qoder account" })
    await expect(dialog).toContainText("Personal Access Token from Qoder's settings")
    await expect(dialog).toContainText("picked by hand")
    await expect(dialog.getByRole("tab")).toHaveCount(0)
    await dialog.getByLabel("Name").fill("second")
    const pat = dialog.getByLabel("Personal Access Token")
    await expect(pat).toHaveAttribute("placeholder", "pt-…")
    await pat.fill("pt-made-up-token")
    await shot(page, `models-qoder-add-${theme}`)

    const sent = page.waitForRequest(
      (request) => request.method() === "POST" && request.url().endsWith("/api/v1/accounts"),
    )
    await dialog.getByRole("button", { name: "Add account" }).click()
    expect((await sent).postDataJSON()).toMatchObject({ runtime: "qoder", label: "second" })
    await expect(dialog).toHaveCount(0)
    await expect(qoder.getByLabel("Qoder account second")).toBeVisible()
    expect(calls).toContain("POST /accounts")
  })
}

// Scenario (issue #1750): OpenRouter and Qoder head their rows with their own marks (OpenRouter's lists no models, as
// the server allows it none), and each of Qoder's models has its maker's mark: a Qoder key its maker's (qmodel Qwen, kmodel Kimi, dfmodel DeepSeek, gmodel GLM, mmodel MiniMax) or
// Qoder's own (Sonus, Cantus, the tiers), and the full name Qoder's list gives it, its key below.
for (const theme of ["light", "dark"] as const) {
  test(`OpenRouter and Qoder show their marks and Qoder its models' full names in ${theme}`, async ({
    page,
  }) => {
    const accounts: Account[] = [
      {
        id: "acc_qoder",
        runtime: "qoder",
        label: "pro",
        status: "active",
        position: 1,
        created_at: added,
      },
      {
        id: "acc_router",
        runtime: "openrouter",
        label: "main",
        status: "active",
        position: 1,
        created_at: added,
      },
    ]
    await fakeServer(page, accounts)
    await page.addInitScript((theme) => localStorage.setItem("theme", theme), theme)
    const full: Record<string, string> = {
      cmodel: "Cantus",
      smodel: "Sonus",
      qmodel_38max: "Qwen3.8-Max",
      kmodel: "Kimi-K2.7",
      dfmodel: "DeepSeek-V4-Flash",
      gmodel: "GLM-5.1",
      mmodel: "MiniMax-M3",
    }
    // Nine, so that the list has its filter (FILTER_THRESHOLD).
    const qoderModels = [...Object.keys(full), "auto", "efficient"]
    const served = (provider: string, upstream: string, display_name?: string) => ({
      name: `${provider}/${upstream}`,
      display_name,
      targets: [{ provider, upstream_model: upstream }],
      hidden: false,
      updated_at: iso(now),
      attributes: {
        context_window: { value: 200000, source: "models_dev" },
        max_output: { source: "unknown" },
        input: { source: "unknown" },
        reasoning: { source: "unknown" },
        efforts: { source: "unknown" },
      },
    })
    await page.route("**/api/v1/providers", (route) =>
      route.fulfill({
        json: {
          data: [
            provider("qoder", "qoder", qoderModels),
            // OpenRouter's provider lists no models: the server refuses any (profilestore/providers.go, issue #1216).
            provider("openrouter", "openrouter", []),
            ...providers.filter((p) => p.name !== "openrouter"),
          ],
        },
      }),
    )
    await page.route("**/api/v1/gateway/models", (route) =>
      route.fulfill({
        json: {
          data: [...qoderModels.map((m) => served("qoder", m, full[m]))],
        },
      }),
    )
    await page.goto("/settings/models")

    const qoder = await card(page, "Qoder")
    await openModels(qoder)
    await expect(qoder.getByLabel("Model qoder/cmodel")).toBeVisible()
    await expect(qoder.locator("svg:not(.lucide)").first()).toBeVisible()
    await qoder.scrollIntoViewIfNeeded()
    await shot(page, `models-1750-qoder-${theme}`)

    for (const [key, name] of Object.entries(full)) {
      const model = qoder.getByLabel(`Model qoder/${key}`)
      await expect(model.locator('[data-slot="item-title"]')).toHaveText(name)
      await expect(model).toContainText(`qoder/${key}`)
      await expect(model.locator("svg:not(.lucide)").first()).toBeVisible()
    }
    await expect(qoder.getByLabel("Model qoder/auto").locator("svg:not(.lucide)")).toBeVisible()

    // The filter finds a model by the name it shows, as well as by its key (review of PR #1754).
    const filter = qoder.getByLabel("Filter qoder's models")
    await filter.fill("Cantus")
    await expect(qoder.getByLabel(/^Model qoder\//)).toHaveCount(1)
    await expect(qoder.getByLabel("Model qoder/cmodel")).toBeVisible()
    await filter.scrollIntoViewIfNeeded()
    await shot(page, `models-1750-qoder-filtered-${theme}`)
    await filter.fill("cmodel")
    await expect(qoder.getByLabel("Model qoder/cmodel")).toBeVisible()
    await filter.fill("")

    const router = await card(page, "OpenRouter")
    await expect(router.getByLabel("OpenRouter account main")).toBeVisible()
    await expect(router.locator("svg:not(.lucide)").first()).toBeVisible()
    await router.scrollIntoViewIfNeeded()
    await shot(page, `models-1750-openrouter-${theme}`)
    expect(await fits(page)).toBe(true)
  })
}

// Scenario (issue #1750): OpenCode Free has no account and no key, yet the gateway serves its models: the page lists it
// as a free provider of its own, with OpenCode's mark, the plain facts and its models, each with its maker's mark,
// as 9router lists its keyless free providers (open-sse/providers/registry/opencode.js noAuth).
for (const theme of ["light", "dark"] as const) {
  test(`OpenCode Free is listed as a free provider with its models in ${theme}`, async ({
    page,
  }) => {
    await fakeServer(page)
    await page.addInitScript((theme) => localStorage.setItem("theme", theme), theme)
    // OpenCode's own free models as its list names them (models.dev opencode); Flint is Recursive's, which has no
    // mark, so it keeps the plain one.
    const free = [
      "big-pickle",
      "nemotron-3-super-free",
      "hy4-flash-free",
      "iceman-free",
      "seaglass-alpha-free",
      "flint-40b-free",
    ]
    await page.route("**/api/v1/providers", (route) =>
      route.fulfill({
        json: { data: [...providers, provider("opencode-free", "opencode_free", free)] },
      }),
    )
    await page.route("**/api/v1/gateway/models", (route) =>
      route.fulfill({
        json: {
          data: free.map((m) => ({
            name: `opencode-free/${m}`,
            targets: [{ provider: "opencode-free", upstream_model: m }],
            hidden: false,
            updated_at: iso(now),
            attributes: {
              context_window: { value: 200000, source: "models_dev" },
              max_output: { source: "unknown" },
              input: { source: "unknown" },
              reasoning: { source: "unknown" },
              efforts: { source: "unknown" },
            },
          })),
        },
      }),
    )
    await page.goto("/settings/models")

    // The picture is of the page's end, where the free providers are, taken first so that a build without them
    // gives its own.
    const rows = page.getByTestId("provider-card")
    await expect(rows.first()).toBeVisible()
    await rows.last().scrollIntoViewIfNeeded()
    await shot(page, `models-1750-opencode-free-closed-${theme}`)

    await expect(page.getByRole("heading", { name: "Free providers" })).toBeVisible()
    await expect(row(page, "OpenCode Free")).toContainText("No account, no key")
    const go = await card(page, "OpenCode Free")
    await openModels(go)
    await expect(go.getByLabel("Model opencode-free/big-pickle")).toBeVisible()
    await go.scrollIntoViewIfNeeded()
    await shot(page, `models-1750-opencode-free-${theme}`)

    await expect(go.getByText("Free", { exact: true })).toBeVisible()
    await expect(go.locator("svg:not(.lucide)").first()).toBeVisible()
    for (const name of free.filter((n) => n !== "flint-40b-free")) {
      await expect(
        go.getByLabel(`Model opencode-free/${name}`).locator("svg:not(.lucide)"),
      ).toBeVisible()
    }
    await expect(
      go.getByLabel("Model opencode-free/flint-40b-free").locator("svg.lucide-box"),
    ).toBeVisible()
    expect(await fits(page)).toBe(true)
  })
}

// Regression (issue #2143): the Add compatible provider dialog stays inside the viewport on mobile and short desktop
// screens, keeps its header and footer visible, and scrolls its DialogPanel all the way to the bottom fields.
for (const viewport of [
  { label: "mobile", width: 390, height: 844 },
  { label: "short desktop", width: 1024, height: 600 },
]) {
  test(`Add compatible provider dialog scrolls on ${viewport.label} viewport (#2143)`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: viewport.width, height: viewport.height })
    await fakeServer(page)
    await page.goto("/settings/models")

    await page.getByRole("button", { name: "Add provider" }).click()
    const dialog = page.getByRole("dialog", { name: "Add compatible provider" })
    await expect(dialog).toBeVisible()

    const dialogBox = await dialog.boundingBox()
    expect(dialogBox).not.toBeNull()
    expect(dialogBox!.y).toBeGreaterThanOrEqual(0)
    expect(dialogBox!.y + dialogBox!.height).toBeLessThanOrEqual(viewport.height + 1)
    expect(dialogBox!.x).toBeGreaterThanOrEqual(0)
    expect(dialogBox!.x + dialogBox!.width).toBeLessThanOrEqual(viewport.width + 1)

    const cancelButton = dialog.getByRole("button", { name: "Cancel" })
    const submitButton = dialog.getByRole("button", { name: "Add provider" })
    await expect(cancelButton).toBeVisible()
    await expect(submitButton).toBeVisible()
    const submitBox = await submitButton.boundingBox()
    expect(submitBox).not.toBeNull()
    expect(submitBox!.y + submitBox!.height).toBeLessThanOrEqual(viewport.height + 1)

    const scrollViewport = dialog.locator('[data-slot="scroll-area-viewport"]')
    await expect(scrollViewport).toBeVisible()
    const metricsBefore = await scrollViewport.evaluate((el) => ({
      scrollHeight: el.scrollHeight,
      clientHeight: el.clientHeight,
      scrollTop: el.scrollTop,
    }))
    expect(metricsBefore.scrollHeight).toBeGreaterThan(metricsBefore.clientHeight)

    const scrolledTop = await scrollViewport.evaluate((el) => {
      el.scrollTop = el.scrollHeight
      return el.scrollTop
    })
    expect(scrolledTop).toBeGreaterThan(0)

    const modelsInput = dialog.getByLabel("Models")
    await expect(modelsInput).toBeVisible()
    await modelsInput.fill("deepseek-v4")
    await expect(modelsInput).toHaveValue("deepseek-v4")
    await expect(dialog.getByRole("button", { name: "Add header" })).toBeVisible()
  })
}
