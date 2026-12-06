import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"

import type { Account, ChatMessage, Integration, Provider, Secret } from "@/api/generated/types.gen"

import { ProviderAuthBanner } from "./provider-auth-banner"
import { detectAuthIssues, detectMissingSecret } from "./provider-auth-state"

afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

const claudeProvider: Provider = {
  name: "claude-subscription",
  kind: "claude_subscription",
  models: ["claude-sonnet-4-6"],
  hidden_models: [],
  source: "subscription",
  updated_at: "2026-11-01T00:00:00Z",
}

const expiredAccount: Account = {
  id: "acc_1",
  runtime: "claude",
  label: "work@example.com",
  status: "active",
  position: 1,
  sign_in: "login_required",
  created_at: "2026-11-01T00:00:00Z",
}

const mcpService: Integration = {
  id: "mcp-linear",
  name: "Linear MCP",
  kind: "mcp",
  services: [],
  connections: [
    {
      integration: "mcp-linear",
      label: "workspace",
      account: "workspace",
      services: [],
      sign_in_required: true,
      chats: true,
      cannot: [],
      created_at: "2026-11-01T00:00:00Z",
      updated_at: "2026-11-01T00:00:00Z",
    },
  ],
}

const oauthService: Integration = {
  id: "google",
  name: "Google",
  kind: "oauth",
  services: ["gmail"],
  connections: [
    {
      integration: "google",
      label: "personal",
      account: "me@example.com",
      services: ["gmail"],
      sign_in_required: true,
      chats: true,
      cannot: [],
      created_at: "2026-11-01T00:00:00Z",
      updated_at: "2026-11-01T00:00:00Z",
    },
  ],
}

const message = (seq: number, partial: Partial<ChatMessage>): ChatMessage => ({
  seq,
  chat_id: "cht_1",
  role: "system",
  text: "",
  created_at: "2026-11-10T10:00:00Z",
  ...partial,
})

function renderBanner(ui: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

describe("detectMissingSecret", () => {
  test("extracts missing secret name from failed system notice or tool error", () => {
    const notice = message(1, {
      kind: "failed",
      text: 'Cannot call API: missing vault secret "OPENAI_API_KEY"',
    })
    expect(detectMissingSecret([notice], [])).toBe("openai-api-key")

    const toolErr = message(2, {
      role: "tool",
      parts: [
        {
          type: "tool_result",
          id: "t1",
          name: "bash",
          error: true,
          output: 'secret "stripe-token" not found',
        },
      ],
    })
    expect(detectMissingSecret([toolErr], [])).toBe("stripe-token")
  })

  test("skips secret when it already exists in Vault", () => {
    const notice = message(1, {
      kind: "failed",
      text: 'missing secret "stripe-token"',
    })
    const existing: Secret = {
      name: "stripe-token",
      kind: "generic",
      version: 1,
      used_by: [],
      key_missing: false,
      login_required: false,
      created_at: "2026-11-10T10:00:00Z",
      updated_at: "2026-11-10T10:00:00Z",
    }
    expect(detectMissingSecret([notice], [existing])).toBeNull()
  })
})

describe("detectAuthIssues", () => {
  test("detects provider sign-in required, integration OAuth/MCP sign-in, and missing secret", () => {
    const issues = detectAuthIssues({
      chatProvider: "claude-subscription",
      providers: [claudeProvider],
      accounts: [expiredAccount],
      services: [oauthService, mcpService],
      messages: [message(1, { kind: "failed", text: 'secret "github-pat" is missing' })],
      secrets: [],
    })

    expect(issues.map((i) => i.kind)).toEqual(["provider", "integration", "integration", "secret"])
  })

  test("handles a minimal bot without connections safely", () => {
    const issues = detectAuthIssues({
      chatProvider: "gateway",
      providers: [],
      accounts: [],
      services: [oauthService],
      bot: {},
      messages: [],
      secrets: [],
    })

    expect(issues).toHaveLength(1)
    expect(issues[0]?.kind).toBe("integration")
  })
})

describe("ProviderAuthBanner", () => {
  test("renders inline provider sign-in, MCP authorize, refresh, and dismiss actions", async () => {
    let refreshes = 0
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const req = input as Request
      const path = new URL(req.url).pathname.replace("/api/v1", "")
      if (path === "/providers") return json({ data: [claudeProvider] })
      if (path === "/accounts") {
        refreshes += 1
        return json({ data: [expiredAccount] })
      }
      if (path === "/integrations") return json({ data: [mcpService] })
      if (path === "/secrets") return json({ data: [] })
      if (path === "/accounts/sign-in" && req.method === "POST") {
        return json({
          id: "sin_1",
          url: "https://claude.ai/oauth/authorize",
          expires_in_seconds: 300,
        })
      }
      return json({ data: [] })
    })

    const user = userEvent.setup()

    renderBanner(
      <ProviderAuthBanner
        chatProvider="claude-subscription"
        messages={[message(1, { kind: "failed", text: 'missing vault secret "my-api-key"' })]}
      />,
    )

    expect(await screen.findByText("Claude (work@example.com) needs sign-in")).toBeInTheDocument()
    expect(screen.getByText("Linear MCP (workspace) needs authorization")).toBeInTheDocument()
    expect(screen.getByText("Missing Vault secret: my-api-key")).toBeInTheDocument()

    // Clicking Refresh re-queries accounts.
    const beforeRefresh = refreshes
    const refreshButtons = screen.getAllByRole("button", { name: "Refresh status" })
    await user.click(refreshButtons[0]!)
    await waitFor(() => {
      expect(refreshes).toBeGreaterThan(beforeRefresh)
    })

    // Clicking Sign in opens AccountSignInDialog inline without leaving chat.
    await user.click(screen.getByRole("button", { name: "Sign in" }))
    expect(await screen.findByText("Sign work@example.com in again")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "Cancel" }))

    // Dismissing hides that banner.
    await user.click(
      screen.getByRole("button", { name: "Dismiss Claude (work@example.com) needs sign-in" }),
    )
    expect(screen.queryByText("Claude (work@example.com) needs sign-in")).not.toBeInTheDocument()
  })
})
