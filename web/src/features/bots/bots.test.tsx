import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { choose, options } from "@/test/choose"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type {
  Bot,
  BotSettings,
  BotVersion,
  GitHost,
  Integration,
  Model,
  Profile,
  Skill,
} from "@/api/generated/types.gen"

import { BotScreen, NewBotScreen } from "./bot-screen"
import { BotsScreen } from "./bots-screen"
import { emptyDraft, memoryEntries, memoryUsed, problem, settingsOf } from "./bots-state"
import { SidebarProvider } from "@/components/ui/sidebar"
import { GitHubIcon, GitLabIcon } from "@/components/icons/brand-icons"
import type { ReactElement } from "react"

// mark is the drawing of the mark in a list item; markOf is a mark's own drawing, to compare it with.
const mark = (item: HTMLElement) => item.querySelector("svg")?.innerHTML
const markOf = (icon: ReactElement) => render(icon).container.querySelector("svg")?.innerHTML

beforeEach(() => {
  window.localStorage.clear()
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const bot = (name: string, m: Partial<Bot> = {}): Bot => ({
  id: name,
  name,
  position: 0,
  main: name === "coordinator",
  instructions: "",
  memory: "",
  memory_limit: 2200,
  fallbacks: [],
  skills: [],
  skills_off: [],
  preset: "full",
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  scopes: {},
  tool_display: "on",
  guaranteed_dispatches: 4,
  created_at: new Date(Date.now() - 48 * 3_600_000).toISOString(),
  updated_at: new Date(Date.now() - 2 * 3_600_000).toISOString(),
  ...m,
})

const models: Model[] = [
  {
    provider: "claude-subscription",
    name: "claude-opus-5-5",
    kind: "claude_subscription",
    hidden: false,
  },
  { provider: "gateway", name: "gpt-luna", kind: "model_gateway", hidden: false },
]

const skill = (name: string, everyone = false): Skill => ({
  name,
  everyone,
  built_in: false,
  latest: {
    revision: 1,
    description: `What ${name} teaches.`,
    digest: "d",
    size: 1,
    files: 1,
    source: "upload",
    created_at: new Date(0).toISOString(),
  },
  created_at: new Date(0).toISOString(),
  updated_at: new Date(0).toISOString(),
})

// The server: the Bots, the models and the skills. A PUT stores what it is given and keeps the memory; a DELETE
// answers as `remove` says, or takes the Bot away. It keeps what was put and what was removed.
function server(
  start: Bot[],
  opts: {
    remove?: (name: string) => Response | undefined
    skills?: Skill[]
    integrations?: Integration[]
    hosts?: GitHost[]
    profiles?: Profile[]
    // hold keeps a PUT unanswered until it resolves.
    hold?: Promise<void>
    // versions are each Bot's saved settings, newest first (issue #1336).
    versions?: Record<string, BotVersion[]>
  } = {},
) {
  let bots = start
  const put: { name: string; settings: BotSettings }[] = []
  const removed: string[] = []
  const renamed: { id: string; name: string }[] = []
  const restored: { id: string; versionId: string }[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    if (request.method === "GET" && path === "/bots") return json({ data: bots })
    if (request.method === "GET" && path === "/models") return json({ data: models })
    if (request.method === "GET" && path === "/skills") return json({ data: opts.skills ?? [] })
    if (request.method === "GET" && path === "/integrations")
      return json({ data: opts.integrations ?? [] })
    if (request.method === "GET" && path === "/profiles") return json({ data: opts.profiles ?? [] })
    if (request.method === "GET" && path === "/hosts") return json({ data: opts.hosts ?? [] })

    const versionsOf = /^\/bots\/([^/]+)\/versions$/.exec(path)
    if (request.method === "GET" && versionsOf) {
      return json({ data: opts.versions?.[versionsOf[1]!] ?? [] })
    }

    const restore = /^\/bots\/([^/]+)\/versions\/([^/]+)\/restore$/.exec(path)
    if (request.method === "POST" && restore) {
      const [, id, versionId] = restore as unknown as [string, string, string]
      const version = opts.versions?.[id]?.find((v) => v.id === versionId)
      const had = bots.find((b) => b.id === id)
      if (!version || !had) return json({ code: "not_found", message: "no such version" }, 404)

      restored.push({ id, versionId })
      const stored: Bot = { ...had, instructions: version.settings.instructions ?? "" }
      bots = bots.map((b) => (b.id === id ? stored : b))

      return json(stored)
    }

    const one = /^\/bots\/([^/]+)$/.exec(path)
    const found = one && bots.find((b) => b.id === one[1])

    // A Bot's repositories (issue #1334): acme/orbit is another Bot's, and its claim is refused.
    const owns = /^\/bots\/([^/]+)\/repos$/.exec(path)
    if (request.method === "PUT" && owns) {
      const { repos } = (await request.clone().json()) as { repos: string[] }
      if (repos.includes("acme/orbit"))
        return json({ code: "conflict", message: "acme/orbit belongs to bot Orbit (orbit)" }, 409)
      const stored: Bot = { ...bots.find((b) => b.id === owns[1])!, repos }
      bots = bots.map((b) => (b.id === stored.id ? stored : b))

      return json(stored)
    }

    if (request.method === "GET" && one) {
      return found ? json(found) : json({ code: "not_found", message: "no such bot" }, 404)
    }

    if (request.method === "PUT" && one) {
      const settings = (await request.clone().json()) as BotSettings
      put.push({ name: one[1]!, settings })
      await opts.hold

      const { provider: _provider, model: _model, effort: _effort, ...kept } = found ?? bot(one[1]!)
      const stored: Bot = { ...kept, ...settings, instructions: settings.instructions ?? "" }
      bots = [...bots.filter((b) => b.id !== one[1]), stored]

      return json(stored)
    }

    if (request.method === "PATCH" && found) {
      const { name } = (await request.clone().json()) as { name: string }
      if (bots.some((b) => b.id !== found.id && b.name === name)) {
        return json({ code: "conflict", message: `a bot is named ${name} already` }, 409)
      }
      renamed.push({ id: found.id, name })
      const stored: Bot = { ...found, name }
      bots = bots.map((b) => (b.id === found.id ? stored : b))

      return json(stored)
    }

    if (request.method === "DELETE" && one) {
      const refused = opts.remove?.(one[1]!)
      if (refused) return refused

      removed.push(one[1]!)
      bots = bots.filter((b) => b.id !== one[1])

      return new Response(null, { status: 204 })
    }

    return json({ code: "not_found", message: "not found" }, 404)
  })

  return { put, removed, renamed, restored }
}

function open(path: string) {
  const root = createRootRoute({ component: Outlet })
  const routes = [
    createRoute({ getParentRoute: () => root, path: "/bots", component: BotsScreen }),
    createRoute({ getParentRoute: () => root, path: "/bots/new", component: NewBotScreen }),
    createRoute({
      getParentRoute: () => root,
      path: "/bots/$id",
      component: function One() {
        const { id } = routes[2]!.useParams() as { id: string }

        return <BotScreen key={id} id={id} />
      },
    }),
    createRoute({ getParentRoute: () => root, path: "/", component: () => <p>Start</p> }),
  ]
  const router = createRouter({
    routeTree: root.addChildren(routes),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )

  return router
}

// The memory is counted as the server counts it: a character a code point, the newlines between entries too.
test("the memory's size is counted in code points", () => {
  expect(memoryUsed("")).toBe(0)
  expect(memoryUsed("ab\ncd")).toBe(5)
  expect(memoryUsed("Tiếng Việt 👍")).toBe(12)
})

test("the memory is read as one entry a line, without the empty ones", () => {
  expect(memoryEntries("")).toEqual([])
  expect(memoryEntries("The owner writes in Vietnamese.\n\nDeploys go out on Fridays.\n")).toEqual([
    "The owner writes in Vietnamese.",
    "Deploys go out on Fridays.",
  ])
})

// A save replaces the model, the effort and the instructions together, so what is empty is left out, not sent empty.
// The skills are always sent: an empty list takes the Bot's skills away (issue #21).
test("a draft is sent as the settings the server replaces", () => {
  expect(
    settingsOf({ ...emptyDraft, name: "helper", instructions: "  Be brief.\n" }, models),
  ).toEqual({
    instructions: "Be brief.",
    skills: [],
    skills_off: [],
    preset: "full",
    tools: [],
    tools_off: [],
  })
  expect(
    settingsOf(
      {
        name: "helper",
        model: "gateway/gpt-luna",
        fallbacks: [],
        effort: "high",
        instructions: "Be brief.",
        skills: ["review-go"],
        skillsOff: ["pdf"],
        preset: "report",
        tools: [],
        toolsOff: ["agent_browser_*"],
      },
      models,
    ),
  ).toEqual({
    provider: "gateway",
    model: "gpt-luna",
    effort: "high",
    instructions: "Be brief.",
    skills: ["review-go"],
    skills_off: ["pdf"],
    preset: "report",
    tools: [],
    tools_off: ["agent_browser_*"],
  })
})

test("a new Bot's name follows the server's rule and is not one taken", () => {
  const named = (name: string) => problem({ ...emptyDraft, name }, ["coordinator"])

  expect(named("  ")).toBe("Give the Bot a name.")
  expect(named("a".repeat(65))).toBe("A name is at most 64 characters.")
  expect(named(" coordinator ")).toBe("A Bot has this name already.")
  expect(named("Trợ lý")).toBeNull()
  expect(named("a".repeat(64))).toBeNull()
})

// Scenario: the owner renames the main Bot to a name with Vietnamese letters; a name another Bot has is refused
// before anything is sent, and the page's heading follows the new name (issue #466).
test("the main Bot is renamed on its page, and a name another Bot has is refused", async () => {
  const { renamed } = server([bot("coordinator"), bot("researcher")])
  open("/bots/coordinator")
  const user = userEvent.setup()

  const form = await screen.findByRole("form", { name: "Name" })
  const field = within(form).getByRole("textbox")
  expect(field).toHaveValue("coordinator")
  expect(form).toHaveTextContent("The main Bot")
  expect(within(form).getByRole("button", { name: "Rename" })).toBeDisabled()

  await user.clear(field)
  await user.type(field, "researcher")
  expect(form).toHaveTextContent("A Bot has this name already.")
  expect(within(form).getByRole("button", { name: "Rename" })).toBeDisabled()

  await user.clear(field)
  await user.type(field, "Trợ lý")
  await user.click(within(form).getByRole("button", { name: "Rename" }))

  expect(await screen.findByRole("heading", { name: "Trợ lý", level: 2 })).toBeInTheDocument()
  expect(renamed).toEqual([{ id: "coordinator", name: "Trợ lý" }])
})

// Scenario: two Bots. Each card says its model, or that pi chooses, and how full its memory is.
test("a card says the Bot's model and how much memory it uses", async () => {
  server([
    bot("coordinator", { memory: "The owner writes in Vietnamese.\nDeploys go out on Fridays." }),
    bot("researcher", {
      provider: "gateway",
      model: "gpt-luna",
      effort: "high",
      instructions: "You are the team's researcher.",
    }),
  ])
  open("/bots")

  const first = await screen.findByRole("article", { name: "coordinator" })
  expect(first).toHaveTextContent("No instructions.")
  expect(first).toHaveTextContent("Model:Default (Claude Opus 5.5)")
  expect(first).toHaveTextContent("Memory:58 of 2,200 characters")

  const second = screen.getByRole("article", { name: "researcher" })
  expect(second).toHaveTextContent("You are the team's researcher.")
  expect(second).toHaveTextContent("Model:gpt-luna(gateway)")
  expect(second).toHaveTextContent("Effort:High")
  expect(second).toHaveTextContent("Memory:0 of 2,200 characters")
})

// Scenario: the owner asked to see on each card what a Bot works with (2026-11-13). The coordinator has no list,
// so it works with everything switched on; superset-report is limited to two Connections, named with their
// Integration's name; a Bot limited to none says so.
test("a card says which Connections the Bot works with", async () => {
  const service = (id: string, name: string): Integration => ({
    id,
    name,
    kind: "app",
    services: [],
    connections: [],
  })
  server(
    [
      bot("coordinator"),
      bot("superset-report", {
        connections: { limited: true, names: ["superset:prod", "lark:report"] },
      }),
      bot("quiet", { connections: { limited: true, names: [] } }),
    ],
    { integrations: [service("superset", "Superset"), service("lark", "Lark")] },
  )
  open("/bots")

  expect(await screen.findByRole("article", { name: "coordinator" })).toHaveTextContent(
    "Works with:Everything you switched on",
  )
  const report = screen.getByRole("article", { name: "superset-report" })
  expect(
    within(report)
      .getAllByRole("listitem")
      .map((item) => item.textContent),
  ).toEqual(["Superset · prod", "Lark · report"])
  expect(screen.getByRole("article", { name: "quiet" })).toHaveTextContent("Works with:No account")
})

// Scenario: a Bot may use a git host's Connection; its card shows the host's mark, GitHub's or GitLab's by the host's
// kind, as the Integrations page does, not a plain plug (issue #824).
test("a git host Connection a Bot works with shows its host's mark", async () => {
  const host = (name: string, kind: GitHost["kind"]): GitHost => ({
    host: name,
    kind,
    has_token: true,
    connections: ["default"],
    known: name === "github.com",
  })
  server(
    [
      bot("coder", {
        connections: { limited: true, names: ["github.com:default", "git.example.com:ci"] },
      }),
    ],
    { hosts: [host("github.com", "github"), host("git.example.com", "gitlab")] },
  )
  open("/bots")

  const card = await screen.findByRole("article", { name: "coder" })
  const items = within(card).getAllByRole("listitem")
  expect(items.map((item) => item.textContent)).toEqual([
    "github.com · default",
    "git.example.com · ci",
  ])
  const github = markOf(<GitHubIcon />)
  const gitlab = markOf(<GitLabIcon />)
  await waitFor(() => expect(mark(items[0]!)).toBe(github))
  expect(mark(items[1]!)).toBe(gitlab)
})

// Scenario: the owner prefers the table; the choice is kept in this browser, and the table says the same things.
test("the table shows the same Bots and the layout is remembered", async () => {
  server([bot("coordinator", { memory: "One entry." })])
  open("/bots")
  const user = userEvent.setup()

  await screen.findByRole("article", { name: "coordinator" })
  await user.click(screen.getByRole("button", { name: "table" }))

  expect(screen.getByRole("row", { name: /coordinator/ })).toHaveTextContent(
    "10 of 2,200 characters",
  )
  expect(window.localStorage.getItem("hypomnema.bots.layout")).toBe("table")
})

test("the list says so when it cannot be read", async () => {
  vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
    json({ code: "internal", message: "boom" }, 500),
  )
  open("/bots")

  expect(await screen.findByText("Couldn't load this list.")).toBeInTheDocument()
  expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument()
})

// Scenario: the owner opens a Bot, reads what it keeps, and rewrites its instructions. The save sends the model with
// the instructions, since the server replaces them together; the memory is not sent and stays.
test("a Bot's instructions are saved with its model, and its memory is read only", async () => {
  const { put } = server([
    bot("researcher", {
      provider: "gateway",
      model: "gpt-luna",
      effort: "high",
      instructions: "You are the team's researcher.",
      memory: "The owner writes in Vietnamese.\nDeploys go out on Fridays.",
    }),
  ])
  open("/bots/researcher")
  const user = userEvent.setup()

  expect(await screen.findByRole("heading", { name: "researcher", level: 2 })).toBeInTheDocument()
  await vi.waitFor(() =>
    expect(screen.getByLabelText("Model")).toHaveTextContent("gpt-lunagateway"),
  )
  expect(screen.getByRole("button", { name: "Save" })).toBeDisabled()

  // The memory is the Bot's own writing, which the owner may edit; untouched, it offers nothing to save.
  const memory = screen.getByRole("form", { name: "Memory" })
  expect(memory).toHaveTextContent("58 of 2,200 characters")
  expect(within(memory).getByRole("textbox")).toHaveValue(
    "The owner writes in Vietnamese.\nDeploys go out on Fridays.",
  )
  expect(within(memory).queryByRole("button", { name: "Save memory" })).not.toBeInTheDocument()

  const instructions = screen.getByLabelText("Instructions")
  await user.clear(instructions)
  await user.type(instructions, "Answer briefly, with sources.")
  await user.click(screen.getByRole("button", { name: "Save" }))

  await vi.waitFor(() =>
    expect(put).toEqual([
      {
        name: "researcher",
        settings: {
          provider: "gateway",
          model: "gpt-luna",
          effort: "high",
          instructions: "Answer briefly, with sources.",
          skills: [],
          skills_off: [],
          preset: "full",
          tools: [],
          tools_off: [],
        },
      },
    ]),
  )
  await vi.waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toBeDisabled())
  expect(screen.getByLabelText("Instructions")).toHaveValue("Answer briefly, with sources.")
})

// Scenario (issue #2176): under the memory's field each entry says when it was last written; one kept before dates
// were says it is undated.
test("a Bot's memory says when each entry was last written", async () => {
  server([
    bot("researcher", {
      memory: "The owner writes in Vietnamese.\nDeploys go out on Fridays.",
      memory_entries: [
        { text: "The owner writes in Vietnamese." },
        {
          text: "Deploys go out on Fridays.",
          updated_at: new Date(Date.now() - 2 * 86_400_000).toISOString(),
        },
      ],
    }),
  ])
  open("/bots/researcher")

  const dates = await screen.findByRole("region", { name: "Last written" })
  const items = within(dates).getAllByRole("listitem")
  expect(items.map((item) => item.textContent)).toEqual([
    "undatedThe owner writes in Vietnamese.",
    "2d agoDeploys go out on Fridays.",
  ])
})

// Scenario: a skill for everyone, one the Bot adds and one it could add (issue #21). The owner turns the first
// off for this Bot, takes the second away and adds the third; they are saved with the Bot.
test("a Bot's skills are turned off, removed and added in its form", async () => {
  const { put } = server([bot("researcher", { skills: ["review-go"] })], {
    skills: [skill("pdf", true), skill("review-go"), skill("forms")],
  })
  open("/bots/researcher")
  const user = userEvent.setup()

  const everyone = await screen.findByRole("list", { name: "Skills for everyone" })
  expect(everyone).toHaveTextContent("What pdf teaches.")
  const pdf = within(everyone).getByRole("switch", { name: /pdf/ })
  expect(pdf).toBeChecked()
  await user.click(pdf)

  const add = screen.getByLabelText("Skills")
  expect(await options(user, add)).toEqual(["forms"])
  await choose(user, add, "forms")
  expect(screen.getByLabelText("Skills")).toBeDisabled()
  await user.click(screen.getByRole("button", { name: "Remove skill review-go" }))
  expect(screen.getByLabelText("Skills")).toBeEnabled()

  await user.click(screen.getByRole("button", { name: "Save" }))
  await vi.waitFor(() => expect(put).toHaveLength(1))
  expect(put[0]?.settings).toMatchObject({ skills: ["forms"], skills_off: ["pdf"] })
})

// Scenario: the owner changes a Bot and thinks again; the form goes back to what the server holds.
test("discarding returns the form to the stored Bot", async () => {
  server([bot("researcher", { instructions: "You are the team's researcher." })])
  open("/bots/researcher")
  const user = userEvent.setup()

  await user.type(await screen.findByLabelText("Instructions"), " Be brief.")
  await user.click(screen.getByRole("button", { name: "Discard changes" }))

  expect(screen.getByLabelText("Instructions")).toHaveValue("You are the team's researcher.")
  expect(screen.getByRole("button", { name: "Save" })).toBeDisabled()
})

// Scenario: the owner removes a Bot that has chats. The server refuses, and the question stays with its reason.
test("a refused removal says why in the dialog", async () => {
  const { removed } = server([bot("researcher")], {
    remove: () => json({ code: "conflict", message: "the bot researcher has chats" }, 409),
  })
  const router = open("/bots/researcher")
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Remove Bot" }))
  const dialog = await screen.findByRole("alertdialog")
  expect(dialog).toHaveTextContent("Remove researcher?")
  await user.click(within(dialog).getByRole("button", { name: "Remove" }))

  expect(await within(dialog).findByRole("alert")).toHaveTextContent("the bot researcher has chats")
  expect(removed).toEqual([])
  expect(router.state.location.pathname).toBe("/bots/researcher")
})

// Scenario: a Bot with no chats and no memory is removed, and the list shows without it.
test("a removed Bot leaves the list", async () => {
  const { removed } = server([bot("coordinator"), bot("researcher")])
  const router = open("/bots/researcher")
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "Remove Bot" }))
  await user.click(
    within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Remove" }),
  )

  await vi.waitFor(() => expect(router.state.location.pathname).toBe("/bots"))
  expect(removed).toEqual(["researcher"])
  expect(await screen.findByRole("article", { name: "coordinator" })).toBeInTheDocument()
  expect(screen.queryByRole("article", { name: "researcher" })).not.toBeInTheDocument()
})

const google: Integration = {
  id: "google",
  name: "Google",
  kind: "oauth",
  services: ["gmail"],
  connections: ["work", "home"].map((label) => ({
    integration: "google",
    label,
    account: `${label}@example.com`,
    services: ["gmail"],
    sign_in_required: false,
    chats: label === "work",
    cannot: [],
    created_at: new Date(0).toISOString(),
    updated_at: new Date(0).toISOString(),
  })),
}

const reviewer = {
  name: "reviewer",
  description: "Reviews a pull request.",
  version_id: "pfv_1",
  version: 1,
  runtime: "claude",
  instructions: "",
  fallbacks: [],
  skills: [],
  skills_off: [],
  preset: "full",
  tools: [],
  tools_off: [],
  source: "",
  created_at: new Date(0).toISOString(),
} as Profile

// Scenario: the owner limits what a Bot may use (issue #169). Limiting starts with none; the Connections offered
// are those switched on for chats; each switch saves at once with the Bot's stored model and instructions, so nothing
// else changes. The workers' card is the same, its profiles each a switch.
test("a Bot's Connections and workers are limited by switches that save at once", async () => {
  const { put } = server(
    [
      bot("vmap", {
        provider: "gateway",
        model: "gpt-luna",
        instructions: "You answer about VMAP.",
      }),
    ],
    { integrations: [google], profiles: [reviewer] },
  )
  open("/bots/vmap")
  const user = userEvent.setup()

  const connections = await screen.findByRole("region", { name: "Connections" })
  expect(connections).toHaveTextContent("Every account switched on for chats")

  await user.click(within(connections).getByRole("switch", { name: "Limit Connections" }))
  expect(put.at(-1)).toEqual({
    name: "vmap",
    settings: {
      provider: "gateway",
      model: "gpt-luna",
      instructions: "You answer about VMAP.",
      connections: { limited: true, names: [] },
    },
  })

  expect(
    await within(connections).findByText(/No account: every Connection is off/),
  ).toBeInTheDocument()
  expect(within(connections).queryByRole("switch", { name: "Connections: google:home" })).toBeNull()

  await user.click(within(connections).getByRole("switch", { name: "Connections: google:work" }))
  expect(put.at(-1)?.settings.connections).toEqual({ limited: true, names: ["google:work"] })

  const workers = screen.getByRole("region", { name: "Workers" })
  await user.click(within(workers).getByRole("switch", { name: "Limit workers" }))
  expect(put.at(-1)?.settings).toEqual(
    expect.objectContaining({ workers: { limited: true, names: [] } }),
  )
  expect(put.at(-1)?.settings.connections).toBeUndefined()

  await user.click(await within(workers).findByRole("switch", { name: "Workers: reviewer" }))
  expect(put.at(-1)?.settings.workers).toEqual({ limited: true, names: ["reviewer"] })
})

// Scenario: the owner sets a Bot's guaranteed share of the room (issue #731; its limit before). The card starts from
// the Bot's number and cannot send it unchanged; a new number is saved with the Bot's stored model and instructions.
test("a Bot's guaranteed workers are saved from its card", async () => {
  const { put } = server([bot("vmap", { instructions: "You answer about VMAP." })])
  open("/bots/vmap")
  const user = userEvent.setup()

  const card = await screen.findByRole("region", { name: "Guaranteed workers" })
  const input = within(card).getByRole("spinbutton", { name: "Guaranteed workers" })
  expect(input).toHaveValue(4)
  expect(within(card).getByRole("button", { name: "Save guaranteed workers" })).toBeDisabled()

  await user.clear(input)
  await user.type(input, "2")
  await user.click(within(card).getByRole("button", { name: "Save guaranteed workers" }))
  expect(put.at(-1)).toEqual({
    name: "vmap",
    settings: { instructions: "You answer about VMAP.", guaranteed_dispatches: 2 },
  })
})

// Each save carries the Bot's whole settings: while the form saves new instructions, the switches wait, so that one
// sending the instructions as it was cannot land after it and put it back.
test("a Bot's switches wait while its form saves", async () => {
  let release = () => {}
  const hold = new Promise<void>((resolve) => {
    release = resolve
  })
  server([bot("vmap", { instructions: "You answer about VMAP." })], {
    integrations: [google],
    hold,
  })
  open("/bots/vmap")
  const user = userEvent.setup()

  const limit = await screen.findByRole("switch", { name: "Limit Connections" })
  await user.clear(screen.getByLabelText("Instructions"))
  await user.type(screen.getByLabelText("Instructions"), "You answer about maps.")
  await user.click(screen.getByRole("button", { name: "Save" }))

  expect(limit).toHaveAttribute("aria-disabled", "true")
  release()
  await vi.waitFor(() => expect(limit).not.toHaveAttribute("aria-disabled", "true"))
})

// Scenario: issue #1334. The owner gives a project Bot its repository on its page: it is listed and saved at once. A
// repository another Bot owns is refused with the server's words, naming that Bot, and the list stays. Removing one
// saves the list without it. The main Bot's page says it owns none.
test("a Bot's repositories are added and removed on its page, and a taken one is refused", async () => {
  server([bot("coordinator"), bot("atlas", { name: "Atlas", repos: [] })])
  open("/bots/atlas")
  const user = userEvent.setup()

  const repos = await screen.findByRole("region", { name: "Repositories" })
  const field = within(repos).getByRole("textbox", { name: "Repository" })
  await user.type(field, "acme/atlas")
  await user.click(within(repos).getByRole("button", { name: "Add" }))
  const owned = await within(repos).findByRole("list", { name: "Repositories it owns" })
  expect(owned).toHaveTextContent("acme/atlas")
  expect(field).toHaveValue("")

  await user.type(field, "acme/orbit")
  await user.click(within(repos).getByRole("button", { name: "Add" }))
  expect(await within(repos).findByRole("alert")).toHaveTextContent(
    "acme/orbit belongs to bot Orbit",
  )
  expect(within(owned).getAllByRole("listitem")).toHaveLength(1)

  await user.click(within(repos).getByRole("button", { name: "Stop owning acme/atlas" }))
  await waitFor(() =>
    expect(
      within(repos).queryByRole("list", { name: "Repositories it owns" }),
    ).not.toBeInTheDocument(),
  )
})

test("the main Bot's page says it owns no repository", async () => {
  server([bot("coordinator")])
  open("/bots/coordinator")

  const repos = await screen.findByRole("region", { name: "Repositories" })
  expect(repos).toHaveTextContent("The main Bot owns no repository")
  expect(within(repos).queryByRole("textbox")).not.toBeInTheDocument()
})

// Scenario (issue #1336): the owner opens a Bot's versions, each with who saved it, and restores the first: the
// form then shows its instructions again. The newest is the current one and offers no restore.
test("a Bot's versions say who saved them, and an older one is restored", async () => {
  const at = new Date(Date.now() - 3_600_000).toISOString()
  const version = (n: number, instructions: string, m: Partial<BotVersion> = {}): BotVersion => ({
    id: `bov_${n}`,
    version: n,
    settings: { instructions, model: "gpt-luna", provider: "gateway", effort: "high" },
    source: "save",
    saved_by: "owner",
    created_at: at,
    ...m,
  })
  const { restored } = server([bot("researcher", { instructions: "You answer about roads." })], {
    versions: {
      researcher: [
        version(2, "You answer about roads.", { saved_by: "main_bot", chat_id: "cht_1" }),
        version(1, "You answer about maps."),
      ],
    },
  })
  open("/bots/researcher")
  const user = userEvent.setup()

  const list = await screen.findByRole("list", { name: "Versions" })
  const rows = within(list).getAllByRole("listitem")
  expect(rows).toHaveLength(2)
  expect(rows[0]).toHaveTextContent("Version 2")
  expect(rows[0]).toHaveTextContent("Saved by the main Bot")
  expect(rows[0]).toHaveTextContent("Current")
  expect(rows[1]).toHaveTextContent("Saved by you")

  await user.click(within(rows[1]!).getByText("Version 1"))
  expect(within(rows[1]!).getByText("gateway/gpt-luna (high)")).toBeInTheDocument()
  await user.click(within(rows[1]!).getByRole("button", { name: "Restore this version" }))
  await user.click(await screen.findByRole("button", { name: "Restore" }))

  await vi.waitFor(() => expect(restored).toEqual([{ id: "researcher", versionId: "bov_1" }]))
  await vi.waitFor(() =>
    expect(screen.getByLabelText("Instructions")).toHaveValue("You answer about maps."),
  )
})
