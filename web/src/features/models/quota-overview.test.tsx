import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import type { ReactNode } from "react"
import { afterEach, describe, expect, it, vi } from "vitest"

import type { Account, AccountLimits, Provider } from "@/api/generated/types.gen"
import { TooltipProvider } from "@/components/ui/tooltip"
import { setPrivacyMask } from "@/lib/privacy"

import type { Subscription } from "./models-state"

const disableAccountMock = vi.fn<() => Promise<unknown>>()
const enableAccountMock = vi.fn<() => Promise<unknown>>()
const refreshAccountsMock = vi.fn<() => void>()
const limitsById = new Map<string, AccountLimits>()

vi.mock("@tanstack/react-router", () => ({
  Link: ({
    children,
    params,
    ...rest
  }: {
    children: ReactNode
    params?: { provider?: string }
    [key: string]: unknown
  }) => (
    <a href={`/settings/models/${params?.provider ?? ""}`} {...rest}>
      {children}
    </a>
  ),
}))

vi.mock("@/api/generated/sdk.gen", () => ({
  disableAccount: (...args: unknown[]) => disableAccountMock(...(args as [])),
  enableAccount: (...args: unknown[]) => enableAccountMock(...(args as [])),
}))

vi.mock("./use-models", () => ({
  useAllAccountLimits: (accounts: Account[]) =>
    accounts.map((account) => ({
      data: limitsById.get(account.id),
      isPending: false,
    })),
  useRefreshAccounts: () => refreshAccountsMock,
}))

import { PrivacyToggle } from "./privacy-toggle"
import { QuotaHealthOverview } from "./quota-overview"

const subscriptions: Subscription[] = [
  {
    provider: {
      name: "claude-subscription",
      kind: "claude_subscription",
      models: [],
    } as unknown as Provider,
    name: "Claude",
    account: "Claude subscription",
    runtime: "claude",
    accounts: [
      {
        id: "acc-healthy",
        runtime: "claude",
        label: "alice@example.com",
        status: "active",
        position: 1,
        sign_in: "active",
        created_at: "2026-11-01T00:00:00Z",
      },
      {
        id: "acc-paused",
        runtime: "claude",
        label: "bob@example.com",
        status: "disabled",
        position: 2,
        sign_in: "active",
        created_at: "2026-11-01T00:00:00Z",
      },
    ],
  },
  {
    provider: {
      name: "codex-subscription",
      kind: "codex_subscription",
      models: [],
    } as unknown as Provider,
    name: "Codex",
    account: "ChatGPT subscription",
    runtime: "codex",
    accounts: [
      {
        id: "acc-depleted",
        runtime: "codex",
        label: "carol@example.com",
        status: "active",
        position: 1,
        sign_in: "active",
        created_at: "2026-11-01T00:00:00Z",
      },
    ],
  },
]

function renderOverview() {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <PrivacyToggle />
        <QuotaHealthOverview subscriptions={subscriptions} />
      </TooltipProvider>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  vi.clearAllMocks()
  limitsById.clear()
  setPrivacyMask(false)
  window.localStorage.clear()
})

describe("QuotaHealthOverview & PrivacyToggle", () => {
  it("renders accounts sorted by lowest remaining first and switches to provider order", () => {
    limitsById.set("acc-healthy", { windows: [{ name: "5 hours", used_percent: 25 }] })
    limitsById.set("acc-paused", { windows: [{ name: "5 hours", used_percent: 10 }] })
    limitsById.set("acc-depleted", { windows: [{ name: "5 hours", used_percent: 100 }] })

    renderOverview()

    const rows = () =>
      screen.getAllByTestId("quota-health-row").map((el) => el.getAttribute("data-account-id"))

    expect(rows()).toEqual(["acc-depleted", "acc-healthy", "acc-paused"])
    expect(screen.getByText("0% left")).toBeTruthy()
    expect(screen.getByText("75% left")).toBeTruthy()
    expect(screen.getByText("90% left")).toBeTruthy()

    fireEvent.click(screen.getByRole("button", { name: "Provider order" }))
    expect(rows()).toEqual(["acc-healthy", "acc-paused", "acc-depleted"])
  })

  it("masks account emails when PrivacyToggle is enabled", () => {
    limitsById.set("acc-healthy", { windows: [{ name: "5 hours", used_percent: 25 }] })
    limitsById.set("acc-paused", { windows: [{ name: "5 hours", used_percent: 10 }] })
    limitsById.set("acc-depleted", { windows: [{ name: "5 hours", used_percent: 100 }] })

    renderOverview()

    expect(screen.getByText("alice@example.com")).toBeTruthy()
    expect(screen.queryByText("al***@ex***.com")).toBeNull()

    fireEvent.click(screen.getByRole("button", { name: "Mask accounts" }))

    expect(screen.getByText("al***@ex***.com")).toBeTruthy()
    expect(screen.getByText("bo***@ex***.com")).toBeTruthy()
    expect(screen.getByText("ca***@ex***.com")).toBeTruthy()
    expect(screen.queryByText("alice@example.com")).toBeNull()
  })

  it("pauses depleted accounts and resumes available accounts after confirmation", async () => {
    limitsById.set("acc-healthy", { windows: [{ name: "5 hours", used_percent: 25 }] })
    limitsById.set("acc-paused", { windows: [{ name: "5 hours", used_percent: 10 }] })
    limitsById.set("acc-depleted", { windows: [{ name: "5 hours", used_percent: 100 }] })
    disableAccountMock.mockResolvedValue({})
    enableAccountMock.mockResolvedValue({})

    renderOverview()

    fireEvent.click(screen.getByRole("button", { name: "Pause depleted (1)" }))
    fireEvent.click(screen.getByRole("button", { name: "Pause depleted" }))

    await waitFor(() => {
      expect(disableAccountMock).toHaveBeenCalledWith({
        path: { account_id: "acc-depleted" },
        throwOnError: true,
      })
    })
    expect(refreshAccountsMock).toHaveBeenCalledTimes(1)

    fireEvent.click(screen.getByRole("button", { name: "Resume available (1)" }))
    fireEvent.click(screen.getByRole("button", { name: "Resume available" }))

    await waitFor(() => {
      expect(enableAccountMock).toHaveBeenCalledWith({
        path: { account_id: "acc-paused" },
        throwOnError: true,
      })
    })
    expect(refreshAccountsMock).toHaveBeenCalledTimes(2)
  })
})
