import { expect, test, type Page } from "@playwright/test"

import type {
  ActionPolicy,
  ConnectionUse,
  IntegrationConnection,
  McpServerStatus,
  NewAccountConnectionWritable,
} from "../src/api/generated/types.gen.js"
import { choose } from "./choose.js"
import { shot } from "./shot.js"

function server(label: string, state: McpServerStatus["state"]): IntegrationConnection {
  return {
    integration: "mcp",
    label,
    account: "",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    address: "https://tools.example/mcp",
    services: [],
    chats: false,
    cannot: [],
    sign_in_required: state === "needs_sign_in",
    mcp: {
      state,
      auth: state === "needs_sign_in" ? "oauth" : "none",
      tools: state === "connected" ? ["search_docs", "publish_docs"] : [],
      headers: [],
      connect_timeout_seconds: 10,
      call_timeout_seconds: 60,
      workers: false,
      ...(state === "error" ? { reason: "The server returned HTTP 503." } : {}),
    },
  }
}

async function ownerApi(
  page: Page,
  seed: IntegrationConnection[] = [],
  capabilityActions: Record<string, string> = {},
) {
  const servers = new Map(seed.map((entry) => [entry.label, entry]))
  const policies = new Map<string, ActionPolicy>()
  const saves: NewAccountConnectionWritable[] = []
  const patches: ConnectionUse[] = []
  const signIns: unknown[] = []
  let finished = false
  let finishSignIn = () => {}
  const consentGranted = new Promise<void>((resolve) => {
    finishSignIn = resolve
  })
  let hostAdded = false
  let integrationReads = 0

  await page.route("**/api/v1/**", async (route) => {
    const req = route.request()
    const path = decodeURIComponent(new URL(req.url()).pathname.replace("/api/v1", ""))
    const method = req.method()
    const reply = (value: unknown, status = 200) => route.fulfill({ status, json: value })

    switch (`${method} ${path}`) {
      case "GET /me":
        return reply({ id: "fixture", name: "Owner", kind: "owner" })
      case "GET /tasks":
        return reply({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /integrations":
        integrationReads++
        return reply({
          data: [
            {
              id: "google",
              name: "Google",
              kind: "oauth",
              client_id: "synthetic-client",
              services: ["drive"],
              connections: [
                {
                  integration: "google",
                  label: "workspace",
                  account: "",
                  created_at: "2026-01-01T00:00:00Z",
                  updated_at: "2026-01-01T00:00:00Z",
                  services: ["drive"],
                  chats: false,
                  sign_in_required: false,
                  cannot: [],
                },
              ],
            },
            {
              id: "mcp",
              name: "MCP",
              kind: "mcp",
              services: [],
              connections: [...servers.values()],
            },
          ],
        })
      case "GET /hosts":
        return reply({
          data: [
            {
              host: "github.com",
              kind: "github",
              known: true,
              has_token: true,
              connections: ["default"],
            },
            ...(hostAdded
              ? [
                  {
                    host: "git.example",
                    kind: "github",
                    known: false,
                    has_token: false,
                    connections: [],
                  },
                ]
              : []),
          ],
        })
      case "PUT /hosts/git.example":
        hostAdded = true
        return reply({
          host: "git.example",
          kind: "github",
          known: false,
          has_token: false,
          connections: [],
        })
      case "POST /integrations/mcp/sign-ins":
        signIns.push(req.postDataJSON())
        return reply({
          id: "test-attempt",
          url: "https://consent.example/authorize",
          expires_in_seconds: 600,
        })
      case "POST /integrations/mcp/sign-ins/test-attempt": {
        await consentGranted
        finished = true
        const signedIn = server("research", "connected")
        signedIn.mcp!.auth = "oauth"
        servers.set("research", signedIn)
        return reply(signedIn)
      }
    }

    const [, , , , label, action, name] = path.split("/")
    if (!label || !path.startsWith("/integrations/mcp/connections/")) return reply({ data: [] })

    const saved = servers.get(label)
    if (method === "PUT" && !action) {
      const body = req.postDataJSON() as NewAccountConnectionWritable
      saves.push(body)
      const next = server(label, body.auth === "oauth" ? "needs_sign_in" : "connected")
      next.address = body.address
      next.chats = body.chats ?? saved?.chats ?? false
      next.mcp = {
        ...next.mcp!,
        auth: body.auth ?? saved?.mcp?.auth ?? "none",
        headers: body.headers ? Object.keys(body.headers) : (saved?.mcp?.headers ?? []),
        tools_include: body.tools_include ?? saved?.mcp?.tools_include,
        tools_exclude: body.tools_exclude ?? saved?.mcp?.tools_exclude,
      }
      const events = body.events ?? saved?.mcp?.events?.on
      if (events !== undefined) {
        next.mcp.events = {
          on: events,
          state: events ? "pending" : "off",
          events: [],
          bots: [],
          delivered: 0,
          skipped: 0,
        }
      }
      servers.set(label, next)
      return reply(next)
    }
    if (method === "PATCH" && !action && saved) {
      const body = req.postDataJSON() as ConnectionUse
      patches.push(body)
      if (body.chats !== undefined) saved.chats = body.chats
      if (body.workers !== undefined) saved.mcp!.workers = body.workers
      return reply(saved)
    }
    if (method === "POST" && action === "check") {
      const next = server(label, "connected")
      servers.set(label, next)
      return reply(next)
    }
    if (method === "DELETE" && !action) {
      servers.delete(label)
      return route.fulfill({ status: 204 })
    }
    if (method === "PUT" && action === "actions" && name) {
      policies.set(name, (req.postDataJSON() as { policy: ActionPolicy }).policy)
    }
    const tools = (saved?.mcp?.tools ?? []).filter(
      (tool) =>
        (!saved?.mcp?.tools_include?.length || saved.mcp.tools_include.includes(tool)) &&
        !saved?.mcp?.tools_exclude?.includes(tool),
    )
    const actions = [...tools, ...Object.keys(capabilityActions)].map((id) => ({
      id,
      service: capabilityActions[id] ? "Resources and prompts" : "Tools",
      name: capabilityActions[id] ?? id,
      kind: "needs_care",
      policy: policies.get(id) ?? "ask",
      default: "ask",
      access: "unknown",
    }))

    return reply(name ? actions.find((entry) => entry.id === name) : { data: actions })
  })

  return {
    saves,
    patches,
    signIns,
    finishSignIn,
    completed: () => finished,
    finishDiscovery: (label: string) => servers.set(label, server(label, "connected")),
    reads: () => integrationReads,
    // finishEvents is the control plane's pass that subscribes a server whose events were turned on.
    finishEvents: (label: string) => {
      const saved = servers.get(label)!
      saved.mcp!.events = {
        on: true,
        state: "subscribed",
        events: ["page.changed"],
        bots: ["Docs"],
        delivered: 0,
        skipped: 0,
      }
    },
  }
}

const catalog = (page: Page) => page.getByRole("dialog", { name: "Add integration" })
const card = (page: Page, name: string) =>
  page.getByTestId("integration-card").filter({ has: page.getByText(name, { exact: true }) })

async function waitForNotice(page: Page, title: string) {
  const notice = page.getByText(title, { exact: true })
  await expect(notice).toBeVisible()
  await page.mouse.move(0, 0)
  await expect(notice).toBeHidden({ timeout: 10_000 })
}

async function openCatalog(page: Page) {
  await page.getByRole("button", { name: "Add integration" }).click()
  await expect(catalog(page).getByRole("searchbox")).toBeFocused()
}

test("searches the grouped catalog and reaches the existing service and Git host forms", async ({
  page,
}) => {
  await ownerApi(page)
  await page.goto("/settings/integrations")
  await expect(card(page, "Google")).toBeVisible()
  await shot(page, "page")
  await page.getByText("No MCP servers added.").scrollIntoViewIfNeeded()
  await shot(page, "mcp-empty")
  await openCatalog(page)
  const dialog = catalog(page)
  for (const group of ["Services", "MCP servers", "Git hosts"]) {
    await expect(dialog.getByRole("heading", { name: group })).toBeVisible()
  }
  await expect(dialog.getByRole("button", { name: /Google/ })).toContainText("1 account")
  await shot(page, "catalog")
  const search = dialog.getByRole("searchbox")
  await search.fill("no-such-integration")
  await expect(dialog.getByText("No integrations found")).toBeVisible()
  await shot(page, "catalog-empty")
  await search.fill("  GooGLE ")
  await expect(dialog.getByRole("button", { name: /MCP server/ })).toHaveCount(0)
  await shot(page, "catalog-search")
  await dialog.getByRole("button", { name: /Google/ }).click()
  const google = page
    .getByRole("dialog")
    .filter({ has: page.getByRole("heading", { name: /Google/ }) })
  await expect(google.getByText("Drive", { exact: true })).toBeVisible()
  await shot(page, "catalog-service")
  await google.getByRole("button", { name: "Cancel" }).click()
  await search.fill("enterprise")
  await dialog.getByRole("button", { name: /GitHub/ }).click()
  const host = page.getByRole("dialog", { name: "Add a GitHub Enterprise server" })
  await expect(host.getByLabel("Access token")).toHaveAttribute("type", "password")
  await shot(page, "catalog-git-host")
  await host.getByLabel("Address").fill("git.example")
  await host.getByRole("button", { name: "Add", exact: true }).click()
  await expect(dialog.getByRole("button", { name: /GitHub/ })).toContainText("2 hosts")
})

test("creates and edits an MCP server, keeps headers write-only, and applies existing tool policies", async ({
  page,
}) => {
  const api = await ownerApi(page)
  await page.goto("/settings/integrations")
  await openCatalog(page)
  await catalog(page)
    .getByRole("button", { name: /^MCP server/ })
    .click()
  const add = page.getByRole("dialog", { name: "Add MCP server" })
  await expect(add.getByLabel("Name", { exact: true })).toBeVisible()
  await shot(page, "mcp-create")
  await add.getByLabel("Name", { exact: true }).fill("docs")
  await add.getByLabel("URL", { exact: true }).fill("https://tools.example/mcp")
  await choose(page, add.getByRole("combobox", { name: "Authentication" }), "HTTP headers")
  await expect(add.getByLabel("Header value")).toHaveAttribute("type", "password")
  await add.getByLabel("Header name").fill("X-Api-Key")
  await add.getByLabel("Header value").fill("synthetic-write-only")
  await shot(page, "mcp-headers")
  await add.getByRole("button", { name: "Add server" }).click()
  await expect(add).toBeHidden()
  await catalog(page).getByRole("button", { name: "Close", exact: true }).click()

  await waitForNotice(page, "docs was added")
  const docs = card(page, "docs")
  await expect(docs.getByText("Connected", { exact: true })).toBeVisible()
  await docs.getByText("2 tools", { exact: true }).click()
  await expect(docs.getByText("publish_docs", { exact: true })).toBeVisible()
  expect(api.saves[0]?.headers).toEqual({ "X-Api-Key": "synthetic-write-only" })
  await docs.scrollIntoViewIfNeeded()
  await shot(page, "mcp-connected")
  await docs.getByRole("button", { name: "Edit" }).click()
  const edit = page.getByRole("dialog", { name: "Edit docs" })
  await expect(edit.getByLabel("Header value")).toHaveValue("")
  await expect(edit.getByLabel("Header name")).toHaveValue("")
  const url = edit.getByLabel("URL", { exact: true })
  await url.fill("https://other.example/mcp")
  await edit.getByRole("button", { name: "Save changes" }).click()
  await expect(edit.getByRole("alert")).toContainText("Enter the headers for this endpoint.")
  expect(api.saves).toHaveLength(1)
  await shot(page, "mcp-edit-headers-needed")
  await url.fill("https://tools.example/mcp")
  await edit.getByLabel("Include tools").fill("search_docs, publish_docs")
  await edit.getByLabel("Exclude tools").fill("publish_docs")
  await shot(page, "mcp-edit")
  await edit.getByRole("button", { name: "Save changes" }).click()
  await expect(edit).toBeHidden()
  await waitForNotice(page, "docs was updated")
  expect(api.saves[1]).toMatchObject({
    tools_include: ["search_docs", "publish_docs"],
    tools_exclude: ["publish_docs"],
  })
  expect(api.saves[1]).not.toHaveProperty("headers")
  await expect(docs).not.toContainText(/X-Api-Key|synthetic-write-only/)
  await expect(docs.getByText("search_docs, publish_docs", { exact: true })).toBeVisible()
  await shot(page, "mcp-filtered")
  await docs.getByRole("button", { name: "What agents may do with docs" }).click()
  const policy = page.getByRole("group", { name: "search_docs" })
  await expect(page.getByRole("group", { name: "publish_docs" })).toHaveCount(0)
  await expect(policy.getByRole("button", { name: "Ask" })).toHaveAttribute("aria-pressed", "true")
  await policy.getByRole("button", { name: "On its own" }).click()
  await expect(policy.getByRole("button", { name: "On its own" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  await policy.getByRole("button", { name: "Never" }).click()
  await expect(policy.getByRole("button", { name: "Never" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  await shot(page, "mcp-policies")
  await page.getByRole("dialog").getByRole("button", { name: "Close", exact: true }).click()
  await docs.getByRole("button", { name: "Disconnect" }).click()
  const disconnect = page.getByRole("alertdialog", { name: "Disconnect docs?" })
  await expect(disconnect).toBeVisible()
  await shot(page, "mcp-disconnect")
  await disconnect.getByRole("button", { name: "Disconnect" }).click()
  await expect(docs).toHaveCount(0)
})

test("uses the existing policy controls for remote MCP resources and prompts", async ({ page }) => {
  await ownerApi(page, [server("docs", "connected")], {
    "list_resources#capability": "List MCP resources",
    "read_resource#capability": "Read an MCP resource",
    "list_prompts#capability": "List MCP prompts",
    "get_prompt#capability": "Get an MCP prompt",
  })
  await page.goto("/settings/integrations")
  const docs = card(page, "docs")
  const actions = docs.getByRole("button", { name: "What agents may do with docs" })
  await expect(actions).toContainText("ask before 6")
  await docs.scrollIntoViewIfNeeded()
  await shot(page, "mcp-capabilities-card")
  await actions.click()
  const resource = page.getByRole("group", { name: "Read an MCP resource" })
  const prompt = page.getByRole("group", { name: "Get an MCP prompt" })
  await expect(resource.getByRole("button", { name: "Ask" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  await expect(prompt.getByRole("button", { name: "Ask" })).toHaveAttribute("aria-pressed", "true")
  await expect(page.getByRole("group", { name: "List MCP resources" })).toBeAttached()
  await expect(page.getByRole("group", { name: "List MCP prompts" })).toBeAttached()
  await page.getByText("Resources and prompts", { exact: true }).scrollIntoViewIfNeeded()
  await shot(page, "mcp-capabilities-ask")

  const updated = page.waitForRequest(
    (req) =>
      req.method() === "PUT" &&
      new URL(req.url()).pathname.endsWith("/actions/read_resource%23capability"),
  )
  await resource.getByRole("button", { name: "Never" }).click()
  expect((await updated).postDataJSON()).toEqual({ policy: "never" })
  await expect(resource.getByRole("button", { name: "Never" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  await shot(page, "mcp-capabilities-never")
})

test("shows a server's events and turns them on from its dialog", async ({ page }) => {
  const docs = server("docs", "connected")
  docs.chats = true
  docs.mcp!.events = {
    on: true,
    state: "subscribed",
    events: ["comment.added", "page.changed"],
    bots: ["Docs", "Ops"],
    delivered: 3,
    skipped: 2,
    refresh_before: "2026-01-01T01:00:00Z",
    last_event_at: "2026-01-01T00:30:00Z",
  }
  const quiet = server("quiet", "connected")
  quiet.mcp!.events = { on: false, state: "off", events: [], bots: [], delivered: 0, skipped: 0 }
  const api = await ownerApi(page, [docs, quiet])
  await page.goto("/settings/integrations")

  const subscribed = card(page, "docs")
  await expect(
    subscribed.getByText(
      "Subscribed · comment.added, page.changed · for Docs, Ops · 3 woke a Bot · 2 skipped by the rate limit",
    ),
  ).toBeVisible()
  await subscribed.scrollIntoViewIfNeeded()
  await shot(page, "mcp-events-subscribed")

  const off = card(page, "quiet")
  await expect(off.getByText("Off", { exact: true })).toBeVisible()
  await off.scrollIntoViewIfNeeded()
  await shot(page, "mcp-events-off")
  await off.getByRole("button", { name: "Edit" }).click()
  const edit = page.getByRole("dialog", { name: "Edit quiet" })
  const wake = edit.getByRole("switch", { name: "Wake Bots on events" })
  await expect(wake).not.toBeChecked()
  await wake.click()
  await expect(wake).toBeChecked()
  await wake.scrollIntoViewIfNeeded()
  await shot(page, "mcp-events-switch")
  await edit.getByRole("button", { name: "Save changes" }).click()
  await expect(edit).toBeHidden()
  await waitForNotice(page, "quiet was updated")
  expect(api.saves.at(-1)).toMatchObject({ events: true })
  await expect(off.getByText("On, subscribing", { exact: true })).toBeVisible()
  await off.scrollIntoViewIfNeeded()
  await shot(page, "mcp-events-pending")

  // The page reads the list again while a subscription is pending, so the pass's outcome shows without a reload.
  const before = api.reads()
  api.finishEvents("quiet")
  await expect(off.getByText("Subscribed · page.changed · for Docs", { exact: true })).toBeVisible()
  expect(api.reads()).toBeGreaterThan(before)

  await subscribed.getByRole("button", { name: "Edit" }).click()
  const editDocs = page.getByRole("dialog", { name: "Edit docs" })
  const wakeDocs = editDocs.getByRole("switch", { name: "Wake Bots on events" })
  await expect(wakeDocs).toBeChecked()
  await wakeDocs.click()
  await expect(wakeDocs).not.toBeChecked()
  await wakeDocs.scrollIntoViewIfNeeded()
  await shot(page, "mcp-events-switch-off")
  await editDocs.getByRole("button", { name: "Save changes" }).click()
  await expect(editDocs).toBeHidden()
  await waitForNotice(page, "docs was updated")
  expect(api.saves.at(-1)).toMatchObject({ events: false })
  await expect(subscribed.getByText("Off", { exact: true })).toBeVisible()
})

test("shows why a server's events wake no Bot", async ({ page }) => {
  const states = [
    {
      label: "lonely",
      shot: "mcp-events-no-bot",
      events: {
        state: "no_bot",
        reason: "Fresh has no main chat: an event wakes only a main chat a Bot has, and makes none",
      },
      text: "On, but no Bot can be woken",
    },
    {
      label: "plain",
      shot: "mcp-events-unsupported",
      events: {
        state: "unsupported",
        reason:
          "the server does not advertise MCP events (io.modelcontextprotocol/events) in 2026-07-28",
      },
      text: "The server offers none",
    },
    {
      label: "strict",
      shot: "mcp-events-error",
      events: { state: "error", reason: "the server refused every event type: page.changed" },
      text: "Failed",
    },
  ] as const
  const seeded = states.map((entry) => {
    const next = server(entry.label, "connected")
    next.mcp!.events = { on: true, events: [], bots: [], delivered: 0, skipped: 0, ...entry.events }
    return next
  })
  await ownerApi(page, seeded)
  await page.goto("/settings/integrations")

  for (const entry of states) {
    const entryCard = card(page, entry.label)
    await expect(entryCard.getByText(entry.text)).toBeVisible()
    await expect(entryCard.getByText(`(${entry.events.reason})`)).toBeVisible()
    await entryCard.scrollIntoViewIfNeeded()
    await shot(page, entry.shot)
  }

  await openCatalog(page)
  await catalog(page)
    .getByRole("button", { name: /^MCP server/ })
    .click()
  const add = page.getByRole("dialog", { name: "Add MCP server" })
  const wake = add.getByRole("switch", { name: "Wake Bots on events" })
  await expect(wake).not.toBeChecked()
  await wake.scrollIntoViewIfNeeded()
  await shot(page, "mcp-events-add")
})

test("shows each server's state, checks failures, and uses the existing OAuth callback flow", async ({
  page,
}) => {
  const api = await ownerApi(page, [server("archive", "error"), server("notes", "fetching_tools")])
  await page.goto("/settings/integrations")

  await openCatalog(page)
  await catalog(page)
    .getByRole("button", { name: /^MCP server/ })
    .click()
  const add = page.getByRole("dialog", { name: "Add MCP server" })
  await add.getByLabel("Name", { exact: true }).fill("research")
  await add.getByLabel("URL", { exact: true }).fill("https://tools.example/mcp")
  await choose(page, add.getByRole("combobox", { name: "Authentication" }), "OAuth")
  await shot(page, "mcp-create-oauth")
  await add.getByRole("button", { name: "Add server" }).click()
  await expect(add).toBeHidden()
  await catalog(page).getByRole("button", { name: "Close", exact: true }).click()
  await waitForNotice(page, "research was added")
  expect(api.saves[0]).toMatchObject({ auth: "oauth", address: "https://tools.example/mcp" })

  const research = card(page, "research")
  const archive = card(page, "archive")
  await expect(research.getByText("Needs sign-in", { exact: true })).toBeVisible()
  await expect(archive.getByText("The server returned HTTP 503.")).toBeVisible()
  await expect(card(page, "notes").getByText("Fetching tools", { exact: true })).toBeVisible()
  for (const [name, entry] of [
    ["error", archive],
    ["fetching", card(page, "notes")],
    ["sign-in-needed", research],
  ] as const) {
    await entry.scrollIntoViewIfNeeded()
    await shot(page, `mcp-${name}`)
  }
  api.finishDiscovery("notes")
  await expect(card(page, "notes").getByText("Connected", { exact: true })).toBeVisible()
  await archive.getByRole("button", { name: "Check again" }).click()
  await expect(archive.getByText("Connected", { exact: true })).toBeVisible()

  await research.getByRole("button", { name: "Sign in" }).click()
  const signIn = page.getByRole("dialog", { name: "Sign in to research" })
  await expect(signIn.getByLabel("Client secret")).toHaveAttribute("type", "password")
  await shot(page, "mcp-sign-in")
  await signIn.getByLabel("Client ID").fill("synthetic-client")
  await signIn.getByLabel("Client secret").fill("synthetic-secret")
  await signIn.getByRole("button", { name: "Continue" }).click()
  const consent = signIn.getByRole("link", { name: "Open sign-in page" })
  await expect(consent).toHaveAttribute("href", "https://consent.example/authorize")
  await expect(signIn.getByLabel("Client secret")).toHaveCount(0)
  await shot(page, "mcp-consent")
  expect(api.signIns).toEqual([
    { label: "research", client_id: "synthetic-client", client_secret: "synthetic-secret" },
  ])
  // The approval tab is synthetic. The app completes through the owner API after the link is opened.
  await page
    .context()
    .route("https://consent.example/**", (route) => route.fulfill({ body: "Fixture" }))
  await consent.click()
  await expect(signIn.getByText("Waiting for sign-in…")).toBeVisible()
  await shot(page, "mcp-awaiting-consent")
  api.finishSignIn()
  await expect(research.getByText("Connected", { exact: true })).toBeVisible()
  expect(api.completed()).toBe(true)
  await expect(page.getByText("Signed in to research")).toBeVisible()
  await research.scrollIntoViewIfNeeded()
  await shot(page, "mcp-signed-in")
})

test("gives a server to every worker from its card, beside Use in chats", async ({ page }) => {
  const docs = server("library-docs", "connected")
  docs.chats = true
  docs.address = "https://docs.example/mcp"
  docs.mcp!.tools = ["resolve-library-id", "query-docs"]
  const api = await ownerApi(page, [docs])
  await page.goto("/settings/integrations")

  const docsCard = card(page, "library-docs")
  const workers = docsCard.getByRole("switch", { name: "Give to workers" })
  await expect(docsCard.getByRole("switch", { name: "Use in chats" })).toBeChecked()
  await expect(workers).not.toBeChecked()
  await workers.scrollIntoViewIfNeeded()
  await shot(page, "mcp-workers-off")

  await workers.click()
  await expect(workers).toBeChecked()
  expect(api.patches).toEqual([{ workers: true }])
  await waitForNotice(page, "Every worker gets library-docs")
  await workers.scrollIntoViewIfNeeded()
  await shot(page, "mcp-workers-on")

  await workers.click()
  await expect(workers).not.toBeChecked()
  expect(api.patches).toEqual([{ workers: true }, { workers: false }])
})
