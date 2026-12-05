import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// The Team page, built, against a fake client API, on a phone and a desktop: the Bots, the machines their work
// runs on, the links between them, and who hands work to whom.
// UI_THEME picks the theme of the pictures UI_CHECK keeps.

test.beforeEach(async ({ page }) => {
  const theme = process.env.UI_THEME
  if (theme) await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
})

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

const bot = (name: string, model?: string) => ({
  id: name,
  main: name === "coordinator",
  name,
  model,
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
})

const bots = [
  bot("coordinator", "gpt-6.1-sol"),
  { ...bot("key-check", "claude-sonnet-5-5"), main_chat: "cht_5" },
  bot("researcher"),
  bot("reporter", "claude-opus-5-5"),
]

const chat = (id: string, name: string, title: string, m: object = {}) => ({
  id,
  title,
  bot: name,
  working: false,
  coordinator: true,
  created_at: ago(3600),
  updated_at: ago(600),
  ...m,
})

const chats = [
  chat("cht_1", "coordinator", "Add a /health page", { working: true, updated_at: ago(30) }),
  chat("cht_2", "key-check", "Rotate the staging key"),
  chat("cht_3", "researcher", "Read the release notes", { coordinator: false }),
  chat("cht_4", "reporter", "Weekly usage summary", { updated_at: ago(7200) }),
]

const run = (id: string, objective: string, m: object = {}) => ({
  id,
  objective,
  status: "open",
  created_by: "pi",
  repo: "kl3inIT/hypomnema",
  created_at: ago(900),
  updated_at: ago(900),
  ...m,
})

const runs = [
  run("run_1", "Add a /health page to the control plane", { bot: "coordinator", chat_id: "cht_1" }),
  run("run_2", "Fix the header layout", {
    bot: "coordinator",
    chat_id: "cht_1",
    created_at: ago(400),
  }),
  run("run_3", "Weekly usage summary", {
    bot: "reporter",
    chat_id: "cht_4",
    status: "finished",
    created_at: ago(9000),
  }),
  // A Run made from the command line belongs to no Bot: its work shows on its machine, with no link.
  run("run_4", "Decide the /health access", { created_at: ago(300) }),
]

const dispatch = (id: string, task: string, node: string, m: object = {}) => ({
  id,
  task_id: task,
  node_id: node,
  status: "running",
  epoch: 1,
  created_at: ago(100),
  updated_at: ago(10),
  started_at: ago(94),
  ...m,
})

const task = (id: string, runId: string, spec: string, m: object = {}) => ({
  id,
  run_id: runId,
  position: 1,
  profile: "implementer",
  runtime: "claude",
  spec,
  status: "running",
  failure_count: 0,
  created_at: ago(300),
  updated_at: ago(10),
  ...m,
})

const tasks = [
  task("tsk_1", "run_1", "Cover /health with an end-to-end test", {
    latest_dispatch: dispatch("dsp_1", "tsk_1", "nod_1", {
      activity: "Bash: go test ./internal/e2e/",
    }),
  }),
  task("tsk_2", "run_2", "Move the counts into the View menu", {
    profile: "codex-implementer",
    runtime: "codex",
    latest_dispatch: dispatch("dsp_2", "tsk_2", "nod_3", {
      started_at: ago(362),
      activity: "Edit web/src/features/machines/columns-menu.tsx",
    }),
  }),
  task("tsk_3", "run_4", "Decide whether /health needs a login", {
    latest_dispatch: dispatch("dsp_3", "tsk_3", "nod_3", { waiting_since: ago(240) }),
  }),
  task("tsk_4", "run_3", "Summarise the week's usage", {
    profile: "explorer",
    status: "succeeded",
    finished_at: ago(7200),
    latest_dispatch: dispatch("dsp_4", "tsk_4", "nod_2", { status: "succeeded" }),
  }),
]

// A review held after its chain of models was tried (issue #1424): its own model rests, the next is the author's
// vendor, and the last two rest too. Made-up times.
const held1424 = task("tsk_5", "run_1", "Review the /health handler", {
  profile: "reviewer",
  runtime: undefined,
  status: "ready",
  waiting_reason:
    "no account free for codex-subscription/gpt-6.2-sol until 2026-12-03T15:05:14Z\n" +
    "claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)\n" +
    "opencode-go/deepseek-v4.1-flash: no account free until 2026-12-04T00:00:00Z\n" +
    "opencode-go/hy4-flash-free: waits for the first answer to another Task's request",
})

// A Task pinned to Codex, limited with no wait the gateway stored for its model: it says the generic accounts_cooling,
// then when Codex is tried again (issue #1424, review of PR #1771). Made-up time.
const retry1424 = task("tsk_6", "run_1", "Fix the flaky /health test", {
  runtime: "codex",
  kind: "narrow",
  status: "ready",
  waiting_reason:
    "accounts_cooling\ncodex-subscription/gpt-6.2-sol: tried again at 2026-11-07T09:01:00Z",
})

const asked = {
  id: "qst_1",
  dispatch_id: "dsp_3",
  task_id: "tsk_3",
  run_id: "run_4",
  mode: "wait",
  addressed_to: "owner",
  text: "Should /health be public or behind a login?",
  options: [{ label: "Public" }, { label: "Behind a login" }],
  status: "open",
  created_at: ago(240),
}

const approval = {
  id: "apr_1",
  integration: "google",
  label: "work",
  action: "drive.share",
  action_name: "Share a file",
  asked_by: "pi",
  chat_id: "cht_2",
  title: "Share a file: staging.env",
  payload: [],
  status: "pending",
  used: false,
  created_at: ago(120),
}

const node = (id: string, name: string, m: object = {}) => ({
  id,
  name,
  status: "active",
  max_dispatches: 2,
  reserved: { cpu_millis: 0, memory_bytes: 0 },
  allocatable: { cpu_millis: 0, memory_bytes: 0 },
  requested: { cpu_millis: 0, memory_bytes: 0 },
  runtimes: [],
  connected: true,
  active: 0,
  created_at: ago(86400 * 10),
  last_seen_at: ago(5),
  ...m,
})

const nodes = [
  node("nod_1", "kdlstc-dev", { active: 1 }),
  node("nod_2", "aioffice-app"),
  node("nod_3", "stc-hy-app", { active: 2 }),
  node("nod_4", "gpu-box", { status: "drained" }),
  node("nod_5", "elitex", { connected: false, last_seen_at: ago(2 * 86400) }),
]

const item = (seq: number, m: object) => ({ seq, kind: "message", created_at: ago(60), ...m })

// What the worker of tsk_1 said and did so far.
const transcript = [
  item(1, { text: "I will look at the existing end-to-end tests first." }),
  item(2, { kind: "tool_call", call_id: "c1", tool: "Grep", input: { pattern: "TestNode" } }),
  item(3, { kind: "tool_result", call_id: "c1", text: "internal/e2e/node_test.go:264" }),
  item(4, {
    kind: "tool_call",
    call_id: "c2",
    tool: "Read",
    input: { file_path: "internal/e2e/node_test.go" },
  }),
  item(5, { kind: "tool_result", call_id: "c2", text: "package e2e" }),
  item(6, {
    kind: "tool_call",
    call_id: "c3",
    tool: "Edit",
    input: {
      file_path: "internal/e2e/health_test.go",
      old_string: "t.Skip()",
      new_string: 'resp := get(t, "/health")\nrequire.Equal(t, 200, resp.StatusCode)',
    },
  }),
  item(7, { kind: "tool_result", call_id: "c3", text: "edited" }),
  item(8, {
    kind: "tool_call",
    call_id: "c4",
    tool: "Bash",
    input: { command: "go test ./internal/e2e/" },
  }),
  item(9, { kind: "tool_result", call_id: "c4", text: "FAIL TestHealth: got 404", failed: true }),
  item(10, {
    kind: "tool_call",
    call_id: "c5",
    tool: "Bash",
    input: { command: "CGO_ENABLED=0 go build ./cmd/hypomnema" },
  }),
]

// What the worker of tsk_1 asked to do with the owner's Google account, held for his approval.
const held = {
  id: "apr_2",
  integration: "google",
  label: "work",
  action: "drive.share",
  action_name: "Share a file",
  asked_by: "worker",
  dispatch_id: "dsp_1",
  task_id: "tsk_1",
  run_id: "run_1",
  title: "Share a file: Release notes v0.6.docx",
  payload: [
    { label: "emailAddress", value: "team@example.com" },
    { label: "role", value: "commenter" },
    { label: "type", value: "group" },
  ],
  status: "pending",
  used: false,
  created_at: ago(60),
}

// What the fake server was sent: the answers to questions, decisions on held requests, live messages, and rewinds.
type Sent = { answers: unknown[]; decisions: unknown[]; messages: unknown[]; rewinds: unknown[] }

async function fakeServer(
  page: Page,
  start: {
    bots?: object[]
    held?: boolean
    waiting?: boolean
    checkpoints?: boolean
    diff?: boolean
  } = {},
): Promise<Sent> {
  const sent: Sent = { answers: [], decisions: [], messages: [], rewinds: [] }
  let pending = start.held ? [held] : []
  const liveNotices: object[] = []
  let nextSeq = transcript.length + 1
  let task4Checkpoints = start.checkpoints
    ? [
        {
          id: 1,
          task_id: "tsk_4",
          dispatch_id: "dsp_4",
          phase: "pre",
          ref_name: "refs/hypomnema/checkpoints/tsk_4/dsp_4/pre",
          commit_oid: "11111111aaaa",
          head_oid: "00000000aaaa",
          status: "ready",
          created_at: ago(7300),
        },
        {
          id: 2,
          task_id: "tsk_4",
          dispatch_id: "dsp_4",
          phase: "post",
          ref_name: "refs/hypomnema/checkpoints/tsk_4/dsp_4/post",
          commit_oid: "22222222bbbb",
          head_oid: "00000000bbbb",
          status: "ready",
          created_at: ago(7200),
        },
      ]
    : []

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (path) {
      case "/me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "/bots":
        return json({ data: start.bots ?? bots })
      case "/chats":
        return json({ data: start.bots ? [] : chats })
      case "/approvals": {
        const task = url.searchParams.get("task_id")

        return json({ data: task ? pending.filter((a) => a.task_id === task) : [approval] })
      }
      case `/approvals/${held.id}/decision`:
        sent.decisions.push(route.request().postDataJSON())
        pending = []

        return json({ ...held, status: "approved", scope: "session" })
      case "/tasks":
        return json({
          data: start.waiting ? [...tasks, held1424, retry1424] : tasks,
          runs,
          after: 5,
        })
      case "/questions":
        return json({ data: sent.answers.length ? [] : [asked] })
      case `/questions/${asked.id}/answer`:
        sent.answers.push(route.request().postDataJSON())

        return json({ ...asked, status: "answered" })
      case "/nodes":
        return json({ data: nodes })
      case "/profiles":
        return json({ data: [] })
      case "/tasks/tsk_1/diff": {
        if (!start.diff) {
          return json({
            base_ref: "main",
            head_ref: "HEAD",
            patch: "",
            truncated: false,
            incomplete: false,
            files: [],
          })
        }
        const metadataOnly = url.searchParams.get("metadata_only") === "true"
        const healthPatch = [
          "diff --git a/internal/health.go b/internal/health.go",
          "--- a/internal/health.go",
          "+++ b/internal/health.go",
          "@@ -10,4 +10,5 @@ func HealthHandler(w http.ResponseWriter, r *http.Request) {",
          " \tif r.Method != http.MethodGet {",
          "-\t\tw.WriteHeader(http.StatusMethodNotAllowed)",
          '+\t\thttp.Error(w, "method not allowed", http.StatusMethodNotAllowed)',
          "+\t\treturn",
          " \t}",
          " \tw.WriteHeader(http.StatusOK)",
        ].join("\n")

        return json({
          base_ref: "main",
          head_ref: "HEAD",
          patch: metadataOnly ? "" : healthPatch,
          truncated: false,
          incomplete: false,
          files: [
            {
              path: "internal/health.go",
              change_type: "change",
              additions: 2,
              deletions: 1,
              binary: false,
            },
          ],
        })
      }
      case "/tasks/tsk_1/messages": {
        const body = route.request().postDataJSON() as {
          body: string
          mode?: string
          client_msg_id?: string
        }
        sent.messages.push(body)
        liveNotices.push(item(nextSeq++, { kind: "notice", text: body.body }))

        return json(
          {
            seq: sent.messages.length,
            id: `msg_${sent.messages.length}`,
            task_id: "tsk_1",
            dispatch_id: "dsp_1",
            sender_kind: "owner",
            body: body.body,
            mode: body.mode ?? "auto",
            status: "pending",
            client_msg_id: body.client_msg_id,
            created_at: new Date().toISOString(),
          },
          201,
        )
      }
      case "/runs":
        return json({ data: runs })
      case "/tasks/tsk_4/checkpoints":
        return json({ data: task4Checkpoints })
      case "/tasks/tsk_4/checkpoints/2/diff":
        return json({
          from_checkpoint_id: 1,
          to_checkpoint_id: 2,
          patch: "diff --git a/summary.md b/summary.md\n+Weekly usage report\n",
          truncated: false,
          files: [{ path: "summary.md", additions: 1, deletions: 0, binary: false }],
        })
      case "/tasks/tsk_4/rewind": {
        const body = route.request().postDataJSON() as { checkpoint_id: number }
        sent.rewinds.push(body)
        const target =
          task4Checkpoints.find((c) => c.id === body.checkpoint_id) ?? task4Checkpoints[0]
        const undoCheckpoint = {
          id: Math.max(...task4Checkpoints.map((c) => c.id)) + 1,
          task_id: "tsk_4",
          dispatch_id: "dsp_4",
          phase: "pre_rewind",
          ref_name: `refs/hypomnema/checkpoints/tsk_4/rwd_${sent.rewinds.length}/pre-rewind`,
          commit_oid: "99999999cccc",
          head_oid: target.head_oid,
          status: "ready",
          created_at: new Date().toISOString(),
        }
        task4Checkpoints = [
          ...task4Checkpoints.map((c) => (c.id > target.id ? { ...c, status: "stale" } : c)),
          undoCheckpoint,
        ]
        return json({
          task_id: "tsk_4",
          target_checkpoint: target,
          undo_checkpoint: undoCheckpoint,
          already_pushed: true,
        })
      }
      case "/dispatches/dsp_1/items":
        if (url.searchParams.has("before")) return json({ data: transcript, has_more: false })
        if (liveNotices.length > 0) {
          return json({ data: liveNotices.splice(0), has_more: false })
        }
        await new Promise((resolve) => setTimeout(resolve, 200))
        if (liveNotices.length > 0) {
          return json({ data: liveNotices.splice(0), has_more: false })
        }
        return json({ data: [], has_more: false })
      case "/dispatches/dsp_4/items":
        return json({ data: [], has_more: false })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        if (/^\/tasks\/[^/]+\/checkpoints$/.test(path)) {
          return json({ data: [] })
        }
        if (/^\/tasks\/[^/]+\/diff$/.test(path)) {
          return json({
            base_ref: "main",
            head_ref: "HEAD",
            patch: "",
            truncated: false,
            incomplete: false,
            files: [],
          })
        }
        return json({ code: "not_found", message: "not found" }, 404)
    }
  })

  return sent
}

// Scenario: the owner opens the Team page. Each Bot says in words what it is doing and why; each machine lists
// the work it runs; a live link joins a Bot to the machines its work runs on; under the map, the question that
// waits for the owner comes first, then who hands work to whom.
test("the Team page shows the Bots, their machines and who hands work to whom", async ({
  page,
}) => {
  await fakeServer(page)
  await page.goto("/team")

  await expect(page.getByRole("heading", { name: "Team", level: 1 })).toBeVisible()
  const map = page.getByRole("application", { name: "Team map" })
  const card = (name: string) => map.getByTestId("team-bot").filter({ hasText: name })
  await expect(card("coordinator")).toContainText("Working")
  await expect(card("coordinator")).toContainText("2 Tasks running on 2 machines")
  await expect(card("key-check")).toContainText("Waiting for you")
  await expect(card("key-check")).toContainText("An action waits for your approval")
  await expect(card("researcher")).toContainText("No signal")
  await expect(card("reporter")).not.toContainText(/Working|Waiting|No signal/)

  const machine = (name: string) => map.getByTestId("team-machine").filter({ hasText: name })
  await expect(machine("kdlstc-dev")).toContainText("1 of 2")
  await expect(machine("kdlstc-dev")).toContainText("Bash: go test ./internal/e2e/")
  await expect(machine("stc-hy-app")).toContainText("Waiting for an answer · 4m")
  await expect(machine("aioffice-app")).toContainText("–")
  await expect(machine("gpu-box")).toContainText("Drained")
  await expect(map.getByTestId("team-link")).toHaveCount(2)

  await shot(page, "team")

  // Under the map, closed at first as OpenMausBot's, the question to the owner comes first.
  await page.getByText("Who hands work to whom · 4").click()
  const list = page.getByRole("list", { name: "Who hands work to whom" })
  const rows = list.getByTestId("team-handoff")
  await expect(rows.nth(0)).toContainText("Needs you")
  await expect(rows.nth(0)).toContainText("implementer asks:")
  await expect(rows.nth(1)).toContainText("Running")
  await expect(rows.filter({ hasText: "reporter" })).toContainText("Done")
  await expect(rows.filter({ hasText: "codex-implementer" })).toContainText(/6m 0\ds/)
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  await shot(page, "team-list")

  // The toolbar zooms and fits, never past 100%.
  await page.getByRole("button", { name: "Zoom in" }).click()
  await page.getByRole("button", { name: "Fit", exact: true }).click()
  const percent = Number(
    (await page.getByRole("button", { name: "Fit to view" }).innerText()).replace("%", ""),
  )
  expect(percent).toBeLessThanOrEqual(100)
})

// Scenario: a Task's line on a machine opens its panel over the map, the other cards fade, and Escape returns.
test("a Task on a machine opens its panel over the map", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/team")

  await page.getByTestId("team-work").filter({ hasText: "Cover /health" }).click()
  await expect(page).toHaveURL(/task=tsk_1/)
  const panel = page.getByRole("dialog")
  await expect(
    panel.getByRole("heading", { name: "Cover /health with an end-to-end test" }),
  ).toBeVisible()
  await expect(panel.getByRole("log", { name: "Transcript" })).toContainText(
    "I will look at the existing end-to-end tests first.",
  )
  // Its machine comes into view beside the panel, without zooming.
  const machine = page.getByTestId("team-machine").filter({ hasText: "kdlstc-dev" })
  await expect
    .poll(async () => {
      const card = await machine.boundingBox()
      const side = await panel.boundingBox()

      return !!card && !!side && (side.x < 200 || card.x + card.width <= side.x)
    })
    .toBe(true)
  await shot(page, "team-task-panel")

  await page.keyboard.press("Escape")
  await expect(panel).toBeHidden()
  await expect(page).not.toHaveURL(/task=/)
})

// Scenario: a worker asks the owner. Its Task opens from the URL, the owner reads the whole question and answers
// it in the panel. The Run, made from the command line, has no chat, so the panel only names it.
test("the owner answers a worker in its Task's panel", async ({ page }) => {
  const sent = await fakeServer(page)
  await page.goto("/team?task=tsk_3")

  const panel = page.getByRole("dialog")
  await expect(
    panel.getByRole("heading", { name: "Decide whether /health needs a login" }),
  ).toBeVisible()
  await expect(panel).toContainText("Decide the /health access")
  await expect(panel.getByRole("link", { name: /Open Run/ })).toHaveCount(0)

  await panel.getByText("Behind a login", { exact: true }).click()
  await expect(panel.getByRole("radio", { name: "Behind a login" })).toBeChecked()
  await panel.getByRole("button", { name: "Send answer" }).click()
  await expect.poll(() => sent.answers).toEqual([{ option: 1 }])
})

// Scenario: a running worker's Task names its Run; the Run opens in the chat that started it.
test("a Task's Run opens in its chat", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/team?task=tsk_1")

  await page
    .getByRole("dialog")
    .getByRole("link", { name: "Open Run Add a /health page to the control plane in its chat" })
    .click()
  await expect(page).toHaveURL(/\/chats\/cht_1$/)
})

// Scenario: a running worker asked to share a file from the owner's Drive, and the request is held. Its Task
// shows what would be shared and with whom, above the transcript. The owner approves sharing for the rest of the
// Run from the card's menu, and the card goes.
test("the owner approves what a worker asked to do with an account", async ({ page }) => {
  const sent = await fakeServer(page, { held: true })
  await page.goto("/team?task=tsk_1")

  const panel = page.getByRole("dialog")
  const card = panel.getByRole("region", {
    name: "Approval needed: Share a file: Release notes v0.6.docx",
  })
  await expect(card).toContainText("team@example.com")
  await expect(card).toContainText("google:work · Share a file · asked by worker")
  // The request's own field names read as words.
  await expect(card.getByRole("term")).toHaveText(["Email address", "Role", "Type"])
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  await shot(page, "task-approval")

  // Approving for the rest of the Run waits in the menu beside Decline and Approve.
  await card.getByRole("button", { name: "More approval options" }).click()
  await shot(page, "task-approval-menu")
  await page.getByRole("menuitem", { name: "Approve for this Run" }).click()
  await expect(card).toHaveCount(0)
  expect(sent.decisions).toEqual([{ decision: "approve_session" }])
})

// Scenario: a worker is running. Its Task opens at the transcript, where its last steps are in view; the reads and
// searches fold into one line, an edit says how much it changed, and a failed step opens to what it printed.
test("a running worker's transcript is read in its Task's panel", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/team?task=tsk_1")

  const log = page.getByRole("dialog").getByRole("log", { name: "Transcript" })
  await expect(log).toContainText("I will look at the existing end-to-end tests first.")
  await shot(page, "task-panel")
  await expect(log.getByRole("button", { name: /Read 1 file, ran 1 search/ })).toBeVisible()
  await expect(
    log.getByRole("button", { name: /Edit internal\/e2e\/health_test\.go/ }),
  ).toContainText("+2 -1")

  await log.getByRole("button", { name: /go test \.\/internal\/e2e\// }).click()
  await expect(log).toContainText("FAIL TestHealth: got 404")
})

// Scenario: a review waits after its chain of models was tried (issue #1424). Its panel says its own model's wait
// first, as before, then why each other model of its chain cannot run, each on a line of its own, wrapped to the
// panel's width on a phone.
test("a Task held on its chain says why each model cannot run", async ({ page }) => {
  await fakeServer(page, { waiting: true })
  await page.goto("/team?task=tsk_5")

  const panel = page.getByRole("dialog")
  await expect(panel.getByRole("heading", { name: "Review the /health handler" })).toBeVisible()
  await expect(panel).toContainText(
    "Waiting: no account free for codex-subscription/gpt-6.2-sol until 2026-12-03T15:05:14Z",
  )
  await page.waitForTimeout(300)
  await shot(page, "task-chain-wait")

  const lines = panel.getByRole("list").filter({ hasText: "opencode-go/deepseek-v4.1-flash" })
  await expect(lines.getByRole("listitem")).toHaveText([
    "claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)",
    "opencode-go/deepseek-v4.1-flash: no account free until 2026-12-04T00:00:00Z",
    "opencode-go/hy4-flash-free: waits for the first answer to another Task's request",
  ])
  // Each line is read whole: nothing is cut off or runs past the panel.
  for (const line of await lines.getByRole("listitem").all()) {
    await expect(line).toBeInViewport({ ratio: 1 })
  }
  expect(
    await page.evaluate(
      `[...document.querySelectorAll("[role=dialog] li")].every((e) => e.scrollWidth <= e.clientWidth)`,
    ),
  ).toBe(true)
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
})

// Scenario: a Task pinned to Codex met its limit while the gateway knew no reset (issue #1424, review of PR #1771).
// Its panel says every account of its agent waits, as before, then when Codex is tried again, on a line of its own.
test("a Task pinned to Codex says when Codex is tried again", async ({ page }) => {
  await fakeServer(page, { waiting: true })
  await page.goto("/team?task=tsk_6")

  const panel = page.getByRole("dialog")
  await expect(panel.getByRole("heading", { name: "Fix the flaky /health test" })).toBeVisible()
  await page.waitForTimeout(300)
  await shot(page, "task-codex-retry")
  await expect(panel).toContainText(
    "Waiting: every account of its agent waits for its limit to reset",
  )

  const lines = panel.getByRole("list").filter({ hasText: "codex-subscription/gpt-6.2-sol" })
  await expect(lines.getByRole("listitem")).toHaveText([
    "codex-subscription/gpt-6.2-sol: tried again at 2026-11-07T09:01:00Z",
  ])
  await expect(lines.getByRole("listitem")).toBeInViewport({ ratio: 1 })
  await expect(panel.getByRole("heading", { name: "Models of its chain" })).toBeVisible()
})

// Scenario: a Bot opens its main chat, though another of its chats waits for the owner (issue #471); a Bot with no
// main chat opens its latest chat (issue #923).
test("a Bot opens its main chat", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/team")

  await page.getByTestId("team-bot").filter({ hasText: "key-check" }).click()
  await expect(page).toHaveURL(/\/chats\/cht_5$/)

  await page.goto("/team")
  await page.getByTestId("team-bot").filter({ hasText: "reporter" }).click()
  await expect(page).toHaveURL(/\/chats\/cht_4$/)
})

// Scenario: with no Bots, the page says so.
test("the Team page with no Bots", async ({ page }) => {
  await fakeServer(page, { bots: [] })
  await page.goto("/team")

  await expect(page.getByText("No Bots yet")).toBeVisible()
})

// Scenario (issue #688): the owner opens a running Task panel, sends a live message to the worker, sees
// inline delivery feedback, and sees the steered message echoed as a notice in the live transcript.
test("the owner sends a live message to a running worker and sees it in the transcript", async ({
  page,
}) => {
  const sent = await fakeServer(page)
  await page.goto("/team?task=tsk_1")

  const panel = page.getByRole("dialog")
  const input = panel.getByRole("textbox", { name: "Message the worker" })
  await expect(input).toBeVisible()

  await input.fill("Focus on the /health handler tests first")
  await input.press("Enter")

  await expect.poll(() => sent.messages.length).toBe(1)
  expect(sent.messages[0]).toMatchObject({
    body: "Focus on the /health handler tests first",
    mode: "auto",
  })
  await expect(input).toHaveValue("")
  await expect(panel.getByText("Queued for worker")).toBeVisible()
  await expect(panel.getByRole("note")).toContainText("Focus on the /health handler tests first")
})

// Scenario (issue #1980): on desktop and phone, the owner inspects turn checkpoints, previews a diff,
// rewinds a settled Task's worktree with confirmation (seeing the already_pushed notice), and undoes the rewind.
test("the owner inspects checkpoints, previews diff, rewinds and undoes", async ({ page }) => {
  const sent = await fakeServer(page, { checkpoints: true })
  await page.goto("/team?task=tsk_4")

  const panel = page.getByRole("dialog")
  const section = panel.getByRole("region", { name: "Checkpoints" })
  await expect(section.getByText(/#1 · Before turn/)).toBeVisible()
  await expect(section.getByText(/#2 · After turn/)).toBeVisible()

  // Preview diff on checkpoint #2.
  await section.getByRole("button", { name: "Diff" }).nth(1).click()
  await expect(section.getByText("summary.md", { exact: true })).toBeVisible()
  await expect(section.getByText("+Weekly usage report")).toBeVisible()

  // Rewind to checkpoint #1 via confirmation dialog.
  await section.getByRole("button", { name: "Rewind to here" }).first().click()
  const confirmDialog = page.getByRole("alertdialog")
  await expect(confirmDialog).toContainText("Rewind worktree to checkpoint #1?")
  await confirmDialog.getByRole("button", { name: "Rewind worktree" }).click()

  await expect.poll(() => sent.rewinds.length).toBe(1)
  expect(sent.rewinds[0]).toEqual({ checkpoint_id: 1 })
  await expect(section).toContainText("Rewound worktree to checkpoint #1")
  await expect(section).toContainText("HEAD and commit history were preserved without a force-push")

  // Undo rewind using the newly captured ready pre_rewind checkpoint (#3).
  await section.getByRole("button", { name: "Undo rewind" }).click()
  const undoDialog = page.getByRole("alertdialog")
  await expect(undoDialog).toContainText("Undo rewind using checkpoint #3?")
  await undoDialog.getByRole("button", { name: "Undo rewind" }).click()

  await expect.poll(() => sent.rewinds.length).toBe(2)
  expect(sent.rewinds[1]).toEqual({ checkpoint_id: 3 })

  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
})

// Scenario (issue #2027): with two failed Tasks and one open question to the owner, the Team sidebar badge reads 1
// (not 3), the Bot with only failed Tasks shows its red Failed state (not Waiting for you), and both failed Tasks
// remain visible with their red Failed badge under Who hands work to whom.
test("failed Tasks stay visible in red without inflating Team's needs-you badge", async ({
  page,
}) => {
  const fakeBots = [bot("pilot", "gpt-6.1-sol"), bot("scribe", "claude-sonnet-5-5")]
  const fakeChats = [
    chat("cht_p1", "pilot", "Ship telemetry fix"),
    chat("cht_s1", "scribe", "Clarify API contract"),
  ]
  const fakeRuns = [
    run("run_fail", "Ship telemetry fix", {
      bot: "pilot",
      chat_id: "cht_p1",
      repo: "acme/widget",
      created_at: ago(1200),
    }),
    run("run_ask", "Clarify API contract", {
      bot: "scribe",
      chat_id: "cht_s1",
      repo: "acme/widget",
      created_at: ago(600),
    }),
  ]
  const fakeTasks = [
    task("tsk_fail_1", "run_fail", "Parse batch metrics payload", {
      profile: "implementer",
      runtime: "claude",
      status: "failed",
      result: "3 failed attempts; the last: worker_error",
      finished_at: ago(180),
      updated_at: ago(180),
      latest_dispatch: dispatch("dsp_fail_1", "tsk_fail_1", "nod_lab", {
        status: "failed",
        failure_class: "worker_error",
        result: { summary: "Parser panicked on empty header", evidence: [] },
      }),
    }),
    task("tsk_fail_2", "run_fail", "Verify batch retry backoff", {
      profile: "implementer",
      runtime: "codex",
      status: "failed",
      result: "3 failed attempts; the last: worker_error",
      finished_at: ago(60),
      updated_at: ago(60),
      latest_dispatch: dispatch("dsp_fail_2", "tsk_fail_2", "nod_lab", {
        status: "failed",
        failure_class: "worker_error",
        result: { summary: "Timeout waiting for test harness", evidence: [] },
      }),
    }),
    task("tsk_busy", "run_fail", "Wait for a free agy account", {
      profile: "reviewer",
      runtime: "agy",
      status: "ready",
      waiting_reason: "accounts_cooling",
      updated_at: ago(30),
    }),
    task("tsk_ask", "run_ask", "Pick default retention window", {
      profile: "architect",
      runtime: "claude",
      status: "running",
      latest_dispatch: dispatch("dsp_ask", "tsk_ask", "nod_lab", { waiting_since: ago(120) }),
    }),
  ]
  const fakeQuestion = {
    id: "qst_ask",
    dispatch_id: "dsp_ask",
    task_id: "tsk_ask",
    run_id: "run_ask",
    mode: "wait",
    addressed_to: "owner",
    text: "Keep telemetry logs for 7 or 30 days?",
    options: [{ label: "7 days" }, { label: "30 days" }],
    status: "open",
    created_at: ago(120),
  }
  const fakeNodes = [node("nod_lab", "lab-box", { active: 1 })]

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (path) {
      case "/me":
        return json({ id: "tok_fake", name: "web", kind: "owner" })
      case "/bots":
        return json({ data: fakeBots })
      case "/chats":
        return json({ data: fakeChats })
      case "/approvals":
        return json({ data: [] })
      case "/tasks":
        return json({ data: fakeTasks, runs: fakeRuns, after: 10 })
      case "/questions":
        return json({ data: [fakeQuestion] })
      case "/nodes":
        return json({ data: fakeNodes })
      case "/profiles":
        return json({ data: [] })
      case "/runs":
        return json({ data: fakeRuns })
      case "/inbox/needs-you":
        return json({ count: 0 })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  await page.goto("/team")
  await expect(page.getByRole("heading", { name: "Team", level: 1 })).toBeVisible()
  await expect(page.getByText("Something went wrong!")).toHaveCount(0)

  const failedList = page.getByRole("list", { name: "Failed Tasks" })
  await expect(failedList).toBeVisible()

  const summary = page.locator("details summary", { hasText: "Who hands work to whom" })
  await expect(summary).toBeVisible()
  await summary.click()
  const list = page.getByRole("list", { name: "Who hands work to whom" })
  await expect(list).toBeVisible()

  await shot(page, "team-failed-needs-you-dark")

  const menuButton = page.getByRole("button", { name: "Menu" })
  const isPhone = await menuButton.isVisible()
  if (isPhone) {
    await menuButton.click()
    await expect(page.getByRole("navigation", { name: "Places" })).toBeVisible()
    await shot(page, "team-failed-needs-you-drawer-dark")
  }

  const teamLink = page.getByRole("navigation", { name: "Places" }).getByRole("link", {
    name: /^Team/,
  })
  await expect(teamLink.getByLabel("1 need you")).toHaveText("1")
  if (isPhone) {
    await page.keyboard.press("Escape")
  }

  const map = page.getByRole("application", { name: "Team map" })
  const pilotCard = map.getByTestId("team-bot").filter({ hasText: "pilot" })
  await expect(pilotCard).toContainText("Failed")
  await expect(pilotCard).toContainText("2 Tasks failed")
  await expect(pilotCard).not.toContainText("Waiting for you")

  const scribeCard = map.getByTestId("team-bot").filter({ hasText: "scribe" })
  await expect(scribeCard).toContainText("Waiting for you")

  const failedRows = failedList.getByTestId("team-failed")
  await expect(failedRows).toHaveCount(2)
  const failedRow1 = failedRows.filter({ hasText: "Parse batch metrics payload" })
  const failedRow2 = failedRows.filter({ hasText: "Verify batch retry backoff" })
  await expect(failedRow1).toContainText("Failed")
  await expect(failedRow2).toContainText("Failed")
  await expect(failedRow1.locator('[data-slot="badge"][data-variant="destructive"]')).toHaveText(
    "Failed",
  )
  await expect(failedRow2.locator('[data-slot="badge"][data-variant="destructive"]')).toHaveText(
    "Failed",
  )

  const rows = list.getByTestId("team-handoff")
  await expect(rows.nth(0)).toContainText("Needs you")
  await expect(rows.nth(0)).toContainText("Keep telemetry logs for 7 or 30 days?")
  await expect(rows.filter({ hasText: "reviewer" })).toContainText("Queued")
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )

  // Light theme check for both desktop and phone (issue #2027).
  await page.evaluate(`localStorage.setItem("theme", "light")`)
  await page.reload()
  await expect(page.locator("html")).not.toHaveClass(/dark/)
  await expect(page.getByRole("list", { name: "Failed Tasks" })).toBeVisible()
  await page.locator("details summary", { hasText: "Who hands work to whom" }).click()
  await expect(page.getByRole("list", { name: "Who hands work to whom" })).toBeVisible()
  await shot(page, "team-failed-needs-you-light")
  if (isPhone) {
    await menuButton.click()
    await expect(page.getByRole("navigation", { name: "Places" })).toBeVisible()
    await shot(page, "team-failed-needs-you-drawer-light")
  }
})

// Scenario (issue #1981): on desktop and phone, the owner opens the Changes tab of a repo-backed Task,
// views its inline @pierre/diffs diff, clicks a line number to attach an inline review comment, and sends
// the formatted comment to the worker via POST /tasks/{task_id}/messages.
test("the owner reviews a Task diff and sends an inline line comment to the worker", async ({
  page,
}) => {
  const sent = await fakeServer(page, { diff: true })
  await page.goto("/team?task=tsk_1")

  const panel = page.getByRole("dialog")
  await panel.getByRole("tab", { name: "Changes (1)" }).click()

  const fileCard = panel.getByRole("region", { name: "internal/health.go" })
  await expect(fileCard).toBeVisible()

  // Click a gutter line number inside @pierre/diffs shadow DOM to open the inline comment box.
  const lineNumber = fileCard.locator("[data-column-number]").first()
  await expect(lineNumber).toBeVisible()
  await lineNumber.click()

  const commentBox = panel.getByRole("textbox", { name: /Comment on L/ })
  await expect(commentBox).toBeVisible()
  await commentBox.fill("Return JSON instead of plain text")
  await panel.getByRole("button", { name: "Add comment" }).click()

  await expect(panel.getByText("Return JSON instead of plain text")).toBeVisible()
  await expect(panel.getByText("1 review comment")).toBeVisible()

  await panel.getByRole("button", { name: "Send to worker" }).click()
  await expect.poll(() => sent.messages.length).toBe(1)
  expect(sent.messages[0]).toMatchObject({ mode: "auto" })
  const sentBody = (sent.messages[0] as { body: string }).body
  expect(sentBody).toContain("`internal/health.go`")
  expect(sentBody).toContain("```diff")
  expect(sentBody).toContain("Return JSON instead of plain text")

  await expect(panel.getByText("Queued for worker")).toBeVisible()
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
})
