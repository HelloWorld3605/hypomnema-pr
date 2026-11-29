import { describe, expect, it } from "vitest"

import type { Model } from "@/api/generated/types.gen"

import { choices } from "./model-choices"

const models: Model[] = [
  { provider: "opencode-go", name: "glm-5.3", kind: "opencode_go", hidden: true },
  { provider: "opencode-go", name: "minimax-m3", kind: "opencode_go", hidden: false },
]

const keys = (model: string) =>
  choices(models, model, "Default")
    .flatMap((g) => g.items)
    .map((c) => (c.gone ? `gone:${c.key}` : c.key))

describe("a model picker's choices (issue #1401)", () => {
  it("leaves out a model the owner hid", () => {
    expect(keys("")).toEqual(["", "opencode-go/minimax-m3"])
  })

  it("keeps a hidden model that is the one chosen, as a model of its provider and not one that is gone", () => {
    expect(keys("opencode-go/glm-5.3")).toEqual([
      "",
      "opencode-go/glm-5.3",
      "opencode-go/minimax-m3",
    ])
  })
})
