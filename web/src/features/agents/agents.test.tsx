import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { choose, options } from "@/test/choose"
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { Model, Profile, RoleRoutingRole, Skill } from "@/api/generated/types.gen"

import { AgentsScreen } from "./agents-screen"
import { NewAgentScreen, ProfileScreen } from "./profile-screen"

// Monaco needs a real browser; here the YAML is a plain field with the same name, value and change. The editor
// itself is covered by the browser tests (tests/agents.spec.ts).
vi.mock("./yaml-editor", () => ({
  default: ({
    label,
    value,
    onChange,
  }: {
    label: string
    value: string
    onChange: (value: string) => void
  }) => (
    <textarea aria-label={label} value={value} onChange={(event) => onChange(event.target.value)} />
  ),
}))
import { profileSchema } from "./profile-schema"
import { cpuText, memoryText, problem, toYaml, type Draft } from "./profiles-state"
import { SidebarProvider } from "@/components/ui/sidebar"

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

const profile = (name: string, m: Partial<Profile> = {}): Profile => ({
  name,
  description: `What ${name} is for.`,
  version_id: `pfv_${name}_1`,
  version: 1,
  runtime: "claude",
  instructions: "",
  fallbacks: [],
  skills: [],
  skills_off: [],
  preset: "full",
  tools: [],
  tools_off: [],
  source: `name: ${name}\ndescription: What ${name} is for.\nruntime: claude\n`,
  created_at: new Date(Date.now() - 2 * 3_600_000).toISOString(),
  available: true,
  ...m,
})

const models: Model[] = [
  {
    provider: "claude-subscription",
    name: "claude-opus-5-5",
    kind: "claude_subscription",
    hidden: false,
  },
  { provider: "gateway", name: "gpt-sol", kind: "model_gateway", hidden: false },
]

// The server: the profiles, their versions and the models, and one answer per PUT; it keeps what was applied.
function server(
  profiles: Profile[],
  opts: {
    versions?: Record<string, Profile[]>
    // restored gets the name and version id of each restore asked for.
    restored?: { name: string; versionId: string }[]
    apply?: (name: string, source: string) => Response
    skills?: Skill[]
    roleRouting?: RoleRoutingRole[]
  } = {},
) {
  const applied: { name: string; source: string }[] = []
  const memories: Record<string, string> = { writer: "Run the tests first." }

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    if (request.method === "GET" && path === "/profiles") return json({ data: profiles })
    if (request.method === "GET" && path === "/models") return json({ data: models })
    if (request.method === "GET" && path === "/role-routing/chains") {
      return json({ roles: opts.roleRouting ?? [] })
    }

    // An agent's memory (issue #21): the writer's, read and replaced by the owner.
    const memoryOf = /^\/profiles\/([^/]+)\/memory$/.exec(path)
    if (memoryOf && request.method === "GET") {
      return json({
        profile: memoryOf[1],
        memory: memories[memoryOf[1]!] ?? "",
        memory_limit: 2200,
      })
    }
    if (memoryOf && request.method === "PUT") {
      const { memory } = (await request.clone().json()) as { memory: string }
      memories[memoryOf[1]!] = memory.trim()

      return json({ profile: memoryOf[1], memory: memory.trim(), memory_limit: 2200 })
    }
    if (request.method === "GET" && path === "/skills") return json({ data: opts.skills ?? [] })

    const versions = /^\/profiles\/([^/]+)\/versions$/.exec(path)
    if (request.method === "GET" && versions) {
      return json({ data: opts.versions?.[versions[1]!] ?? [] })
    }

    const restore = /^\/profiles\/([^/]+)\/versions\/([^/]+)\/restore$/.exec(path)
    if (request.method === "POST" && restore) {
      opts.restored?.push({ name: restore[1]!, versionId: restore[2]! })

      return json(profile(restore[1]!, { version: 3 }), 201)
    }

    const one = /^\/profiles\/([^/]+)$/.exec(path)
    if (request.method === "GET" && one) {
      const found = profiles.find((p) => p.name === one[1])

      return found ? json(found) : json({ code: "not_found", message: "no such profile" }, 404)
    }

    if (request.method === "PUT" && one) {
      const { source } = (await request.clone().json()) as { source: string }
      applied.push({ name: one[1]!, source })

      return opts.apply?.(one[1]!, source) ?? json(profile(one[1]!, { version: 2, source }), 201)
    }

    return json({ code: "not_found", message: "not found" }, 404)
  })

  return applied
}

function open(path: string) {
  const root = createRootRoute({ component: Outlet })
  const routes = [
    createRoute({ getParentRoute: () => root, path: "/settings/agents", component: AgentsScreen }),
    createRoute({
      getParentRoute: () => root,
      path: "/settings/agents/new",
      component: function New() {
        const { from } = routes[1]!.useSearch() as { from?: string }

        return <NewAgentScreen from={from} />
      },
    }),
    createRoute({
      getParentRoute: () => root,
      path: "/settings/agents/$name",
      component: function One() {
        const { name } = routes[2]!.useParams() as { name: string }

        return <ProfileScreen key={name} name={name} />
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

const agent = (name: string) => screen.findByRole("article", { name })

// Scenario: three workers' profiles. Each card says its model and whether a worker can start now, in words; the
// View menu's Status group counts them.
test("a card says what the agent runs on and whether it can run now", async () => {
  server([
    profile("implementer", {
      model: "claude-opus-5-5",
      provider: "model-gateway",
      effort: "xhigh",
    }),
    profile("codex-implementer", {
      runtime: "codex",
      available: false,
      unavailable_reason: "no_node",
    }),
    profile("reviewer", { available: false, unavailable_reason: "needs_gateway" }),
  ])
  open("/settings/agents")

  const implementer = await agent("implementer")
  expect(implementer).toHaveTextContent("What implementer is for.")
  expect(implementer).toHaveTextContent("Model:Claude Opus 5.5(model-gateway)")
  expect(implementer).toHaveTextContent("Effort:Extra High")
  expect(implementer).toHaveTextContent("Version:1saved 2h ago")
  expect(implementer).toHaveTextContent("Can run now")

  expect(await agent("codex-implementer")).toHaveTextContent("No machine online has Codex")
  expect(await agent("reviewer")).toHaveTextContent(
    "Claude Code runs only through the model gateway",
  )
  expect(await agent("reviewer")).toHaveTextContent("Runtime default")

  await userEvent.click(screen.getByRole("button", { name: "View" }))
  const statuses = await screen.findAllByRole("menuitemradio")
  expect(statuses.map((item) => item.textContent)).toEqual([
    "All agents",
    "Can run (1)",
    "Cannot run (2)",
  ])
  await userEvent.click(screen.getByRole("menuitemradio", { name: "Cannot run (2)" }))
  expect(screen.queryByRole("article", { name: "implementer" })).toBeNull()
  expect(await agent("reviewer")).toBeVisible()
  expect(window.localStorage.getItem("hypomnema.agents.status")).toBe("cannot")
})

// Scenario: the owner prefers the table; the choice is kept in this browser, and the table says the same things.
test("the table shows the same agents and the layout is remembered", async () => {
  server([profile("implementer"), profile("explorer", { effort: "low" })])
  open("/settings/agents")
  await agent("implementer")

  await userEvent.click(screen.getByRole("button", { name: "table" }))

  const rows = screen.getAllByTestId("agent")
  expect(rows).toHaveLength(2)
  expect(rows[1]).toHaveTextContent("explorer")
  expect(rows[1]).toHaveTextContent("Low")
  expect(rows[1]).toHaveTextContent("Can run now")
  expect(window.localStorage.getItem("hypomnema.agents.layout")).toBe("table")
})

// Scenario: the table starts without the version, which is for editing an agent and is on its page; the owner shows
// it from the View menu, as on the Machines page, and the choice is kept (issue #242).
test("the table hides the version until the owner shows it", async () => {
  const user = userEvent.setup()
  server([profile("implementer")])
  open("/settings/agents")
  await agent("implementer")

  await user.click(screen.getByRole("button", { name: "table" }))
  expect(screen.getByRole("columnheader", { name: "Effort" })).toBeInTheDocument()
  expect(screen.queryByRole("columnheader", { name: "Version" })).toBeNull()

  await user.click(screen.getByRole("button", { name: "View" }))
  expect(await screen.findByRole("menuitemcheckbox", { name: "Model" })).toBeChecked()
  expect(screen.queryByRole("menuitemcheckbox", { name: "Name" })).toBeNull()
  await user.click(screen.getByRole("menuitemcheckbox", { name: "Version" }))

  expect(screen.getByRole("columnheader", { name: "Version" })).toBeInTheDocument()
  expect(screen.getByTestId("agent")).toHaveTextContent("1, 2h ago")
  expect(JSON.parse(window.localStorage.getItem("hypomnema.agents.columns")!)).toEqual({
    version: true,
  })
})

test("a list that cannot be read offers to try again, and an empty one says what an agent is", async () => {
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async () => json({ code: "internal", message: "boom" }, 500))
  open("/settings/agents")

  expect(await screen.findByText("Couldn't load this list.")).toBeInTheDocument()

  fetch.mockImplementation(async () => json({ data: [] }))
  await userEvent.click(screen.getByRole("button", { name: "Retry" }))

  expect(await screen.findByText(/No agents yet\. An agent is a saved profile/)).toBeInTheDocument()
})

// Scenario: the owner makes a Codex agent from the builder. What is sent is the YAML the server stores, under
// the name typed, and the page opens the new agent.
test("a new agent is sent as YAML built from the fields", async () => {
  const applied = server([profile("codex-implementer", { runtime: "codex", version: 2 })])
  const router = open("/settings/agents/new")
  const user = userEvent.setup()

  const create = await screen.findByRole("button", { name: "Create profile" })
  expect(create).toBeDisabled()

  await user.click(screen.getByLabelText("Name"))
  await user.paste("codex-implementer")
  await user.click(screen.getByLabelText("Description"))
  await user.paste("Makes a narrow change.")
  await choose(user, screen.getByLabelText("Runs on"), "Codex")
  // The model is found by typing: words of its provider and its name, and Enter takes the first match.
  await user.click(screen.getByLabelText("Model"))
  const search = await screen.findByLabelText("Search models")
  await user.type(search, "zzz")
  expect(await screen.findByText("No models found.")).toBeInTheDocument()
  await user.clear(search)
  await user.type(search, "gate sol")
  await vi.waitFor(() =>
    expect(
      within(screen.getByRole("listbox"))
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["gpt-sol"]),
  )
  await user.keyboard("{Enter}")
  expect(screen.getByLabelText("Model")).toHaveTextContent("gpt-solgateway")
  await user.click(
    within(screen.getByRole("group", { name: "Effort" })).getByRole("button", { name: "High" }),
  )
  await user.click(screen.getByLabelText("Instructions"))
  await user.paste("Keep the change small.")
  await user.click(create)

  await screen.findByRole("heading", { name: "codex-implementer" })
  expect(router.state.location.pathname).toBe("/settings/agents/codex-implementer")
  expect(applied).toEqual([
    {
      name: "codex-implementer",
      source:
        "name: codex-implementer\n" +
        'description: "Makes a narrow change."\n' +
        "runtime: codex\n" +
        "model:\n  provider: gateway\n  name: gpt-sol\n  effort: high\n" +
        'instructions: "Keep the change small."\n',
    },
  ])
})

test("a name with other characters is not sent, and the form says why", async () => {
  const applied = server([])
  open("/settings/agents/new")
  const user = userEvent.setup()

  await user.type(await screen.findByLabelText("Name"), "my agent")
  await user.type(screen.getByLabelText("Description"), "x")

  expect(
    screen.getByText("Use only letters, numbers, hyphens, and underscores."),
  ).toBeInTheDocument()
  expect(screen.getByRole("button", { name: "Create profile" })).toBeDisabled()
  expect(applied).toEqual([])
})

// Scenario: the owner changes an agent's description. The name cannot change; Save revision is off until
// something changed; a refusal of the server is shown in its words and the edit stays.
test("saving an agent makes a revision, and a refusal is shown in the server's words", async () => {
  const applied = server([profile("reviewer")], {
    apply: () =>
      json(
        { code: "invalid", message: 'model "claude-opus-5-5" cannot run against provider gateway' },
        422,
      ),
  })
  open("/settings/agents/reviewer")
  const user = userEvent.setup()

  const save = await screen.findByRole("button", { name: "Save revision" })
  expect(save).toBeDisabled()
  expect(screen.getByLabelText("Name")).toHaveAttribute("readonly")
  expect(screen.getByText("The name cannot be changed.")).toBeInTheDocument()

  const description = screen.getByLabelText("Description")
  await user.clear(description)
  await user.type(description, "Reviews a change.")
  await user.click(save)

  expect(
    await screen.findByText('model "claude-opus-5-5" cannot run against provider gateway'),
  ).toBeInTheDocument()
  expect(applied[0]?.source).toContain('description: "Reviews a change."')
  expect(screen.getByLabelText("Description")).toHaveValue("Reviews a change.")

  await user.click(screen.getByRole("button", { name: "Discard changes" }))
  expect(screen.getByLabelText("Description")).toHaveValue("What reviewer is for.")
  expect(screen.getByRole("button", { name: "Save revision" })).toBeDisabled()
})

// Scenario: the owner orders the models a worker of the agent runs while its own cannot be served (issue #1336; they
// were other agents until 2026-11-28). The picker offers every model but the agent's own; the order chosen is the
// order saved, and a row can be removed.
test("fallbacks are models chosen in order and saved with the agent", async () => {
  const applied = server([
    profile("writer", {
      provider: "claude-subscription",
      model: "claude-opus-5-5",
      source:
        "name: writer\ndescription: What writer is for.\nruntime: claude\n" +
        "model: {provider: claude-subscription, name: claude-opus-5-5}\n",
    }),
  ])
  open("/settings/agents/writer")
  const user = userEvent.setup()

  await user.click(await screen.findByLabelText("Fallback models"))
  await vi.waitFor(() =>
    expect(
      within(screen.getByRole("listbox"))
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["Add a fallback…", "gpt-sol"]),
  )
  await user.click(within(screen.getByRole("listbox")).getByRole("option", { name: "gpt-sol" }))

  const rows = within(screen.getByRole("list", { name: "Fallback models, in order" })).getAllByRole(
    "listitem",
  )
  expect(rows).toHaveLength(1)
  expect(screen.getByLabelText("Fallback models")).toHaveTextContent("gpt-sol")

  await user.click(screen.getByRole("button", { name: "Save revision" }))
  await vi.waitFor(() => expect(applied).toHaveLength(1))
  expect(applied[0]?.source).toContain('fallbacks: ["gateway/gpt-sol"]\n')

  await user.click(screen.getByRole("button", { name: "Remove fallback 1" }))
  expect(screen.queryByRole("list", { name: "Fallback models, in order" })).not.toBeInTheDocument()
})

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

// Scenario: a skill for everyone and two the agent could add (issue #21). The owner turns the first off and adds
// one; the revision saved names both. A skill the agent named that is no longer here is marked.
test("an agent's skills are chosen in the builder and saved in its YAML", async () => {
  const applied = server([profile("writer", { skills: ["gone"] })], {
    skills: [skill("pdf", true), skill("review-go"), skill("forms")],
  })
  open("/settings/agents/writer")
  const user = userEvent.setup()

  const everyone = await screen.findByRole("list", { name: "Skills for everyone" })
  await user.click(within(everyone).getByRole("switch", { name: /pdf/ }))

  const added = screen.getByRole("list", { name: "Skills added" })
  expect(added).toHaveTextContent("No skill of this name any more.")

  const add = screen.getByLabelText("Skills")
  expect(await options(user, add)).toEqual(["review-go", "forms"])
  await choose(user, add, "review-go")
  await user.click(screen.getByRole("button", { name: "Remove skill gone" }))

  await user.click(screen.getByRole("button", { name: "Save revision" }))
  await vi.waitFor(() => expect(applied).toHaveLength(1))
  expect(applied[0]?.source).toContain("skills: [review-go]\nskills_off: [pdf]\n")
})

// Scenario: the owner opens an agent's memory, which its workers wrote (issue #21). It is apart from the
// configuration: editing it offers its own save, which replaces it and makes no new version.
test("an agent's memory is read and edited beside its configuration", async () => {
  const applied = server([profile("writer")])
  open("/settings/agents/writer")
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "memory" }))

  const field = await screen.findByRole("textbox", { name: "Memory" })
  expect(field).toHaveValue("Run the tests first.")
  expect(screen.getByText("20 of 2,200 characters")).toBeInTheDocument()

  await user.type(field, "\nLinh reviews Go.")
  await user.click(screen.getByRole("button", { name: "Save memory" }))

  await vi.waitFor(() =>
    expect(screen.queryByRole("button", { name: "Save memory" })).not.toBeInTheDocument(),
  )
  expect(screen.getByRole("textbox", { name: "Memory" })).toHaveValue(
    "Run the tests first.\nLinh reviews Go.",
  )
  expect(applied).toEqual([])
})

// Scenario: the owner looks for an agent by a word of its name or of its description; a word nothing has says so,
// which is not the empty list's invitation to make the first agent.
test("the search narrows the agents by name and description", async () => {
  server([
    profile("implementer"),
    profile("reviewer", { description: "Reads a pull request against its spec." }),
  ])
  open("/settings/agents")
  const user = userEvent.setup()

  await agent("implementer")
  const search = screen.getByRole("searchbox", { name: "Search agents" })

  await user.type(search, "pull request")
  expect(screen.getAllByTestId("agent").map((a) => a.getAttribute("aria-label"))).toEqual([
    "reviewer",
  ])

  await user.clear(search)
  await user.type(search, "IMPLEM")
  expect(screen.getAllByTestId("agent").map((a) => a.getAttribute("aria-label"))).toEqual([
    "implementer",
  ])

  await user.clear(search)
  await user.type(search, "nothing has this")
  expect(screen.getByText("No results.")).toBeInTheDocument()
  expect(screen.queryByText(/No agents yet/)).toBeNull()
})

// Scenario: a starting profile was put in by a migration and has no time of its own; the card gives its version
// and no age, where it used to count the days since 1970.
test("a version with no time shows no age", async () => {
  server([profile("implementer", { created_at: new Date(0).toISOString() })])
  open("/settings/agents")

  const card = await agent("implementer")
  expect(card).toHaveTextContent("Version:1")
  expect(card).not.toHaveTextContent(/saved|ago/)
})

// Scenario: the YAML is edited by hand, then the owner goes back to the builder. The builder cannot read YAML,
// so it asks first; keeping the edits stays on YAML, discarding them returns to the fields as they were.
test("going back to the builder asks before YAML edits are discarded", async () => {
  const applied = server([profile("reviewer")])
  open("/settings/agents/reviewer")
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "YAML" }))
  const yaml = await screen.findByRole("textbox", { name: "Config (YAML)" })
  expect(yaml).toHaveValue(profile("reviewer").source)

  await user.type(yaml, "instructions: by hand\n")
  await user.click(screen.getByRole("button", { name: "Builder" }))

  const dialog = await screen.findByRole("alertdialog", { name: "Discard YAML edits?" })
  await user.click(within(dialog).getByRole("button", { name: "Keep editing YAML" }))
  expect(screen.getByRole("textbox", { name: "Config (YAML)" })).toHaveValue(
    `${profile("reviewer").source}instructions: by hand\n`,
  )

  await user.click(screen.getByRole("button", { name: "Save revision" }))
  expect(applied[0]?.source).toBe(`${profile("reviewer").source}instructions: by hand\n`)
})

// Scenario: an earlier version is restored. It is restored by its id, so the server applies that version's own source
// with the provider it recorded (issue #1002); nothing is removed.
test("restoring a version restores that version by its id", async () => {
  const first = profile("reviewer", {
    version: 1,
    version_id: "pfv_1",
    source: "name: reviewer\n# one\n",
  })
  const second = profile("reviewer", {
    version: 2,
    version_id: "pfv_2",
    source: "name: reviewer\n# two\n",
  })
  const restored: { name: string; versionId: string }[] = []
  const applied = server([second], { versions: { reviewer: [second, first] }, restored })
  open("/settings/agents/reviewer")
  const user = userEvent.setup()

  await user.click(await screen.findByRole("button", { name: "versions" }))
  const list = await screen.findByRole("list", { name: "Versions" })
  const rows = within(list).getAllByRole("listitem")
  expect(rows[0]).toHaveTextContent("Version 2")
  expect(rows[0]).toHaveTextContent("Current")
  expect(within(rows[0]!).queryByRole("button", { name: "Restore this version" })).toBeNull()

  await user.click(within(rows[1]!).getByText("Version 1"))
  await user.click(within(rows[1]!).getByRole("button", { name: "Restore this version" }))
  const dialog = await screen.findByRole("alertdialog", { name: "Restore version 1?" })
  await user.click(within(dialog).getByRole("button", { name: "Restore" }))

  await vi.waitFor(() => expect(restored).toEqual([{ name: "reviewer", versionId: "pfv_1" }]))
  expect(applied).toEqual([])
})

const draft = (m: Partial<Draft>): Draft => ({
  name: "a",
  description: "d",
  runtime: "claude",
  model: "",
  effort: "",
  instructions: "",
  fallbacks: [],
  skills: [],
  skillsOff: [],
  preset: "full",
  tools: [],
  toolsOff: [],
  cpu: "",
  memory: "",
  memoryLimit: "",
  ...m,
})

// The YAML the builder writes is read by the server's strict decoder, so what YAML would read as something else
// (a number, a boolean, a colon) is quoted, and several lines keep their breaks.
test("the builder's YAML quotes what YAML would misread and keeps lines", () => {
  expect(toYaml(draft({ name: "123", description: "yes: no # not a comment" }), models)).toBe(
    'name: "123"\ndescription: "yes: no # not a comment"\nruntime: claude\n',
  )
  expect(toYaml(draft({ effort: "low" }), models)).toBe(
    'name: a\ndescription: "d"\nruntime: claude\nmodel:\n  effort: low\n',
  )
  expect(toYaml(draft({ model: "gpt-5/turbo" }), models)).toContain(
    'model:\n  name: "gpt-5/turbo"\n',
  )
  expect(toYaml(draft({ instructions: "Read only.\n\nReport with file paths.\n" }), models)).toBe(
    'name: a\ndescription: "d"\nruntime: claude\ninstructions: |\n  Read only.\n\n  Report with file paths.\n',
  )
  // Fallbacks are models named with their provider (issue #1336), written as they are.
  expect(
    toYaml(
      draft({ fallbacks: ["claude-subscription/claude-opus-5-5", "gateway/gpt-sol"] }),
      models,
    ),
  ).toBe(
    'name: a\ndescription: "d"\nruntime: claude\nfallbacks: ["claude-subscription/claude-opus-5-5", "gateway/gpt-sol"]\n',
  )
  // The builder does not edit an agent's skills yet; saving it keeps them (issue #21).
  expect(toYaml(draft({ skills: ["review-go"], skillsOff: ["pdf"] }), models)).toBe(
    'name: a\ndescription: "d"\nruntime: claude\nskills: [review-go]\nskills_off: [pdf]\n',
  )
  // So are its tool switches (issue #536).
  expect(toYaml(draft({ tools: ["web_*"], toolsOff: ["web_fetch"] }), models)).toBe(
    'name: a\ndescription: "d"\nruntime: claude\ntools: ["web_*"]\ntools_off: [web_fetch]\n',
  )
  expect(toYaml(draft({ instructions: "  indented first line\nsecond" }), models)).toContain(
    'instructions: "  indented first line\\nsecond"\n',
  )
  // And what a worker asks of a machine (issue #731), as the profile's requests: an agent saved from the builder
  // keeps them.
  expect(toYaml(draft({ cpu: "500m", memory: "512Mi" }), models)).toBe(
    'name: a\ndescription: "d"\nruntime: claude\nrequests:\n  cpu: "500m"\n  memory: "512Mi"\n',
  )
  // The YAML editor's schema allows what the builder writes, so switching to YAML shows no error (PR #759).
  const written = toYaml(draft({ cpu: "500m", memory: "512Mi" }), models)
  const keys = (indent: string) =>
    [...written.matchAll(new RegExp(`^${indent}([a-z_]+):`, "gm"))].map((m) => m[1] ?? "")
  expect(keys("").filter((k) => !(k in profileSchema.properties))).toEqual([])
  expect(keys("  ").filter((k) => !(k in profileSchema.properties.requests.properties))).toEqual([])
  // And the most memory each worker may use (issue #1313), as the profile's limits: the builder keeps them.
  const limited = toYaml(draft({ memory: "2Gi", memoryLimit: "4Gi" }), models)
  expect(limited).toBe(
    'name: a\ndescription: "d"\nruntime: claude\nrequests:\n  memory: "2Gi"\nlimits:\n  memory: "4Gi"\n',
  )
  expect(
    [...limited.matchAll(/^([a-z_]+):/gm)]
      .map((m) => m[1] ?? "")
      .filter((k) => !(k in profileSchema.properties)),
  ).toEqual([])
  expect(Object.keys(profileSchema.properties.limits.properties)).toEqual(["memory"])
  expect(cpuText(1500)).toBe("1500m")
  expect(cpuText(2000)).toBe("2")
  expect(memoryText(3 * 2 ** 30)).toBe("3Gi")
  expect(memoryText(512 * 2 ** 20)).toBe("512Mi")
  expect(memoryText(undefined)).toBe("")
})

// Scenario: the owner wants a second reviewer like the first. "Duplicate" opens the new agent's form filled in
// from it under a name that is free, and it can be created as it is.
test("an agent is duplicated into the new agent's form", async () => {
  const reviewer = profile("reviewer", {
    description: "Reviews a change.",
    provider: "claude-subscription",
    model: "claude-opus-5-5",
    effort: "high",
    instructions: "Be strict.",
  })
  const applied = server([reviewer, profile("reviewer-copy"), profile("reviewer-copy-2")])
  const router = open("/settings/agents/reviewer")
  const user = userEvent.setup()

  await user.click(await screen.findByRole("link", { name: "Duplicate" }))

  expect(
    await screen.findByText("A copy of reviewer. Change what differs, then create it."),
  ).toBeInTheDocument()
  expect(router.state.location.pathname).toBe("/settings/agents/new")
  expect(screen.getByLabelText("Name")).toHaveValue("reviewer-copy-3")
  expect(screen.getByLabelText("Description")).toHaveValue("Reviews a change.")
  expect(screen.getByLabelText("Model")).toHaveTextContent("Claude Opus 5.5")
  expect(screen.getByLabelText("Instructions")).toHaveValue("Be strict.")

  await user.click(screen.getByRole("button", { name: "Create profile" }))
  await vi.waitFor(() => expect(applied).toHaveLength(1))
  expect(applied[0]?.name).toBe("reviewer-copy-3")
  expect(applied[0]?.source).toContain("  name: claude-opus-5-5\n  effort: high\n")
})

// Scenario (issue #2021): role-routed agents show their broad, narrow and quick chains from GET /role-routing/chains
// on both their card and their detail page, with Primary on the first entry and dimmed states on unavailable providers.
test("role-routed cards and detail show each Task kind's chain and unavailable provider states", async () => {
  const roleRouting: RoleRoutingRole[] = [
    {
      role: "implementer",
      chains: [
        {
          kind: "broad",
          entries: [
            {
              runtime: "claude",
              provider: "claude-subscription",
              model: "claude-opus-5-5",
              effort: "xhigh",
              state: "ready",
            },
            {
              runtime: "agy",
              provider: "antigravity-subscription",
              model: "gemini-4-neon-medium",
              effort: "medium",
              state: "ready",
            },
            {
              runtime: "codex",
              provider: "codex-subscription",
              model: "gpt-6.2-sol",
              state: "no_account",
            },
          ],
        },
        {
          kind: "narrow",
          entries: [
            {
              runtime: "omp",
              provider: "qoder",
              model: "cmodel",
              display_name: "Cantus",
              effort: "medium",
              state: "cooling",
              cooling_until: new Date(Date.now() + 60 * 60_000).toISOString(),
              cooling_code: "usage_limit",
              cooling_reason: "5-hour window used",
            },
          ],
        },
        {
          kind: "quick",
          entries: [
            {
              runtime: "omp",
              provider: "opencode-go",
              model: "deepseek-v4.1-flash",
              display_name: "DeepSeek V4.1 Flash 1017",
              state: "disabled",
            },
          ],
        },
      ],
    },
  ]

  server(
    [
      profile("implementer", {
        runtime: "",
        available: undefined,
        source: "name: implementer\ndescription: Implements an assigned change.\n",
      }),
    ],
    { roleRouting },
  )
  open("/settings/agents")

  const card = await agent("implementer")
  const broad = await within(card).findByRole("region", { name: "Broad chain" })
  const broadEntries = within(broad).getAllByTestId("routing-entry")
  expect(broadEntries).toHaveLength(3)
  expect(broadEntries[0]).toHaveTextContent("Claude Opus 5.5")
  expect(broadEntries[0]).toHaveTextContent("Primary")
  expect(broadEntries[0]).toHaveTextContent("Claude Code")
  expect(broadEntries[0]).not.toHaveClass("opacity-70")

  // Each entry shows its own effort beside its model (issue #2155); the chain's heading names none, and an entry whose
  // runtime and model take none shows no badge.
  const efforts = broadEntries.map(
    (e) => within(e).queryByTestId("entry-effort")?.textContent ?? null,
  )
  expect(efforts).toEqual(["Extra High effort", "Medium effort", null])
  expect(broadEntries[1]).toHaveTextContent("Gemini 4 Neon Medium")
  expect(within(broad).getByRole("heading")).toHaveTextContent(/^Broad$/)

  expect(broadEntries[2]).toHaveTextContent("GPT-6.2-Sol")
  expect(broadEntries[2]).toHaveTextContent("Codex")
  expect(broadEntries[2]).toHaveTextContent("No account")
  expect(broadEntries[2]).toHaveClass("opacity-70")

  const narrow = within(card).getByRole("region", { name: "Narrow chain" })
  expect(narrow).toHaveTextContent("Cantus")
  expect(narrow).toHaveTextContent(/Usage limit, resets /)

  const quick = within(card).getByRole("region", { name: "Quick chain" })
  expect(quick).toHaveTextContent("DeepSeek V4.1 Flash 1017")
  expect(quick).not.toHaveTextContent("deepseek-v4.1-flash")
  expect(quick).toHaveTextContent("Off")

  expect(card).not.toHaveTextContent("Role routing")

  // Table view shows each kind's primary model instead of "Role routing".
  await userEvent.click(screen.getByRole("button", { name: "table" }))
  const row = screen.getByTestId("agent")
  expect(row).toHaveTextContent("Broad:Claude Opus 5.5Extra High+2")
  expect(row).toHaveTextContent("Narrow:Cantus")
  expect(row).toHaveTextContent("Quick:DeepSeek V4.1 Flash 1017")
  expect(row).not.toHaveTextContent("Role routing")

  // Detail page shows the same three chains read-only with the CLI hint.
  await userEvent.click(within(row).getByRole("link", { name: "implementer" }))
  const detailChains = await screen.findByTestId("role-routing-chains")
  const detailBroad = within(detailChains).getByRole("region", { name: "Broad chain" })
  expect(detailBroad).toHaveTextContent("claude-subscription")
  expect(
    within(detailBroad)
      .getAllByTestId("entry-effort")
      .map((e) => e.textContent),
  ).toEqual(["Extra High effort", "Medium effort"])
  expect(within(detailChains).getByRole("region", { name: "Narrow chain" })).toHaveTextContent(
    "Cantus",
  )
  expect(within(detailChains).getByRole("region", { name: "Quick chain" })).toHaveTextContent("Off")
  expect(screen.getByText(/hypomnema roles routing-apply/)).toBeInTheDocument()
})

// Scenario (issue #2065): architect is a role-routed profile; planner is no longer accepted for role routing.
test("role routing allows architect and refuses planner", () => {
  expect(
    problem(draft({ name: "architect", description: "Whole-system design.", runtime: "" })),
  ).toBeNull()
  expect(problem(draft({ name: "planner", description: "Old role.", runtime: "" }))).toBe(
    "Only implementer, architect, explorer and reviewer can use role routing.",
  )
})
