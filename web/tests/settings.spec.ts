import { expect, test, type Locator, type Page } from "@playwright/test"
import QRCode from "qrcode"

import type { GitHost as Host, Repo } from "../src/api/generated/types.gen.js"
import { choose } from "./choose.js"
import { openMenu } from "./menu.js"
import { shot } from "./shot.js"

// Settings, built, against a fake client API, on a phone and a desktop.

const now = new Date().toISOString()

// The owner entering the code of a sign-in by device code at Lark: the fake waits for it before it answers.
let codeEntered: Promise<void> = Promise.resolve()
let enterCode = () => {}
// The owner's phone scanning the QR code that links his WhatsApp: the fake waits for it before it answers.
let phoneScanned: Promise<void> = Promise.resolve()
let scanPhone = () => {}

async function fakeServer(page: Page, start: { hosts?: Host[]; repos?: Repo[] } = {}) {
  let hosts: Host[] = start.hosts ?? [
    { host: "github.com", kind: "github", known: true, has_token: true, connections: ["default"] },
    { host: "gitlab.com", kind: "gitlab", known: true, has_token: false, connections: [] },
    {
      host: "git.company.example",
      kind: "gitlab",
      known: false,
      has_token: false,
      connections: [],
    },
  ]
  let repos = start.repos ?? []
  // Google, with its OAuth client and one account that was signed in.
  let accounts: {
    integration: string
    label: string
    account: string
    services: string[]
    sign_in_required: boolean
    chats: boolean
    proxy?: string
    dial_address?: string
    created_at: string
    updated_at: string
  }[] = [
    {
      integration: "google",
      label: "personal",
      account: "owner@example.com",
      services: ["gmail:read", "calendar"],
      sign_in_required: false,
      chats: true,
      created_at: now,
      updated_at: now,
    },
  ]
  // Lark, an app: connected with no sign-in once its id and secret were given.
  // Lark, an app Integration: each account is an app given with its App ID and App Secret (issue #311).
  let apps: ((typeof accounts)[number] & { app_id?: string; app?: string })[] = []
  codeEntered = new Promise((resolve) => (enterCode = resolve))
  phoneScanned = new Promise((resolve) => (scanPhone = resolve))
  let asked: { label: string; services: string[] } | undefined
  // What agents may do with a Google account: the actions of the service proxy's catalog, with their answers.
  const action = (id: string, service: string, name: string, text: string, policy: string) => ({
    id,
    service,
    name,
    text,
    kind: policy === "allow" ? "reads" : "needs_care",
    policy,
    default: policy,
    // Not read at the service until the owner checks it (issue #567).
    access: "unknown",
    reason: undefined as string | undefined,
  })
  let actions = [
    action("gmail.read", "Gmail", "Read mail", "List, search and read messages", "allow"),
    action(
      "gmail.draft",
      "Gmail",
      "Write drafts",
      "Create and edit drafts; nothing is sent",
      "allow",
    ),
    action(
      "gmail.send",
      "Gmail",
      "Send mail",
      "A new message, a reply, a forward or a draft",
      "ask",
    ),
    action("gmail.trash", "Gmail", "Trash or delete mail", "Move a message to the trash", "ask"),
    action("calendar.read", "Calendar", "Read events", "The agenda, free and busy times", "allow"),
    action("calendar.write", "Calendar", "Create or change an event", "Guests get an email", "ask"),
    action("drive.read", "Drive", "Read files", "Search, list and download", "allow"),
    action("drive.share", "Drive", "Share a file", "Give someone access", "ask"),
  ]
  // Superset, an account at an address of its own: connected with what the owner types. Its actions are the parts
  // of Superset's API: reading runs on its own, the rest asks.
  let supersets: (typeof accounts)[number][] = []
  // WhatsApp: the owner's own account, linked as a device by a QR code (issue #615).
  let phones: Record<string, unknown>[] = []
  let codes = 0
  // Zalo: the owner's own account, linked by a QR code Zalo gives as a picture (issue #657).
  let zalos: Record<string, unknown>[] = []
  // A sync from the phone (issue #697) goes a stage further each time the page reads the accounts again.
  const syncStages = ["asking", "sending", "importing", "done"] as const
  const syncOn = () =>
    zalos.map((a) => {
      const session = a.session as { state: string; phone_sync?: { stage: string } }
      const sync = session.phone_sync
      if (!sync || sync.stage === "done") return a
      const stage = syncStages[syncStages.indexOf(sync.stage as (typeof syncStages)[number]) + 1]
      const done = stage === "done"

      return {
        ...a,
        session: {
          ...session,
          phone_sync: {
            stage,
            messages: done ? 18_240 : 0,
            chats: done ? 96 : 0,
            skipped: done ? 2 : 0,
            at: now,
          },
        },
      }
    })
  // AWS: a role a Connection, assumed with a key kept under a name (issue #331).
  let roles: Record<string, unknown>[] = []
  const keys = new Set<string>()
  const supersetActions = [
    action("superset.dashboards.read", "Dashboards", "Read", "Every GET", "allow"),
    action(
      "superset.dashboards.write",
      "Dashboards",
      "Create or change",
      "Creating, changing",
      "ask",
    ),
    action("superset.charts.read", "Charts", "Read", "Every GET, and a chart's data", "allow"),
    action("superset.charts.delete", "Charts", "Delete", "", "ask"),
    action(
      "superset.sql.run",
      "SQL Lab",
      "Run SQL",
      "Run SQL the agent wrote on a database",
      "ask",
    ),
  ]
  const calls: string[] = []
  let ownerMemory = "The owner writes in Vietnamese.\nShort answers, one recommendation."

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = decodeURIComponent(new URL(request.url()).pathname.replace("/api/v1", ""))
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (request.method() !== "GET") calls.push(call)

    if (path === "/me") return json({ id: "usr_1", name: "admin", kind: "owner" })

    // The memory about the owner (issue #21), which agents wrote and the owner replaces.
    if (path === "/owner-memory") {
      if (request.method() === "PUT")
        ownerMemory = (request.postDataJSON() as { memory: string }).memory.trim()

      return json({ memory: ownerMemory, memory_limit: 1375 })
    }
    if (path === "/push/subscriptions") return json({ public_key: "BKey", data: [] })

    const [, kind, name, sub] = path.split("/")

    if (kind === "integrations" && path.endsWith("/actions")) {
      return json({
        data: name === "google" ? actions : name === "superset" ? supersetActions : [],
      })
    }

    // Checking the account again reads what it was granted (issue #567): personal has Gmail read only and Calendar.
    if (kind === "integrations" && request.method() === "POST" && path.endsWith("/check")) {
      const why: Record<string, string> = {
        Gmail: "gmail granted read only",
        Drive: "drive not granted at sign-in",
      }
      actions = actions.map((a) => {
        const cannot = a.id !== "gmail.read" && why[a.service] !== undefined
        return {
          ...a,
          access: cannot ? "missing" : "granted",
          reason: cannot ? why[a.service] : "granted",
        }
      })
      const label = path.split("/")[4]
      const checked = accounts.find((c) => c.label === label)
      Object.assign(checked ?? {}, { access_checked_at: new Date().toISOString() })

      return json({
        ...checked,
        access_checked_at: new Date().toISOString(),
        cannot: actions
          .filter((a) => a.access === "missing")
          .map((a) => ({ action: a.id, service: a.service, name: a.name, reason: a.reason })),
      })
    }

    if (kind === "integrations" && path.includes("/actions/")) {
      const id = path.split("/").at(-1)
      const body = request.postDataJSON() as { policy: string }
      actions = actions.map((a) => (a.id === id ? { ...a, policy: body.policy } : a))

      return json(actions.find((a) => a.id === id))
    }

    if (kind === "hosts" && name) {
      if (name === "refused.example") {
        return json({ code: "invalid", message: "the vault has no key" }, 422)
      }

      if (sub === "connections") {
        hosts = hosts.map((h) =>
          h.host === name
            ? {
                ...h,
                has_token: request.method() === "PUT",
                connections: request.method() === "PUT" ? ["default"] : [],
              }
            : h,
        )
      } else if (request.method() === "DELETE") {
        hosts = hosts.filter((h) => h.host !== name)
      } else if (!hosts.some((h) => h.host === name)) {
        const body = request.postDataJSON() as { kind: Host["kind"] }
        hosts = [
          ...hosts,
          { host: name, kind: body.kind, known: false, has_token: false, connections: [] },
        ]
      }

      return request.method() === "DELETE" && sub !== "connections"
        ? route.fulfill({ status: 204 })
        : json(hosts.find((h) => h.host === name))
    }

    // Linking WhatsApp (issue #615): a QR code, a new one when the page reads it again, and completing waits until
    // the test scans it.
    if (kind === "integrations" && sub === "sign-ins" && name === "whatsapp") {
      const signIn = (code: string) => ({
        id: "link-1",
        url: "",
        qr_code: code,
        qr_expires_at: new Date(Date.now() + 20_000).toISOString(),
        expires_in_seconds: 1800,
      })

      if (path.endsWith("/sign-ins")) {
        asked = request.postDataJSON() as { label: string; services: string[] }

        return json(signIn("2@code-0"))
      }

      if (request.method() === "GET") return json(signIn(`2@code-${++codes}`))

      await phoneScanned

      const added = {
        integration: "whatsapp",
        label: asked?.label ?? "",
        account: "+84912345678",
        services: [],
        sign_in_required: false,
        chats: false,
        session: { state: "connected" },
        created_at: now,
        updated_at: now,
      }
      phones = [...phones.filter((a) => a.label !== added.label), added]

      return json(added)
    }

    // Linking Zalo (issue #657): its QR code is a picture, a new one when the page reads it again.
    if (kind === "integrations" && sub === "sign-ins" && name === "zalo") {
      const signIn = async (code: string) => ({
        id: "link-zalo",
        url: "",
        qr_image: await QRCode.toDataURL(code),
        qr_expires_at: new Date(Date.now() + 100_000).toISOString(),
        expires_in_seconds: 1800,
      })

      if (path.endsWith("/sign-ins")) {
        asked = request.postDataJSON() as { label: string; services: string[] }

        return json(await signIn("zalo-0"))
      }

      if (request.method() === "GET") return json(await signIn(`zalo-${++codes}`))

      await phoneScanned

      const added = {
        integration: "zalo",
        label: asked?.label ?? "",
        account: "Nguyễn Văn An",
        services: [],
        sign_in_required: false,
        chats: false,
        session: { state: "connected" },
        created_at: now,
        updated_at: now,
      }
      zalos = [...zalos.filter((a) => a.label !== added.label), added]

      return json(added)
    }

    if (
      kind === "integrations" &&
      sub === "connections" &&
      name === "zalo" &&
      path.endsWith("/phone-sync")
    ) {
      zalos = zalos.map((a) => ({
        ...a,
        session: {
          state: "connected",
          phone_sync: { stage: "asking", messages: 0, chats: 0, skipped: 0, at: now },
        },
      }))

      return route.fulfill({ status: 202 })
    }

    if (kind === "integrations" && sub === "connections" && name === "zalo") {
      const label = path.split("/")[4] ?? ""
      zalos = zalos.filter((a) => a.label !== label)

      return json({ revoked: true })
    }

    if (kind === "integrations" && sub === "connections" && name === "whatsapp") {
      const label = path.split("/")[4] ?? ""
      phones = phones.filter((a) => a.label !== label)

      return json({ revoked: true })
    }

    // The owner's own sign-in to Lark through one of his apps (issue #468): a code he enters at Lark, which
    // completing waits for until the test enters it.
    if (kind === "integrations" && sub === "sign-ins" && name === "lark") {
      if (path.endsWith("/sign-ins")) {
        asked = request.postDataJSON() as { label: string; services: string[] }

        return json({
          id: "signin-device",
          url: "https://accounts.larksuite.com/oauth/v1/device/verify?user_code=WXYZ-1234",
          user_code: "WXYZ-1234",
          expires_in_seconds: 240,
        })
      }

      await codeEntered

      const app = (asked as unknown as { app: string }).app
      const added = {
        integration: "lark",
        label: asked?.label ?? "",
        account: "Nguyen Van Owner",
        app_id: apps.find((a) => a.label === app)?.app_id,
        app,
        services: [],
        sign_in_required: false,
        chats: false,
        created_at: now,
        updated_at: now,
      }
      apps = [...apps.filter((a) => a.label !== added.label), added]

      return json(added)
    }

    if (kind === "integrations" && sub === "sign-ins") {
      if (path.endsWith("/sign-ins")) {
        asked = request.postDataJSON() as { label: string; services: string[] }

        return json({
          id: "signin-1",
          url: "https://accounts.example/auth",
          expires_in_seconds: 1800,
        })
      }

      const added = {
        ...accounts[0]!,
        label: asked?.label ?? "",
        services: asked?.services ?? [],
        chats: false,
      }
      accounts = [...accounts.filter((a) => a.label !== added.label), added]

      return json(added)
    }

    if (kind === "integrations" && sub === "connections" && name === "aws") {
      const label = path.split("/")[4] ?? ""

      if (request.method() === "PUT") {
        const body = request.postDataJSON() as {
          role_arn: string
          key: string
          access_key_id?: string
          secret_access_key?: string
        }
        if (body.access_key_id === undefined && !keys.has(body.key)) {
          return json(
            {
              code: "invalid_request",
              message: `invalid: there is no key "${body.key}" yet; give its access key id and secret access key`,
            },
            400,
          )
        }
        if (body.access_key_id !== undefined && body.secret_access_key !== "the-right-secret") {
          return json(
            {
              code: "invalid_request",
              message: `invalid: the sign-in did not complete: AWS did not let key ${body.key} assume ${body.role_arn}: AccessDenied: User is not authorized to perform: sts:AssumeRole`,
            },
            400,
          )
        }
        keys.add(body.key)

        const added = {
          integration: "aws",
          label,
          account: body.role_arn.split(":")[4] ?? "",
          role_arn: body.role_arn,
          key: body.key,
          services: [],
          sign_in_required: false,
          chats: false,
          created_at: now,
          updated_at: now,
        }
        roles = [...roles.filter((a) => a.label !== label), added]

        return json(added)
      }

      roles = roles.filter((a) => a.label !== label)

      return json({ revoked: true })
    }

    if (kind === "integrations" && sub === "connections" && name === "superset") {
      const label = path.split("/")[4] ?? ""

      if (request.method() === "PUT") {
        const body = request.postDataJSON() as {
          address: string
          username: string
          password: string
        }
        if (body.password !== "the-right-password") {
          return json(
            {
              code: "invalid_request",
              message:
                "invalid: the sign-in did not complete: Superset refused the user name and password, or the address is not its API: status 401",
            },
            400,
          )
        }

        const added = {
          integration: "superset",
          label,
          account: body.username,
          address: body.address,
          version: "6.1.0",
          services: [],
          sign_in_required: false,
          chats: false,
          created_at: now,
          updated_at: now,
        }
        supersets = [...supersets.filter((a) => a.label !== label), added]

        return json(added)
      }

      if (request.method() === "PATCH") {
        const asked = request.postDataJSON() as {
          chats?: boolean
          proxy?: string
          dial_address?: string
        }
        supersets = supersets.map((a) =>
          a.label === label
            ? {
                ...a,
                chats: asked.chats ?? a.chats,
                proxy: asked.proxy === undefined ? a.proxy : asked.proxy || undefined,
                dial_address:
                  asked.dial_address === undefined
                    ? a.dial_address
                    : asked.dial_address || undefined,
              }
            : a,
        )

        return json(supersets.find((a) => a.label === label))
      }

      supersets = supersets.filter((a) => a.label !== label)

      return json({ revoked: true })
    }

    if (kind === "integrations" && sub === "connections" && request.method() === "PUT") {
      const body = request.postDataJSON() as { app_id: string; app_secret: string }
      const added = {
        integration: name ?? "",
        label: path.split("/")[4] ?? "",
        // Lark answers with the app's own name.
        account: body.app_id === "cli_report" ? "Superset Report" : "Hypomnema",
        app_id: body.app_id,
        services: [],
        sign_in_required: false,
        chats: false,
        created_at: now,
        updated_at: now,
      }
      apps = [...apps.filter((a) => a.label !== added.label), added]

      return json(added)
    }

    if (kind === "integrations" && sub === "connections" && name === "lark") {
      apps = apps.filter((a) => a.label !== path.split("/")[4])

      return json({ revoked: true })
    }

    if (kind === "integrations" && sub === "connections" && request.method() === "PATCH") {
      const asked = request.postDataJSON() as { chats?: boolean; proxy?: string }
      accounts = accounts.map((a) =>
        a.label === path.split("/")[4]
          ? {
              ...a,
              chats: asked.chats ?? a.chats,
              proxy: asked.proxy === undefined ? a.proxy : asked.proxy || undefined,
            }
          : a,
      )

      return json(accounts.find((a) => a.label === path.split("/")[4]))
    }

    if (kind === "integrations" && sub === "connections") {
      accounts = accounts.filter((a) => a.label !== path.split("/")[4])

      return json({ revoked: true })
    }

    if (kind === "repos" && name) {
      repos = repos.filter((r) => r.name !== name)
      if (request.method() === "DELETE") return route.fulfill({ status: 204 })

      const body = request.postDataJSON() as {
        repo: string
        base?: string
        ssh_url?: string
        ssh_host_key?: string
      }
      const added = {
        name,
        host: "git.company.example",
        path: "team/app",
        base: body.base,
        ssh_url: body.ssh_url,
        ssh_host_key: body.ssh_host_key,
        created_at: now,
      }
      repos = [...repos, added]

      return json(added)
    }

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /hosts":
        return json({ data: hosts })
      case "GET /integrations":
        return json({
          data: [
            {
              id: "google",
              name: "Google",
              kind: "oauth",
              client_id: "1234.apps.example",
              services: ["gmail", "calendar", "drive", "docs", "sheets"],
              connections: accounts,
            },
            {
              id: "lark",
              name: "Lark",
              kind: "app",
              services: [],
              connections: apps,
            },
            {
              id: "superset",
              name: "Superset",
              kind: "account",
              services: [],
              connections: supersets,
            },
            {
              id: "aws",
              name: "AWS",
              kind: "role",
              services: [],
              connections: roles,
            },
            {
              id: "whatsapp",
              name: "WhatsApp",
              kind: "device",
              services: [],
              connections: phones,
            },
            {
              id: "zalo",
              name: "Zalo",
              kind: "device",
              services: [],
              connections: (zalos = syncOn()),
            },
          ],
        })
      case "GET /repos":
        return json({ data: repos })
      case "GET /git/ssh-key":
        return json({
          public_key:
            "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq0Zx4bU3m7cJ9eWQb0rS2n8yF1vKpT6dHhXoL5aE3c hypomnema",
        })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /chats":
      case "GET /questions":
      case "GET /profiles":
        return json({ data: [] })
      default:
        return json({ code: "not_found", message: "not found" }, 404)
    }
  })

  return calls
}

const card = (page: Page, name: string) =>
  page.getByTestId("integration-card").filter({ has: page.getByText(name, { exact: true }) })

const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

// Scenario: the owner opens General (issue #1377), one page with About you, Appearance and Notifications in that
// order, reads what every agent and Bot knows about him, and adds a rule (issue #21).
test("the owner reads and edits what every agent knows about him", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/general")

  await expect(page.getByRole("heading", { name: "General", level: 1 })).toBeVisible()
  await expect(page.getByRole("main").getByRole("heading", { level: 2 })).toHaveText([
    "About you",
    "Appearance",
    "Notifications",
  ])
  await expect(page.getByRole("main").getByRole("region", { name: "About you" })).toContainText(
    "What every agent and Bot knows about you.",
  )
  await expect(page.getByRole("main").getByRole("region", { name: "Notifications" })).toContainText(
    "Your devices are told when something waits on you",
  )
  const field = page.getByRole("textbox", { name: "Memory" })
  await expect(field).toHaveValue(
    "The owner writes in Vietnamese.\nShort answers, one recommendation.",
  )
  await expect(page.getByText("66 of 1,375 characters")).toBeVisible()
  await shot(page, "general-dark")

  await field.fill(
    "The owner writes in Vietnamese.\nShort answers, one recommendation.\nAsk before pushing.",
  )
  await page.getByRole("button", { name: "Save memory" }).click()
  await expect(page.getByRole("button", { name: "Save memory" })).toHaveCount(0)
  expect(calls).toEqual(["PUT /owner-memory"])
})

// Scenario (issue #2176): under About you each entry of the memory about the owner says when it was last written; an
// entry kept before dates were says it is undated.
test("About you says when each entry was last written", async ({ page }) => {
  const memory = [
    "The owner writes in Vietnamese.",
    "Short answers, one recommendation, and the reason for it in a sentence of its own.",
    "Ask before pushing.",
  ]
  await fakeServer(page)
  await page.route("**/api/v1/owner-memory", (route) =>
    route.fulfill({
      json: {
        memory: memory.join("\n"),
        memory_limit: 1375,
        entries: [
          { text: memory[0] },
          { text: memory[1], updated_at: new Date(Date.now() - 3 * 86_400_000).toISOString() },
          { text: memory[2], updated_at: new Date().toISOString() },
        ],
      },
    }),
  )
  await page.goto("/settings/general")

  const dates = page.getByRole("main").getByRole("region", { name: "Last written" })
  await expect(dates.getByRole("listitem")).toHaveText([
    `undated${memory[0]}`,
    `3d ago${memory[1]}`,
    `just now${memory[2]}`,
  ])
  expect(await fits(page)).toBe(true)
  await dates.scrollIntoViewIfNeeded()
  await shot(page, "about-you-memory-dates")
})

const html = (page: Page) => page.locator("html")
const dark = /(^|\s)dark(\s|$)/
const light = /(^|\s)light(\s|$)/
const themes = (page: Page) => page.getByRole("radiogroup", { name: "Color mode" })
const themeChoice = (page: Page, name: "System" | "Light" | "Dark") =>
  themes(page).getByRole("radio", { name })

// Scenario: the owner, who has never chosen a theme, opens General: the app is dark and Appearance says Dark. He
// chooses Light, then Dark: each applies at once and is still chosen after a reload (issue #1377).
test("Appearance starts on Dark and keeps Light or Dark after a reload", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/general")

  await expect(page.getByText("Color mode", { exact: true })).toBeVisible()
  await expect(themes(page)).toHaveAccessibleDescription(
    "System follows your device's light or dark mode.",
  )
  const radios = themes(page).getByRole("radio")
  await expect(radios).toHaveCount(3)
  for (const [i, name] of ["System", "Light", "Dark"].entries())
    await expect(radios.nth(i)).toHaveAccessibleName(name)
  await expect(themeChoice(page, "Dark")).toBeChecked()
  await expect(html(page)).toHaveClass(dark)
  expect(await fits(page)).toBe(true)
  await top(page.getByRole("main").getByRole("region", { name: "Appearance" }))
  await shot(page, "general-appearance-dark")

  await themeChoice(page, "Light").click()
  await expect(themeChoice(page, "Light")).toBeChecked()
  await expect(html(page)).toHaveClass(light)
  await page.reload()
  await expect(themeChoice(page, "Light")).toBeChecked()
  await expect(html(page)).toHaveClass(light)
  await expect(page.getByRole("textbox", { name: "Memory" })).toBeVisible()
  await shot(page, "general-light")

  await themeChoice(page, "Dark").click()
  await expect(html(page)).toHaveClass(dark)
  await page.reload()
  await expect(themeChoice(page, "Dark")).toBeChecked()
  await expect(html(page)).toHaveClass(dark)
})

// Scenario: the owner chooses System: the app takes the browser's colour scheme, and follows it when it changes, as
// when his phone turns dark at night (issue #1377).
test("System follows the browser's colour scheme", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" })
  await fakeServer(page)
  await page.goto("/settings/general")

  await themeChoice(page, "System").click()
  await expect(themeChoice(page, "System")).toBeChecked()
  await expect(html(page)).toHaveClass(light)
  await top(page.getByRole("main").getByRole("region", { name: "Appearance" }))
  await shot(page, "general-appearance-system-light")

  await page.emulateMedia({ colorScheme: "dark" })
  await expect(html(page)).toHaveClass(dark)
  await page.reload()
  await expect(themeChoice(page, "System")).toBeChecked()
  await expect(html(page)).toHaveClass(dark)
})

// Scenario: the owner presses D, which still turns the theme over: Appearance shows the new one. A d typed in About
// you is a letter, not a change of theme. A choice made in another tab shows here too (issue #1377).
test("Appearance follows the D key and another tab", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/general")
  await expect(themeChoice(page, "Dark")).toBeChecked()

  await page.getByRole("heading", { name: "General", level: 1 }).click()
  await page.keyboard.press("d")
  await expect(themeChoice(page, "Light")).toBeChecked()
  await expect(html(page)).toHaveClass(light)
  await top(page.getByRole("main").getByRole("region", { name: "Appearance" }))
  await shot(page, "general-appearance-light")

  const field = page.getByRole("textbox", { name: "Memory" })
  await field.click()
  await field.press("End")
  await page.keyboard.type("d")
  await expect(field).toHaveValue(/d$/)
  await expect(themeChoice(page, "Light")).toBeChecked()
  await expect(html(page)).toHaveClass(light)

  const other = await page.context().newPage()
  await fakeServer(other)
  await other.goto("/settings/general")
  await expect(themeChoice(other, "Light")).toBeChecked()
  await themeChoice(other, "Dark").click()
  await expect(themeChoice(page, "Dark")).toBeChecked()
  await expect(html(page)).toHaveClass(dark)
})

// Scenario: on a 320px screen each theme choice shows its icon and name, nothing is cut off or overlaps, and the page
// does not scroll sideways (issue #1452).
test("Appearance choices with icons fit at 320px", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 700 })
  await fakeServer(page)
  await page.goto("/settings/general")
  const radios = themes(page).getByRole("radio")
  for (const [i, name] of ["System", "Light", "Dark"].entries())
    await expect(radios.nth(i)).toHaveAccessibleName(name)
  const boxes = await themes(page)
    .locator("label")
    .evaluateAll((els) =>
      els.map((el) => {
        const r = el.getBoundingClientRect()
        return {
          l: r.left,
          r: r.right,
          icons: el.querySelectorAll("svg[aria-hidden=true]").length,
          over: el.scrollWidth > el.clientWidth,
        }
      }),
    )
  for (const [i, b] of boxes.entries()) {
    expect(b.icons).toBeGreaterThanOrEqual(1)
    expect(b.over).toBe(false)
    if (i > 0) expect(b.l).toBeGreaterThanOrEqual(boxes[i - 1]!.r - 0.5)
  }
  expect(await fits(page)).toBe(true)
  const appearance = page.getByRole("region", { name: "Appearance" })
  const width = appearance.getByRole("combobox", { name: "Chat width" })
  await width.scrollIntoViewIfNeeded()
  await expect(width).toBeInViewport({ ratio: 1 })
  const subtitle = appearance.getByText(
    "Set how wide messages and the composer can grow on large screens.",
  )
  await expect(subtitle).toBeVisible()
  const descriptionBounds = (await subtitle.boundingBox())!
  const controlBounds = (await width.boundingBox())!
  expect(descriptionBounds.y + descriptionBounds.height).toBeLessThanOrEqual(controlBounds.y)
  expect(
    await appearance.evaluate((section) =>
      [section, section.closest(".overflow-y-auto")].every(
        (el) => !el || el.scrollWidth <= el.clientWidth,
      ),
    ),
  ).toBe(true)
  await width.click()
  await expect(page.getByRole("option", { name: "Comfortable (default)" })).toBeInViewport({
    ratio: 1,
  })
  await page.keyboard.press("Escape")
  await top(appearance)
  await shot(page, "general-appearance-320")
})

// Scenario: Appearance's three settings are in one card, Color mode, Chat width and Chat background in that order
// (issue #1457). On a desktop the controls of Color mode and Chat width are on the right of their text; at 390px and
// 320px they are under it, Color mode's three choices on one row (issue #1470), each at least 44px high, nothing cut
// off or overlapping and the page not scrolling sideways.
test("Appearance's settings are in one card", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/general")
  const appearance = page.getByRole("main").getByRole("region", { name: "Appearance" })
  const box = appearance.locator("[data-slot=card]")
  await expect(box).toHaveCount(1)
  await expect(box.locator("[data-slot=field-label], label[for=chat-width]")).toContainText([
    "Color mode",
    "Chat width",
    "Chat background",
  ])
  const rows = [
    {
      text: box.getByText("System follows your device's light or dark mode."),
      control: themes(page),
    },
    {
      text: box.getByText("Set how wide messages and the composer can grow on large screens."),
      control: box.getByRole("combobox", { name: "Chat width" }),
    },
  ]

  for (const width of [1280, 390, 320]) {
    await page.setViewportSize({ width, height: 900 })
    for (const { text, control } of rows) {
      await control.scrollIntoViewIfNeeded()
      const t = (await text.boundingBox())!
      const c = (await control.boundingBox())!
      if (width > 600) {
        expect(c.x, `${width}px: control right of its text`).toBeGreaterThanOrEqual(t.x + t.width)
        expect(c.y, `${width}px: control beside its text`).toBeLessThan(t.y + t.height)
      } else {
        expect(c.y, `${width}px: control under its text`).toBeGreaterThanOrEqual(t.y + t.height)
      }
      const card = (await box.boundingBox())!
      expect(c.x).toBeGreaterThanOrEqual(card.x)
      expect(c.x + c.width).toBeLessThanOrEqual(card.x + card.width)
    }
    const choices = await themes(page)
      .locator("label")
      .evaluateAll((els) =>
        els.map((el) => {
          const r = el.getBoundingClientRect()
          return {
            top: r.top,
            left: r.left,
            right: r.right,
            height: r.height,
            over: el.scrollWidth > el.clientWidth,
          }
        }),
      )
    expect(choices).toHaveLength(3)
    for (const [i, b] of choices.entries()) {
      expect(b.top, `${width}px: the choices on one row`).toBeCloseTo(choices[0]!.top, 0)
      expect(b.over).toBe(false)
      if (width <= 600) expect(b.height).toBeGreaterThanOrEqual(44)
      if (i > 0) expect(b.left).toBeGreaterThanOrEqual(choices[i - 1]!.right - 0.5)
    }
    expect(await fits(page)).toBe(true)
  }
})

// Scenario: the owner chooses the theme with the keyboard alone: Tab reaches the chosen one, the arrows choose
// another (issue #1377). The focus shows on the choice, and the chosen one is marked by more than its colour, a
// raised outline the others lack (issue #1457).
test("Appearance is chosen with the keyboard", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/general")
  await expect(themeChoice(page, "Dark")).toBeChecked()

  await page.getByRole("textbox", { name: "Memory" }).focus()
  for (let i = 0; i < 10; i++) {
    if (await page.evaluate(`document.activeElement?.getAttribute("role") === "radio"`)) break
    await page.keyboard.press("Tab")
  }
  await expect(themeChoice(page, "Dark")).toBeFocused()
  await page.keyboard.press("ArrowLeft")
  await expect(themeChoice(page, "Light")).toBeChecked()
  await expect(themeChoice(page, "Light")).toBeFocused()
  await expect(html(page)).toHaveClass(light)
  await page.keyboard.press("ArrowLeft")
  await expect(themeChoice(page, "System")).toBeChecked()

  // One tab stop: Tab leaves the group rather than going to the next choice.
  await page.keyboard.press("Tab")
  await expect(themes(page).getByRole("radio").and(page.locator(":focus"))).toHaveCount(0)
  await page.keyboard.press("Shift+Tab")
  await expect(themeChoice(page, "System")).toBeFocused()

  const looks = await themes(page)
    .locator("label")
    .evaluateAll((els) =>
      els.map((el) => {
        const s = el.ownerDocument.defaultView!.getComputedStyle(el)
        return { shadow: s.boxShadow, outline: s.outlineStyle, border: s.borderTopWidth }
      }),
    )
  const marked = (l: (typeof looks)[number]) =>
    l.shadow !== "none" || l.outline !== "none" || l.border !== "0px"
  // System is focused and chosen: its focus ring shows. Light and Dark are neither, and carry no outline.
  expect(marked(looks[0]!)).toBe(true)
  expect(marked(looks[1]!)).toBe(false)
  expect(marked(looks[2]!)).toBe(false)
  // Chosen without focus: the outline stays.
  await page.getByRole("heading", { name: "General", level: 1 }).click()
  const chosen = await themes(page)
    .locator("label")
    .first()
    .evaluate((el) => el.ownerDocument.defaultView!.getComputedStyle(el).boxShadow)
  expect(chosen).not.toBe("none")
})

// Scenario: the owner uses forced colours (Windows High Contrast), which drops backgrounds and shadows: the chosen
// theme is still marked, underlined, and the focus shows as a Highlight outline (issue #1484), as OpenClaw's
// segmented control does (ui/src/styles/settings-controls.css, @media (forced-colors: active)).
test("Appearance marks the chosen theme in forced colours", async ({ page }) => {
  await page.emulateMedia({ forcedColors: "active", colorScheme: "dark" })
  await fakeServer(page)
  await page.goto("/settings/general")
  await expect(themeChoice(page, "Dark")).toBeChecked()
  const appearance = page.getByRole("main").getByRole("region", { name: "Appearance" })

  const looks = () =>
    themes(page)
      .locator("label")
      .evaluateAll((els) =>
        els.map((el) => {
          const s = el.ownerDocument.defaultView!.getComputedStyle(el)
          return {
            line: s.textDecorationLine,
            thickness: s.textDecorationThickness,
            outline: s.outlineStyle,
            outlineColor: s.outlineColor,
          }
        }),
      )
  const underlined = async (chosen: number) => {
    const all = await looks()
    for (const [i, l] of all.entries()) expect(l.line).toBe(i === chosen ? "underline" : "none")
    expect(all[chosen]!.thickness).toBe("2px")
    return all
  }

  await underlined(2)
  await top(appearance)
  await shot(page, "general-appearance-forced-colors-dark")

  await page.emulateMedia({ forcedColors: "active", colorScheme: "light" })
  await themeChoice(page, "Light").click()
  await expect(themeChoice(page, "Light")).toBeChecked()
  await page.getByRole("heading", { name: "General", level: 1 }).click()
  await underlined(1)
  await top(appearance)
  await shot(page, "general-appearance-forced-colors-light")

  // The keyboard moves the choice: the focused one has a Highlight outline, the others none.
  await themeChoice(page, "Light").focus()
  await page.keyboard.press("ArrowLeft")
  await expect(themeChoice(page, "System")).toBeChecked()
  await expect(themeChoice(page, "System")).toBeFocused()
  const all = await underlined(0)
  const highlight = await page.evaluate(`(() => {
    const probe = document.createElement("div")
    probe.style.color = "Highlight"
    document.body.append(probe)
    const color = getComputedStyle(probe).color
    probe.remove()
    return color
  })()`)
  expect(all[0]!.outline).toBe("solid")
  expect(all[0]!.outlineColor).toBe(highlight)
  expect(all[1]!.outline).toBe("none")
  expect(all[2]!.outline).toBe("none")
  await top(appearance)
  await shot(page, "general-appearance-forced-colors-focus")
})

// top shows a part of the page at the top of the screen, for a picture of it.
const top = (target: Locator) => target.evaluate((e) => e.scrollIntoView({ block: "start" }))

// Scenario: the owner opens Settings from the app and lands on Integrations; a phone opens Settings from the drawer
// behind ≡ and picks Integrations from the list of sections (issue #604). There is a card a product, a row a
// host: GitHub's one host has a token; gitlab.com and the company's GitLab server have none, and the GitLab card
// says once how to connect them. The owner gives gitlab.com a token and sees its row connected while the company's
// server is still without one; the token is typed into a password field and is nowhere on the page afterwards.
test("the owner opens Settings and gives a host its token", async ({ page, isMobile }) => {
  const calls = await fakeServer(page)
  await page.goto("/")
  await openMenu(page)
  await page.getByRole("link", { name: "Settings" }).click()
  if (isMobile) {
    await expect(page).toHaveURL(/\/settings$/)
  } else {
    await expect(page).toHaveURL(/\/settings\/general$/)
  }
  await page.getByRole("link", { name: "Integrations" }).click()

  await expect(page).toHaveURL(/\/settings\/integrations$/)
  await expect(page.getByRole("heading", { name: "Integrations", level: 1 })).toBeVisible()
  const github = card(page, "GitHub")
  const gitlab = card(page, "GitLab")
  const gitlabCom = gitlab.getByLabel("GitLab host gitlab.com")
  const company = gitlab.getByLabel("GitLab host git.company.example")
  await expect(github.getByLabel("GitHub host github.com")).toContainText("Connected")
  await expect(github.getByText("How to create a token")).toHaveCount(0)
  await expect(gitlabCom).toContainText("No token")
  await expect(company).toContainText("server")
  await expect(company).toContainText("No token")
  await expect(gitlab.getByText("How to create a token")).toHaveCount(1)
  expect(await fits(page)).toBe(true)
  await top(page.getByRole("heading", { name: "Git hosts" }))
  await shot(page, "git-hosts-github")
  await top(gitlab)
  await shot(page, "git-hosts-no-token")

  await gitlabCom.getByRole("button", { name: "Add token" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await expect(dialog.getByLabel("Access token")).toHaveAttribute("type", "password")
  await dialog.getByLabel("Access token").fill("glpat-typed")
  await shot(page, "integrations-token-dialog")
  await dialog.getByRole("button", { name: "Save token" }).click()

  await expect(gitlabCom).toContainText("Connected")
  await expect(company).toContainText("No token")
  await expect(gitlab.getByText("How to create a token")).toHaveCount(1)
  await expect(dialog).toBeHidden()
  await expect(page.getByText("glpat-typed")).toHaveCount(0)
  expect(await fits(page)).toBe(true)
  // The picture waits for the toast to go: it would cover the card's foot.
  if (process.env.UI_CHECK) {
    await expect(page.getByText("The token of GitLab was saved")).toBeHidden({ timeout: 15_000 })
  }
  await top(gitlab)
  await shot(page, "git-hosts-one-token")
  expect(calls).toEqual(["PUT /hosts/gitlab.com/connections/default"])
})

// Scenario: the owner adds a company's server from the GitLab card; one the server refuses says why in the
// dialog. The added server is a row of the GitLab card. Then the owner removes it after being asked.
test("the owner adds and removes a company's git server", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  await card(page, "GitLab").getByRole("button", { name: "Add server" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await expect(dialog.getByRole("heading", { name: "Add a GitLab server" })).toBeVisible()
  await dialog.getByLabel("Address").fill("https://refused.example/team/app")
  await shot(page, "integrations-add-server")
  await dialog.getByRole("button", { name: "Add", exact: true }).click()
  await expect(dialog.getByRole("alert")).toHaveText("the vault has no key")
  await shot(page, "integrations-add-server-refused")

  await dialog.getByLabel("Address").fill("gitlab.other.example")
  await dialog.getByRole("button", { name: "Add", exact: true }).click()
  const added = card(page, "GitLab").getByLabel("GitLab host gitlab.other.example")
  await expect(added).toContainText("No token")

  await added.getByRole("button", { name: "Remove gitlab.other.example" }).click()
  await shot(page, "integrations-remove-confirm")
  await page.getByRole("alertdialog").getByRole("button", { name: "Remove host" }).click()
  await expect(added).toHaveCount(0)

  expect(calls).toEqual([
    "PUT /hosts/refused.example",
    "PUT /hosts/gitlab.other.example",
    "DELETE /hosts/gitlab.other.example",
  ])
})

const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8TL1wZn5vEveB+nHTVCX490uF9kH8g6jcBT6BgFep8"

const registered = (name: string, host: string, over: Partial<Repo> = {}): Repo => ({
  name,
  host,
  path: host === "github.com" ? `kl3inIT/${name}` : `mobility/${name}`,
  created_at: now,
  ...over,
})

// The repositories of the pictures: a few on the company's GitLab, one cloned over SSH, and one on GitHub.
const several = () => [
  registered("beyondpilot", "github.com", { base: "main" }),
  registered("deployment", "git.company.example"),
  registered("platform", "git.company.example", {
    ssh_url: "ssh://git@167.254.68.172:222/mobility/platform.git",
    ssh_host_key: hostKey,
  }),
  registered("vmap-ai-faq", "git.company.example", { base: "main" }),
]

// Scenario: the owner finds General first, with no heading (issue #1377), where About you and Notifications were
// under Preferences, and Repositories after Skills in Agents (issue #647), in the desktop Settings sidebar and the
// phone's list. Repositories opens with the
// SSH key the nodes clone with, whole on a phone too, and the host whose repositories use it with a link to that
// host's SSH keys page; each repository says whether it is cloned over HTTPS or SSH.
test("the owner opens Repositories from the Settings menu and reads the SSH key", async ({
  page,
  isMobile,
}) => {
  await fakeServer(page, { repos: several() })
  await page.goto(isMobile ? "/settings" : "/settings/integrations")

  const menu = page.getByRole("navigation", { name: "Settings" })
  const group = (name: string) =>
    isMobile
      ? menu.getByRole("region", { name })
      : menu.locator("div").filter({ has: page.locator("p").getByText(name, { exact: true }) })
  const general = menu.getByRole("link").nth(isMobile ? 0 : 1)
  await expect(general).toHaveText("General")
  await expect(general).toHaveAttribute("href", "/settings/general")
  await expect(menu.getByText("Preferences", { exact: true })).toHaveCount(0)
  await expect(menu.getByRole("link", { name: "About you" })).toHaveCount(0)
  await expect(menu.getByRole("link", { name: "Notifications" })).toHaveCount(0)
  const workers = group("Workers")
  await expect(workers.getByRole("link")).toHaveText([
    "Skills",
    "Repositories",
    "Worker profiles",
    "Machines",
  ])
  if (isMobile) await shot(page, "settings-list")
  await workers.getByRole("link", { name: "Repositories" }).click()

  await expect(page).toHaveURL(/\/settings\/repositories$/)
  await expect(page.getByRole("heading", { name: "Repositories", level: 1 })).toBeVisible()
  const key = page.getByTestId("ssh-key")
  await expect(key).toContainText("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5")
  await expect(key.getByRole("button", { name: "Copy" })).toBeVisible()
  await expect(
    page.getByLabel("SSH host git.company.example").getByRole("link", { name: /SSH keys/ }),
  ).toHaveAttribute("href", "https://git.company.example/-/user_settings/ssh_keys")
  const platform = page.locator("[data-slot=item]").filter({ hasText: "platform" })
  await expect(platform).toContainText("SSH")
  await expect(platform).toContainText("cloned over SSH from 167.254.68.172:222")
  await expect(page.locator("[data-slot=item]").filter({ hasText: "deployment" })).toContainText(
    "HTTPS",
  )
  expect(await fits(page)).toBe(true)
  await shot(page, "repositories")
  await top(page.getByRole("heading", { name: "Repositories", level: 2 }))
  await shot(page, "repositories-list")
})

// Scenario: the company's GitLab cuts a large clone over HTTPS (issue #625), so the owner moves a repository to SSH
// from its row's Edit (issue #647): the dialog starts from what the repository is now, asks for the address and the
// host's key once SSH is chosen, and shows the key's fingerprint to check. The row then says SSH.
test("the owner moves a repository to SSH from its Edit dialog", async ({ page }) => {
  const calls = await fakeServer(page, {
    repos: [registered("app", "git.company.example", { path: "team/app", base: "main" })],
  })
  await page.goto("/settings/repositories")

  const row = page.locator("[data-slot=item]").filter({ hasText: "app" })
  await expect(row).toContainText("HTTPS")
  await row.getByRole("button", { name: "Edit app" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await expect(dialog.getByRole("heading", { name: "Edit app" })).toBeVisible()
  await expect(dialog.getByLabel("Base branch")).toHaveValue("main")
  await expect(dialog.getByLabel("SSH address")).toHaveCount(0)
  await shot(page, "repositories-edit")

  await dialog.getByRole("button", { name: "SSH", exact: true }).click()
  await dialog.getByLabel("SSH address").fill("ssh://git@167.254.68.172:222/team/app.git")
  await dialog.getByLabel("SSH host key").fill(hostKey)
  await expect(dialog.getByTestId("host-key-fingerprint")).toContainText(
    "SHA256:Ls1IQVqyE39d8qi/ZFNrZbP7SsHmSqWVrJiVjUjpJ/M",
  )
  await shot(page, "repositories-edit-ssh")
  await dialog.getByRole("button", { name: "Save" }).click()

  await expect(dialog).toBeHidden()
  await expect(row).toContainText("cloned over SSH from 167.254.68.172:222")
  await expect(row).toContainText("SSH")
  expect(calls).toEqual(["PUT /repos/app"])
})

// Scenario: the company's GitLab row under Integrations says how many registered repositories are on it; the link
// opens Repositories narrowed to that host (issue #647), where the pills narrow the list, or show all again.
// Integrations no longer holds the SSH key.
test("the owner opens a host's repositories from Integrations and filters them", async ({
  page,
}) => {
  await fakeServer(page, { repos: several() })
  await page.goto("/settings/integrations")

  await expect(page.getByTestId("ssh-key")).toHaveCount(0)
  await expect(page.getByText("SSH key", { exact: true })).toHaveCount(0)
  const company = card(page, "GitLab").getByLabel("GitLab host git.company.example")
  await top(card(page, "GitLab"))
  await shot(page, "integrations-repositories-link")
  await company.getByRole("link", { name: "3 repositories" }).click()

  await expect(page).toHaveURL(/\/settings\/repositories\?host=git\.company\.example$/)
  const filter = page.getByRole("group", { name: "Git host" })
  await expect(filter.getByRole("button", { name: "git.company.example 3" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  const rows = page.locator("[data-slot=item][data-variant=outline]")
  await expect(rows).toHaveCount(3)
  await expect(rows.filter({ hasText: "beyondpilot" })).toHaveCount(0)
  expect(await fits(page)).toBe(true)
  await top(page.getByRole("heading", { name: "Repositories", level: 2 }))
  await shot(page, "repositories-filtered")

  await filter.getByRole("button", { name: "All 4" }).click()
  await expect(page).toHaveURL(/\/settings\/repositories$/)
  await expect(rows).toHaveCount(4)
})

// Scenario: no repository is registered. The owner opens the Repositories page, registers one from its URL under the
// proposed name, and removes it.
test("the owner registers and removes a repository", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/repositories")

  await expect(page.getByText("No repositories yet")).toBeVisible()
  await shot(page, "repositories-empty")

  await page.getByRole("button", { name: "Add repository" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await dialog.getByLabel("Repository").fill("https://git.company.example/team/app.git")
  await expect(dialog.getByLabel("Name")).toHaveValue("app")
  await dialog.getByLabel("Base branch").fill("develop")
  await shot(page, "repositories-add")
  await dialog.getByRole("button", { name: "Add", exact: true }).click()

  await expect(page.locator("[data-slot=item]")).toContainText(
    "git.company.example/team/app · starts from develop",
  )
  expect(await fits(page)).toBe(true)
  await shot(page, "repositories-one")

  await page.getByRole("button", { name: "Remove app" }).click()
  await page.getByRole("alertdialog").getByRole("button", { name: "Remove repository" }).click()
  await expect(page.getByText("No repositories yet")).toBeVisible()
  expect(calls).toEqual(["PUT /repos/app", "DELETE /repos/app"])
})

// Scenario: Google has one account. The owner adds his work account: names it, lets Gmail only be read, opens
// Google's page from the link and pastes back the address the browser ended on. Then he disconnects the first one.
test("the owner signs a second Google account in and disconnects the first", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const google = card(page, "Google")
  await expect(google).toContainText("Connected")
  await expect(google.getByLabel("Google account personal")).toContainText("owner@example.com")
  expect(await fits(page)).toBe(true)

  await google.getByRole("button", { name: "Add account" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await dialog.getByLabel("Name").fill("work")
  await choose(page, dialog.getByLabel("Gmail"), "Read only")
  await choose(page, dialog.getByLabel("Sheets"), "Not connected")
  await shot(page, "integrations-google-add")
  await dialog.getByRole("button", { name: "Continue" }).click()

  await expect(dialog.getByRole("link", { name: /Open Google's sign-in page/ })).toBeVisible()
  await dialog.getByLabel("Address the browser ended on").fill("http://localhost:1/?state=s&code=c")
  await shot(page, "integrations-google-paste")
  await dialog.getByRole("button", { name: "Connect" }).click()

  await expect(google.getByLabel("Google account work")).toContainText("Gmail · read only")
  await expect(dialog).toBeHidden()
  await shot(page, "integrations-google-two")

  await google.getByRole("button", { name: "Disconnect personal" }).click()
  await page.getByRole("alertdialog").getByRole("button", { name: "Disconnect" }).click()
  await expect(google.getByLabel("Google account personal")).toHaveCount(0)

  expect(calls).toEqual([
    "POST /integrations/google/sign-ins",
    "POST /integrations/google/sign-ins/signin-1",
    "DELETE /integrations/google/connections/personal",
  ])
})

// Scenario: the owner looks at what agents may do with his Google account. The line under the account says it in
// words; the sheet lists each action of each service with its answer. He forbids sending mail, and the line says
// so. Lark, which does not go through the service proxy, has no such line.
test("the owner sets what agents may do with an account", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const may = page.getByRole("button", { name: "What agents may do with personal" })
  await expect(may).toContainText("4 on their own · ask before 4")
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-agents-may")

  await may.click()
  const sheet = page.locator("[data-slot=sheet-content]")
  await expect(sheet.getByRole("heading", { name: "Google · personal" })).toBeVisible()
  await expect(sheet.getByRole("region", { name: "Drive" })).toContainText("Share a file")
  await expect(
    sheet.getByRole("group", { name: "Read mail" }).getByRole("button", { name: "On its own" }),
  ).toHaveAttribute("aria-pressed", "true")
  await expect(sheet).toContainText("What the account can do at Google was not read yet.")
  await shot(page, "integrations-actions")

  // Checked again at Google: what the account was not granted stays in the list, muted, with why.
  await sheet.getByRole("button", { name: "Check again" }).click()
  await expect(sheet.getByText("This account cannot:")).toHaveCount(5)
  await expect(sheet.getByRole("region", { name: "Gmail" })).toContainText(
    "gmail granted read only",
  )
  await expect(sheet).toContainText("was read just now")
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-actions-checked")
  await sheet.getByRole("region", { name: "Drive" }).scrollIntoViewIfNeeded()
  await shot(page, "integrations-actions-checked-drive")

  await sheet
    .getByRole("group", { name: "Send mail" })
    .getByRole("button", { name: "Never" })
    .click()
  await expect(
    sheet.getByRole("group", { name: "Send mail" }).getByRole("button", { name: "Never" }),
  ).toHaveAttribute("aria-pressed", "true")
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-actions-changed")

  await page.keyboard.press("Escape")
  await expect(sheet).toBeHidden()
  await expect(may).toContainText("4 on their own · ask before 3 · never 1")
  await expect(page.getByRole("button", { name: /What agents may do/ })).toHaveCount(1)

  await expect(may).toContainText("5 the account cannot")
  await shot(page, "integrations-agents-may-cannot")

  expect(calls).toEqual([
    "POST /integrations/google/connections/personal/check",
    "PUT /integrations/google/connections/personal/actions/gmail.send",
  ])
})

// Scenario: one Lark organization, two apps (issue #311). The owner adds his own app as "work" and a reports app
// as "report", each with its App ID and App Secret as a Lark channel's are given, with no link to open and nothing
// to paste. Each shows under the app's own name with its id. He changes the app of "report", then disconnects
// "work" after being told its secret leaves the vault. On a phone nothing runs off the side.
test("the owner adds two Lark apps and disconnects one", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const lark = card(page, "Lark")
  await expect(lark).toContainText("Not connected")
  await shot(page, "integrations-lark-ready")

  const dialog = page.locator("[data-slot=dialog-content]")
  for (const [label, id] of [
    ["work", "cli_work"],
    ["report", "cli_report"],
  ] as const) {
    await lark.getByRole("button", { name: "Add app" }).click()
    await dialog.getByLabel("Name").fill(label)
    await dialog.getByLabel("App ID").fill(id)
    await dialog.getByLabel("App Secret").fill(`${label}-secret`)
    if (label === "report") await shot(page, "integrations-lark-add")
    await dialog.getByRole("button", { name: "Connect" }).click()
    await expect(dialog).toBeHidden()
  }

  await expect(lark.getByLabel("Lark account work")).toContainText("Hypomnema")
  await expect(lark.getByLabel("Lark account work")).toContainText("cli_work")
  await expect(lark.getByLabel("Lark account report")).toContainText("Superset Report")
  await expect(lark).toContainText("Connected")
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-lark-connected")

  await lark.getByLabel("Lark account report").getByRole("button", { name: "Change app" }).click()
  await expect(dialog.getByLabel("App ID")).toHaveValue("cli_report")
  await expect(dialog.getByLabel("Name")).toHaveCount(0)
  await shot(page, "integrations-lark-change")
  await dialog.getByLabel("App Secret").fill("reset-secret")
  await dialog.getByRole("button", { name: "Connect" }).click()
  await expect(dialog).toBeHidden()

  await lark.getByRole("button", { name: "Disconnect work" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText("removes its secret from the vault")
  await shot(page, "integrations-lark-disconnect")
  await confirm.getByRole("button", { name: "Disconnect" }).click()
  await expect(lark.getByLabel("Lark account work")).toHaveCount(0)

  expect(calls).toEqual([
    "PUT /integrations/lark/connections/work",
    "PUT /integrations/lark/connections/report",
    "PUT /integrations/lark/connections/report",
    "DELETE /integrations/lark/connections/work",
  ])
})

// Scenario (issue #468): with his app "work" connected, the owner signs in to Lark as himself. He names the account
// and the app, is shown the code and a link, and the dialog waits until he entered the code at Lark. His account
// then shows as his own through the app, with who may use it, and can be signed in again or disconnected, which
// says Lark is asked to end it. Before any app there is nothing to sign in through. On a phone nothing runs off
// the side.
test("the owner signs in to Lark as himself through his app", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const lark = card(page, "Lark")
  await expect(lark).toContainText("Not connected")
  await expect(lark.getByRole("button", { name: "Sign in as me" })).toHaveCount(0)

  const dialog = page.locator("[data-slot=dialog-content]")
  await lark.getByRole("button", { name: "Add app" }).click()
  await dialog.getByLabel("Name").fill("work")
  await dialog.getByLabel("App ID").fill("cli_work")
  await dialog.getByLabel("App Secret").fill("work-secret")
  await dialog.getByRole("button", { name: "Connect" }).click()
  await expect(dialog).toBeHidden()

  await lark.getByRole("button", { name: "Sign in as me" }).click()
  await expect(dialog.getByLabel("Name")).toHaveValue("me")
  await expect(dialog).toContainText("work (Hypomnema)")
  await shot(page, "integrations-lark-as-me")
  await dialog.getByRole("button", { name: "Continue" }).click()

  await expect(dialog).toContainText("WXYZ-1234")
  await expect(dialog.getByRole("link", { name: "Open Lark's sign-in page" })).toHaveAttribute(
    "href",
    "https://accounts.larksuite.com/oauth/v1/device/verify?user_code=WXYZ-1234",
  )
  await expect(dialog.getByText("Waiting for the code, for 4 minutes")).toBeVisible()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-lark-as-me-code")

  enterCode()
  await expect(dialog).toBeHidden()

  const mine = lark.getByLabel("Lark account me")
  await expect(mine).toContainText("Nguyen Van Owner")
  await expect(mine).toContainText("You, through work")
  await expect(mine).toContainText("Only a Bot given it, when you ask it yourself")
  await expect(mine.getByRole("button", { name: "Change app" })).toHaveCount(0)
  await expect(mine.getByRole("button", { name: "Sign in again" })).toBeVisible()
  expect(await fits(page)).toBe(true)
  await mine.scrollIntoViewIfNeeded()
  await shot(page, "integrations-lark-as-me-connected")

  await lark.getByRole("button", { name: "Disconnect me" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText("Lark is asked to end your sign-in")
  await confirm.getByRole("button", { name: "Disconnect" }).click()
  await expect(mine).toHaveCount(0)

  expect(calls).toEqual([
    "PUT /integrations/lark/connections/work",
    "POST /integrations/lark/sign-ins",
    "POST /integrations/lark/sign-ins/signin-device",
    "DELETE /integrations/lark/connections/me",
  ])
})

// Scenario: the owner connects his company's Superset: its address, a user name and a password, with no client to
// set up first. A password Superset refuses is said in the dialog, which keeps what was typed, and nothing is
// connected. With the right one the account shows its user name, its address, Superset's version and that the
// last sign-in worked, with what agents may do with it and the switch for chats. He disconnects it after being
// told what is removed. On a phone nothing runs off the side.
test("the owner connects his Superset account and disconnects it", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const superset = card(page, "Superset")
  await expect(superset).toContainText("No account")
  await expect(superset).toContainText("Dashboards and charts, read as data")
  await superset.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-superset-ready")

  await superset.getByRole("button", { name: "Add account" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await dialog.getByLabel("Name", { exact: true }).fill("vmaps")
  await dialog.getByLabel("Address").fill("https://superset.example.com")
  await dialog.getByLabel("User name").fill("hypomnema-reader")
  await expect(dialog.getByLabel("Password")).toHaveAttribute("type", "password")
  await dialog.getByLabel("Password").fill("a-wrong-password")
  await shot(page, "integrations-superset-connect")
  await dialog.getByRole("button", { name: "Connect" }).click()

  await expect(dialog.getByRole("alert")).toContainText(
    "Superset refused the user name and password",
  )
  await expect(dialog.getByLabel("Address")).toHaveValue("https://superset.example.com")
  await shot(page, "integrations-superset-refused")
  await expect(superset).toContainText("No account")

  await dialog.getByLabel("Password").fill("the-right-password")
  await dialog.getByRole("button", { name: "Connect" }).click()
  await expect(dialog).toBeHidden()

  const account = superset.getByLabel("Superset account vmaps")
  await expect(account).toContainText("hypomnema-reader")
  await expect(account).toContainText("https://superset.example.com")
  await expect(account).toContainText("Superset 6.1.0")
  await expect(account).toContainText("The last sign-in worked")
  await expect(superset).toContainText("Connected")
  await expect(page.getByText("the-right-password")).toHaveCount(0)
  await expect(page.getByRole("button", { name: "What agents may do with vmaps" })).toContainText(
    "2 on their own · ask before 3",
  )
  await superset.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-superset-connected")

  await account.getByRole("switch", { name: "Use in chats" }).click()
  await expect(account.getByRole("switch", { name: "Use in chats" })).toBeChecked()

  // A Superset in a private network is reached through a local proxy (issue #850): a proxy with a password is
  // refused before it is sent, and the one he saves shows on the account.
  await account.getByRole("button", { name: "Proxy" }).click()
  const proxy = page.locator("[data-slot=dialog-content]")
  await proxy.getByLabel("Proxy").fill("socks5://me:secret@127.0.0.1:1055")
  await proxy.getByRole("button", { name: "Save" }).click()
  await expect(proxy).toContainText("with a host and a port")
  await proxy.getByLabel("Proxy").fill("socks5://127.0.0.1:1055")
  await proxy.getByLabel("Connect to (temporary)").fill("100.64.0.7:443")
  await shot(page, "integrations-superset-proxy")
  await proxy.getByRole("button", { name: "Save" }).click()
  await expect(proxy).toBeHidden()
  await expect(account).toContainText("Through socks5://127.0.0.1:1055")
  await expect(account).toContainText("Dialed at 100.64.0.7:443 (temporary)")
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-superset-through-proxy")

  await superset.getByRole("button", { name: "Disconnect vmaps" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText("removes its password from the vault")
  await confirm.getByRole("button", { name: "Disconnect" }).click()
  await expect(superset.getByLabel("Superset account vmaps")).toHaveCount(0)

  expect(calls).toEqual([
    "PUT /integrations/superset/connections/vmaps",
    "PUT /integrations/superset/connections/vmaps",
    "PATCH /integrations/superset/connections/vmaps",
    "PATCH /integrations/superset/connections/vmaps",
    "DELETE /integrations/superset/connections/vmaps",
  ])
})

// Scenario: the owner links his own WhatsApp (issue #615). He names it and is shown a QR code, which changes as the
// page reads the current one; once his phone scanned it the dialog closes and the account shows his number and a
// connected session. Disconnecting tells him the phone drops the device. On a phone nothing runs off the side.
test("the owner links his WhatsApp by QR", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const whatsapp = card(page, "WhatsApp")
  await expect(whatsapp).toContainText("Not linked")
  await expect(whatsapp).toContainText("Your own account, linked as a device of your phone")

  await whatsapp.getByRole("button", { name: "Link phone" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await expect(dialog.getByLabel("Name", { exact: true })).toHaveValue("main")
  await expect(dialog).toContainText("a number can be banned")
  await shot(page, "integrations-whatsapp-link")
  await dialog.getByRole("button", { name: "Show the code" }).click()

  const qr = dialog.getByRole("img", { name: "QR code to link WhatsApp" })
  await expect(qr).toBeVisible()
  await expect(dialog).toContainText("Linked devices › Link a device")
  const first = await qr.getAttribute("src")
  // The code changes about every 20 seconds: the page reads the current one and draws it.
  await expect(qr).not.toHaveAttribute("src", first ?? "", { timeout: 10_000 })
  await shot(page, "integrations-whatsapp-qr")

  scanPhone()
  await expect(dialog).toBeHidden()

  const main = whatsapp.getByLabel("WhatsApp account main")
  await expect(main).toContainText("+84912345678")
  await expect(main).toContainText("Connected")
  await expect(whatsapp).toContainText("Linked")
  await whatsapp.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-whatsapp-linked")

  await whatsapp.getByRole("button", { name: "Disconnect main" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText("your phone's linked devices drop it")
  await confirm.getByRole("button", { name: "Disconnect" }).click()
  await expect(main).toHaveCount(0)

  expect(calls.filter((c) => c.includes("/whatsapp/"))).toEqual([
    "POST /integrations/whatsapp/sign-ins",
    "POST /integrations/whatsapp/sign-ins/link-1",
    "DELETE /integrations/whatsapp/connections/main",
  ])
})

// Scenario: the owner adds the roles agents use in his AWS account (issue #331). The first role gives its key; a
// secret AWS refuses is said in the dialog and nothing is connected. The right one connects the role, which shows
// its ARN, its account and its key. A second role is added with the key's name alone. He disconnects one after
// being told its key stays while another role uses it. On a phone nothing runs off the side.
test("the owner adds AWS roles with one key", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const aws = card(page, "AWS")
  await expect(aws).toContainText("Not connected")
  await expect(aws).toContainText("Roles of your AWS accounts")

  await aws.getByRole("button", { name: "Add role" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  await dialog.getByLabel("Name", { exact: true }).fill("main-read")
  await dialog
    .getByLabel("Role ARN")
    .fill("arn:aws:iam::123456789012:role/hypomnema/hypomnema-read")
  await expect(dialog.getByLabel("Key", { exact: true })).toHaveValue("main")
  await dialog.getByLabel("Access key ID").fill("AKIAEXAMPLEKEY00001")
  await expect(dialog.getByLabel("Secret access key")).toHaveAttribute("type", "password")
  await dialog.getByLabel("Secret access key").fill("a-wrong-secret")
  await shot(page, "integrations-aws-add")
  await dialog.getByRole("button", { name: "Connect" }).click()

  await expect(dialog.getByRole("alert")).toContainText("AccessDenied")
  await shot(page, "integrations-aws-refused")

  await dialog.getByLabel("Secret access key").fill("the-right-secret")
  await dialog.getByRole("button", { name: "Connect" }).click()
  await expect(dialog).toBeHidden()

  const read = aws.getByLabel("AWS account main-read")
  await expect(read).toContainText("123456789012")
  await expect(read).toContainText("Role hypomnema-read")
  await expect(
    read.getByTitle("arn:aws:iam::123456789012:role/hypomnema/hypomnema-read"),
  ).toBeVisible()
  await expect(read).toContainText("Key main")
  await expect(page.getByText("the-right-secret")).toHaveCount(0)

  await aws.getByRole("button", { name: "Add role" }).click()
  await dialog.getByLabel("Name", { exact: true }).fill("main-machines")
  await dialog
    .getByLabel("Role ARN")
    .fill("arn:aws:iam::123456789012:role/hypomnema/hypomnema-machines")
  await expect(dialog).toContainText("Kept: main")
  await dialog.getByRole("button", { name: "Connect" }).click()
  await expect(dialog).toBeHidden()

  await expect(aws.getByLabel("AWS account main-machines")).toContainText("Key main")
  await expect(aws).toContainText("Connected")
  await aws.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-aws-connected")

  await aws.getByRole("button", { name: "Disconnect main-read" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText(
    "Its key is removed from the vault when no other role uses it",
  )
  await confirm.getByRole("button", { name: "Disconnect" }).click()
  await expect(aws.getByLabel("AWS account main-read")).toHaveCount(0)

  expect(calls.filter((c) => c.includes("/aws/"))).toEqual([
    "PUT /integrations/aws/connections/main-read",
    "PUT /integrations/aws/connections/main-read",
    "PUT /integrations/aws/connections/main-machines",
    "DELETE /integrations/aws/connections/main-read",
  ])
})

// Scenario: the owner links his own Zalo (issue #657). Zalo gives its QR code as a picture, which the dialog shows
// and replaces as the page reads the current one, with where Zalo's app scans it; once his phone confirmed, the
// account shows his name. Disconnecting tells him to remove the login on his phone, since Zalo cannot be told to.
test("the owner links his Zalo by its QR picture", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/integrations")

  const zalo = card(page, "Zalo")
  await expect(zalo).toContainText("Not linked")
  await zalo.getByRole("button", { name: "Link phone" }).click()
  const dialog = page.locator("[data-slot=dialog-content]")
  // Zalo keeps the chats from the link on; the Bot writes in them only after the owner's approval.
  await expect(dialog).toContainText("each message it sends after your approval")
  await shot(page, "integrations-zalo-link")
  await dialog.getByRole("button", { name: "Show the code" }).click()

  const qr = dialog.getByRole("img", { name: "QR code to link Zalo" })
  await expect(qr).toBeVisible()
  await expect(qr).toHaveAttribute("src", /^data:image\/png;base64,/)
  await expect(dialog).toContainText("tap the QR scanner")
  const first = await qr.getAttribute("src")
  await expect(qr).not.toHaveAttribute("src", first ?? "", { timeout: 10_000 })
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-zalo-qr")

  scanPhone()
  await expect(dialog).toBeHidden()

  const main = zalo.getByLabel("Zalo account main")
  await expect(main).toContainText("Nguyễn Văn An")
  await expect(main).toContainText("Connected")
  await zalo.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-zalo-linked")

  // The past comes from his phone (issue #697): he confirms on it, and the account says what was kept.
  await main.getByRole("button", { name: "Sync from phone" }).click()
  await expect(main).toContainText(/Confirm the sync on your phone|Your phone is sending/)
  await expect(main.getByRole("button", { name: "Sync from phone" })).toBeDisabled()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-zalo-syncing")
  await expect(main).toContainText(
    "18,240 messages from your phone kept, in 96 chats; 2 chats could not be read",
    {
      timeout: 20_000,
    },
  )
  await expect(main.getByRole("button", { name: "Sync from phone" })).toBeEnabled()
  expect(await fits(page)).toBe(true)
  await shot(page, "integrations-zalo-synced")

  await zalo.getByRole("button", { name: "Disconnect main" }).click()
  const confirm = page.getByRole("alertdialog")
  await expect(confirm).toContainText("Account and security › Login devices")
  await shot(page, "integrations-zalo-disconnect")
  await confirm.getByRole("button", { name: "Disconnect" }).click()
  await expect(main).toHaveCount(0)

  expect(calls.filter((c) => c.includes("/zalo/"))).toEqual([
    "POST /integrations/zalo/sign-ins",
    "POST /integrations/zalo/sign-ins/link-zalo",
    "POST /integrations/zalo/connections/main/phone-sync",
    "DELETE /integrations/zalo/connections/main",
  ])
})
