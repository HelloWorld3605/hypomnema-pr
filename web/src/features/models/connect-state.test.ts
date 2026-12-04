import { describe, expect, it } from "vitest"

import type { GatewayKey } from "@/api/generated/types.gen"

import { connectKeys, connectModelLabel, connectModelNames, toolNote } from "./connect-state"

const key = (id: string, name: string, stored: boolean): GatewayKey => ({
  id,
  name,
  prefix: "hyp_gateway_v1_abcdef",
  masked_value: stored ? "hyp_ga•••wxyz" : undefined,
  models: ["*"],
  endpoints: [],
  search_order: [],
  created_at: new Date().toISOString(),
})

describe("Connect a tool's keys", () => {
  it("offers the keys whose value is stored, by name, and the key it was opened for", () => {
    const keys = [
      key("gwk_1", "zed", true),
      key("gwk_2", "old", false),
      key("gwk_3", "alpha", true),
    ]

    expect(connectKeys(keys).map((k) => k.name)).toEqual(["alpha", "zed"])
    expect(connectKeys(keys, "gwk_2").map((k) => k.name)).toEqual(["alpha", "old", "zed"])
  })
})

describe("a tool's note", () => {
  it("says what the file turns on, and what omp's two files do", () => {
    expect(toolNote("claude_code", "m")).toContain("CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY")
    expect(toolNote("codex", "m")).toContain("model_catalog_url")
    expect(toolNote("omp", "claude-subscription/claude-opus-5-5")).toContain(
      "config.yml makes hypomnema/claude-subscription/claude-opus-5-5 the default",
    )
    expect(toolNote("omp", "")).toContain("hypomnema/<model> the default")
    expect(toolNote("opencode", "m")).toContain("every model of the key")
  })
})

describe("Connect a tool's model labels (issue #1759)", () => {
  it("uses the gateway model's display_name when present, else modelName", () => {
    const names = connectModelNames([
      { name: "qoder/cmodel", display_name: "Cantus" },
      { name: "qoder/auto" },
      { name: "qoder/empty", display_name: "" },
    ])

    expect(connectModelLabel("qoder/cmodel", names)).toBe("Cantus")
    expect(connectModelLabel("qoder/auto", names)).toBe("qoder/auto")
    expect(connectModelLabel("qoder/empty", names)).toBe("qoder/empty")
    expect(connectModelLabel("claude-subscription/claude-opus-5-5", names)).toBe(
      "claude-subscription/Claude Opus 5.5",
    )
  })
})
