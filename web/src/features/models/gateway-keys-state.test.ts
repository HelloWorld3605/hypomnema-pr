import { describe, expect, it } from "vitest"

import type { GatewayKey, GatewayModel, Provider } from "@/api/generated/types.gen"

import {
  connectSnippet,
  formatCompactTokens,
  formatMaskedKey,
  pickGroups,
  policyBadges,
  policyBody,
  policyOf,
  policySummary,
  routingBadges,
  routingBody,
  routingOf,
  routingSummary,
} from "./gateway-keys-state"

const key = (more: Partial<GatewayKey> = {}): GatewayKey => ({
  id: "gwk_1",
  name: "beyondpilot",
  prefix: "hyp_gateway_v1_abcdef",
  models: ["*"],
  endpoints: [],
  search_order: [],
  created_at: new Date().toISOString(),
  ...more,
})

// Scenario (issue #1277): a key's own routing, as its form holds it, its Routing header says it and the keys table
// marks it; a key that sets none follows Settings and is not marked.
describe("a key's own routing", () => {
  it("follows Settings when nothing is set", () => {
    const routing = routingOf(key())
    expect(routing).toEqual({ accounts: "every", chosen: [], order: "settings", providers: [] })
    expect(routingSummary(routing)).toBe("like Settings")
    expect(routingBadges(key())).toEqual([])
    expect(routingOf()).toEqual(routing)
  })

  it("says the accounts it is limited to and its own order", () => {
    const limited = key({
      accounts: [
        { id: "acc_1", runtime: "claude" },
        { id: "acc_2", runtime: "claude" },
        { id: "acc_3", runtime: "codex" },
      ],
      search_order: ["codex", "claude", "exa"],
    })
    const routing = routingOf(limited)
    expect(routing).toEqual({
      accounts: "some",
      chosen: ["acc_1", "acc_2", "acc_3"],
      order: "own",
      providers: ["codex", "claude", "exa"],
    })
    expect(routingSummary(routing)).toBe("3 accounts · own search order")
    expect(routingSummary({ ...routing, chosen: ["acc_1"], order: "settings" })).toBe("1 account")
    expect(routingBadges(limited)).toEqual([
      "2 Claude accounts",
      "1 Codex account",
      "Own search order",
    ])
    expect(routingBadges(key({ accounts: [] }))).toEqual(["No account"])
  })

  it("sends what a new key sets, and both on an edit", () => {
    const routing = routingOf(key())
    expect(routingBody(routing)).toEqual({})
    expect(routingBody(routing, key())).toEqual({})
    expect(routingBody({ ...routing, accounts: "some", chosen: ["acc_1"] }, key())).toEqual({
      accounts: ["acc_1"],
    })
    expect(
      routingBody(
        routing,
        key({ accounts: [{ id: "acc_1", runtime: "claude" }], search_order: ["exa"] }),
      ),
    ).toEqual({ accounts: ["*"], search_order: [] })

    const own = {
      accounts: "some",
      chosen: ["acc_1"],
      order: "own",
      providers: ["claude"],
    } as const
    expect(routingBody({ ...own, chosen: [...own.chosen], providers: [...own.providers] })).toEqual(
      {
        accounts: ["acc_1"],
        search_order: ["claude"],
      },
    )
  })
})

it("gives a tool the base URL and the key", () => {
  const snippet = connectSnippet("https://hyp.example", "hyp_gateway_v1_x")
  expect(snippet).toContain(
    "OPENAI_BASE_URL=https://hyp.example/v1\nOPENAI_API_KEY=hyp_gateway_v1_x",
  )
  expect(snippet).toContain(
    "ANTHROPIC_BASE_URL=https://hyp.example\nANTHROPIC_AUTH_TOKEN=hyp_gateway_v1_x",
  )
})

// Scenario (issue #1750): the key's picker names a Qoder model by the full name Qoder's list gives it, and keeps its
// id; a model of no full name is named as people read its id.
describe("the key's model picker", () => {
  const served = (name: string, provider: string, display_name?: string): GatewayModel => ({
    name,
    display_name,
    targets: [{ provider, upstream_model: name.slice(provider.length + 1) }],
    hidden: false,
    updated_at: new Date().toISOString(),
    attributes: {
      context_window: { source: "unknown" },
      max_output: { source: "unknown" },
      input: { source: "unknown" },
      reasoning: { source: "unknown" },
      efforts: { source: "unknown" },
    },
  })
  const providers = [
    { name: "qoder", kind: "qoder" },
    { name: "codex-subscription", kind: "codex_subscription" },
  ] as Provider[]

  it("names a Qoder model by its full name", () => {
    const groups = pickGroups(
      [
        served("qoder/cmodel", "qoder", "Cantus"),
        served("qoder/qmodel_38max", "qoder", "Qwen3.8-Max"),
        served("codex-subscription/gpt-6.1-sol", "codex-subscription"),
      ],
      providers,
    )

    expect(groups.map((g) => [g.title, g.models.map((m) => [m.name, m.id])])).toEqual([
      [
        "Qoder",
        [
          ["Cantus", "qoder/cmodel"],
          ["Qwen3.8-Max", "qoder/qmodel_38max"],
        ],
      ],
      [
        "Codex subscription",
        [["codex-subscription/GPT-6.1-Sol", "codex-subscription/gpt-6.1-sol"]],
      ],
    ])
  })
})

describe("key masking and policy helpers", () => {
  it("formats a constant-length mask chip regardless of secret length", () => {
    const short = formatMaskedKey({
      masked_value: "hyp_ga••••••••••••wxyz",
      prefix: "hyp_gateway_v1_abcdef",
    })
    const long = formatMaskedKey({
      masked_value: `hyp_ga${"•".repeat(48)}wxyz`,
      prefix: "hyp_gateway_v1_abcdef",
    })
    expect(short).toBe("hyp_ga••••••••wxyz")
    expect(long).toBe(short)
  })

  it("formats compact token counts", () => {
    expect(formatCompactTokens(500)).toBe("500")
    expect(formatCompactTokens(500_000)).toBe("500K")
    expect(formatCompactTokens(2_000_000)).toBe("2M")
    expect(formatCompactTokens(1_500_000_000)).toBe("1.5B")
  })

  it("builds policy summaries, badges (including Expired), and PATCH diffs", () => {
    const now = new Date("2026-12-05T00:00:00Z")
    const expiredKey = key({
      expires_at: "2026-12-04T00:00:00Z",
      rpm_limit: 60,
      tpm_limit: 100_000,
      token_quota: 2_000_000,
    })

    expect(policyBadges(expiredKey, now)).toEqual([
      { label: "Expired", expired: true },
      { label: "60 RPM" },
      { label: "100K TPM" },
      { label: "2M quota" },
    ])

    const p = policyOf(expiredKey)
    expect(policySummary(p)).toBe("60 RPM · 100K TPM · 2M quota · expires")
    expect(policyBody(p, expiredKey)).toEqual({})

    // Clearing all policies sends 0 / "" on edit.
    expect(
      policyBody({ expiresAt: "", rpmLimit: "", tpmLimit: "", tokenQuota: "" }, expiredKey),
    ).toEqual({
      expires_at: "",
      rpm_limit: 0,
      tpm_limit: 0,
      token_quota: 0,
    })
  })
})
