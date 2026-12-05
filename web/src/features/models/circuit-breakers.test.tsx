import { fireEvent, render, screen } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

import type { GatewayBreaker } from "@/api/generated/types.gen"

let mockBreakers: GatewayBreaker[] = []
let mockPending = false
const mockMutate = vi.fn<(body: { provider?: string; model?: string }, opts?: unknown) => void>()

vi.mock("./use-models", () => ({
  useGatewayBreakers: () => ({
    data: mockBreakers,
    isPending: mockPending,
    error: null,
  }),
  useResetGatewayBreakers: () => ({
    isPending: false,
    error: null,
    mutate: mockMutate,
  }),
}))

import { CircuitBreakers } from "./circuit-breakers"

describe("CircuitBreakers", () => {
  beforeEach(() => {
    mockBreakers = []
    mockPending = false
    mockMutate.mockReset()
  })

  it("renders a healthy empty state when no breakers are tripped", () => {
    render(<CircuitBreakers />)
    expect(screen.getByTestId("breakers-healthy")).toBeTruthy()
    expect(screen.getByText("All models healthy")).toBeTruthy()
    expect(screen.queryByRole("button", { name: /Reset all/i })).toBeNull()
  })

  it("renders tripped breakers with failure count, last error, and per-pair Reset", () => {
    const future = new Date(Date.now() + 45_000).toISOString()
    mockBreakers = [
      {
        provider: "anthropic",
        model: "claude-opus-4",
        state: "open",
        failures: 5,
        cycles: 2,
        retry_after_seconds: 45,
        cooldown_until: future,
        last_error: "HTTP 529 (overloaded)",
      },
      {
        provider: "openrouter",
        model: "openai/gpt-5",
        state: "half_open",
        failures: 5,
        cycles: 1,
        retry_after_seconds: 0,
        last_error: "connection reset",
      },
    ]

    render(<CircuitBreakers />)
    expect(screen.getByText("2 tripped")).toBeTruthy()
    expect(screen.getByText("anthropic / claude-opus-4")).toBeTruthy()
    expect(screen.getByText("HTTP 529 (overloaded)")).toBeTruthy()
    expect(screen.getByText("cycle 2")).toBeTruthy()
    expect(screen.getByText("openrouter / openai/gpt-5")).toBeTruthy()
    expect(screen.getByText("Ready to probe")).toBeTruthy()

    fireEvent.click(screen.getByRole("button", { name: "Reset anthropic/claude-opus-4" }))
    expect(mockMutate).toHaveBeenCalledWith(
      { provider: "anthropic", model: "claude-opus-4" },
      expect.any(Object),
    )
  })

  it("confirms Reset All via AlertDialog before resetting all breakers", async () => {
    mockBreakers = [
      {
        provider: "anthropic",
        model: "claude-opus-4",
        state: "open",
        failures: 5,
        cycles: 1,
        retry_after_seconds: 30,
      },
    ]

    render(<CircuitBreakers />)
    fireEvent.click(screen.getByRole("button", { name: /Reset all/i }))

    const dialog = await screen.findByRole("alertdialog", { name: "Reset all circuit breakers?" })
    expect(dialog).toBeTruthy()
    expect(mockMutate).not.toHaveBeenCalled()

    const confirmButtons = screen.getAllByRole("button", { name: "Reset all" })
    fireEvent.click(confirmButtons[confirmButtons.length - 1]!)
    expect(mockMutate).toHaveBeenCalledWith({}, expect.any(Object))
  })
})
