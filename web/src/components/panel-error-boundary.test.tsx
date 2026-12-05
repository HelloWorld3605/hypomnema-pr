import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"

import { registerStaleChunkReload } from "@/lib/stale-chunk-reload"

import { PanelErrorBoundary } from "./panel-error-boundary"

afterEach(() => {
  vi.restoreAllMocks()
  window.sessionStorage.clear()
})

function Boom({ shouldThrow }: { shouldThrow: boolean }) {
  if (shouldThrow) throw new Error("Render exploded")
  return <p>Healthy panel</p>
}

test("catches panel render errors, isolates siblings, and recovers on Try again", async () => {
  const user = userEvent.setup()
  vi.spyOn(console, "error").mockImplementation(() => {})
  let broken = true

  function FlakyPanel() {
    if (broken) throw new Error("Render exploded")
    return <p>Healthy panel</p>
  }

  function Harness() {
    return (
      <div>
        <p>App chrome stays alive</p>
        <PanelErrorBoundary name="Task panel">
          <FlakyPanel />
        </PanelErrorBoundary>
      </div>
    )
  }

  render(<Harness />)

  expect(screen.getByText("App chrome stays alive")).toBeInTheDocument()
  const alert = screen.getByRole("alert")
  expect(alert).toHaveTextContent("Task panel ran into an error")
  expect(alert).toHaveTextContent("Render exploded")

  broken = false
  await user.click(screen.getByRole("button", { name: /Try again/ }))

  expect(screen.getByText("Healthy panel")).toBeInTheDocument()
  expect(screen.queryByRole("alert")).toBeNull()
})

test("resets automatically when resetKey changes", () => {
  vi.spyOn(console, "error").mockImplementation(() => {})

  const { rerender } = render(
    <PanelErrorBoundary name="Code editor" resetKey="a.ts">
      <Boom shouldThrow />
    </PanelErrorBoundary>,
  )

  expect(screen.getByRole("alert")).toHaveTextContent("Code editor ran into an error")

  rerender(
    <PanelErrorBoundary name="Code editor" resetKey="b.ts">
      <Boom shouldThrow={false} />
    </PanelErrorBoundary>,
  )

  expect(screen.getByText("Healthy panel")).toBeInTheDocument()
})

test("renders a spinner instead of error UI while stale-chunk reload is pending", () => {
  vi.spyOn(console, "error").mockImplementation(() => {})
  const unregister = registerStaleChunkReload({ reload: vi.fn<() => void>(), now: () => 100_000 })

  try {
    window.dispatchEvent(new Event("vite:preloadError"))

    render(
      <PanelErrorBoundary name="PDF viewer">
        <Boom shouldThrow />
      </PanelErrorBoundary>,
    )

    expect(screen.queryByRole("alert")).toBeNull()
    expect(screen.getByRole("status")).toBeInTheDocument()
  } finally {
    unregister()
  }
})
