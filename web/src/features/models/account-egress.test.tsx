import { render, screen } from "@testing-library/react"
import { describe, expect, it, vi } from "vitest"

import type { Account } from "@/api/generated/types.gen"

const nodes = [
  { id: "nod_1", name: "workstation", in_pool: true, active: true, connected: true },
  { id: "nod_2", name: "drained-live", in_pool: true, active: false, connected: true },
  { id: "nod_3", name: "drained-offline", in_pool: true, active: false, connected: false },
]
let mode: "agy" | "direct" = "agy"

vi.mock("./use-models", () => ({
  useGatewayEgress: () => ({
    data: { nodes, providers: [{ provider: "antigravity-subscription", antigravity_mode: mode }] },
  }),
  useBindAccountEgress: () => ({ isPending: false, mutate: vi.fn<() => void>() }),
  useTestAccountEgress: () => ({ isPending: false, mutate: vi.fn<() => void>() }),
}))

import { AccountEgress } from "./provider-screen"

const account = { id: "acc_1", label: "me@example.com" } as Account

describe("AccountEgress", () => {
  it("says an agy account runs on the pool's nodes, looked up by the provider's name", () => {
    mode = "agy"
    render(<AccountEgress account={account} provider="antigravity-subscription" />)
    expect(screen.getByText("Egress: runs on the pool's nodes")).toBeTruthy()
    expect(screen.queryByText(/Egress: direct/)).toBeNull()
  })

  it("shows the node binding in direct mode", () => {
    mode = "direct"
    render(<AccountEgress account={account} provider="antigravity-subscription" />)
    expect(screen.getByText(/Egress: direct/)).toBeTruthy()
  })

  it("offers drained nodes only while they are connected", () => {
    render(<AccountEgress account={account} provider="antigravity-subscription" />)
    const names = screen.getAllByRole("option").map((o) => o.textContent)
    expect(names).toEqual(["Automatic", "workstation", "drained-live"])
  })
})
