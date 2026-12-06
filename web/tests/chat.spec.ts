import { writeFile } from "node:fs/promises"

import { expect, test, type Locator, type Page } from "@playwright/test"

import { highlightTimeout } from "./code-contrast.js"
import { openMenu } from "./menu.js"
import { pasteImage } from "./paste-image.js"
import { shot } from "./shot.js"

// One open chat against a fake client API, with its stream held open by the test: page.route can only answer a
// request whole, so the page's fetch of the chat's stream is answered by a stream the test writes frames into.

const chat = {
  id: "cht_1",
  title: "health page",
  bot: "bot_builder",
  working: false,
  coordinator: true,
  created_at: "2026-11-09T10:00:00Z",
  updated_at: "2026-11-09T10:00:00Z",
}

// The models a chat may run with (issue #369): what the providers offer, and the gateway's attributes of each, which
// say whether it reasons and at which levels.
const models = [
  { provider: "gateway", name: "gpt-sol", kind: "model_gateway" },
  { provider: "gateway", name: "gpt-luna", kind: "model_gateway" },
  { provider: "gateway", name: "plain-mini", kind: "model_gateway" },
  // A subscription's models, which the gateway serves under "<provider>/<model>" (issue #549).
  { provider: "claude-subscription", name: "claude-opus-5-5", kind: "claude_subscription" },
  { provider: "codex-subscription", name: "gpt-6.1-sol", kind: "codex_subscription" },
]

const gatewayModel = (name: string, reasoning: boolean, efforts: string[]) => ({
  name,
  targets: [{ provider: "openai", upstream_model: name }],
  updated_at: "2026-11-09T10:00:00Z",
  attributes: {
    context_window: { source: "unknown" },
    max_output: { source: "unknown" },
    input: { source: "unknown" },
    reasoning: { value: reasoning, source: "models_dev" },
    efforts: { value: efforts, source: "models_dev" },
  },
})

const gatewayModels = [
  gatewayModel("gpt-sol", true, ["low", "medium", "high", "xhigh"]),
  gatewayModel("gpt-luna", true, ["none", "low", "high"]),
  gatewayModel("plain-mini", false, []),
  gatewayModel("claude-subscription/claude-opus-5-5", true, ["low", "medium", "high", "max"]),
  gatewayModel("codex-subscription/gpt-6.1-sol", true, ["low", "medium", "high", "xhigh"]),
]

const builder = {
  id: "bot_builder",
  main: true,
  name: "builder",
  provider: "gateway",
  model: "gpt-sol",
  effort: "high",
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
  tool_display: "on",
  guaranteed_dispatches: 4,
  created_at: "2026-11-09T10:00:00Z",
  updated_at: "2026-11-09T10:00:00Z",
}

const message = (seq: number, m: object) => ({
  seq,
  chat_id: chat.id,
  text: "",
  created_at: "2026-11-09T10:00:00Z",
  ...m,
})

// The work a chat's Run did, as GET /tasks and GET /questions answer: its wake-up cards name it by title.
const run = {
  id: "run_1",
  objective: "Add a /health page to the control plane",
  status: "open",
  created_by: "pi",
  chat_id: chat.id,
  created_at: "2026-11-09T10:00:00Z",
  updated_at: "2026-11-09T10:00:00Z",
}

const task = (id: string, position: number, spec: string, status: string) => ({
  id,
  run_id: run.id,
  position,
  profile: "implementer",
  runtime: "claude",
  spec,
  status,
  failure_count: 0,
  created_at: "2026-11-09T10:00:00Z",
  updated_at: "2026-11-09T10:00:00Z",
})

const tasks = [
  task("tsk_1", 1, "Add the /health handler and its test", "succeeded"),
  task("tsk_2", 2, "Deploy the control plane to zm", "failed"),
  task("tsk_3", 3, "Add Google login to the web client", "running"),
]

const asked = {
  id: "qst_1",
  dispatch_id: "dsp_3",
  task_id: "tsk_3",
  run_id: run.id,
  mode: "wait",
  addressed_to: "coordinator",
  text: "Use goth or hand-written OAuth for the Google login?\nBoth work with the vault.",
  options: [],
  status: "open",
  created_at: "2026-11-09T10:00:00Z",
}

const kept = (seq: number, m: object) =>
  `id: ${seq}\nevent: message\ndata: ${JSON.stringify(message(seq, m))}\n\n`

const state = (working: boolean) => `event: state\ndata: ${JSON.stringify({ working })}\n\n`

type Streams = { push: (text: string) => void; end: () => void }[]

// The page's global, as the scripts that run in it see it (this package's types have no DOM).
type PageGlobal = { fetch: typeof fetch; streams: Streams }

// The chat's own work as GET /runs?chat_id=, GET /runs/{id} and GET /questions?chat_id= answer it: the Runs docked
// above the composer and the questions their workers put to the owner. Finishing a Run or answering a question
// takes it out of what the next read answers.
type Work = {
  runs: { id: string; status: string; tasks: object[]; usage?: object; review_stall?: object }[]
  questions: Record<string, unknown>[]
  // The requests that wait for the owner's answer (GET /approvals); answering one takes it out.
  approvals?: Record<string, unknown>[]
}

const noWork = (): Work => ({
  runs: [{ ...run, status: "finished", tasks }],
  questions: [],
})

// The chat's Bot's folder (issue #343): its folder of attachments holds a report.pdf before the test, and a file
// uploaded into it is kept with its bytes, which the raw read gives back.
const botFolder = () =>
  new Map<string, Buffer>([["attachments/cht_1/report.pdf", Buffer.from("%PDF-1.7")]])

async function fakeServer(
  page: Page,
  send: (text: string, body: Record<string, unknown>) => { status: number; body: unknown },
  work: Work = noWork(),
  files = botFolder(),
  kept: Record<string, unknown> = chat,
  // older is the history kept before the test, read from its end a page at a time (issue #502).
  older: { seq: number }[] = [],
) {
  const calls: string[] = []
  // A page as GET /chats/{id}/messages?before= answers it: the newest messages below before, oldest first.
  const history = (q: URLSearchParams) => {
    const below = older.filter((m) => m.seq < Number(q.get("before") ?? Infinity))
    const page = below.slice(-Number(q.get("limit") ?? 200))
    calls.push(`history before ${q.get("before")}`)

    return {
      data: page,
      next_after: page.at(-1)?.seq ?? 0,
      next_before: page[0]?.seq,
      has_more: below.length > page.length,
    }
  }
  const uploads = new Map<string, { path: string; bytes: Buffer }>()
  // The chat as the server keeps it: a PATCH changes its model and effort.
  let current: Record<string, unknown> = { ...kept }

  await page.addInitScript(() => {
    const page = globalThis as unknown as PageGlobal
    const streams: Streams = []
    page.streams = streams
    const real = page.fetch.bind(globalThis)

    page.fetch = (input, init) => {
      const url = input instanceof Request ? input.url : String(input)
      if (!/\/chats\/[^/]+\/stream/.test(url)) return real(input, init)

      const encoder = new TextEncoder()
      let writer: ReadableStreamDefaultController<Uint8Array> | undefined
      const body = new ReadableStream<Uint8Array>({ start: (c) => void (writer = c) })
      streams.push({
        push: (text) => writer?.enqueue(encoder.encode(text)),
        end: () => writer?.close(),
      })

      return Promise.resolve(
        new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
      )
    }
  })

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    calls.push(`${route.request().method()} ${path}`)

    const bot = /^\/chats\/cht_1\/workspaces\/bot\/([a-z/]+)$/.exec(path)
    if (bot) {
      const op = bot[1]
      const where = url.searchParams.get("path") ?? ""
      const body = route.request().postDataJSON() as Record<string, string> | null
      calls.push(`${route.request().method()} ${op} ${body?.path ?? where}`)

      if (op === "folders") return json({ path: body?.path })
      if (op === "changes") return json({ git: true, changes: [], truncated: false })
      if (op === "tree") {
        const prefix = `${where}/`
        const entries = [...files]
          .filter(([p]) => p.startsWith(prefix) && !p.slice(prefix.length).includes("/"))
          .map(([p, bytes]) => ({
            name: p.slice(prefix.length),
            path: p,
            type: "file",
            bytes: bytes.length,
            modified_at: 1,
          }))

        return json({ entries, has_more: false })
      }
      if (op === "uploads" && body) {
        const upload = `u${uploads.size + 1}`
        uploads.set(upload, { path: body.path ?? "", bytes: Buffer.alloc(0) })

        return json({ path: body.path, upload }, 201)
      }
      if (op === "uploads/chunk" && body) {
        const up = uploads.get(body.upload ?? "")
        if (!up) return json({ code: "not_found", message: "no upload" }, 404)
        up.bytes = Buffer.concat([up.bytes, Buffer.from(body.data ?? "", "base64")])

        return route.fulfill({ status: 204 })
      }
      if (op === "uploads/commit" && body) {
        const up = uploads.get(body.upload ?? "")
        if (!up) return json({ code: "not_found", message: "no upload" }, 404)
        if (files.has(up.path)) {
          return json({ code: "conflict", message: `${up.path} is already there` }, 409)
        }
        files.set(up.path, up.bytes)

        return json({ path: up.path, sha256: "x" })
      }
      if (op === "raw") {
        const bytes = files.get(where)
        if (!bytes) return json({ code: "not_found", message: "not there" }, 404)

        return route.fulfill({ status: 200, contentType: "application/octet-stream", body: bytes })
      }
      if (op === "file") {
        const bytes = files.get(where)
        if (!bytes) return json({ code: "not_found", message: "not there" }, 404)

        return json({
          path: where,
          bytes: bytes.length,
          binary: true,
          truncated: false,
          content: "",
          sha256: "x",
        })
      }

      return json({ code: "not_found", message: "not found" }, 404)
    }
    if (path === `/chats/${chat.id}/workspaces`) {
      return json({
        data: [{ id: "bot", kind: "bot", name: chat.bot, root: "/bots/builder", online: true }],
      })
    }

    if (path === "/me") return json({ id: "usr_1", name: "admin", kind: "owner" })
    if (path === "/approvals") return json({ data: work.approvals ?? [] })
    const deciding = /^\/approvals\/([^/]+)\/decision$/.exec(path)
    if (deciding) {
      const a = work.approvals?.find((x) => x.id === deciding[1])
      const body = route.request().postDataJSON() as { decision: string }
      calls.push(`decide ${deciding[1]} ${body.decision}`)
      work.approvals = work.approvals?.filter((x) => x.id !== deciding[1])

      return json({ ...a, status: body.decision === "reject" ? "rejected" : "approved" })
    }
    if (path === "/tasks") return json({ data: tasks, runs: [run], after: 5 })
    if (path === "/runs" && url.searchParams.get("chat_id") === chat.id)
      return json({ data: work.runs.filter((r) => r.status === "open") })
    const runPath = /^\/runs\/([^/]+)(\/finish|\/cancel)?$/.exec(path)
    if (runPath) {
      const found = work.runs.find((r) => r.id === runPath[1])
      if (!found) return json({ code: "not_found", message: "not found" }, 404)
      if (runPath[2]) found.status = runPath[2] === "/finish" ? "finished" : "canceled"

      return runPath[2] ? route.fulfill({ status: 204 }) : json(found)
    }
    // A Task read on its own, as GET /tasks/{id} answers it, with what its workers used (issue #856).
    const reading = /^\/tasks\/([^/]+)$/.exec(path)
    if (reading) {
      const found = work.runs
        .flatMap((r) => r.tasks as Record<string, unknown>[])
        .find((t) => t.id === reading[1])
      if (!found) return json({ code: "not_found", message: "not found" }, 404)

      return json(found)
    }
    // Stopping a Task marks it asked to stop, as POST /tasks/{id}/cancel does while its worker stops.
    const canceling = /^\/tasks\/([^/]+)\/cancel$/.exec(path)
    if (canceling) {
      const found = work.runs
        .flatMap((r) => r.tasks as Record<string, unknown>[])
        .find((t) => t.id === canceling[1])
      if (found) found.cancel_requested_at = new Date().toISOString()

      return json(found ?? {})
    }
    if (path === "/questions" && url.searchParams.get("chat_id") === chat.id)
      return json({ data: work.questions })
    const answering = /^\/questions\/([^/]+)\/answer$/.exec(path)
    if (answering) {
      const q = work.questions.find((x) => x.id === answering[1])
      work.questions = work.questions.filter((x) => x.id !== answering[1])

      return json({ ...q, status: "answered" })
    }
    if (path === "/questions") return json({ data: [asked] })
    if (path === "/chats") return json({ data: [chat] })
    if (path === "/bots") return json({ data: [builder] })
    if (path === "/models") return json({ data: models })
    if (path === "/gateway/models") return json({ data: gatewayModels })
    if (path === `/chats/${chat.id}` && route.request().method() === "PATCH") {
      const change = route.request().postDataJSON() as Record<string, string>
      calls.push(`PATCH ${JSON.stringify(change)}`)
      current = { ...current }
      for (const [k, v] of Object.entries(change)) {
        if (v) current[k] = v
        else delete current[k]
      }

      return json(current)
    }
    if (path === `/chats/${chat.id}`) return json(current)
    if (path === `/chats/${chat.id}/abort`) return route.fulfill({ status: 204 })
    if (path === `/chats/${chat.id}/compact`) return route.fulfill({ status: 202 })
    // The queue (issue #497): Remove answers the message removed, Send now the message as kept in the chat.
    const queued = /^\/chats\/[^/]+\/queue\/(\d+)(\/send)?$/.exec(path)
    if (queued) {
      const id = Number(queued[1])
      calls.push(`${queued[2] ? "send now" : "remove"} ${id}`)
      const item = {
        id,
        chat_id: chat.id,
        text: `queued ${id}`,
        created_at: "2026-11-09T10:00:00Z",
      }

      return queued[2]
        ? json(message(20 + id, { role: "owner", text: item.text }), 201)
        : json(item)
    }
    if (path === `/chats/${chat.id}/messages` && route.request().method() === "GET") {
      return json(history(new URL(route.request().url()).searchParams))
    }
    if (path === `/chats/${chat.id}/messages`) {
      const body = route.request().postDataJSON() as { text: string }
      const answer = send(body.text, body)

      return json(answer.body, answer.status)
    }

    return json({ code: "not_found", message: "not found" }, 404)
  })

  return calls
}

// streams is how many times the page opened the chat's stream; write and end act on the last one.
const streams = (page: Page) =>
  page.evaluate(() => (globalThis as unknown as PageGlobal).streams.length)

const write = (page: Page, text: string) =>
  page.evaluate((t) => (globalThis as unknown as PageGlobal).streams.at(-1)?.push(t), text)

const end = (page: Page) =>
  page.evaluate(() => (globalThis as unknown as PageGlobal).streams.at(-1)?.end())

async function open(page: Page) {
  await page.goto(`/chats/${chat.id}`)
  await expect.poll(() => streams(page)).toBe(1)
}

// Scenario: the owner sends a message. It shows in the chat before the server has kept it, and the box names the
// chat's Bot. A send the server refuses says why, and the text is back in the box to send again.
test("a message shows at once, and a refused one is kept to send again", async ({ page }) => {
  let refuse = false
  await fakeServer(page, (text) =>
    refuse
      ? { status: 503, body: { code: "unavailable", message: "the coordinator is not running" } }
      : { status: 201, body: message(2, { role: "owner", text }) },
  )
  await open(page)
  await write(page, state(false) + kept(1, { role: "owner", text: "add a health page" }))

  const box = page.getByRole("textbox", { name: "Message" })
  await expect(box).toHaveAttribute("placeholder", "Ask builder to build something")
  await shot(page, "chat-box-bot-name")

  const log = page.getByRole("log")
  await box.fill("and a test for it")
  await box.press("Enter")
  // Not kept yet: the stream has not sent it.
  await expect(log.getByText("and a test for it")).toBeVisible()
  await expect(box).toHaveValue("")

  // Kept: it shows once.
  await write(page, kept(2, { role: "owner", text: "and a test for it" }))
  await expect(log.getByText("and a test for it")).toHaveCount(1)

  refuse = true
  await box.fill("deploy it")
  await box.press("Enter")
  await expect(page.getByRole("alert")).toHaveText("Not sent: the coordinator is not running")
  await expect(box).toHaveValue("deploy it")
  await expect(log.getByText("deploy it")).toHaveCount(0)
  await shot(page, "chat-send-failed")
})

// Scenario: the Bot is working and the owner presses Stop. The server ends the turn with a stopped row; the chat
// says it was stopped, quietly, not that it failed.
test("a turn the owner stopped says Stopped", async ({ page }) => {
  const calls = await fakeServer(page, (text) => ({
    status: 201,
    body: message(2, { role: "owner", text }),
  }))
  await open(page)
  await write(page, state(true) + kept(1, { role: "owner", text: "refactor everything" }))

  await expect(page.getByRole("textbox", { name: "Message" })).toHaveAttribute(
    "placeholder",
    "Add to what builder is doing",
  )
  await page.getByRole("button", { name: "Stop" }).click()
  await expect.poll(() => calls).toContain(`POST /chats/${chat.id}/abort`)

  await write(page, kept(2, { role: "system", kind: "stopped", text: "Stopped" }) + state(false))

  const log = page.getByRole("log")
  await expect(log.getByRole("note", { name: "Stopped" })).toBeVisible()
  await expect(log.getByRole("note", { name: "Notice" })).toHaveCount(0)
  await shot(page, "chat-stopped")
})

// Scenario: the server restarts and the chat's stream ends. The chat says it is reconnecting until the stream is
// open again.
test("the chat says when its stream is reconnecting", async ({ page }) => {
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }))
  await open(page)
  await write(page, state(false) + kept(1, { role: "owner", text: "add a health page" }))

  const reconnecting = page.getByText("Reconnecting…")
  await expect(reconnecting).toHaveCount(0)

  await end(page)
  await expect(reconnecting).toBeVisible()
  await shot(page, "chat-reconnecting")

  await expect.poll(() => streams(page)).toBe(2)
  await write(page, state(false))
  await expect(reconnecting).toHaveCount(0)
})

// Scenario: the chat's Run moved on while the owner was away. Each wake-up is a card across the lane that says
// what happened in words, the Task by its title: one done, one failed with its reason, and a worker's question.
// The Task's chip opens its panel over the chat, kept in the URL; the Run's shows it docked.
test("wake-ups are cards that name their Task and open it", async ({ page }) => {
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }))
  await open(page)

  const wake = (seq: number, text: string, w: object) =>
    kept(seq, {
      role: "system",
      kind: "wake",
      event_seq: seq,
      text,
      wake: { run_id: run.id, ...w },
    })

  await write(
    page,
    state(false) +
      kept(1, { role: "owner", text: "add a /health page and deploy it" }) +
      kept(2, { role: "coordinator", text: "Given to three workers." }) +
      wake(3, "Task tsk_1 of run run_1 is succeeded", {
        event: "task.status",
        task_id: "tsk_1",
        status: "succeeded",
      }) +
      wake(4, "Task tsk_2 of run run_1 is failed", {
        event: "task.status",
        task_id: "tsk_2",
        status: "failed",
        reason: "3 failed attempts; the last: worker_error",
      }) +
      wake(5, "A worker on task tsk_3 asks you question qst_1", {
        event: "question.opened",
        task_id: "tsk_3",
        question_id: "qst_1",
      }) +
      wake(6, "Run run_1 is finished", { event: "run.finished", status: "finished" }),
  )

  const log = page.getByRole("log")
  await expect(
    log.getByRole("note", { name: "Task Add the /health handler and its test done" }),
  ).toBeVisible()
  await expect(
    log.getByRole("note", {
      name: "Task Deploy the control plane to zm failed: 3 failed attempts; the last: worker error",
    }),
  ).toBeVisible()
  await expect(
    log.getByRole("note", {
      name: "implementer asks: Use goth or hand-written OAuth for the Google login?",
    }),
  ).toBeVisible()
  await expect(log.getByRole("note", { name: /^Task tsk_/ })).toHaveCount(0)
  await shot(page, "chat-wake-ups")

  // The Run is this chat's: its chip shows it docked above the composer, finished, rather than leaving the chat.
  await log
    .getByRole("button", { name: "Show Run Add a /health page to the control plane" })
    .click()
  const docked = page.getByRole("list", { name: "Runs of this chat" })
  await expect(
    docked.getByRole("button", { name: /^Add a \/health page to the control plane: Finished/ }),
  ).toHaveAttribute("aria-expanded", "true")
  await shot(page, "chat-wake-run-shown")

  await log.getByRole("button", { name: "Open Task Deploy the control plane to zm" }).click()
  await expect(page).toHaveURL(/[?&]task=tsk_2/)
  await expect(page.getByRole("dialog")).toBeVisible()
  await shot(page, "chat-wake-task-open")
})

// Scenario: a wake-up names a Run of another chat and one made from the command line. Neither docks here: once
// read, the first's chip opens the chat it belongs to, and the second's, with no chat, opens its first Task's panel
// over this chat.
test("a wake-up's Run of another chat opens that chat", async ({ page }) => {
  const other = { ...run, id: "run_7", chat_id: "cht_9", status: "finished", tasks: [] }
  const cli = {
    ...run,
    id: "run_8",
    chat_id: undefined,
    status: "finished",
    tasks: [task("tsk_8", 1, "Check the release notes", "succeeded")],
  }
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }), {
    runs: [other, cli],
    questions: [],
  })
  await open(page)

  const wake = (seq: number, runId: string) =>
    kept(seq, {
      role: "system",
      kind: "wake",
      event_seq: seq,
      text: `Run ${runId} is finished`,
      wake: { run_id: runId, event: "run.finished", status: "finished" },
    })
  await write(page, state(false) + wake(1, "run_7") + wake(2, "run_8"))

  const log = page.getByRole("log")
  await log.getByRole("button", { name: "Show Run A background run" }).nth(1).click()
  await log.getByRole("button", { name: "Open Run A background run" }).click()
  await expect(page).toHaveURL(/[?&]task=tsk_8/)
  await page.keyboard.press("Escape")

  await log.getByRole("button", { name: "Show Run A background run" }).first().click()
  await log.getByRole("link", { name: "Open Run A background run in its chat" }).click()
  await expect(page).toHaveURL(/\/chats\/cht_9$/)
})

const openRun = (id: string, objective: string, list: object[]) => ({
  ...run,
  id,
  objective,
  status: "open",
  tasks: list.map((t) => ({ ...t, run_id: id })),
})

// Scenario: the chat has two Runs going. Each is a closed strip above the composer that says where it stands and
// how many of its Tasks are done; one opens to its Tasks, each with its status in words, and a Task opens its panel
// over the chat.
// What a Run's or a Task's workers used (issue #856): the gateway's requests at API prices, and a runtime's own report.
const used = (requests: number, cost: number, reported = 0) => ({
  dispatches: 2,
  gateway_dispatches: requests > 0 ? 1 : 0,
  requests,
  prompt_tokens: requests * 41_000,
  completion_tokens: requests * 900,
  cached_tokens: requests * 35_000,
  reasoning_tokens: 0,
  cache_write_tokens: 0,
  cost_micros: cost,
  unpriced: 0,
  reported: { input: reported, output: reported / 10, cache_read: 0, cache_write: 0 },
})

test("a docked Run opens to its Tasks", async ({ page }) => {
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }), {
    runs: [
      {
        ...openRun(
          "run_1",
          run.objective,
          tasks.map((t) => ({ ...t, usage: t.id === "tsk_2" ? used(31, 1_840_000) : used(0, 0) })),
        ),
        usage: used(52, 4_210_000, 12_000),
      },
      openRun("run_2", "Write the release notes for 0.9", [
        task("tsk_9", 1, "Draft the notes from the merged pull requests", "pending"),
      ]),
    ],
    questions: [],
  })
  await open(page)
  await write(page, state(false) + kept(1, { role: "owner", text: "add a /health page" }))

  // Two Runs fold under one row, closed at first (issue #1408).
  const fold = page.getByRole("button", { name: "2 Runs, 1 failed" })
  await expect(fold).toHaveAttribute("aria-expanded", "false")
  await fold.click()
  const docked = page.getByRole("list", { name: "Runs of this chat" })
  const strip = docked.getByRole("button", {
    name: "Add a /health page to the control plane: Failed, 1 of 3 Tasks done",
  })
  await expect(strip).toHaveAttribute("aria-expanded", "false")
  await expect(
    docked.getByRole("button", {
      name: "Write the release notes for 0.9: Queued, 0 of 1 Task done",
    }),
  ).toHaveAttribute("aria-expanded", "false")
  await shot(page, "chat-dock-collapsed")

  await strip.click()
  const first = docked.getByRole("listitem", {
    name: "Run Add a /health page to the control plane",
  })
  const rows = first.getByRole("list", { name: "Tasks" })
  await expect(rows.getByRole("button", { name: /^Open Task/ })).toHaveText([
    /Add the \/health handler and its test\s*Done/,
    /Deploy the control plane to zm\s*Failed/,
    /Add Google login to the web client\s*Working/,
  ])
  await expect(first.getByRole("button", { name: "Finish Run" })).toBeDisabled()
  await expect(first).toContainText(
    "Used $4.21 at API prices · 2.13M in, 46.8k out · 52 requests · 12k in, 1.2k out as its runtime reported",
  )
  await shot(page, "chat-dock-expanded")

  await rows.getByRole("button", { name: /^Open Task Deploy the control plane to zm/ }).click()
  await expect(page).toHaveURL(/[?&]task=tsk_2/)
  const panel = page.getByRole("dialog")
  await expect(panel).toContainText("Used$1.84 at API prices · 1.27M in, 27.9k out · 31 requests")
  await page.waitForTimeout(300)
  await shot(page, "task-panel-used")
})

// Scenario: a worker of the chat's Run is at work (issue #687). Its row says how long it runs and what it does,
// as does the strip's head. The owner stops it from its row: asked first, the row then says it is stopping.
test("a running Task's row says what it does, and Stop stops it", async ({ page }) => {
  const calls = await fakeServer(
    page,
    (text) => ({ status: 201, body: message(2, { role: "owner", text }) }),
    {
      runs: [
        openRun("run_1", run.objective, [
          task("tsk_1", 1, "Add the /health handler and its test", "succeeded"),
          {
            ...task("tsk_3", 2, "Add Google login to the web client", "running"),
            latest_dispatch: {
              id: "dsp_3",
              task_id: "tsk_3",
              node_id: "n1",
              status: "running",
              epoch: 1,
              created_at: new Date(Date.now() - 200_000).toISOString(),
              updated_at: new Date().toISOString(),
              started_at: new Date(Date.now() - 200_000).toISOString(),
              progress_at: new Date().toISOString(),
              activity: "Bash: go test ./internal/auth/...",
            },
          },
        ]),
      ],
      questions: [],
    },
  )
  await open(page)
  await write(page, state(false))

  const docked = page.getByRole("list", { name: "Runs of this chat" })
  await expect(
    docked.getByRole("button", { name: /^Add a \/health page to the control plane: Working/ }),
  ).toContainText("Bash: go test ./internal/auth/...")
  const row = docked.getByRole("button", { name: /^Open Task Add Google login/ })
  await expect(row).toContainText(/Running 3m \d\ds · Bash: go test \.\/internal\/auth\/\.\.\./)

  await docked.getByRole("button", { name: "Stop Task Add Google login to the web client" }).click()
  const ask = page.getByRole("alertdialog")
  await expect(ask).toContainText('Stop the Task "Add Google login to the web client"?')
  await ask.getByRole("button", { name: "Stop Task" }).click()

  await expect.poll(() => calls).toContain("POST /tasks/tsk_3/cancel")
  await expect(row).toContainText(/Stopping · \d+s/)
  await expect(
    docked.getByRole("button", { name: "Stop Task Add Google login to the web client" }),
  ).toHaveCount(0)
})

// Scenario: every Task of the chat's Run has ended. The owner presses Finish Run, is asked first, and the Run
// finishes and leaves the dock.
test("a completed review leaves the docked Run stalled", async ({ page }) => {
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }), {
    runs: [
      {
        ...openRun("run_1", run.objective, [
          task("tsk_1", 1, "Review the /health PR", "succeeded"),
        ]),
        review_stall: {
          task_id: "tsk_1",
          pull_request: "https://github.com/owner/repo/pull/840",
          verdict: "correct",
          merge_state: "DIRTY",
          mergeable: "CONFLICTING",
          checks: "PASSING",
          waiting_for_owner: false,
        },
      },
      {
        ...openRun("run_2", "Write the release notes", [
          task("tsk_2", 3, "Review again", "succeeded"),
        ]),
        review_stall: {
          task_id: "tsk_2",
          pull_request: "https://github.com/owner/repo/pull/841",
          verdict: "incorrect",
          merge_state: "BLOCKED",
          mergeable: "MERGEABLE",
          checks: "PASSING",
          waiting_for_owner: true,
        },
      },
    ],
    questions: [],
  })
  await open(page)
  await write(page, state(false))

  await page.getByRole("button", { name: "2 Runs, 1 needs you" }).click()
  const docked = page.getByRole("list", { name: "Runs of this chat" })
  await expect(
    docked.getByRole("button", { name: /Stalled after review.*correct.*DIRTY/ }),
  ).toBeVisible()
  await expect(docked.getByRole("button", { name: /Waiting for you.*incorrect/ })).toBeVisible()
  await shot(page, "chat-dock-review-stall")
})

test("Finish asks and finishes the docked Run", async ({ page }) => {
  const calls = await fakeServer(
    page,
    (text) => ({ status: 201, body: message(2, { role: "owner", text }) }),
    {
      runs: [
        openRun("run_1", run.objective, [
          task("tsk_1", 1, "Add the /health handler and its test", "succeeded"),
          task("tsk_2", 2, "Deploy the control plane to zm", "canceled"),
        ]),
      ],
      questions: [],
    },
  )
  await open(page)
  await write(page, state(false))

  const docked = page.getByRole("list", { name: "Runs of this chat" })
  await expect(
    docked.getByRole("button", {
      name: "Add a /health page to the control plane: Ready to finish, 1 of 2 Tasks done",
    }),
  ).toHaveAttribute("aria-expanded", "true")
  // A single Run has no row over it (issue #1408).
  await expect(page.getByRole("button", { name: /^\d+ Runs/ })).toHaveCount(0)
  await shot(page, "chat-dock-single")

  await docked.getByRole("button", { name: "Finish Run" }).click()
  const ask = page.getByRole("alertdialog")
  await expect(ask).toContainText('Finish the Run "Add a /health page to the control plane"?')
  await shot(page, "chat-dock-finish")
  await ask.getByRole("button", { name: "Finish Run" }).click()

  await expect.poll(() => calls).toContain("POST /runs/run_1/finish")
  await expect(ask).toHaveCount(0)
  await expect(docked).toHaveCount(0)
})

// Scenario: a worker of the chat's Run asks the owner. The question waits above the composer with the Task it
// comes from; answered there, it goes.
test("a question answered in the chat disappears", async ({ page }) => {
  const calls = await fakeServer(
    page,
    (text) => ({ status: 201, body: message(2, { role: "owner", text }) }),
    {
      runs: [openRun("run_1", run.objective, tasks)],
      questions: [
        {
          ...asked,
          id: "qst_9",
          addressed_to: "owner",
          text: "May I drop the old sessions table?",
          options: [{ label: "Yes, drop it" }, { label: "No, keep it", allows_text: true }],
        },
      ],
    },
  )
  await open(page)
  await write(page, state(false))

  const question = page.getByRole("region", {
    name: "Question: May I drop the old sessions table?",
  })
  await expect(question).toContainText("Task 3 · Add Google login to the web client")
  await shot(page, "chat-dock-question")

  await question.getByRole("button", { name: "Send answer" }).click()
  await expect.poll(() => calls).toContain("POST /questions/qst_9/answer")
  await expect(question).toHaveCount(0)
})

// A request pi made in this chat that waits for the owner, as GET /approvals answers it.
const pendingApproval = (id: string, to: string) => ({
  id,
  integration: "google",
  label: "work",
  action: "gmail.send",
  action_name: "Send mail",
  asked_by: "pi",
  chat_id: chat.id,
  title: `Send mail: ${to}`,
  payload: [
    { label: "To", value: to },
    { label: "Subject", value: "Re: October invoice" },
  ],
  status: "pending",
  used: false,
  created_at: "2026-11-09T10:00:00Z",
})

// Scenario: issue #1360. pi asks to send a Telegram message as the owner. Before he answers "Approve for this chat",
// the answer itself says what it lets through: every later send in this chat with the Bot, to anyone.
test("approving a send for this chat says it covers any recipient", async ({ page }) => {
  const work = noWork()
  work.approvals = [
    {
      ...pendingApproval("apr_3", "Minh Anh"),
      integration: "telegram",
      label: "main",
      action: "telegram.send",
      action_name: "Send a message as you",
      title: "Send a message as you: Minh Anh",
      payload: [
        { label: "To", value: "Minh Anh" },
        { label: "Text", value: "See you at 3." },
      ],
    },
  ]
  await fakeServer(
    page,
    (text) => ({ status: 201, body: message(9, { role: "owner", text }) }),
    work,
  )
  await open(page)
  await write(page, state(false))
  await write(page, kept(1, { role: "owner", text: "Tell Minh Anh I'll be there at 3" }))

  const card = page.getByRole("region", {
    name: "Approval needed: Send a message as you: Minh Anh",
  })
  await card.getByRole("button", { name: "More approval options" }).click()
  const item = page.getByRole("menuitem", { name: "Approve for this chat" })
  await expect(item).toHaveAccessibleDescription(
    "Every later “Send a message as you” in this chat with the Bot runs without asking you, to any recipient, with any content.",
  )
  await expect(item).toBeInViewport({ ratio: 1 })
  await shot(page, "approval-for-this-chat")
})

// Scenario: pi asks twice to send a mail (issue #465). The owner approves the first for the rest of the chat and
// denies the second in the card above the composer; each answer then stays in the chat as a row that says the
// answer, what was asked, how far it reaches and when, and the card is gone.
test("an answered approval stays in the chat as a row", async ({ page }) => {
  const work = noWork()
  work.approvals = [
    pendingApproval("apr_1", "minh@example.com"),
    pendingApproval("apr_2", "lan@example.com"),
  ]
  const calls = await fakeServer(
    page,
    (text) => ({ status: 201, body: message(9, { role: "owner", text }) }),
    work,
  )
  await open(page)
  await write(page, state(false))
  await write(page, kept(1, { role: "owner", text: "Answer Minh and Lan about the invoice" }))

  const first = page.getByRole("region", { name: "Approval needed: Send mail: minh@example.com" })
  await expect(first).toBeVisible()
  await first.getByRole("button", { name: "More approval options" }).click()
  await page.getByRole("menuitem", { name: "Approve for this chat" }).click()
  await expect.poll(() => calls).toContain("decide apr_1 approve_session")
  await write(
    page,
    kept(2, {
      role: "system",
      kind: "approval",
      text: 'Approved: "Send mail: minh@example.com" (apr_1), and Send mail for the rest of this chat.',
      approval_id: "apr_1",
      approval: {
        title: "Send mail: minh@example.com",
        action_name: "Send mail",
        status: "approved",
        scope: "session",
        decided_at: "2026-11-09T10:01:00Z",
      },
    }),
  )

  const approved = page.getByRole("note", { name: "Approved: Send mail: minh@example.com" })
  await expect(approved).toContainText("Send mail · For the rest of this chat")
  await expect(first).toHaveCount(0)

  const second = page.getByRole("region", { name: "Approval needed: Send mail: lan@example.com" })
  await second.getByRole("button", { name: "Decline" }).click()
  await expect.poll(() => calls).toContain("decide apr_2 reject")
  await write(
    page,
    kept(3, {
      role: "system",
      kind: "approval",
      text: 'Denied: "Send mail: lan@example.com" (apr_2). Do not run it; say so in your report.',
      approval_id: "apr_2",
      approval: {
        title: "Send mail: lan@example.com",
        action_name: "Send mail",
        status: "rejected",
        decided_at: "2026-11-09T10:02:00Z",
      },
    }),
  )

  const denied = page.getByRole("note", { name: "Denied: Send mail: lan@example.com" })
  await expect(denied).toBeVisible()
  await expect(second).toHaveCount(0)
  await expect(approved).toBeVisible()
  await settled(page)
  await shot(page, "chat-approval-rows")
})

// The docked Runs fold under one row (issue #1408), after Orca's worker dock: with two Runs or more, a row that
// counts them ("9 Runs · 1 needs you") heads the list and opens or closes it, the list starts closed, and what
// waits for an answer stays outside it. UI_THEME picks the theme of the pictures, UI_CHECK keeps them.
test.describe("docked Runs folded under one row", () => {
  test.beforeEach(async ({ page }) => {
    const theme = process.env.UI_THEME
    if (theme) await page.addInitScript((mode) => localStorage.setItem("theme", mode), theme)
  })

  const objectives = [
    "Write the release notes for 0.9",
    "Translate the settings page",
    "Review the backup pull request",
    "Move the backups to the new bucket",
    "Speed up the search index",
    "Fix the login redirect on Safari",
    "Add CSV export to the report",
    "Clean up old feature flags",
    "Check the invoice totals",
  ]
  const statuses = ["running", "ready", "succeeded", "running", "pending", "running"]

  // Nine Runs of this chat with a Task each: the third's review waits for the owner, the others work or wait.
  const nine = () =>
    objectives.map((objective, i) => {
      const n = i + 1
      const one = openRun(`run_${n}`, objective, [
        task(`tsk_${n}`, 1, `Task of ${objective.toLowerCase()}`, statuses[i % statuses.length]),
      ])

      return n === 3
        ? {
            ...one,
            review_stall: {
              task_id: "tsk_3",
              pull_request: "https://github.com/owner/repo/pull/841",
              verdict: "incorrect",
              merge_state: "BLOCKED",
              mergeable: "MERGEABLE",
              checks: "PASSING",
              waiting_for_owner: true,
            },
          }
        : one
    })

  const reply = (text: string) => ({ status: 201, body: message(2, { role: "owner", text }) })
  const fold = (page: Page) => page.getByRole("button", { name: /^\d+ Runs/ })
  const list = (page: Page) => page.getByRole("list", { name: "Runs of this chat" })
  const strips = (page: Page) => list(page).getByRole("listitem", { name: /^Run / })

  // fits says the page does not scroll sideways and the composer is whole on the screen.
  async function fits(page: Page) {
    expect(
      await page.evaluate(
        "document.documentElement.scrollWidth <= document.documentElement.clientWidth",
      ),
    ).toBe(true)
    await expect(page.getByRole("textbox", { name: "Message" })).toBeInViewport({ ratio: 1 })
  }

  for (const background of ["none", "misty-lake"]) {
    // Scenario: the owner's chat has nine Runs going, one of them waiting for him. Only the row shows, on phone
    // and desktop; it opens to every strip, the one that needs him first, and closes again, with the keyboard
    // alone, and the composer stays on the screen.
    test(`nine docked Runs fold under one row that opens and closes (background ${background})`, async ({
      page,
    }, testInfo) => {
      await fakeServer(page, reply, { runs: nine(), questions: [] })
      if (background !== "none")
        await page.route("**/api/v1/me/chat-background", (route) =>
          route.fulfill({ json: { id: background } }),
        )
      await open(page)
      await write(page, state(false) + kept(1, { role: "owner", text: "how are the Runs doing?" }))

      const row = fold(page)
      await expect(row).toHaveAccessibleName("9 Runs, 1 needs you")
      await expect(row).toHaveText("9 Runs · 1 needs you")
      await expect(row).toHaveAttribute("aria-expanded", "false")
      await expect(list(page)).toHaveCount(0)
      if (testInfo.project.name === "phone")
        expect((await row.boundingBox())!.height).toBeGreaterThanOrEqual(44)
      await fits(page)
      const suffix = background === "none" ? "" : "-background"
      await shot(page, `chat-dock-fold-closed${suffix}`)

      await row.focus()
      await page.keyboard.press("Enter")
      await expect(row).toHaveAttribute("aria-expanded", "true")
      await expect(strips(page)).toHaveCount(9)
      await expect(strips(page).first()).toHaveAccessibleName("Run Review the backup pull request")
      await expect(strips(page).nth(1)).toHaveAccessibleName("Run Write the release notes for 0.9")
      await expect(strips(page).last()).toHaveAccessibleName("Run Check the invoice totals")
      await fits(page)
      await row.focus()
      await shot(page, `chat-dock-fold-open${suffix}`)

      // Each strip still opens and closes as before.
      const strip = list(page).getByRole("button", { name: /^Translate the settings page: Queued/ })
      await strip.click()
      await expect(strip).toHaveAttribute("aria-expanded", "true")
      await expect(
        list(page).getByRole("button", { name: /^Open Task Task of translate the settings page/ }),
      ).toBeVisible()
      await fits(page)

      await row.focus()
      await page.keyboard.press("Space")
      await expect(row).toHaveAttribute("aria-expanded", "false")
      await expect(list(page)).toHaveCount(0)
      await fits(page)
    })
  }

  // Scenario: the list is closed while the chat's work moves on. A new Run and a question to the owner change the
  // row's counts and leave it closed; the question, an Approval and a Connection request wait beside it and are
  // answered there.
  test("the closed list counts new Runs and questions, and what waits stays answerable", async ({
    page,
  }) => {
    const work: Work = {
      runs: [
        openRun("run_1", objectives[0], [task("tsk_1", 1, "Draft the notes", "running")]),
        openRun("run_2", objectives[1], [task("tsk_2", 1, "Translate the labels", "ready")]),
      ],
      questions: [],
      approvals: [pendingApproval("apr_1", "sam.carter@example.com")],
    }
    const calls = await fakeServer(page, reply, work)
    let requests = [
      {
        id: "cnr_1",
        bot: chat.bot,
        chat_id: chat.id,
        integration: "lark",
        label: "report",
        reason: "To read this week's report for the summary you asked for.",
        state: "pending",
        created_at: "2026-11-09T10:00:00Z",
      },
    ]
    await page.route("**/api/v1/connection-requests**", (route) => {
      if (route.request().method() === "POST") {
        calls.push("decide cnr_1")
        const decided = { ...requests[0], state: "declined" }
        requests = []

        return route.fulfill({ json: decided })
      }

      return route.fulfill({ json: { data: requests } })
    })
    await open(page)
    await write(page, state(false))

    const row = fold(page)
    await expect(row).toHaveAccessibleName("2 Runs, 1 running")
    await expect(row).toHaveAttribute("aria-expanded", "false")

    work.runs.push(
      openRun("run_3", objectives[2], [task("tsk_3", 1, "Review the pull request", "running")]),
    )
    await write(
      page,
      kept(1, {
        role: "system",
        kind: "wake",
        event_seq: 1,
        text: "Task tsk_3 of run run_3 is running",
        wake: { run_id: "run_3", event: "task.status", task_id: "tsk_3", status: "running" },
      }),
    )
    await expect(row).toHaveAccessibleName("3 Runs, 2 running")
    await expect(row).toHaveAttribute("aria-expanded", "false")

    work.questions.push({
      ...asked,
      id: "qst_9",
      task_id: "tsk_2",
      run_id: "run_2",
      addressed_to: "owner",
      text: "May I rename the Save button?",
      options: [{ label: "Yes, rename it" }, { label: "No, keep it", allows_text: true }],
    })
    await expect(row).toHaveAccessibleName("3 Runs, 1 needs you")
    await expect(row).toHaveAttribute("aria-expanded", "false")
    await expect(list(page)).toHaveCount(0)

    const question = page.getByRole("region", { name: "Question: May I rename the Save button?" })
    const approval = page.getByRole("region", {
      name: "Approval needed: Send mail: sam.carter@example.com",
    })
    const connection = page.getByRole("region", { name: "Connection asked for: lark:report" })
    await expect(question).toBeVisible()
    await expect(approval).toBeVisible()
    await expect(connection).toBeVisible()
    await row.scrollIntoViewIfNeeded()
    await shot(page, "chat-dock-fold-question")

    await question.getByRole("button", { name: "Send answer" }).click()
    await expect.poll(() => calls).toContain("POST /questions/qst_9/answer")
    await approval.getByRole("button", { name: "Decline" }).click()
    await expect.poll(() => calls).toContain("decide apr_1 reject")
    await connection.getByRole("button", { name: "Decline" }).click()
    await expect.poll(() => calls).toContain("decide cnr_1")
    await expect(row).toHaveAttribute("aria-expanded", "false")
  })

  // Scenario: a wake-up names the last of nine Runs. Its chip opens the closed list and that Run's strip, and
  // brings the strip into view; after the owner closed the list again, a second press does the same.
  test("a wake-up's Run chip opens the closed list and its strip", async ({ page }) => {
    await fakeServer(page, reply, { runs: nine(), questions: [] })
    await open(page)
    await write(
      page,
      state(false) +
        kept(1, {
          role: "system",
          kind: "wake",
          event_seq: 1,
          text: "Run run_9 is finished",
          wake: { run_id: "run_9", event: "run.finished", status: "finished" },
        }),
    )

    const row = fold(page)
    await expect(row).toHaveAttribute("aria-expanded", "false")
    const chip = page.getByRole("log").getByRole("button", { name: /^Show Run/ })
    const strip = list(page).getByRole("button", { name: /^Check the invoice totals:/ })

    for (let press = 0; press < 2; press++) {
      await chip.click()
      await expect(row).toHaveAttribute("aria-expanded", "true")
      await expect(strip).toHaveAttribute("aria-expanded", "true")
      await expect(strip).toBeInViewport({ ratio: 1 })

      await row.click()
      await expect(row).toHaveAttribute("aria-expanded", "false")
      await expect(strip).toHaveCount(0)
    }
  })
})

// settled waits for the page's animations and transitions to end, so that a picture shows where things came to rest.
const settled = (page: Page) =>
  page.waitForFunction("document.getAnimations().every((a) => a.playState !== 'running')")

// Scenario: the owner attaches a report with the paperclip and pastes a screenshot (issue #343). Each is a chip
// that uploads into the chat's folder of attachments in the Bot's folder, the report under "report (2).pdf" since
// one is there; Send sends the text with both. In the chat the message shows the screenshot as a picture that
// opens large and the report as a chip that opens it in the pane. A chip removed before Send is not sent.
test("files attached by button and paste are sent and shown with the message", async ({ page }) => {
  let sent: Record<string, unknown> = {}
  const calls = await fakeServer(page, (text, body) => {
    sent = body

    return { status: 201, body: message(2, { role: "owner", text, attachments: body.attachments }) }
  })
  await open(page)
  await write(page, state(false) + kept(1, { role: "owner", text: "add a health page" }))

  await page.getByLabel("Files to attach").setInputFiles([
    { name: "report.pdf", mimeType: "application/pdf", buffer: Buffer.from("%PDF-1.7 report") },
    { name: "stray.txt", mimeType: "text/plain", buffer: Buffer.from("not this one") },
  ])
  await pasteImage(page)

  const chips = page.getByLabel("Files to send")
  await expect(chips.getByText("report.pdf")).toBeVisible()
  await expect(chips.getByText("image.png")).toBeVisible()
  await expect(chips.getByText("Uploading", { exact: false })).toHaveCount(0)
  await expect(chips.locator('[title="report.pdf"] img')).toHaveAttribute("src", /\/pdf\.svg$/)
  await chips.getByRole("button", { name: "Remove stray.txt" }).click()
  await expect(chips.getByText("stray.txt")).toHaveCount(0)
  expect(calls).toContain("POST folders attachments/cht_1")
  expect(calls).toContain("POST uploads attachments/cht_1/report (2).pdf")
  expect(calls).toContain("DELETE file attachments/cht_1/stray.txt")

  const box = page.getByRole("textbox", { name: "Message" })
  await box.fill("the page works, see the report")
  await shot(page, "chat-attach-chips")
  await box.press("Enter")

  await expect
    .poll(() => sent.attachments)
    .toEqual([
      {
        name: "report.pdf",
        path: "attachments/cht_1/report (2).pdf",
        size: 15,
        type: "application/pdf",
      },
      expect.objectContaining({ name: "image.png", path: "attachments/cht_1/image.png" }),
    ])
  await expect(chips).toHaveCount(0)

  await write(
    page,
    kept(2, {
      role: "owner",
      text: "the page works, see the report",
      attachments: sent.attachments,
    }),
  )
  const log = page.getByRole("log")
  const picture = log.getByRole("button", { name: "Preview image.png" })
  await expect(picture.getByRole("img", { name: "image.png" })).toBeVisible()
  await expect(log.getByText("report.pdf")).toBeVisible()
  await settled(page)
  await shot(page, "chat-attachments-sent")

  await picture.click()
  const dialog = page.getByRole("dialog", { name: "image.png" })
  await expect(dialog.getByRole("img", { name: "image.png" })).toBeVisible()
  await settled(page)
  await shot(page, "chat-attachment-image")
  await page.keyboard.press("Escape")
  await expect(dialog).toHaveCount(0)

  await log.getByRole("button", { name: "Open report.pdf" }).click()
  // A PDF opens in the file preview (issue #422), which reads its bytes as /raw does.
  await expect.poll(() => calls).toContain("GET raw attachments/cht_1/report (2).pdf")
  await settled(page)
  await shot(page, "chat-attachment-opened")
})

// Scenario: the owner picks a file over 50 MiB. It is refused with the reason above the box and never uploaded.
test("a file over 50 MiB is refused before it uploads", async ({ page }) => {
  const calls = await fakeServer(page, (text) => ({
    status: 201,
    body: message(2, { role: "owner", text }),
  }))
  await open(page)
  await write(page, state(false))

  // A file on disk, as the owner's would be: Playwright sends no buffer over 50 MB.
  const big = test.info().outputPath("video.mp4")
  await writeFile(big, Buffer.alloc((50 << 20) + 1))
  await page.getByLabel("Files to attach").setInputFiles(big)
  await expect(page.getByRole("alert")).toHaveText("video.mp4 is larger than 50 MiB.")
  expect(calls.filter((c) => c.startsWith("POST uploads"))).toEqual([])
  await shot(page, "chat-attach-refused")
})

// Scenario: the owner chooses the chat's model and effort in the composer (issue #369). The chat starts with its
// Bot's; the model's list is searched and grouped by provider; the effort lists only the chosen model's levels, the
// Bot's first; a model that does not reason has no effort. Each choice is kept on the chat at once.
test("the owner chooses the chat's model and effort in the composer", async ({ page }) => {
  const calls = await fakeServer(page, (text) => ({
    status: 201,
    body: message(2, { role: "owner", text }),
  }))
  await open(page)
  await write(page, state(false))

  const model = page.getByRole("combobox", { name: /^Model:/ })
  await expect(model).toHaveAccessibleName("Model: gpt-sol")
  await expect(page.getByRole("button", { name: "Effort: High" })).toBeVisible()
  await shot(page, "chat-model-bots")

  await model.click()
  const search = page.getByRole("combobox", { name: "Search models" })
  await expect(page.getByRole("group").getByText("gateway")).toBeVisible()
  await shot(page, "chat-model-list")
  await search.fill("luna")
  await expect(page.getByRole("option")).toHaveCount(1)
  await page.getByRole("option", { name: /gpt-luna/ }).click()
  await expect(model).toHaveAccessibleName("Model: gpt-luna")
  await expect
    .poll(() => calls.filter((c) => c.startsWith("PATCH {")))
    .toEqual(['PATCH {"provider":"gateway","model":"gpt-luna","effort":""}'])

  await page.getByRole("button", { name: "Effort: High" }).click()
  await expect(page.getByRole("menuitemradio")).toHaveText(["Bot's: High", "None", "Low", "High"])
  await shot(page, "chat-model-effort")
  await page.getByRole("menuitemradio", { name: "Low" }).click()
  await expect(page.getByRole("button", { name: "Effort: Low" })).toBeVisible()
  await expect
    .poll(() => calls.filter((c) => c.startsWith("PATCH {")).at(-1))
    .toBe('PATCH {"provider":"gateway","model":"gpt-luna","effort":"low"}')
  await shot(page, "chat-model-chosen")

  await model.click()
  await page.getByRole("option", { name: /plain-mini/ }).click()
  await expect(model).toHaveAccessibleName("Model: plain-mini")
  await expect(page.getByRole("button", { name: /^Effort/ })).toHaveCount(0)
  await shot(page, "chat-model-no-effort")
})

const usage = (u: object) => `event: usage
data: ${JSON.stringify(u)}

`

// Scenario: the composer's context meter (issue #384). A chat pi has reported on shows a ring by the model, amber
// from 80 %; its card says how much of the window is used and where pi compacts. Compact asks the server; the chat
// works while pi compacts, and the ring says "–" until pi's next answer measures it again, then red from 90 %.
test("the context meter shows the window and compacts", async ({ page }) => {
  const calls = await fakeServer(
    page,
    (text) => ({ status: 201, body: message(2, { role: "owner", text }) }),
    noWork(),
    botFolder(),
    {
      ...chat,
      context_usage: {
        context_window: 128000,
        reserve_tokens: 19200,
        tokens: 105000,
        percent: 82.03,
      },
    },
  )
  await open(page)
  await write(page, state(false))

  const ring = page.getByRole("button", { name: "Context: 82% used" })
  await expect(ring).toBeVisible()
  await expect(ring).toHaveAttribute("data-tone", "warning")
  await ring.click()
  const card = page.getByRole("dialog")
  await expect(card.getByText("105k / 128k (82%)")).toBeVisible()
  await expect(card.getByText("pi compacts on its own at about 108,800 tokens.")).toBeVisible()
  await settled(page)
  await shot(page, "chat-context-amber")

  await card.getByRole("button", { name: "Compact" }).click()
  await expect.poll(() => calls).toContain(`POST /chats/${chat.id}/compact`)
  await write(page, state(true))
  await expect(card.getByRole("button", { name: "Compact" })).toBeDisabled()

  await write(page, usage({ context_window: 128000, reserve_tokens: 19200 }) + state(false))
  await expect(
    page.getByRole("button", { name: "Context: not measured since it was compacted" }),
  ).toHaveText("–")
  await expect(card.getByText("– / 128k")).toBeVisible()
  await expect(card.getByRole("button", { name: "Compact" })).toBeEnabled()
  await settled(page)
  await shot(page, "chat-context-compacted")

  await page.keyboard.press("Escape")
  await write(
    page,
    usage({ context_window: 128000, reserve_tokens: 19200, tokens: 120000, percent: 93.75 }),
  )
  const full = page.getByRole("button", { name: "Context: 94% used" })
  await expect(full).toHaveAttribute("data-tone", "critical")
  await full.click()
  await expect(card.getByText("120k / 128k (94%)")).toBeVisible()
  await settled(page)
  await shot(page, "chat-context-red")
})

// Scenario: a chat pi has not reported on yet has no ring at all, as in Orca.
test("no context meter before pi reported", async ({ page }) => {
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }))
  await open(page)
  await write(page, state(false))

  await expect(page.getByRole("combobox", { name: /^Model:/ })).toBeVisible()
  await expect(page.getByRole("button", { name: /^Context:/ })).toHaveCount(0)
})

// The tool calls of one turn as the server sends them at each level of the Bot's setting (issue #441): at full with
// their arguments, output and time; at on with the tool's name only; at off none.
const longOutput = `${"412 rows of the report\n".repeat(60)}END OF REPORT`
const fullCalls = [
  {
    role: "tool",
    text: "pi ran read: report.sql",
    parts: [
      {
        type: "tool_result",
        id: "t1",
        name: "read",
        args: { path: "report.sql" },
        output: "SELECT 1",
        duration_ms: 40,
      },
    ],
  },
  {
    role: "tool",
    text: "pi ran bash: superset export",
    parts: [
      {
        type: "tool_result",
        id: "t2",
        name: "bash",
        args: { command: "superset export --dashboard 12" },
        output: longOutput,
        duration_ms: 4200,
      },
    ],
  },
  {
    role: "tool",
    text: "pi ran bash: lark send",
    parts: [
      {
        type: "tool_result",
        id: "t3",
        name: "bash",
        args: { command: "lark send report.xlsx" },
        output: "permission denied",
        error: true,
        duration_ms: 900,
      },
    ],
  },
]
const onCalls = fullCalls.map((m) => ({
  role: "tool",
  text: `pi used ${m.parts[0]!.name}`,
  parts: m.parts.map((p) => ({
    type: p.type,
    id: p.id,
    name: p.name,
    ...("error" in p && { error: true }),
  })),
}))

async function turn(page: Page, calls: object[]) {
  await fakeServer(page, (text) => ({ status: 201, body: message(9, { role: "owner", text }) }))
  await open(page)
  await write(
    page,
    state(false) +
      kept(1, { role: "owner", text: "send the report" }) +
      calls.map((c, i) => kept(i + 2, c)).join("") +
      kept(calls.length + 2, {
        role: "coordinator",
        text: "The report is ready; Lark refused the send.",
      }),
  )
  await expect(page.getByRole("log").getByText("The report is ready")).toBeVisible()
}

// Scenario: the Bot shows its calls in full. Three calls in a row are one group, "Ran 3 tools", marked as failed
// since one did; open, each row says what it did and how long it took, the failed one in red. A row opens to its
// command and the start of its output, and Show all gives the rest.
test("tool calls in full group, open to their command and output, and show all of it", async ({
  page,
}) => {
  await turn(page, fullCalls)
  const log = page.getByRole("log")

  const group = log.getByRole("button", { name: /Ran 3 tools/ })
  await expect(group.getByLabel("failed")).toBeVisible()
  await group.click()
  await expect(log.getByRole("button", { name: /Read\s*report\.sql/ })).toContainText("40ms")
  await expect(log.getByRole("button", { name: /Ran\s*lark send report\.xlsx/ })).toContainText(
    "900ms",
  )
  await shot(page, "chat-tools-full")

  await log.getByRole("button", { name: /Ran\s*superset export/ }).click()
  await expect(log.getByLabel("Input")).toHaveText("superset export --dashboard 12")
  await expect(log.getByLabel("Output")).not.toContainText("END OF REPORT")
  await shot(page, "chat-tools-full-open")

  await log.getByRole("button", { name: /Show all/ }).click()
  await expect(log.getByLabel("Output")).toContainText("END OF REPORT")
})

// Scenario: the Bot shows its calls on: the rows name each tool, without a command, and do not open.
test("tool calls shown on name their tools and do not open", async ({ page }) => {
  await turn(page, onCalls)
  const log = page.getByRole("log")

  await log.getByRole("button", { name: /Ran 3 tools/ }).click()
  await expect(log.getByText("read", { exact: true })).toBeVisible()
  await expect(log.getByText("bash", { exact: true })).toHaveCount(2)
  await expect(log.getByText(/superset export|lark send/)).toHaveCount(0)
  await expect(log.getByRole("button", { name: /^bash/ })).toHaveCount(0)
  await shot(page, "chat-tools-on")
})

// Scenario: the Bot shows no calls: the server sent none, and the chat has the question and the answer only.
test("tool calls shown off leave only the answers", async ({ page }) => {
  await turn(page, [])
  const log = page.getByRole("log")

  await expect(log.getByRole("button", { name: /Ran \d+ tools?/ })).toHaveCount(0)
  await expect(log.getByText("send the report")).toBeVisible()
  await shot(page, "chat-tools-off")
})

// Scenario: the owner writes in a chat, goes to another chat and comes back, then reloads (issue #433): what was
// written is still there. Sent, the draft goes and a reload finds the box empty. In the empty box ↑ brings back
// what the chat sent, newest first, and ↓ goes back to the empty box.
test("a chat keeps its draft, and ↑ brings back what it sent", async ({ page }) => {
  await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }))
  // The other chat: another Bot's main chat (issue #471), listed beside this one, with no work of its own.
  const other = { ...chat, id: "cht_2", title: "login page", bot: "bot_reviewer" }
  const reviewer = { ...builder, id: "bot_reviewer", main: false, name: "reviewer", position: 1 }
  await page.route(
    (url) =>
      url.pathname.startsWith("/api/v1/") &&
      (url.pathname === "/api/v1/chats" ||
        url.pathname === "/api/v1/bots" ||
        url.pathname.startsWith(`/api/v1/chats/${other.id}`) ||
        url.searchParams.get("chat_id") === other.id),
    (route) => {
      const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
      const body =
        path === "/chats"
          ? { data: [chat, other] }
          : path === "/bots"
            ? {
                data: [
                  { ...builder, position: 0, main_chat: chat.id },
                  { ...reviewer, main_chat: other.id },
                ],
              }
            : path === `/chats/${other.id}`
              ? other
              : { data: [] }

      return route.fulfill({ contentType: "application/json", body: JSON.stringify(body) })
    },
  )
  // goTo opens a Bot's main chat from its row in the list, which a phone shows in the drawer behind ≡.
  const goTo = async (title: string) => {
    await openMenu(page)
    const row = page
      .getByRole("navigation", { name: "Bots" })
      .getByRole("link", { name: title })
      .filter({ visible: true })
      .first()
    await expect(row).toBeVisible()
    await row.click()
  }

  await open(page)
  await write(page, state(false) + kept(1, { role: "owner", text: "add a health page" }))
  const box = page.getByRole("textbox", { name: "Message" })
  await box.fill("and a test for it")

  await goTo("login page")
  await expect(page).toHaveURL(/\/chats\/cht_2$/)
  await expect(box).toHaveValue("")

  await goTo("health page")
  await expect(page).toHaveURL(/\/chats\/cht_1$/)
  await expect(box).toHaveValue("and a test for it")

  await page.reload()
  await expect.poll(() => streams(page)).toBe(1)
  await write(page, state(false) + kept(1, { role: "owner", text: "add a health page" }))
  await expect(box).toHaveValue("and a test for it")
  await shot(page, "chat-draft-kept")

  // The reload waits for the send to be answered, so the chat it reloads holds the message (issue #472); a reload
  // while it is on its way stops it, and its text is not kept as the draft then either (issue #480).
  const sent = page.waitForResponse(
    (r) => r.url().endsWith(`/chats/${chat.id}/messages`) && r.request().method() === "POST",
  )
  await box.press("Enter")
  await expect(box).toHaveValue("")
  await (await sent).finished()
  await write(page, kept(2, { role: "owner", text: "and a test for it" }))
  await page.reload()
  await expect.poll(() => streams(page)).toBe(1)
  await write(
    page,
    state(false) +
      kept(1, { role: "owner", text: "add a health page" }) +
      kept(2, { role: "owner", text: "and a test for it" }),
  )
  const log = page.getByRole("log")
  await expect(log.getByText("and a test for it")).toBeVisible()
  await expect(box).toHaveValue("")

  await box.focus()
  await box.press("ArrowUp")
  await expect(box).toHaveValue("and a test for it")
  await box.press("ArrowUp")
  await expect(box).toHaveValue("add a health page")
  await shot(page, "chat-recall")
  await box.press("ArrowDown")
  await expect(box).toHaveValue("and a test for it")
  await box.press("ArrowDown")
  await expect(box).toHaveValue("")
})

// Scenario: the owner writes twice while the Bot works (issue #497). The server keeps both in the chat's queue (202),
// which the stream shows above the composer; Send now and Remove go to the server, and Edit takes the message out
// and puts its text back in the composer.
test("messages written while the Bot works wait above the composer", async ({ page }) => {
  const calls = await fakeServer(page, (text) => ({
    status: 202,
    body: { id: 1, chat_id: chat.id, text, created_at: "2026-11-09T10:00:00Z" },
  }))
  await open(page)
  await write(page, state(true))
  await write(page, kept(1, { role: "owner", text: "Build the sales report for October" }))

  const box = page.getByRole("textbox", { name: "Message" })
  await box.fill("and add the totals per region")
  await box.press("Enter")
  await expect(box).toHaveValue("")

  const queue = (items: { id: number; text: string }[]) =>
    `event: queue\ndata: ${JSON.stringify({
      items: items.map((i) => ({ ...i, chat_id: chat.id, created_at: "2026-11-09T10:00:00Z" })),
    })}\n\n`
  await write(
    page,
    queue([
      { id: 1, text: "and add the totals per region" },
      { id: 2, text: "use the new price list" },
      { id: 3, text: "queued 3" },
    ]),
  )

  const strip = page.getByRole("list", { name: "Queued messages" })
  await expect(strip.getByRole("listitem")).toHaveCount(3)
  await expect(page.getByText("and add the totals per region")).toHaveCount(1)
  // The Bot works, so its spinner never settles: the picture is taken once the strip is drawn.
  await shot(page, "chat-queue")

  const rows = strip.getByRole("listitem")
  await rows.nth(1).getByRole("button", { name: "Send queued message now" }).click()
  await expect.poll(() => calls).toContain("send now 2")
  await rows.nth(0).getByRole("button", { name: "Remove queued message" }).click()
  await expect.poll(() => calls).toContain("remove 1")
  await rows.nth(2).getByRole("button", { name: "Edit queued message" }).click()
  await expect.poll(() => calls).toContain("remove 3")
  await expect(box).toHaveValue("queued 3")

  await write(page, queue([]))
  await expect(strip).toHaveCount(0)
})

// Scenario: a long chat opens on a slow link (issue #1129). While its newest page is on its way the chat says it is
// loading, never "Send a message to start."; once the page comes, the chat stands at its end at once, with no slide
// down to it: every scroll the page makes lands at the bottom.
test("a long chat says it is loading, then opens at its end without sliding", async ({ page }) => {
  const older = Array.from({ length: 120 }, (_, i) =>
    message(i + 1, { role: i % 2 ? "coordinator" : "owner", text: `message ${i + 1}` }),
  )
  await fakeServer(page, () => ({ status: 201, body: {} }), noWork(), botFolder(), chat, older)
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  // Registered after the fake server, so it is asked first, and hands the request on once released.
  await page.route(`**/api/v1/chats/${chat.id}/messages?*`, async (route) => {
    if (route.request().method() === "GET") await held
    await route.fallback()
  })
  // How far from the bottom the chat's scroller stands after each frame, once it has moved: sampled after the frame
  // (a task the frame posts), when the scroller has followed that frame's growth, and not from scroll events, which
  // a headless browser under load may not send for a scroller set before its first paint (a string: the tests have
  // no DOM types).
  await page.addInitScript(`
    globalThis.fromBottom = []
    let scroller
    const sample = () => {
      const log = document.querySelector('[role="log"]')
      if (log && !(scroller && scroller.isConnected)) {
        scroller = [log, ...log.querySelectorAll("div")].find((el) =>
          ["auto", "scroll"].includes(getComputedStyle(el).overflowY))
      }
      if (scroller && scroller.isConnected && scroller.scrollTop > 0) {
        globalThis.fromBottom.push(Math.round(scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop))
      }
    }
    const frame = () => {
      setTimeout(sample, 0)
      requestAnimationFrame(frame)
    }
    requestAnimationFrame(frame)
  `)

  await page.goto(`/chats/${chat.id}`)
  await expect(page.getByRole("status").filter({ hasText: "Loading conversation" })).toBeVisible()
  await expect(page.getByText("Send a message to start.")).toHaveCount(0)
  await shot(page, "chat-loading")

  release()
  await expect.poll(() => streams(page)).toBe(1)
  await write(page, state(false))

  const log = page.getByRole("log")
  await expect(log.getByText("message 120", { exact: true })).toBeInViewport()
  await expect(page.getByText("Loading conversation")).toHaveCount(0)
  // A smooth slide stands above the end for many frames on its way down; an instant one is at the end after each
  // frame, but for a frame the late layout of a row (its markdown loading) may grow the chat before it follows.
  await page.waitForTimeout(500)
  const fromBottom = await page.evaluate(
    () => (globalThis as unknown as { fromBottom: number[] }).fromBottom,
  )
  expect(fromBottom.length).toBeGreaterThan(0)
  const offTwice = fromBottom.some((d, i) => d > 1 && (fromBottom[i + 1] ?? 0) > 1)
  expect(offTwice, `distances from the bottom: ${fromBottom.join(" ")}`).toBe(false)
})

// Scenario: a long chat opens on its newest 50 messages (issues #502, #1129). Scrolling up brings the older ones a
// page of 200 at a time, and the row the owner was reading stays where it was; the stream follows from the newest
// message read.
test("a long chat opens at its end and brings older messages on scroll", async ({ page }) => {
  const older = Array.from({ length: 250 }, (_, i) =>
    message(i + 1, { role: i % 2 ? "coordinator" : "owner", text: `message ${i + 1}` }),
  )
  const calls = await fakeServer(
    page,
    () => ({ status: 201, body: {} }),
    noWork(),
    botFolder(),
    chat,
    older,
  )
  await open(page)
  await write(page, state(false))

  const log = page.getByRole("log")
  // The chat opens at its end before the owner scrolls.
  await expect(log.getByText("message 250", { exact: true })).toBeInViewport()
  await expect(log.getByText("message 201", { exact: true })).toHaveCount(1)
  await expect(log.getByText("message 200", { exact: true })).toHaveCount(0)
  await expect(log.getByRole("button", { name: "Load earlier messages" })).toBeAttached()
  await shot(page, "chat-history-newest")

  // The owner scrolls up with the wheel, to the top of what was read.
  await log.hover()
  await page.mouse.wheel(0, -1_000_000)

  await expect(log.getByText("message 200", { exact: true })).toHaveCount(1)
  await expect(log.getByRole("button", { name: "Load earlier messages" })).toHaveCount(0)
  // The row read before the page came is still on the screen.
  await expect(log.getByText("message 201", { exact: true })).toBeInViewport()
  await shot(page, "chat-history-earlier")
  expect(calls.filter((c) => c.startsWith("history"))).toEqual([
    `history before ${Number.MAX_SAFE_INTEGER}`,
    "history before 201",
  ])
})

// Scenario: the owner picks a subscription's model in the composer (issue #549). The list is grouped by
// subscription; the model is kept under its subscription, and its effort levels are the gateway's for it.
test("a subscription's model is chosen under its subscription", async ({ page }) => {
  const calls = await fakeServer(page, (text) => ({
    status: 201,
    body: message(2, { role: "owner", text }),
  }))
  await open(page)
  await write(page, state(false))

  const model = page.getByRole("combobox", { name: /^Model:/ })
  await model.click()
  await expect(page.getByRole("group").getByText("claude-subscription")).toBeVisible()
  await expect(page.getByRole("group").getByText("codex-subscription")).toBeVisible()
  await shot(page, "chat-model-subscriptions")

  await page
    .getByRole("group")
    .filter({ hasText: "claude-subscription" })
    .getByRole("option", { name: /Claude Opus 5.5/ })
    .click()
  await expect(model).toHaveAccessibleName(/Opus/)
  await expect
    .poll(() => calls.filter((c) => c.startsWith("PATCH {")).at(-1))
    .toBe('PATCH {"provider":"claude-subscription","model":"claude-opus-5-5","effort":""}')

  await page.getByRole("button", { name: /^Effort/ }).click()
  await expect(page.getByRole("menuitemradio")).toHaveText([
    "Bot's: High",
    "Low",
    "Medium",
    "High",
    "Max",
  ])
  await shot(page, "chat-model-subscription-effort")
})

const chatWidth = (page: Page) =>
  page.getByRole("region", { name: "Appearance" }).getByRole("combobox", { name: "Chat width" })

test("Chat width defaults to Comfortable and can be chosen using only the keyboard", async ({
  page,
}) => {
  await fakeServer(page, () => ({ status: 500, body: {} }))
  await page.goto("/settings/general")
  const width = chatWidth(page)
  await expect(width).toHaveAccessibleDescription(
    "Set how wide messages and the composer can grow on large screens.",
  )
  const html = page.locator("html")
  await expect(width.getByText("Comfortable", { exact: true })).toBeVisible()
  await expect(width).not.toContainText("(default)")
  await expect(html).toHaveCSS("--chat-content-max-width", "46rem")

  await page.evaluate("localStorage.setItem('chat-width', 'unknown')")
  await page.reload()
  await expect(width.getByText("Comfortable", { exact: true })).toBeVisible()
  await expect(html).toHaveCSS("--chat-content-max-width", "46rem")

  await page
    .getByRole("radiogroup", { name: "Color mode" })
    .getByRole("radio", { checked: true })
    .focus()
  await page.keyboard.press("Tab")
  await expect(width).toBeFocused()
  await page.keyboard.press("Enter")
  // Base UI can defer focus into the popup until the next animation frame.
  await expect(
    page.getByRole("option", { name: "Comfortable (default)", exact: true, selected: true }),
  ).toBeFocused()
  await page.keyboard.press("End")
  await expect(page.getByRole("option", { name: "Full" })).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(width.getByText("Full", { exact: true })).toBeVisible()
  await expect(html).toHaveCSS("--chat-content-max-width", "100%")
})

test("Chat width updates the whole chat across tabs and reloads while keeping each pane fitted", async ({
  page,
  context,
}, testInfo) => {
  const desktop = testInfo.project.name === "desktop"
  if (desktop) await page.setViewportSize({ width: 1800, height: 1020 })

  const shots = !!process.env.UI_CHECK
  const fakeChat = (tab: Page) => fakeServer(tab, () => ({ status: 500, body: {} }))
  await fakeChat(page)
  const settings = await context.newPage()
  await fakeChat(settings)
  await settings.goto("/settings/general")

  const taskTab = await context.newPage()
  await fakeChat(taskTab)
  await taskTab.goto(`/chats/${chat.id}?task=tsk_1`)
  const taskPanel = taskTab.getByRole("dialog")

  const report = [
    "### Preview build summary",
    "",
    "| Check | Result | Preview environment |",
    "| --- | --- | --- |",
    "| Web client build | Passed | Linux runner, Chromium |",
    "| Database migrations | Passed | Fresh database and upgrade from the last release |",
    "| Content layout | Passed | Desktop split pane and phone viewport |",
    "",
    "To reproduce the preview build:",
    "",
    "```sh",
    "pnpm --dir web install --frozen-lockfile",
    "pnpm --dir web build && pnpm --dir web preview --host 127.0.0.1",
    "```",
  ].join("\n")
  const queue = {
    id: 1,
    chat_id: chat.id,
    text: "Include a short checklist",
    created_at: chat.created_at,
  }
  const drawChat = async () => {
    await expect.poll(() => streams(page)).toBe(1)
    await write(
      page,
      kept(1, { role: "owner", text: "Summarize the preview build checks." }) +
        kept(2, { role: "coordinator", text: report }) +
        `event: queue\ndata: ${JSON.stringify({ items: [queue] })}\n\n`,
    )
    await expect(page.getByRole("table")).toBeVisible()
    await expect(page.getByText(/pnpm --dir web build/)).toBeVisible()
  }

  await page.goto(`/chats/${chat.id}`)
  await drawChat()
  const log = page.getByRole("log")
  const column = log.locator(".chat-content-lane")
  const composer = page
    .locator("form")
    .filter({ has: page.getByRole("textbox", { name: "Message" }) })
  const queued = page.getByTestId("queued-strip")
  const files = page.getByRole("complementary", { name: "Files" })
  const filesButton = page.getByRole("button", { name: "Files", exact: true })

  const fits = async () => {
    await expect
      .poll(() => page.evaluate("document.documentElement.scrollWidth - innerWidth"))
      .toBe(0)
    const pane = (await log.boundingBox())!
    for (const part of [column, composer, queued]) {
      const box = (await part.boundingBox())!
      expect(box.x).toBeGreaterThanOrEqual(pane.x - 1)
      expect(box.x + box.width).toBeLessThanOrEqual(pane.x + pane.width + 1)
    }
  }
  const checkWidth = async (maxWidth: string) => {
    for (const part of [column, composer, queued])
      await expect(part).toHaveCSS("max-width", maxWidth)
    await expect(taskPanel).toHaveCSS("max-width", "736px")
    await fits()
  }

  for (const [choice, maxWidth] of [
    ["Comfortable", "736px"],
    ["Wide", "1152px"],
    ["Full", "100%"],
  ]) {
    const width = chatWidth(settings)
    if (choice !== "Comfortable") {
      await width.click()
      await settings.getByRole("option", { name: choice }).click()
    }
    await expect(width.getByText(choice, { exact: true })).toBeVisible()
    await checkWidth(maxWidth)

    if (choice !== "Comfortable") {
      await page.reload()
      await drawChat()
      await settings.reload()
      await expect(width.getByText(choice, { exact: true })).toBeVisible()
      await checkWidth(maxWidth)
    }

    if (shots) {
      await page.bringToFront()
      await shot(page, `chat-width-${choice.toLowerCase()}-dark`)
      await page.keyboard.press("d")
      await expect(page.locator("html")).toHaveClass(/\blight\b/)
      await shot(page, `chat-width-${choice.toLowerCase()}-light`)
      await page.keyboard.press("d")
      await expect(page.locator("html")).toHaveClass(/\bdark\b/)
    }

    if (desktop) {
      await filesButton.click()
      await expect(files).toBeVisible()
      await fits()
      await filesButton.click()
      await expect(files).toBeHidden()
    }
  }
})

const backgrounds = [
  ["misty-lake", "Misty lake"],
  ["pine-forest", "Pine forest"],
  ["sand-dunes", "Sand dunes"],
  ["quiet-coast", "Quiet coast"],
  ["moonlit-hills", "Moonlit hills"],
] as const

async function backgroundServer(page: Page, id = "none", work = noWork()) {
  await fakeServer(page, () => ({ status: 500, body: {} }), work)
  let refuse = false
  let cannotRead = false
  const images = new Set<string>()
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname
    if (/^\/chat-backgrounds\/[^/]+\.webp$/.test(path)) images.add(path)
  })
  await page.route("**/api/v1/me/chat-background", async (route) => {
    if (route.request().method() === "PUT") {
      if (refuse) return route.fulfill({ status: 503, json: { message: "Unavailable" } })
      id = (route.request().postDataJSON() as { id: string }).id
    } else if (cannotRead) {
      return route.fulfill({ status: 503, json: { message: "Unavailable" } })
    }
    return route.fulfill({ json: { id } })
  })

  return {
    images,
    choose: (next: string) => {
      id = next
    },
    refuse: () => {
      refuse = true
    },
    cannotRead: () => {
      cannotRead = true
    },
  }
}

const backgroundPicker = (page: Page) => page.getByRole("radiogroup", { name: "Chat background" })
const backgroundImage = (page: Page) => page.locator("img[data-chat-background]")

function readChatSecondaryPalette(page: Page) {
  return page.locator(".chat-background-surface").evaluate((surface) => {
    const view = surface.ownerDocument.defaultView!
    const palette = view.getComputedStyle(surface)
    const root = view.getComputedStyle(surface.ownerDocument.documentElement)
    const mixed = `color-mix(in srgb, ${palette.getPropertyValue("--foreground")} 88%, ${palette.backgroundColor})`
    const tokens = ["--muted-foreground", "--secondary-label"]
    const probe = surface.ownerDocument.createElement("span")
    probe.hidden = true
    probe.style.setProperty("forced-color-adjust", "none")
    surface.append(probe)
    function resolve(color: string) {
      probe.style.color = color
      return view.getComputedStyle(probe).color
    }
    try {
      return {
        actual: tokens.map((token) => resolve(`var(${token})`)),
        plain: tokens.map((token) => resolve(root.getPropertyValue(token))),
        mixed: tokens.map(() => resolve(mixed)),
      }
    } finally {
      probe.remove()
    }
  })
}

async function expectChatSecondaryPalette(page: Page, expected: "plain" | "mixed") {
  const palette = await readChatSecondaryPalette(page)
  expect(palette.actual).toEqual(palette[expected])
}

test("chat background follows the account, is keyboard selectable, and rolls back on failure", async ({
  page,
}) => {
  const server = await backgroundServer(page)
  const initialRead = page.waitForResponse("**/api/v1/me/chat-background")
  await page.goto("/")
  await initialRead
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible()
  await expect(backgroundImage(page)).toHaveCount(0)
  expect([...server.images]).toEqual([])
  await expectChatSecondaryPalette(page, "plain")

  await page.goto("/settings/general")
  const picker = backgroundPicker(page)
  const none = picker.getByRole("radio", { name: "None", exact: true })
  const lake = picker.getByRole("radio", { name: "Misty lake" })
  await expect(picker.getByRole("radio")).toHaveCount(6)
  for (const [, name] of backgrounds)
    await expect(picker.getByRole("radio", { name })).toBeVisible()
  await expect(none).toBeChecked()
  await expect(picker).toHaveAttribute("aria-busy", "false")
  expect([...server.images]).toEqual([])

  await page.getByRole("combobox", { name: "Chat width" }).focus()
  await page.keyboard.press("Tab")
  await expect(none).toBeFocused()
  await page.keyboard.press("ArrowRight")
  await page.keyboard.press("Space")
  await expect(lake).toBeChecked()
  await expect(picker).toHaveAttribute("aria-busy", "false")
  await expect(backgroundImage(page)).toHaveCount(0)

  await page.reload()
  await expect(lake).toBeChecked()
  expect([...server.images]).toEqual([])
  await page.goto(`/chats/${chat.id}`)
  await expect(backgroundImage(page)).toBeVisible()
  await expect(backgroundImage(page)).toHaveAttribute("aria-hidden", "true")
  await expect(backgroundImage(page)).toHaveCSS("pointer-events", "none")
  expect([...server.images]).toEqual(["/chat-backgrounds/misty-lake.webp"])

  await page.goto("/inbox")
  await expect(backgroundImage(page)).toHaveCount(0)
  await page.goto("/")
  await expect(backgroundImage(page)).toBeVisible()

  await page.goto("/settings/general")
  await none.click()
  await expect(none).toBeChecked()
  await expect(picker).toHaveAttribute("aria-busy", "false")
  await page.goto("/")
  await expect(backgroundImage(page)).toHaveCount(0)

  server.refuse()
  await page.goto("/settings/general")
  await expect(lake).toBeEnabled()
  await lake.click()
  await expect(page.getByText("Could not save chat background.")).toBeVisible()
  await expect(none).toBeChecked()
})

test("the chat stays plain with unknown or unreadable preferences, and with a broken image", async ({
  page,
}) => {
  const server = await backgroundServer(page, "retired")
  await page.goto("/settings/general")
  await expect(
    backgroundPicker(page).getByRole("radio", { name: "None", exact: true }),
  ).toBeChecked()
  await page.goto("/")
  await expect(backgroundImage(page)).toHaveCount(0)
  expect([...server.images]).toEqual([])

  let failImage!: () => void
  const blocked = new Promise<void>((resolve) => {
    failImage = resolve
  })
  await page.route("**/chat-backgrounds/misty-lake.webp", async (route) => {
    await blocked
    await route.abort()
  })
  await page.goto("/settings/general")
  const lake = backgroundPicker(page).getByRole("radio", { name: "Misty lake" })
  await lake.click()
  await expect(backgroundPicker(page)).toHaveAttribute("aria-busy", "false")
  await page.goto("/", { waitUntil: "domcontentloaded" })
  await expect(backgroundImage(page)).toHaveCount(1)
  await expect(backgroundImage(page)).toBeHidden()
  await expectChatSecondaryPalette(page, "plain")
  failImage()
  await expect(backgroundImage(page)).toHaveCount(0)
  await expectChatSecondaryPalette(page, "plain")
  await page.goto("/settings/general")
  await expect(lake).toBeChecked()
  server.cannotRead()
  const read = page.waitForResponse("**/api/v1/me/chat-background")
  await page.goto("/")
  await read
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible()
  await expect(backgroundImage(page)).toHaveCount(0)
})

// Measure actual palette colors independently of the optimizer, using WCAG relative luminance.
function measureChatBackground(page: Page) {
  return page.evaluate<{ opacity: number; minimum: number }>(`(() => {
    const img = document.querySelector("[data-chat-background]");
    const host = img.parentElement;
    const opacity = Number(getComputedStyle(img).opacity);
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 1;
    const ctx = canvas.getContext("2d");
    function rgba(css) {
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = css;
      ctx.fillRect(0, 0, 1, 1);
      return Array.from(ctx.getImageData(0, 0, 1, 1).data);
    }
    function luminance(rgb) {
      return rgb.reduce((sum, value, i) => {
        const x = value / 255;
        return sum + [0.2126, 0.7152, 0.0722][i] *
          (x <= 0.04045 ? x / 12.92 : Math.pow((x + 0.055) / 1.055, 2.4));
      }, 0);
    }
    const surface = rgba(getComputedStyle(host).backgroundColor).slice(0, 3);
    const probe = document.createElement("span");
    host.append(probe);
    const minima = [
      "text-foreground", "text-foreground/90", "text-foreground/80",
      "text-muted-foreground", "text-secondary-label", "text-link",
    ].flatMap((className) => {
      probe.className = className;
      const [red, green, blue, alpha] = rgba(getComputedStyle(probe).color);
      return [0, 255].map((pixel) => {
        const painted = surface.map((channel) => channel * (1 - opacity) + pixel * opacity);
        const text = [red, green, blue].map((v, i) => v * alpha / 255 + painted[i] * (1 - alpha / 255));
        const a = luminance(painted) + 0.05;
        const b = luminance(text) + 0.05;
        return Math.max(a, b) / Math.min(a, b);
      });
    });
    probe.remove();
    return { opacity, minimum: Math.min(...minima) };
  })()`)
}

test("chat background caps opacity and applies the light factor", async ({ page }) => {
  await backgroundServer(page, "misty-lake")
  await page.addInitScript(() => localStorage.setItem("theme", "system"))
  await page.emulateMedia({ colorScheme: "dark" })
  await page.goto("/")
  await page.addStyleTag({
    content: `.dark { --background: black; --foreground: white; --muted-foreground: white;
      --secondary-label: white; --info-foreground: white; }
      .light { --background: white; --foreground: black; --muted-foreground: black;
      --secondary-label: black; --info-foreground: black; }`,
  })
  await page.emulateMedia({ colorScheme: "light" })
  await expect(backgroundImage(page)).toBeVisible()
  await expect.poll(async () => (await measureChatBackground(page)).opacity).toBeCloseTo(0.208, 4)
  await page.emulateMedia({ colorScheme: "dark" })
  await expect.poll(async () => (await measureChatBackground(page)).opacity).toBeCloseTo(0.32, 4)
})

test("chat background respects display preferences and follows changes to System theme", async ({
  page,
  context,
}) => {
  await backgroundServer(page, "misty-lake")
  await page.addInitScript(() => localStorage.setItem("theme", "system"))
  await page.emulateMedia({ colorScheme: "dark" })
  await page.goto("/")
  const image = backgroundImage(page)
  await expect(image).toBeVisible()
  const dark = await measureChatBackground(page)
  const darkPalette = await readChatSecondaryPalette(page)
  await shot(page, "new-chat-dark")
  await page.emulateMedia({ colorScheme: "light" })
  await expect.poll(async () => (await measureChatBackground(page)).opacity).not.toBe(dark.opacity)
  const light = await measureChatBackground(page)
  const lightPalette = await readChatSecondaryPalette(page)
  await shot(page, "new-chat-light")
  if (process.env.UI_CHECK) console.log("New chat", { dark, light, darkPalette, lightPalette })

  expect.soft(darkPalette.actual).toEqual(darkPalette.mixed)
  expect.soft(lightPalette.actual).toEqual(lightPalette.mixed)
  expect.soft(light.opacity).toBeGreaterThan(0.1)
  // Lifted dark canvas (#0a0a0a) yields 0.184175 at WCAG 4.5:1 worst-case contrast.
  expect.soft(dark.opacity).toBeGreaterThanOrEqual(0.184)
  for (const measured of [dark, light]) {
    expect(measured.opacity).toBeLessThanOrEqual(0.32)
    expect(measured.minimum).toBeGreaterThanOrEqual(4.5)
  }

  const cdp = await context.newCDPSession(page)
  for (const [name, value] of [
    ["forced-colors", "active"],
    ["prefers-contrast", "more"],
    ["prefers-reduced-transparency", "reduce"],
  ]) {
    await cdp.send("Emulation.setEmulatedMedia", { features: [{ name, value }] })
    await expect.poll(() => page.evaluate(`matchMedia("(${name}: ${value})").matches`)).toBe(true)
    await expect(image).toBeHidden()
    await expectChatSecondaryPalette(page, "plain")
    await cdp.send("Emulation.setEmulatedMedia", { features: [] })
    await expect(image).toBeVisible()
  }
})

test("chat background leaves each theme choice alone and covers a long chat", async ({
  page,
  context,
}) => {
  await backgroundServer(page)
  const theme = page.getByRole("radiogroup", { name: "Color mode" })
  const picker = backgroundPicker(page)

  await page.goto("/settings/general")
  for (const [mode, label] of [
    ["System", "Misty lake"],
    ["Light", "Pine forest"],
    ["Dark", "Quiet coast"],
  ]) {
    const choice = theme.getByRole("radio", { name: mode, exact: true })
    await choice.click()
    await picker.getByRole("radio", { name: label, exact: true }).click()
    await expect(choice).toBeChecked()
    await expect(picker).toHaveAttribute("aria-busy", "false")
    await page.reload()
    await expect(choice).toBeChecked()
    await expect(picker.getByRole("radio", { name: label, exact: true })).toBeChecked()
  }

  await page.goto(`/chats/${chat.id}`)
  await expect(backgroundImage(page)).toBeVisible()
  await drawLongChat(page)
  const before = await backgroundImage(page).boundingBox()
  await page.getByText("Preview build check 1", { exact: true }).scrollIntoViewIfNeeded()
  expect(await backgroundImage(page).boundingBox()).toEqual(before)
  const composer = page.getByRole("textbox", { name: "Message" })
  await composer.click()
  await expect(composer).toBeFocused()
  await expect(composer).toBeInViewport({ ratio: 1 })
  if (test.info().project.name === "phone") {
    const viewport = page.viewportSize()!
    const cdp = await context.newCDPSession(page)
    await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: { bottom: 34 } })
    await expect
      .poll(async () => {
        const box = (await composer.boundingBox())!
        return viewport.height - box.y - box.height
      })
      .toBeGreaterThanOrEqual(34)
    // A smaller layout viewport exercises the focused composer with keyboard-sized space removed.
    await page.setViewportSize({ width: viewport.width, height: viewport.height - 280 })
    await expect(composer).toBeFocused()
    await expect(composer).toBeInViewport({ ratio: 1 })
    await page.setViewportSize(viewport)
    await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: {} })
  }
})

const codeBlock = '[data-streamdown="code-block"]'
const commentToken = (page: Page) =>
  page
    .locator(`${codeBlock} code span[style*="--sdm-c"]`)
    .getByText("// Build a preview", { exact: true })

async function drawLongChat(page: Page) {
  await expect.poll(() => streams(page)).toBe(1)
  await write(
    page,
    Array.from({ length: 19 }, (_, i) =>
      kept(i + 1, { role: "owner", text: `Preview build check ${i + 1}` }),
    ).join("") +
      kept(20, {
        role: "system",
        kind: "artifact",
        artifact: {
          id: "art_preview",
          title: "Preview report",
          type: "file",
          revision: 1,
          updated_at: chat.created_at,
        },
      }) +
      kept(21, { role: "owner", text: "Preview build check 20" }) +
      kept(22, fullCalls[0]!) +
      kept(23, {
        role: "coordinator",
        text:
          "The preview uses a local API and a production web build. " +
          "Every check uses the same settings as the release job, so it can be reproduced before publishing.\n\n" +
          "The report records the result of each step and shows the [build guide](https://example.com/build). " +
          "A repeat run starts from the same inputs, which makes it easier to tell whether a change affected the result.\n\n" +
          "| Check | Result |\n| --- | --- |\n| Build | Passed |\n\n```js\n// Build a preview\nconst mode = 'preview'\n```",
      }),
  )
  await expect(page.getByRole("table")).toBeInViewport()
  // Streamdown's fallback renders whole lines while Shiki loads. Wait for the
  // standalone keyword so the contrast check measures the highlighted tokens.
  await expect(page.locator(codeBlock).getByText("const", { exact: true })).toBeVisible({
    timeout: highlightTimeout,
  })
  await expect(commentToken(page)).toBeInViewport()
  await expect(page.getByText(/report\.sql/).first()).toBeInViewport()
}

// Sample the actual backdrop under each text run. Chromium paints the same frame
// with the glyphs hidden, including the photo, translucent surfaces and code tint.
async function renderedChatContrast(page: Page, targets: string) {
  await page.evaluate("document.fonts.ready")
  const samples = await page.evaluate<{ kind: string; color: number[]; rect: number[] }[]>(`(() => {
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 1;
    const context = canvas.getContext("2d");
    const samples = [];
    const targets = ${targets};
    for (const [kind, selector, text] of targets) {
      for (const element of document.querySelectorAll(selector)) {
        const placeholder = kind === "composer";
        const node = element.firstChild;
        if (!placeholder && (node?.nodeType !== Node.TEXT_NODE || !node.textContent.trim())) continue;
        if (text !== null && node.textContent.trim() !== text) continue;
        if (kind === "code text" && node.textContent.startsWith("//")) continue;
        const range = document.createRange();
        range.selectNodeContents(element);
        context.clearRect(0, 0, 1, 1);
        context.fillStyle = getComputedStyle(element, placeholder ? "::placeholder" : null).color;
        context.fillRect(0, 0, 1, 1);
        const color = [...context.getImageData(0, 0, 1, 1).data];
        for (const box of placeholder ? [element.getBoundingClientRect()] : range.getClientRects()) {
          samples.push({ kind, color, rect: [box.left, box.top, box.right, box.bottom] });
        }
        element.setAttribute("data-contrast-sample", "");
      }
    }
    return samples;
  })()`)
  const backdrop = await page.screenshot({
    scale: "css",
    style:
      "[data-contrast-sample], [data-contrast-sample]::placeholder { -webkit-text-fill-color: transparent !important; text-decoration-color: transparent !important; }",
  })
  await page.evaluate(`document.querySelectorAll("[data-contrast-sample]").forEach((element) =>
    element.removeAttribute("data-contrast-sample"))`)
  const contrast = await page.evaluate<Record<string, number>>(`(async () => {
    const image = new Image();
    image.src = "data:image/png;base64,${backdrop.toString("base64")}";
    await image.decode();
    const canvas = document.createElement("canvas");
    canvas.width = image.width;
    canvas.height = image.height;
    const context = canvas.getContext("2d");
    context.drawImage(image, 0, 0);

    function luminance(rgb) {
      return rgb.reduce((sum, value, i) => {
        const x = value / 255;
        return sum + [0.2126, 0.7152, 0.0722][i] *
          (x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4);
      }, 0);
    }
    const minimum = {};
    for (const { kind, color, rect } of ${JSON.stringify(samples)}) {
      const [left, top, right, bottom] = rect;
      const x = Math.ceil(left), y = Math.ceil(top);
      const width = Math.floor(right) - x, height = Math.floor(bottom) - y;
      if (x < 0 || y < 0 || width < 1 || height < 1 || right > image.width || bottom > image.height) {
        throw new Error(kind + " text outside screenshot: " + rect.join(", "));
      }
      const { data } = context.getImageData(x, y, width, height);
      const alpha = color[3] / 255;
      for (let i = 0; i < data.length; i += 4) {
        const bg = [data[i], data[i + 1], data[i + 2]];
        const fg = bg.map((v, c) => v * (1 - alpha) + color[c] * alpha);
        const a = luminance(fg) + 0.05, b = luminance(bg) + 0.05;
        minimum[kind] = Math.min(minimum[kind] ?? Infinity, Math.max(a, b) / Math.min(a, b));
      }
    }
    return minimum;
  })()`)
  return { contrast, colors: Object.fromEntries(samples.map(({ kind, color }) => [kind, color])) }
}

async function statusContrast(page: Page, label: Locator) {
  await label.scrollIntoViewIfNeeded()
  await label.evaluate((element) => element.setAttribute("data-status-sample", ""))
  try {
    const sampled = await renderedChatContrast(page, '[["status", "[data-status-sample]", null]]')
    expect(sampled.contrast.status).toBeDefined()
    return sampled.contrast.status!
  } finally {
    await label.evaluate((element) => element.removeAttribute("data-status-sample"))
  }
}

for (const mode of ["light", "dark"] as const)
  for (const [id] of backgrounds) {
    test(`chat background preserves status text contrast in ${mode} over ${id}`, async ({
      page,
    }) => {
      // Screenshots of one image are enough; the ratios are measured over every image.
      const snap = (name: string) => (id === "misty-lake" ? shot(page, name) : Promise.resolve())
      await page.addInitScript((mode) => localStorage.setItem("theme", mode), mode)
      await backgroundServer(page, id, {
        runs: [
          {
            ...openRun("run_1", "Review the release", [
              task("tsk_1", 1, "Review the release PR", "succeeded"),
            ]),
            review_stall: {
              task_id: "tsk_1",
              pull_request: "https://github.com/owner/repo/pull/841",
              verdict: "incorrect",
              merge_state: "BLOCKED",
              mergeable: "MERGEABLE",
              checks: "PASSING",
              waiting_for_owner: true,
            },
          },
          openRun("run_2", "Write the release notes", [task("tsk_2", 1, "Draft notes", "running")]),
          openRun("run_3", "Check the backups", [task("tsk_3", 1, "Read the logs", "failed")]),
          openRun("run_4", "Translate the settings", [
            task("tsk_4", 1, "Translate labels", "ready"),
          ]),
        ],
        questions: [],
      })
      await open(page)
      await expect(backgroundImage(page)).toBeVisible()
      await write(
        page,
        state(false) + kept(1, { role: "owner", text: "How is the release going?" }),
      )
      await page.addStyleTag({ content: "* { transition: none !important; }" })

      const fold = page.getByRole("button", { name: "4 Runs, 1 needs you, 1 failed" })
      await snap(`chat-status-folded-${mode}`)
      await fold.click()
      const dock = page.getByRole("list", { name: "Runs of this chat" })
      await expect(dock).toBeVisible()
      await page.mouse.move(0, 0)
      await snap(`chat-status-open-${mode}`)

      const contrast: Record<string, number> = {}
      const review = dock.getByRole("button", { name: /^Review the release: Waiting for you/ })
      for (const [name, label] of [
        ["review", review.getByText("Waiting for you", { exact: true })],
        ["working", dock.getByText("Working", { exact: true })],
        ["failed", dock.getByText("Failed", { exact: true })],
        ["queued", dock.getByText("Queued", { exact: true })],
      ] as const) {
        contrast[name] = await statusContrast(page, label)
      }
      if (test.info().project.name === "desktop") {
        await review.hover()
        contrast.hovered = await statusContrast(
          page,
          review.getByText("Waiting for you", { exact: true }),
        )
      }
      await review.click()
      contrast.done = await statusContrast(
        page,
        dock.getByRole("list", { name: "Tasks" }).getByText("Done", { exact: true }),
      )
      if (process.env.UI_CHECK)
        console.log("Dock contrast", mode, id, test.info().project.name, contrast)
      for (const [label, ratio] of Object.entries(contrast)) {
        expect
          .soft(ratio, `${label} (dock ${JSON.stringify(contrast)})`)
          .toBeGreaterThanOrEqual(4.5)
      }

      await fold.click()
      await page.mouse.move(0, 0)
      await write(
        page,
        ["blocked", "failed", "succeeded"]
          .map((status, index) =>
            kept(index + 2, {
              role: "system",
              kind: "wake",
              event_seq: index + 2,
              wake: { event: "task.status", status },
            }),
          )
          .join("") +
          ["approved", "rejected"]
            .map((status, index) =>
              kept(index + 5, {
                role: "system",
                kind: "approval",
                approval: { title: "Send the report", action_name: "Send mail", status },
              }),
            )
            .join(""),
      )
      const log = page.getByRole("log")
      const noticeStatus = ["blocked", "failed", "done", "Approved", "Denied"]
      const measured: Record<string, number> = {}
      await expect(log.getByText("Denied", { exact: true })).toBeVisible()
      await snap(`chat-status-timeline-${mode}`)
      for (const text of noticeStatus) {
        measured[text] = await statusContrast(page, log.getByText(text, { exact: true }))
      }

      // Some status colours predate the image and are already under AA on the plain surface.
      // Keep their existing contrast by comparing the same text with the photo paint disabled.
      await page.addStyleTag({ content: "img[data-chat-background] { opacity: 0 !important; }" })
      const plain: Record<string, number> = {}
      for (const text of noticeStatus) {
        plain[text] = await statusContrast(page, log.getByText(text, { exact: true }))
      }
      if (process.env.UI_CHECK)
        console.log("Timeline contrast", mode, id, test.info().project.name, { measured, plain })
      for (const text of noticeStatus) {
        expect
          .soft(measured[text]!, `${text} (image ${measured[text]}, plain ${plain[text]})`)
          .toBeGreaterThanOrEqual(Math.min(plain[text]!, 4.5))
      }
    })
  }

const transcriptContrastTargets = JSON.stringify([
  ["link", '[data-streamdown="link"]', "build guide"],
  ["code comment", 'code span[style*="--sdm-c"]', "// Build a preview"],
  ["code text", 'code span[style*="--sdm-c"]', null],
  ["muted", '[aria-label="took 40ms"]', "40ms"],
  ["bubble", '[role="log"] div', "Preview build check 20"],
])

const secondaryContrastTargets = JSON.stringify([
  ["bubble time", "[data-contrast-bubble] time", null],
  ["card details", 'button[aria-label="Open Preview report"] span.text-muted-foreground', null],
  ["composer", 'textarea[aria-label="Message"]', null],
])

for (const mode of ["light", "dark"] as const) {
  test(`chat background preserves rendered text contrast in ${mode}`, async ({ page }) => {
    test.setTimeout(60_000)
    const server = await backgroundServer(page)
    await page.addInitScript((mode) => localStorage.setItem("theme", mode), mode)
    const results: Record<string, Record<string, number>> = {}
    const secondary: Record<string, Awaited<ReturnType<typeof renderedChatContrast>>> = {}
    for (const id of ["none", ...backgrounds.map(([id]) => id)]) {
      server.choose(id)
      await page.goto(`/chats/${chat.id}`)
      if (id !== "none") {
        await expect(backgroundImage(page)).toHaveAttribute("src", `/chat-backgrounds/${id}.webp`)
        await expect(backgroundImage(page)).toBeVisible()
      }
      await drawLongChat(page)
      await page.getByText("build guide", { exact: true }).scrollIntoViewIfNeeded()
      results[id] = (await renderedChatContrast(page, transcriptContrastTargets)).contrast
      if (id !== "none") await shot(page, `chat-background-${id}-${mode}`)
      if (id === "none" || id === "misty-lake") {
        const message = page.getByText("Preview build check 20", { exact: true })
        await message.evaluate((element) => element.scrollIntoView({ block: "center" }))
        const bubble = message.locator("..")
        if (test.info().project.name === "desktop") await bubble.hover()
        await bubble.evaluate((element) => element.setAttribute("data-contrast-bubble", ""))
        await expect(page.getByRole("button", { name: "Open Preview report" })).toBeInViewport()
        secondary[id] = await renderedChatContrast(page, secondaryContrastTargets)
        await page.mouse.move(0, 0)
      }
    }
    // The open chat owns a different surface from the new-chat screen.
    const palette = await readChatSecondaryPalette(page)
    if (process.env.UI_CHECK)
      console.log(
        "Secondary contrast",
        JSON.stringify({
          mode,
          device: test.info().project.name,
          secondary,
          openChat: await measureChatBackground(page),
          palette,
        }),
      )
    expect.soft(palette.actual).toEqual(palette.mixed)
    expect(Object.keys(secondary.none!.contrast).sort()).toEqual([
      "bubble time",
      "card details",
      "composer",
    ])
    for (const [kind, contrast] of Object.entries(secondary.none!.contrast)) {
      expect.soft(secondary["misty-lake"]!.contrast[kind]!, kind).toBeGreaterThanOrEqual(contrast)
    }
    const baseline = results.none!
    const classes = ["link", "code comment", "code text", "muted", "bubble"]
    for (const [id, contrast] of Object.entries(results)) {
      expect(Object.keys(contrast).sort()).toEqual([...classes].sort())
      for (const kind of classes) {
        // Code is coloured by code-plugin.ts at 4.5:1 in both themes (issue #1474).
        const minimum = ["link", "code comment", "code text"].includes(kind)
          ? 4.5
          : Math.min(4.5, baseline[kind]!)
        expect
          .soft(contrast[kind]!, `${id} ${kind} (None: ${baseline[kind]})`)
          .toBeGreaterThanOrEqual(minimum - 0.000001)
      }
    }
    if (process.env.UI_CHECK) {
      console.log(
        "Rendered contrast",
        JSON.stringify({ mode, device: test.info().project.name, results }),
      )
      await page.goto("/settings/general")
      await expect(backgroundPicker(page)).toHaveAttribute("aria-busy", "false")
      await page.getByRole("region", { name: "Appearance" }).screenshot({
        path: `${process.env.UI_CHECK}/chat-background-picker-${mode}-${test.info().project.name}.png`,
      })
    }
  })
}

test("chat background keeps code blocks opaque", async ({ page }) => {
  await backgroundServer(page, "quiet-coast")
  await page.addInitScript(() => localStorage.setItem("theme", "dark"))
  await page.goto(`/chats/${chat.id}`)
  await expect(backgroundImage(page)).toBeVisible()
  await drawLongChat(page)
  const opacity = await page.evaluate<number>(`(() => {
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 1;
    const context = canvas.getContext("2d");
    context.fillStyle = getComputedStyle(document.querySelector(${JSON.stringify(codeBlock)})).backgroundColor;
    context.fillRect(0, 0, 1, 1);
    return context.getImageData(0, 0, 1, 1).data[3] / 255;
  })()`)
  expect(opacity).toBe(1)
})

test("the light destructive colour holds 4.5:1 on the page background", async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("theme", "light"))
  await fakeServer(page, () => ({ status: 201, body: message(2, { role: "owner", text: "x" }) }))
  await open(page)
  const ratio = await page.evaluate<number>(`(() => {
    const rgb = (value) => {
      const canvas = document.createElement("canvas").getContext("2d");
      canvas.fillStyle = value;
      canvas.fillRect(0, 0, 1, 1);
      return Array.from(canvas.getImageData(0, 0, 1, 1).data.slice(0, 3));
    };
    const luminance = (c) => c.reduce((sum, v, i) => {
      const x = v / 255;
      return sum + [0.2126, 0.7152, 0.0722][i] * (x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4);
    }, 0);
    const style = getComputedStyle(document.documentElement);
    const a = luminance(rgb(style.getPropertyValue("--destructive"))) + 0.05;
    const b = luminance(rgb(style.getPropertyValue("--background"))) + 0.05;
    return Math.max(a, b) / Math.min(a, b);
  })()`)
  expect(ratio).toBeGreaterThanOrEqual(4.5)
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

// Scenario (issue #1750): the composer's picker lists a Qoder model by the full name Qoder's list gives it, with its
// maker's mark, and names the chosen one by it.
for (const theme of ["light", "dark"] as const) {
  test(`the composer's picker names a Qoder model by its full name in ${theme}`, async ({
    page,
  }) => {
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
    await fakeServer(page, (text) => ({ status: 201, body: message(2, { role: "owner", text }) }))
    await page.route("**/api/v1/models", (route) =>
      route.fulfill({ json: { data: [...models, ...qoderModels] } }),
    )
    await open(page)
    await write(page, state(false))

    const model = page.getByRole("combobox", { name: /^Model:/ })
    await model.click()
    await page.getByRole("combobox", { name: "Search models" }).fill("qoder")
    await expect(page.getByRole("option").first()).toBeVisible()
    await shot(page, `chat-1750-picker-${theme}`)

    await expect(page.getByRole("option", { name: /Qwen3\.8-Max/ })).toBeVisible()
    await page.getByRole("option", { name: /Cantus/ }).click()
    await expect(model).toHaveAccessibleName("Model: Cantus")
    await expect(model.locator("svg:not(.lucide)").first()).toBeVisible()
    await shot(page, `chat-1750-chosen-${theme}`)
  })
}
