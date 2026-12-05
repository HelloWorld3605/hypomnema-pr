import { render, screen } from "@testing-library/react"
import { expect, test } from "vitest"

import { AgentAvatar } from "./agent-avatar"

test("AgentAvatar shows a spinning working ring only when working is true", () => {
  const { rerender } = render(<AgentAvatar name="coordinator" className="size-9" />)
  expect(screen.queryByTestId("working-ring")).not.toBeInTheDocument()

  rerender(<AgentAvatar name="coordinator" className="size-9" working />)
  const ring = screen.getByTestId("working-ring")
  expect(ring).toBeInTheDocument()
  expect(ring.parentElement).toHaveAttribute("data-working", "true")
})
