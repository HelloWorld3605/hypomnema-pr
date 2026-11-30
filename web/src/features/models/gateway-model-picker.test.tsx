import { render, screen } from "@testing-library/react"
import { describe, expect, it } from "vitest"

import { GatewayModelPicker } from "./gateway-model-picker"
import type { PickGroup } from "./gateway-keys-state"

const groups: PickGroup[] = [
  {
    provider: "opencode-go",
    kind: "opencode_go",
    title: "OpenCode Go",
    models: [
      {
        id: "opencode-go/glm-5.3",
        name: "GLM 5.3",
        provider: "opencode-go",
        kind: "opencode_go",
        hidden: true,
      },
      {
        id: "opencode-go/minimax-m3",
        name: "MiniMax M3",
        provider: "opencode-go",
        kind: "opencode_go",
        hidden: false,
      },
    ],
  },
]

describe("a key's model picker (issue #1401)", () => {
  it("does not offer a model the owner hid", () => {
    render(<GatewayModelPicker groups={groups} chosen={[]} onChange={() => {}} />)

    expect(screen.getByTestId("chosen-count")).toHaveTextContent("0 of 1 chosen")
  })

  it("keeps a hidden model the key has already", () => {
    render(
      <GatewayModelPicker groups={groups} chosen={["opencode-go/glm-5.3"]} onChange={() => {}} />,
    )

    expect(screen.getByTestId("chosen-count")).toHaveTextContent("1 of 2 chosen")
    expect(screen.getByLabelText("GLM 5.3")).toBeInTheDocument()
  })
})
