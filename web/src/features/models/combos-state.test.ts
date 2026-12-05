import { describe, expect, it } from "vitest"

import type { GatewayModel, Provider } from "@/api/generated/types.gen"

import {
  comboFormOf,
  comboFormSchema,
  comboRequestOf,
  comboRowsOf,
  evaluateTarget,
  isComboModel,
  matchesComboFilter,
  moveTarget,
  targetOptionGroups,
} from "./combos-state"

const now = "2026-12-04T00:00:00Z"

const provider = (
  name: string,
  kind: Provider["kind"],
  models: string[],
  hidden_models: string[] = [],
): Provider => ({
  name,
  kind,
  models,
  hidden_models,
  source: "",
  updated_at: now,
})

const gatewayModel = (
  name: string,
  targets: GatewayModel["targets"],
  opts: {
    in_table?: boolean
    display_name?: string
    context_window?: {
      value?: number
      source: GatewayModel["attributes"]["context_window"]["source"]
    }
    max_output?: { value?: number; source: GatewayModel["attributes"]["max_output"]["source"] }
  } = {},
): GatewayModel => ({
  name,
  display_name: opts.display_name,
  in_table: opts.in_table,
  targets,
  hidden: false,
  updated_at: now,
  attributes: {
    context_window: opts.context_window ?? { source: "models_dev", value: 200_000 },
    max_output: opts.max_output ?? { source: "models_dev", value: 16_384 },
    input: { source: "models_dev", value: ["text"] },
    reasoning: { source: "models_dev", value: true },
    efforts: { source: "unknown" },
  },
})

describe("combos-state", () => {
  it("distinguishes gateway-table combos from auto-exposed subscription models", () => {
    const sub = gatewayModel(
      "claude-subscription/claude-sonnet-5-5",
      [{ provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" }],
      { in_table: false },
    )
    const tableAlias = gatewayModel(
      "fast/sonnet",
      [{ provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" }],
      { in_table: true },
    )
    const legacyFallback = gatewayModel("multi", [
      { provider: "codex-subscription", upstream_model: "gpt-6.1-sol" },
      { provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" },
    ])

    expect(isComboModel(sub)).toBe(false)
    expect(isComboModel(tableAlias)).toBe(true)
    expect(isComboModel(legacyFallback)).toBe(true)
  })

  it("evaluates target health and flags missing providers, unserved kinds, and missing models", () => {
    const providers = [
      provider("codex-subscription", "codex_subscription", ["gpt-6.1-sol"]),
      provider("openrouter", "openrouter", ["deepseek-v4"]),
    ]
    const byName = new Map(providers.map((p) => [p.name, p] as const))

    expect(
      evaluateTarget({ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }, byName),
    ).toEqual({
      target: { provider: "codex-subscription", upstream_model: "gpt-6.1-sol" },
      stale: false,
      providerKind: "codex_subscription",
    })

    expect(evaluateTarget({ provider: "missing", upstream_model: "m1" }, byName)).toMatchObject({
      stale: true,
      reason: 'Provider "missing" is not configured.',
    })

    expect(
      evaluateTarget({ provider: "openrouter", upstream_model: "deepseek-v4" }, byName),
    ).toMatchObject({
      stale: true,
      reason: 'Provider "openrouter" is not served by the gateway.',
    })

    expect(
      evaluateTarget({ provider: "codex-subscription", upstream_model: "retired-model" }, byName),
    ).toMatchObject({
      stale: true,
      reason: 'Model "retired-model" is not offered by "codex-subscription".',
    })
  })

  it("builds sorted combo rows with stale counts and filters by alias or target", () => {
    const providers = [
      provider("codex-subscription", "codex_subscription", ["gpt-6.1-sol"]),
      provider("claude-subscription", "claude_subscription", ["claude-sonnet-5-5"]),
    ]
    const models = [
      gatewayModel(
        "claude-subscription/claude-sonnet-5-5",
        [{ provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" }],
        { in_table: false },
      ),
      gatewayModel(
        "z-combo",
        [
          { provider: "codex-subscription", upstream_model: "gpt-6.1-sol" },
          { provider: "codex-subscription", upstream_model: "removed-model" },
        ],
        { in_table: true },
      ),
      gatewayModel(
        "a-combo",
        [{ provider: "claude-subscription", upstream_model: "claude-sonnet-5-5" }],
        { in_table: true },
      ),
    ]

    const rows = comboRowsOf(models, providers)
    expect(rows.map((r) => r.model.name)).toEqual(["a-combo", "z-combo"])
    expect(rows[0]!.staleCount).toBe(0)
    expect(rows[1]!.staleCount).toBe(1)

    expect(matchesComboFilter(rows[0]!, "sonnet")).toBe(true)
    expect(matchesComboFilter(rows[0]!, "codex")).toBe(false)
    expect(matchesComboFilter(rows[1]!, "z-combo gpt-6.1")).toBe(true)
  })

  it("reorders targets safely without mutating the input array", () => {
    const initial = [
      { provider: "p1", upstream_model: "m1" },
      { provider: "p2", upstream_model: "m2" },
      { provider: "p3", upstream_model: "m3" },
    ]

    const movedDown = moveTarget(initial, 0, 1)
    expect(movedDown.map((t) => t.upstream_model)).toEqual(["m2", "m1", "m3"])
    expect(initial.map((t) => t.upstream_model)).toEqual(["m1", "m2", "m3"])

    expect(moveTarget(initial, 0, -1)).toBe(initial)
    expect(moveTarget(initial, 2, 1)).toBe(initial)
  })

  it("builds provider-grouped target options only for gateway-served providers", () => {
    const providers = [
      provider("codex-subscription", "codex_subscription", ["gpt-6.1-sol"]),
      provider("openrouter", "openrouter", ["deepseek-v4"]),
      provider("my-api", "openai_compatible", ["llama-4"]),
    ]
    const groups = targetOptionGroups(providers, [])
    expect(groups.map((g) => g.provider)).toEqual(["codex-subscription", "my-api"])
    expect(groups[0]!.options[0]!.key).toBe("codex-subscription/gpt-6.1-sol")
  })

  it("round-trips form values and builds API request payloads with optional token overrides", () => {
    const model = gatewayModel(
      "coding/fast",
      [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
      {
        in_table: true,
        context_window: { source: "set", value: 256_000 },
        max_output: { source: "models_dev", value: 16_384 },
      },
    )

    const form = comboFormOf(model)
    expect(form).toEqual({
      name: "coding/fast",
      targets: [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
      context_window: "256000",
      max_output: "",
    })

    expect(comboRequestOf(form)).toEqual({
      targets: [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
      attributes: { context_window: 256_000 },
    })

    expect(
      comboRequestOf({
        name: "plain",
        targets: [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
        context_window: "",
        max_output: "",
      }),
    ).toEqual({
      targets: [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
    })

    expect(
      comboFormSchema.safeParse({ name: "", targets: [], context_window: "", max_output: "" })
        .success,
    ).toBe(false)
    expect(
      comboFormSchema.safeParse({
        name: "coding/fast",
        targets: [{ provider: "codex-subscription", upstream_model: "gpt-6.1-sol" }],
        context_window: "200,000",
        max_output: "32000",
      }).success,
    ).toBe(true)
  })
})
