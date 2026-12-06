import { expect, test, type Page } from "@playwright/test"

import { choose } from "./choose.js"
import { shot } from "./shot.js"
import { fullToolAccess, toolFamilies } from "./fixtures/tools.js"

// The Agents pages, built, against a fake client API, on a phone and a desktop.

const hours = (n: number) => new Date(Date.now() - n * 3_600_000).toISOString()

const profile = (name: string, m: object = {}) => ({
  name,
  description: "",
  version_id: `pfv_${name}`,
  version: 1,
  runtime: "claude",
  instructions: "",
  fallbacks: [],
  skills: [],
  skills_off: [],
  preset: "full",
  tools: [],
  tools_off: [],
  source: `name: ${name}\nruntime: claude\n`,
  created_at: hours(30),
  available: true,
  ...m,
})

const reviewerSource =
  "name: reviewer\n" +
  "description: >-\n  Reviews a change against its spec and reports problems with file and line; changes files only when the task asks for fixes.\n" +
  "runtime: claude\nmodel:\n  name: claude-opus-5-5\n  effort: xhigh\n" +
  "instructions: |\n  Review the change the task names. Report what is wrong or missing, with file and line, as the summary of\n  `finish`; change files only when the task asks for fixes.\n"

const reviewer = profile("reviewer", {
  tool_access: fullToolAccess,
  description:
    "Reviews a change against its spec and reports problems with file and line; changes files only when the task asks for fixes.",
  version: 3,
  version_id: "pfv_reviewer_3",
  model: "claude-opus-5-5",
  provider: "claude-subscription",
  effort: "xhigh",
  instructions:
    "Review the change the task names. Report what is wrong or missing, with file and line, as the summary of\n`finish`; change files only when the task asks for fixes.\n",
  source: reviewerSource,
  created_at: hours(2),
  available: false,
  unavailable_reason: "accounts_cooling",
  available_at: new Date(Date.now() + 95 * 60_000).toISOString(),
  fallbacks: ["claude-subscription/claude-sonnet-5-5"],
})

const models = [
  { provider: "claude-subscription", name: "claude-opus-5-5", kind: "claude_subscription" },
  { provider: "claude-subscription", name: "claude-sonnet-5-5", kind: "claude_subscription" },
  { provider: "claude-subscription", name: "claude-opus-5-5", kind: "claude_subscription" },
  { provider: "codex-subscription", name: "gpt-6.1-sol", kind: "codex_subscription" },
  { provider: "gateway", name: "gpt-sol", kind: "model_gateway" },
  { provider: "gateway", name: "gpt-luna", kind: "model_gateway" },
  {
    provider: "antigravity-subscription",
    name: "gemini-3-flash",
    kind: "antigravity_subscription",
  },
  { provider: "codex-subscription", name: "gpt-6-sol", kind: "codex_subscription" },
  { provider: "ninerouter", name: "cx/qwen-coder", kind: "openai_compatible" },
]

// The skills the owner added (issue #21): one for everyone, two an agent or a Bot can add.
const skill = (name: string, description: string, everyone = false) => ({
  name,
  everyone,
  latest: {
    revision: 1,
    description,
    digest: "d",
    size: 1,
    files: 1,
    source: "upload",
    created_at: hours(30),
  },
  created_at: hours(30),
  updated_at: hours(30),
})

const skills = [
  skill("pdf", "Read, fill and merge PDF files.", true),
  skill("review-go", "Review Go changes against the repository's conventions."),
  skill("lark-docs", "Write and update documents in Lark."),
]

const roleRoutingChains = [
  {
    role: "implementer",
    chains: [
      {
        kind: "broad",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "medium",
            state: "ready",
          },
          {
            runtime: "codex",
            provider: "codex-subscription",
            provider_kind: "codex_subscription",
            model: "gpt-6.2-sol",
            effort: "medium",
            state: "cooling",
            cooling_until: new Date(Date.now() + 95 * 60_000).toISOString(),
            cooling_code: "usage_limit",
            cooling_reason: "5-hour window used",
          },
        ],
      },
      {
        kind: "narrow",
        entries: [
          {
            runtime: "codex",
            provider: "codex-subscription",
            provider_kind: "codex_subscription",
            model: "gpt-6.2-sol",
            effort: "medium",
            state: "cooling",
            cooling_until: new Date(Date.now() + 95 * 60_000).toISOString(),
            cooling_code: "usage_limit",
            cooling_reason: "5-hour window used",
          },
          {
            runtime: "omp",
            provider: "qoder",
            provider_kind: "qoder",
            model: "cmodel",
            effort: "medium",
            display_name: "Cantus",
            state: "ready",
          },
        ],
      },
      {
        kind: "quick",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-sonnet-5-5",
            effort: "low",
            state: "ready",
          },
          {
            runtime: "omp",
            provider: "opencode-go",
            provider_kind: "opencode_go",
            model: "deepseek-v4.1-flash",
            effort: "low",
            display_name: "DeepSeek V4.1 Flash 1017",
            state: "disabled",
          },
          {
            runtime: "agy",
            provider: "antigravity-subscription",
            provider_kind: "antigravity_subscription",
            model: "gemini-3-pro",
            state: "no_account",
          },
        ],
      },
    ],
  },
  {
    role: "architect",
    chains: [
      {
        kind: "broad",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "xhigh",
            state: "ready",
          },
          {
            runtime: "agy",
            provider: "antigravity-subscription",
            provider_kind: "antigravity_subscription",
            model: "gemini-4-neon-medium",
            effort: "medium",
            state: "ready",
          },
          {
            runtime: "codex",
            provider: "codex-subscription",
            provider_kind: "codex_subscription",
            model: "gpt-6.2-sol",
            effort: "xhigh",
            state: "cooling",
            cooling_until: new Date(Date.now() + 95 * 60_000).toISOString(),
            cooling_code: "usage_limit",
          },
        ],
      },
      {
        kind: "narrow",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "xhigh",
            state: "ready",
          },
        ],
      },
      {
        kind: "quick",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "low",
            state: "ready",
          },
        ],
      },
    ],
  },
  {
    role: "explorer",
    chains: [
      {
        kind: "broad",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-sonnet-5-5",
            effort: "low",
            state: "ready",
          },
          {
            runtime: "omp",
            provider: "opencode-go",
            provider_kind: "opencode_go",
            model: "deepseek-v4.1-flash",
            effort: "low",
            display_name: "DeepSeek V4.1 Flash 1017",
            state: "disabled",
          },
        ],
      },
      {
        kind: "narrow",
        entries: [
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-sonnet-5-5",
            effort: "low",
            state: "ready",
          },
        ],
      },
      {
        kind: "quick",
        entries: [
          {
            runtime: "omp",
            provider: "opencode-free",
            provider_kind: "opencode_free",
            model: "big-pickle",
            effort: "low",
            display_name: "Big Pickle",
            state: "ready",
          },
        ],
      },
    ],
  },
  {
    role: "reviewer",
    chains: [
      {
        kind: "broad",
        entries: [
          {
            runtime: "codex",
            provider: "codex-subscription",
            provider_kind: "codex_subscription",
            model: "gpt-6.2-sol",
            effort: "xhigh",
            state: "cooling",
            cooling_until: new Date(Date.now() + 95 * 60_000).toISOString(),
            cooling_code: "usage_limit",
          },
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "xhigh",
            state: "ready",
          },
        ],
      },
      {
        kind: "narrow",
        entries: [
          {
            runtime: "codex",
            provider: "codex-subscription",
            provider_kind: "codex_subscription",
            model: "gpt-6.2-sol",
            effort: "xhigh",
            state: "cooling",
            cooling_until: new Date(Date.now() + 95 * 60_000).toISOString(),
            cooling_code: "usage_limit",
          },
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "xhigh",
            state: "ready",
          },
        ],
      },
      {
        kind: "quick",
        entries: [
          {
            runtime: "codex",
            provider: "codex-subscription",
            provider_kind: "codex_subscription",
            model: "gpt-6.2-sol",
            effort: "low",
            state: "cooling",
            cooling_until: new Date(Date.now() + 95 * 60_000).toISOString(),
            cooling_code: "usage_limit",
          },
          {
            runtime: "claude",
            provider: "claude-subscription",
            provider_kind: "claude_subscription",
            model: "claude-opus-5-5",
            effort: "low",
            state: "ready",
          },
        ],
      },
    ],
  },
]

async function fakeServer(page: Page, extras: ReturnType<typeof profile>[] = []) {
  let profiles = [
    profile("implementer", {
      description:
        "Makes a change in the repository, runs its checks and opens a pull request. The default for any change.",
      version: 2,
      created_at: hours(20),
    }),
    profile("codex-implementer", {
      description:
        "Makes a narrow, well-scoped change in the repository, runs its checks and opens a pull request. Runs on Codex; use implementer for work across many files, refactors and writing tests.",
      runtime: "codex",
      model: "gpt-sol",
      provider: "gateway",
      effort: "high",
      available: false,
      unavailable_reason: "no_node",
      created_at: hours(1),
    }),
    reviewer,
    profile("explorer", {
      description:
        "Investigates code or a question and reports what it found, with file paths; changes nothing.",
      model: "claude-sonnet-5-5",
      provider: "claude-subscription",
      effort: "low",
      version: 2,
    }),
    ...extras,
  ]
  const applied: { name: string; source: string }[] = []

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const one = /^\/profiles\/([^/]+)$/.exec(path)
    if (one && request.method() === "GET") {
      const found = profiles.find((p) => p.name === one[1])

      return found ? json(found) : json({ code: "not_found", message: "no such profile" }, 404)
    }

    // A profile a Bot's workers list names is refused, as the server refuses it (issue #485).
    if (one && request.method() === "DELETE") {
      if (one[1] === "codex-implementer") {
        return json(
          {
            code: "conflict",
            message: `deleting profile ${one[1]}: the workers list of bots vmap names profile ${one[1]}; change them first`,
          },
          409,
        )
      }

      profiles = profiles.filter((p) => p.name !== one[1])

      return route.fulfill({ status: 204 })
    }

    if (one && request.method() === "PUT") {
      const { source } = request.postDataJSON() as { source: string }
      applied.push({ name: one[1]!, source })

      if (source.includes("gpt-sol") && source.includes("runtime: claude")) {
        return json(
          {
            code: "invalid",
            message: "claude cannot run against the provider gateway (model_gateway)",
          },
          422,
        )
      }

      const before = profiles.find((p) => p.name === one[1])
      const stored = {
        ...(before ??
          profile(one[1]!, { description: "Reviews a change, on Codex.", runtime: "codex" })),
        version: (before?.version ?? 0) + 1,
        version_id: `pfv_${one[1]}_new`,
        source,
        created_at: new Date().toISOString(),
      }
      profiles = [...profiles.filter((p) => p.name !== one[1]), stored]

      return json(stored, 201)
    }

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /profiles":
        return json({ data: profiles })
      case "GET /role-routing/chains":
        return json({ roles: roleRoutingChains })
      case "GET /models":
        return json({ data: models })
      case "GET /skills":
        return json({ data: skills })
      case "GET /tools":
        return json({ data: toolFamilies })
      case "GET /profiles/reviewer/memory":
        return json({
          profile: "reviewer",
          memory: "Run make verify before a review.\nLinh wants findings ranked by severity.",
          memory_limit: 2200,
        })
      case "GET /profiles/reviewer/versions":
        return json({
          data: [
            reviewer,
            {
              ...reviewer,
              version: 2,
              version_id: "pfv_reviewer_2",
              created_at: hours(50),
              source: reviewerSource.replace("  effort: xhigh\n", ""),
            },
            {
              ...reviewer,
              version: 1,
              version_id: "pfv_reviewer_1",
              created_at: hours(200),
              source: "name: reviewer\nruntime: claude\n",
            },
          ],
        })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /chats":
      case "GET /questions":
        return json({ data: [] })
      default:
        return json({ code: "not_found", message: "not found" }, 404)
    }
  })

  return applied
}

// Scenario: the owner looks at the agents as cards, then as a table that scrolls inside its box.
test("the agents show as cards and as a table, each saying whether it can run", async ({
  page,
}) => {
  await fakeServer(page)
  await page.goto("/settings/agents")

  await expect(page.getByRole("heading", { name: "Agents", level: 1 })).toBeVisible()
  await expect(page.getByText("The coordinator gives each Task to one of these")).toBeVisible()
  await expect(page.getByRole("article", { name: "codex-implementer" })).toContainText(
    "No machine online has Codex",
  )
  await expect(page.getByRole("article", { name: "reviewer" })).toContainText(
    /Claude Code accounts wait until/,
  )
  await expect(page.getByRole("article", { name: "implementer", exact: true })).toContainText(
    "Can run now",
  )
  // The model its Tasks run while its own cannot be served (issue #1336).
  await expect(page.getByRole("article", { name: "reviewer" })).toContainText(
    "Fallback:claude-subscription/claude-sonnet-5-5",
  )
  await shot(page, "agents-grid")

  // The counts are the View menu's Status group, which filters the cards, as the Machines page's.
  await page.getByRole("button", { name: "View" }).click()
  await page.getByRole("menuitemradio", { name: "Can run (2)" }).click()
  await expect(page.getByRole("menuitemradio", { name: "Cannot run (2)" })).toBeVisible()
  await shot(page, "agents-grid-view-status")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("article")).toHaveCount(2)
  await page.getByRole("button", { name: "View" }).click()
  await page.getByRole("menuitemradio", { name: "All agents" }).click()
  await page.keyboard.press("Escape")

  await page.getByRole("button", { name: "table" }).click()
  await expect(page.getByRole("row", { name: /explorer/ })).toContainText("Low")
  await shot(page, "agents-table")
  // The page itself does not scroll sideways: the table does, inside its box.
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  // On a laptop the table fits without scrolling: its low-value columns start hidden (issue #242).
  const table = page.getByRole("table")
  if (test.info().project.name === "desktop") {
    expect(
      await table.evaluate((t) => t.parentElement!.scrollWidth <= t.parentElement!.clientWidth),
    ).toBe(true)
  }
  await expect(page.getByRole("columnheader", { name: "Version" })).toHaveCount(0)

  // The View menu shows a hidden column, as Beszel's; the menu stays open for the next one.
  await page.getByRole("button", { name: "View" }).click()
  await page.getByRole("menuitemcheckbox", { name: "Version" }).click()
  await expect(page.getByRole("menuitemcheckbox", { name: "Version" })).toBeChecked()
  await shot(page, "agents-table-view")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("columnheader", { name: "Version" })).toBeVisible()
})

// Scenario: the owner opens a role profile, seeing its chains by Task kind instead of a fixed model.
test("a role profile shows routing by Task kind instead of a fixed model", async ({ page }) => {
  await fakeServer(page, [
    profile("architect", {
      description:
        "Whole-system architecture design only; reads references and proposes one design without editing files.",
      runtime: "",
      model: undefined,
      provider: undefined,
      available: undefined,
      source: "name: architect\ndescription: Proposes one architecture without changing files.\n",
    }),
  ])
  await page.goto("/settings/agents")
  const architectCard = page.getByRole("article", { name: "architect" })
  await expect(architectCard).toContainText("Claude Opus 5.5")
  await expect(architectCard).toContainText("Primary")
  await architectCard.scrollIntoViewIfNeeded()
  await shot(page, "agents-architect-list")
  await page.getByRole("link", { name: "architect" }).click()
  await expect(page.getByLabel("Runs on")).toContainText("By Task kind")
  await expect(page.getByLabel("Model", { exact: true })).toHaveCount(0)
  await expect(page.getByTestId("role-routing-chains")).toContainText("Claude Opus 5.5")
  await shot(page, "role-routing-profile")
})

// Scenario (issue #2065): New agent offers "By Task kind" in Runs on for architect, and not for planner.
test("new agent offers By Task kind for architect and not planner", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/agents/new")

  await page.getByLabel("Name").fill("planner")
  await page.getByLabel("Runs on").click()
  await expect(page.getByRole("option", { name: "Claude Code" })).toBeVisible()
  await expect(page.getByRole("option", { name: "By Task kind" })).toHaveCount(0)
  await page.keyboard.press("Escape")

  await page.getByLabel("Name").fill("architect")
  await page.getByLabel("Runs on").click()
  await expect(page.getByRole("option", { name: "By Task kind" })).toBeVisible()
  await shot(page, "new-agent-architect-runs-on")
})

test("an agent opens to its builder, its YAML and its versions", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/agents")
  await page.getByRole("link", { name: "reviewer" }).click()

  await expect(page.getByRole("heading", { name: "reviewer", level: 2 })).toBeVisible()
  await expect(page.getByText("Version 3 · Claude Code")).toBeVisible()
  await expect(page.getByLabel("Name")).toHaveAttribute("readonly", "")
  await expect(page.getByLabel("Model", { exact: true })).toContainText("Claude Opus")
  await expect(page.getByLabel("Model", { exact: true })).toContainText("claude-subscription")
  await expect(
    page.getByRole("group", { name: "Effort" }).getByRole("button", { name: "Extra High" }),
  ).toHaveAttribute("aria-pressed", "true")
  await expect(page.getByRole("button", { name: "Save revision" })).toBeDisabled()
  await shot(page, "agent-builder")

  // Its fallback models, in order, as a Bot's (issue #1336); another model is added and the list is one longer.
  await expect(page.locator("#profile-fallback-1")).toContainText("Claude Sonnet")
  await page.locator("#profile-fallback-add").click()
  await page.getByLabel("Search models").fill("gpt-6.1")
  await page.getByRole("option", { name: /gpt-6\.1-sol/ }).click()
  await expect(page.locator("#profile-fallback-2")).toContainText("codex-subscription")
  await page.locator("#profile-fallback-2").scrollIntoViewIfNeeded()
  await shot(page, "agent-fallbacks")
  await page.getByRole("button", { name: "Remove fallback 2" }).click()
  await expect(page.getByRole("button", { name: "Save revision" })).toBeDisabled()

  // Its skills (issue #21): the one for everyone is on; one is added, then taken away again.
  const everyone = page.getByRole("list", { name: "Skills for everyone" })
  await expect(everyone.getByRole("switch", { name: /pdf/ })).toBeChecked()
  await choose(page, page.getByLabel("Skills", { exact: true }), "review-go")
  await page.getByRole("list", { name: "Skills added" }).scrollIntoViewIfNeeded()
  await shot(page, "agent-skills")
  await page.getByRole("button", { name: "Remove skill review-go" }).click()
  await expect(page.getByRole("button", { name: "Save revision" })).toBeDisabled()

  const tools = page.getByRole("group", { name: "Tools", exact: true })
  await expect(tools.getByLabel("Preset").locator('[data-slot="select-value"]')).toHaveText("Full")
  await tools.getByLabel("Add exceptions").fill("phone")
  await expect(page.getByRole("button", { name: "Save revision" })).toBeEnabled()
  await tools.scrollIntoViewIfNeeded()
  await shot(page, "agent-tools")
  await tools.getByLabel("Add exceptions").clear()
  await expect(page.getByRole("button", { name: "Save revision" })).toBeDisabled()

  await page.getByRole("button", { name: "YAML" }).click()
  // The YAML is in an editor that knows the profile's shape: a key it does not have is marked as it is typed.
  const yaml = page.getByTestId("yaml-editor")
  await expect(yaml.locator(".view-lines")).toContainText(/name:\sreviewer/)
  await expect(yaml.locator(".squiggly-error, .squiggly-warning")).toHaveCount(0)
  await shot(page, "agent-yaml")
  await yaml.locator(".view-lines").click()
  await page.keyboard.press("Control+End")
  await page.keyboard.type("nope: 1")
  await expect(yaml.locator(".squiggly-error, .squiggly-warning").first()).toBeVisible()
  await shot(page, "agent-yaml-error")

  await page.getByRole("button", { name: "versions" }).click()
  await page.getByText("Version 2", { exact: true }).click()
  await expect(page.getByRole("button", { name: "Restore this version" })).toBeVisible()
  await shot(page, "agent-versions")

  // Its memory, which its workers keep across Tasks (issue #21), beside the configuration and not a version.
  await page.getByRole("button", { name: "memory" }).click()
  await expect(page.getByRole("textbox", { name: "Memory" })).toHaveValue(
    "Run make verify before a review.\nLinh wants findings ranked by severity.",
  )
  await expect(page.getByText("72 of 2,200 characters")).toBeVisible()
  await shot(page, "agent-memory")
})

// Scenario (issue #2176): under an agent's memory each entry says when it was last written; an entry kept before dates
// were says it is undated.
test("an agent's memory says when each entry was last written", async ({ page }) => {
  const memory = [
    "Run make verify before a review.",
    "Findings are ranked by severity, the worst first, each with the file and line it is about.",
    "The release branch is cut on Thursdays.",
  ]
  await fakeServer(page)
  await page.route("**/api/v1/profiles/reviewer/memory", (route) =>
    route.fulfill({
      json: {
        profile: "reviewer",
        memory: memory.join("\n"),
        memory_limit: 2200,
        entries: [
          { text: memory[0] },
          { text: memory[1], updated_at: hours(24 * 5) },
          { text: memory[2], updated_at: hours(2) },
        ],
      },
    }),
  )
  await page.goto("/settings/agents/reviewer")
  await page.getByRole("button", { name: "memory" }).click()

  const dates = page.getByRole("region", { name: "Last written" })
  await expect(dates.getByRole("listitem")).toHaveText([
    `undated${memory[0]}`,
    `5d ago${memory[1]}`,
    `2h ago${memory[2]}`,
  ])
  expect(
    await page.evaluate(
      "document.documentElement.scrollWidth <= document.documentElement.clientWidth",
    ),
  ).toBe(true)
  await dates.scrollIntoViewIfNeeded()
  await shot(page, "agent-memory-dates")
})

// Scenario: a change the server refuses stays on the page with the server's reason; a change it takes becomes
// the next version.
test("a refused save says why, and a saved one becomes the next version", async ({ page }) => {
  const applied = await fakeServer(page)
  await page.goto("/settings/agents/reviewer")

  // The model's picker: every provider's models under the provider's name, and a search that narrows them.
  await page.getByLabel("Model", { exact: true }).click()
  const list = page.getByRole("listbox")
  await expect(list.getByRole("option")).toHaveCount(10)
  // The popup fades in; the picture waits for it.
  await expect(page.locator("[data-slot=combobox-content]")).toHaveCSS("opacity", "1")
  await shot(page, "agent-model-open")
  await page.getByLabel("Search models").fill("nothing like this")
  await expect(page.getByText("No models found.")).toBeVisible()
  await shot(page, "agent-model-none")
  await page.getByLabel("Search models").fill("gate sol")
  await expect(list.getByRole("option")).toHaveText(["gpt-sol"])
  await shot(page, "agent-model-search")
  await page.keyboard.press("Enter")
  await expect(page.getByLabel("Model", { exact: true })).toContainText("gpt-sol")
  await page.getByRole("button", { name: "Save revision" }).click()
  await expect(
    page.getByText("claude cannot run against the provider gateway (model_gateway)"),
  ).toBeVisible()
  await shot(page, "agent-refused")

  await page.getByLabel("Model", { exact: true }).click()
  await page.getByRole("option", { name: "sonnet" }).click()
  await page.getByRole("button", { name: "Save revision" }).click()
  await expect(page.getByText("Version 4 · Claude Code")).toBeVisible()
  expect(applied.at(-1)?.source).toContain("  name: claude-sonnet-5-5\n")
})

// Scenario: the owner makes a new agent on Codex.
test("a new agent is made from the builder", async ({ page }) => {
  const applied = await fakeServer(page)
  await page.goto("/settings/agents")
  await page.getByRole("link", { name: "New agent" }).click()

  await page.getByLabel("Name").fill("codex-reviewer")
  await page.getByLabel("Description").fill("Reviews a change made on Claude Code, on Codex.")
  await choose(page, page.getByLabel("Runs on"), "Codex")
  await page.getByLabel("Model", { exact: true }).click()
  await page.getByRole("option", { name: "gpt-sol" }).click()
  await page
    .getByRole("group", { name: "Effort" })
    .getByRole("button", { name: "Extra High" })
    .click()
  await shot(page, "agent-new")

  await page.getByRole("button", { name: "Create profile" }).click()
  await expect(page.getByRole("heading", { name: "codex-reviewer", level: 2 })).toBeVisible()
  expect(applied[0]?.name).toBe("codex-reviewer")
})

// Scenario: the owner makes a second agent like one that exists.
test("an agent is duplicated", async ({ page }) => {
  const applied = await fakeServer(page)
  await page.goto("/settings/agents/reviewer")

  await page.getByRole("link", { name: "Duplicate" }).click()
  await expect(page.getByLabel("Name")).toHaveValue("reviewer-copy")
  await expect(page.getByLabel("Model", { exact: true })).toContainText("Claude Opus")
  await shot(page, "agent-duplicate")

  await page.getByRole("button", { name: "Create profile" }).click()
  await expect(page.getByRole("heading", { name: "reviewer-copy", level: 2 })).toBeVisible()
  expect(applied.at(-1)?.name).toBe("reviewer-copy")
})

// Scenario: the owner deletes an agent from the bottom of its page (issue #485), after a question. One a Bot's
// workers list names is refused and the dialog says why; a deleted one leaves the list.
test("an agent is deleted after a question, unless a Bot names it", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/agents/codex-implementer")

  const removal = page.getByRole("region", { name: "Delete" })
  await removal.scrollIntoViewIfNeeded()
  await expect(removal).toContainText("implementer is always there")
  await shot(page, "agent-delete")

  await removal.getByRole("button", { name: "Delete agent" }).click()
  const refused = page.getByRole("alertdialog")
  await expect(refused).toContainText("Delete codex-implementer?")
  await refused.getByRole("button", { name: "Delete", exact: true }).click()
  await expect(refused).toContainText("names profile codex-implementer; change them first")
  await shot(page, "agent-delete-refused")
  await refused.getByRole("button", { name: "Cancel" }).click()

  await page.goto("/settings/agents/explorer")
  await page.getByRole("button", { name: "Delete agent" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText("New tasks can no longer go to it")
  await shot(page, "agent-delete-confirm")
  await confirm.getByRole("button", { name: "Delete", exact: true }).click()

  await expect(page).toHaveURL(/\/settings\/agents$/)
  await expect(page.getByText("explorer deleted")).toBeVisible()
  await expect(page.getByRole("article", { name: "explorer" })).toHaveCount(0)
  await expect(page.getByRole("article", { name: "reviewer" })).toBeVisible()
})

// Qoder's models as the server lists them (issue #1750): each with the full name Qoder's list gives it.
const qoderModels = [
  { provider: "qoder", name: "cmodel", kind: "qoder", hidden: false, display_name: "Cantus" },
  {
    provider: "qoder",
    name: "qmodel_38max",
    kind: "qoder",
    hidden: false,
    display_name: "Qwen3.8-Max",
  },
  {
    provider: "qoder",
    name: "dfmodel",
    kind: "qoder",
    hidden: false,
    display_name: "DeepSeek-V4-Flash",
  },
]

// Scenario (issue #1750): an agent's model picker lists a Qoder model by the full name Qoder's list gives it, with its
// maker's mark, and the field names the chosen one by it.
for (const theme of ["light", "dark"] as const) {
  test(`an agent's model picker names a Qoder model by its full name in ${theme}`, async ({
    page,
  }) => {
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    await fakeServer(page)
    await page.route("**/api/v1/models", (route) =>
      route.fulfill({ json: { data: [...models, ...qoderModels] } }),
    )
    await page.goto("/settings/agents")
    await page.getByRole("link", { name: "reviewer" }).click()

    const field = page.getByLabel("Model", { exact: true })
    await field.click()
    await page.getByLabel("Search models").fill("qoder")
    await expect(page.getByRole("option").first()).toBeVisible()
    await shot(page, `agents-1750-picker-${theme}`)

    await expect(page.getByRole("option", { name: /Cantus/ })).toContainText("cmodel")
    await page.getByRole("option", { name: /Cantus/ }).click()
    await expect(field).toContainText("Cantus")
    await expect(field.locator("svg:not(.lucide)").first()).toBeVisible()
    await shot(page, `agents-1750-chosen-${theme}`)
  })
}

// Scenario (issue #2021): the Agents page shows each role's broad, narrow and quick routing chains on the cards,
// table and detail page, with model logos and full names, Primary on the first entry, and dimmed unavailable entries
// with Accounts-page reasons. Shots are taken before assertions so the same scenario captures before shots on main.
for (const theme of ["light", "dark"] as const) {
  test(`role-routed agents show their Task-kind chains in ${theme}`, async ({ page }) => {
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    const roleProfiles = [
      profile("implementer", {
        description: "Implements an assigned change, verifies it and opens its pull request.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        version: 2,
        source: "name: implementer\ndescription: Implements an assigned change.\n",
      }),
      profile("architect", {
        description:
          "Reads reference implementations and this repository, then proposes one architecture without changing files.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        source: "name: architect\ndescription: Proposes one architecture without changing files.\n",
      }),
      profile("explorer", {
        description:
          "Answers a standalone question with evidence when the relevant files or cause are not yet known.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        source: "name: explorer\ndescription: Answers a standalone question.\n",
      }),
      profile("reviewer", {
        description:
          "Independently reviews a plan or a pull request against its contract, without making changes.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        source: "name: reviewer\ndescription: Reviews a plan or a pull request.\n",
      }),
    ]
    await fakeServer(page)
    await page.route("**/api/v1/profiles", (route) =>
      route.fulfill({ json: { data: roleProfiles } }),
    )
    for (const p of roleProfiles) {
      await page.route(`**/api/v1/profiles/${p.name}`, (route) => route.fulfill({ json: p }))
    }

    await page.goto("/settings/agents")
    await expect(page.getByRole("article", { name: "implementer" })).toBeVisible()
    await expect(page.getByText("Something went wrong")).toHaveCount(0)
    await shot(page, `agents-2021-grid-${theme}`)

    const implCard = page.getByRole("article", { name: "implementer" })
    await expect(implCard.getByRole("region", { name: "Broad chain" })).toContainText(
      "Claude Opus 5.5",
    )
    await expect(implCard.getByRole("region", { name: "Broad chain" })).toContainText("Primary")
    await expect(implCard.getByRole("region", { name: "Broad chain" })).toContainText(
      /Usage limit, resets /,
    )
    await expect(implCard.getByRole("region", { name: "Narrow chain" })).toContainText("Cantus")
    await expect(implCard.getByRole("region", { name: "Quick chain" })).toContainText(
      "DeepSeek V4.1 Flash 1017",
    )
    await expect(implCard.getByRole("region", { name: "Quick chain" })).not.toContainText(
      "deepseek-v4.1-flash",
    )
    await expect(implCard.getByRole("region", { name: "Quick chain" })).toContainText("Off")
    await expect(implCard.getByRole("region", { name: "Quick chain" })).toContainText("No account")
    await expect(implCard).not.toContainText("Role routing")
    // Each entry shows its own effort beside its model (issue #2155): the architect's Opus at Extra High, and the
    // Antigravity variant Gemini 4 Neon Medium at the Medium its name states, under a heading that names no effort.
    const archBroad = page
      .getByRole("article", { name: "architect" })
      .getByRole("region", { name: "Broad chain" })
    await expect(archBroad.getByTestId("entry-effort")).toHaveText([
      "Extra High effort",
      "Medium effort",
      "Extra High effort",
    ])
    await expect(archBroad.getByRole("heading")).toHaveText("Broad")
    await expect(
      implCard.getByRole("region", { name: "Quick chain" }).getByTestId("entry-effort"),
    ).toHaveText(["Low effort", "Low effort"])
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )

    // Table view shows each kind's primary model and stays within desktop width without horizontal scroll.
    await page.getByRole("button", { name: "table" }).click()
    await expect(page.getByRole("row", { name: /implementer/ })).toBeVisible()
    // On a phone the table scrolls sideways and the Model column starts off screen: bring the architect's model and
    // its effort (issue #2155) into view before the picture, as the owner would scroll to read it.
    const archEffort = page
      .getByRole("row", { name: /architect/ })
      .getByTestId("entry-effort")
      .first()
    await archEffort.evaluate((el) =>
      el.scrollIntoView({ inline: "center", block: "nearest", behavior: "instant" }),
    )
    await expect(archEffort).toBeInViewport()
    await shot(page, `agents-2021-table-${theme}`)
    await expect(page.getByRole("row", { name: /implementer/ })).toContainText("Claude Opus 5.5")
    await expect(
      page.getByRole("row", { name: /architect/ }).getByTestId("entry-effort"),
    ).toHaveText(["Extra High", "Extra High", "Low"])
    await expect(page.getByRole("row", { name: /implementer/ })).not.toContainText("Role routing")
    if (test.info().project.name === "desktop") {
      expect(
        await page
          .getByRole("table")
          .evaluate((t) => t.parentElement!.scrollWidth <= t.parentElement!.clientWidth),
      ).toBe(true)
    }

    // Detail page shows the role's three chains read-only.
    await page.getByRole("link", { name: "implementer" }).click()
    await expect(page.getByRole("heading", { name: "implementer", level: 2 })).toBeVisible()
    await expect(page.getByText("Something went wrong")).toHaveCount(0)
    await page
      .getByLabel("Runs on")
      .evaluate((el) => el.scrollIntoView({ block: "start", behavior: "instant" }))
    await shot(page, `agents-2021-detail-${theme}`)

    const detail = page.getByTestId("role-routing-chains")
    await expect(detail.getByRole("region", { name: "Broad chain" })).toContainText(
      "claude-subscription",
    )
    await expect(
      detail.getByRole("region", { name: "Broad chain" }).getByTestId("entry-effort"),
    ).toHaveText(["Medium effort", "Medium effort"])
    await expect(detail.getByRole("region", { name: "Narrow chain" })).toContainText("Cantus")
    await expect(detail.getByRole("region", { name: "Quick chain" })).toContainText(
      "DeepSeek V4.1 Flash 1017",
    )
    await expect(detail.getByRole("region", { name: "Quick chain" })).not.toContainText(
      "deepseek-v4.1-flash",
    )
    await expect(detail.getByRole("region", { name: "Quick chain" })).toContainText("No account")
    await expect(page.getByText(/hypomnema roles routing-apply/)).toBeVisible()
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )
  })

  test(`role routing detail loading, error, empty and new-agent By Task kind states in ${theme}`, async ({
    page,
  }) => {
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    const implProfile = profile("implementer", {
      description: "Implements an assigned change, verifies it and opens its pull request.",
      runtime: "",
      model: undefined,
      provider: undefined,
      available: undefined,
      version: 2,
      source: "name: implementer\ndescription: Implements an assigned change.\n",
    })
    await fakeServer(page)
    await page.route("**/api/v1/profiles/implementer", (route) =>
      route.fulfill({ json: implProfile }),
    )

    // Loading state: /role-routing/chains stays in flight while the profile page is open.
    let releaseLoading: (() => void) | undefined
    const loadingDone = new Promise<void>((resolve) => {
      releaseLoading = resolve
    })
    await page.route("**/api/v1/role-routing/chains", async (route) => {
      await loadingDone
      await route.fulfill({ json: { roles: roleRoutingChains } })
    })
    await page.goto("/settings/agents/implementer")
    await expect(page.getByRole("heading", { name: "implementer", level: 2 })).toBeVisible()
    await expect(page.getByText("Loading role routing…")).toBeVisible()
    await page
      .getByLabel("Runs on")
      .evaluate((el) => el.scrollIntoView({ block: "start", behavior: "instant" }))
    await shot(page, `agents-2021-detail-loading-${theme}`)
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )
    releaseLoading?.()
    await expect(page.getByTestId("role-routing-chains")).toBeVisible()

    // Error state: /role-routing/chains fails with 500.
    await page.unroute("**/api/v1/role-routing/chains")
    await page.route("**/api/v1/role-routing/chains", (route) =>
      route.fulfill({
        status: 500,
        contentType: "application/json",
        body: JSON.stringify({ code: "internal", message: "database unavailable" }),
      }),
    )
    await page.goto("/settings/agents/implementer")
    await expect(page.getByText("Couldn't load role routing.")).toBeVisible()
    await page
      .getByLabel("Runs on")
      .evaluate((el) => el.scrollIntoView({ block: "start", behavior: "instant" }))
    await shot(page, `agents-2021-detail-error-${theme}`)
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )

    // Empty state: DB has no stored role routing yet (returns roles: []).
    await page.unroute("**/api/v1/role-routing/chains")
    await page.route("**/api/v1/role-routing/chains", (route) =>
      route.fulfill({ json: { roles: [] } }),
    )
    await page.goto("/settings/agents/implementer")
    await expect(page.getByText("No routing chains found for this role.")).toBeVisible()
    await page
      .getByLabel("Runs on")
      .evaluate((el) => el.scrollIntoView({ block: "start", behavior: "instant" }))
    await shot(page, `agents-2021-detail-empty-${theme}`)
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )

    // Fresh-DB default chain (before any routing-apply save): matches shipped role_routing.yaml on all four roles.
    const opusFirst = [
      {
        runtime: "claude",
        provider: "claude-subscription",
        provider_kind: "claude_subscription",
        model: "claude-opus-5-5",
        state: "no_account",
      },
      {
        runtime: "codex",
        provider: "codex-subscription",
        provider_kind: "codex_subscription",
        model: "gpt-6.2-sol",
        state: "no_account",
      },
    ]
    const flashTrial = [
      {
        runtime: "claude",
        provider: "claude-subscription",
        provider_kind: "claude_subscription",
        model: "claude-sonnet-5-5",
        state: "no_account",
      },
      {
        runtime: "omp",
        provider: "opencode-go",
        provider_kind: "opencode_go",
        model: "deepseek-v4.1-flash",
        display_name: "DeepSeek V4.1 Flash 1017",
        state: "no_account",
      },
      {
        runtime: "omp",
        provider: "opencode-go",
        provider_kind: "opencode_go",
        model: "glm-5.3-flash",
        display_name: "GLM-5.3-Flash",
        state: "no_account",
      },
    ]
    // Each entry carries its own effort (issue #2155): the role's default, normalized to what the model takes.
    // lacks names a model's own level where it lacks the default; "" where it takes none at or below it.
    const at = <T extends { model: string }>(
      entries: T[],
      effort: string,
      lacks: Record<string, string> = {},
    ) =>
      entries.map((e) => {
        const level = lacks[e.model] ?? effort
        return level ? { ...e, effort: level } : e
      })
    const hy4 = {
      runtime: "omp",
      provider: "opencode-go",
      provider_kind: "opencode_go",
      model: "hy4-flash-free",
      display_name: "Hy4 flash Free",
      state: "no_account",
    }
    const reviewChain = [opusFirst[1], opusFirst[0], flashTrial[1], hy4]
    const defaultRoleRoutingChains = [
      {
        role: "implementer",
        chains: [
          { kind: "broad", entries: at(opusFirst, "medium") },
          { kind: "narrow", entries: at([opusFirst[1], opusFirst[0]], "medium") },
          { kind: "quick", entries: at(flashTrial, "low") },
        ],
      },
      {
        role: "architect",
        chains: [
          { kind: "broad", entries: at(opusFirst, "xhigh") },
          { kind: "narrow", entries: at(opusFirst, "xhigh") },
          { kind: "quick", entries: at(opusFirst, "low") },
        ],
      },
      {
        role: "explorer",
        chains: (["broad", "narrow", "quick"] as const).map((kind) => ({
          kind,
          entries: at(flashTrial, "low"),
        })),
      },
      {
        role: "reviewer",
        chains: [
          {
            kind: "broad",
            entries: at(reviewChain, "xhigh", {
              "deepseek-v4.1-flash": "high",
              "hy4-flash-free": "high",
            }),
          },
          {
            kind: "narrow",
            entries: at(reviewChain, "xhigh", {
              "deepseek-v4.1-flash": "high",
              "hy4-flash-free": "high",
            }),
          },
          { kind: "quick", entries: at(reviewChain, "low", { "hy4-flash-free": "" }) },
        ],
      },
    ]
    const defaultRoleProfiles = [
      implProfile,
      profile("architect", {
        description:
          "Reads reference implementations and this repository, then proposes one architecture without changing files.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        source: "name: architect\ndescription: Proposes one architecture without changing files.\n",
      }),
      profile("explorer", {
        description:
          "Answers a standalone question with evidence when the relevant files or cause are not yet known.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        source: "name: explorer\ndescription: Answers a standalone question.\n",
      }),
      profile("reviewer", {
        description:
          "Independently reviews a plan or a pull request against its contract, without making changes.",
        runtime: "",
        model: undefined,
        provider: undefined,
        available: undefined,
        source: "name: reviewer\ndescription: Reviews a plan or a pull request.\n",
      }),
    ]
    await page.unroute("**/api/v1/role-routing/chains")
    await page.route("**/api/v1/profiles", (route) =>
      route.fulfill({ json: { data: defaultRoleProfiles } }),
    )
    await page.route("**/api/v1/role-routing/chains", (route) =>
      route.fulfill({ json: { roles: defaultRoleRoutingChains } }),
    )
    await page.goto("/settings/agents")
    const freshImpl = page.getByRole("article", { name: "implementer" })
    await expect(freshImpl.getByRole("region", { name: "Quick chain" })).toContainText(
      "DeepSeek V4.1 Flash 1017",
    )
    await expect(freshImpl.getByRole("region", { name: "Quick chain" })).toContainText(
      "GLM-5.3-Flash",
    )
    await expect(page.getByRole("article", { name: "architect" })).toContainText("Claude Opus 5.5")
    await shot(page, `agents-2021-default-chain-${theme}`)
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )

    // New agent form when choosing a role name and "By Task kind".
    await page.unroute("**/api/v1/role-routing/chains")
    await page.route("**/api/v1/role-routing/chains", (route) =>
      route.fulfill({ json: { roles: roleRoutingChains } }),
    )
    await page.goto("/settings/agents/new")
    await expect(page.getByRole("heading", { name: "New agent", level: 2 })).toBeVisible()
    await page.getByLabel("Name").fill("implementer")
    await choose(page, page.getByLabel("Runs on"), "By Task kind")
    await expect(page.getByTestId("role-routing-chains")).toContainText("Claude Opus 5.5")
    await expect(page.getByTestId("role-routing-chains")).toContainText("DeepSeek V4.1 Flash 1017")
    await page
      .getByLabel("Runs on")
      .evaluate((el) => el.scrollIntoView({ block: "start", behavior: "instant" }))
    await shot(page, `agents-2021-new-by-kind-${theme}`)
    expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
      true,
    )
  })
}
