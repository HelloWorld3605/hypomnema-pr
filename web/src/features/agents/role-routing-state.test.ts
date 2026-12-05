import { describe, expect, test } from "vitest"

import type { RoleRoutingRole } from "@/api/generated/types.gen"

import {
  chainGroupLabel,
  entryEffort,
  entryModelIsId,
  entryModelTitle,
  entryUnavailable,
  groupChains,
  roleChainsOf,
  taskKindLabel,
} from "./role-routing-state"

describe("role-routing-state", () => {
  test("maps role chains and Task kind labels in order", () => {
    const roles: RoleRoutingRole[] = [
      {
        role: "implementer",
        chains: [
          {
            kind: "broad",
            entries: [
              {
                runtime: "claude",
                provider: "claude-subscription",
                model: "claude-opus-5-5",
                state: "ready",
              },
            ],
          },
          { kind: "narrow", entries: [] },
          { kind: "quick", entries: [] },
        ],
      },
    ]

    expect(roleChainsOf(roles, "implementer")?.map((c) => taskKindLabel(c.kind))).toEqual([
      "Broad",
      "Narrow",
      "Quick",
    ])
    expect(roleChainsOf(roles, "custom")).toBeUndefined()
    expect(roleChainsOf(undefined, "implementer")).toBeUndefined()
  })

  test("formats full model names and prefers vendor display_name", () => {
    expect(entryModelTitle({ model: "claude-opus-5-5" })).toBe("Claude Opus 5.5")
    expect(entryModelIsId({ model: "claude-opus-5-5" })).toBe(false)

    expect(entryModelTitle({ model: "gpt-6.2-sol" })).toBe("GPT-6.2-Sol")
    expect(entryModelIsId({ model: "gpt-6.2-sol" })).toBe(false)

    expect(entryModelTitle({ model: "cmodel", display_name: "Cantus" })).toBe("Cantus")
    expect(entryModelIsId({ model: "cmodel", display_name: "Cantus" })).toBe(false)

    expect(
      entryModelTitle({ model: "deepseek-v4.1-flash", display_name: "DeepSeek V4.1 Flash 1017" }),
    ).toBe("DeepSeek V4.1 Flash 1017")
    expect(
      entryModelIsId({ model: "deepseek-v4.1-flash", display_name: "DeepSeek V4.1 Flash 1017" }),
    ).toBe(false)

    expect(entryModelTitle({ model: "deepseek-v4.1-flash" })).toBe("deepseek-v4.1-flash")
    expect(entryModelIsId({ model: "deepseek-v4.1-flash" })).toBe(true)
  })

  test("maps unavailable provider states to the Accounts page labels and tones", () => {
    const now = Date.parse("2026-12-05T10:00:00Z")
    const later = "2026-12-05T11:30:00Z"

    expect(entryUnavailable({ state: "ready" }, now)).toBeNull()
    expect(entryUnavailable({ state: "no_account" }, now)).toEqual({
      label: "No account",
      tone: "warning",
    })
    expect(entryUnavailable({ state: "disabled" }, now)).toEqual({
      label: "Off",
      tone: "outline",
    })
    expect(entryUnavailable({ state: "workspace_deactivated" }, now)).toEqual({
      label: "Workspace deactivated",
      tone: "destructive",
    })
    expect(entryUnavailable({ state: "needs_verification" }, now)).toEqual({
      label: "Needs verification",
      tone: "destructive",
    })
    expect(entryUnavailable({ state: "needs_sign_in" }, now)).toEqual({
      label: "Needs sign-in",
      tone: "destructive",
    })
    expect(entryUnavailable({ state: "no_key" }, now)).toEqual({
      label: "No key",
      tone: "warning",
    })

    const cooling = entryUnavailable(
      {
        state: "cooling",
        cooling_until: later,
        cooling_code: "usage_limit",
        cooling_reason: "5-hour window used",
      },
      now,
    )
    expect(cooling?.tone).toBe("warning")
    expect(cooling?.label).toMatch(/^Usage limit, resets /)
    expect(cooling?.why).toBe("5-hour window used")

    const authCooling = entryUnavailable(
      { state: "cooling", cooling_until: later, cooling_code: "auth" },
      now,
    )
    expect(authCooling?.tone).toBe("destructive")
    expect(authCooling?.label).toMatch(/^Key refused until /)

    expect(entryUnavailable({ state: "cooling" }, now)).toEqual({
      label: "Resting",
      tone: "warning",
      why: undefined,
    })
  })

  describe("groupChains", () => {
    const opus = {
      runtime: "claude",
      provider: "claude-subscription",
      model: "claude-opus-5-5",
      state: "ready" as const,
    }
    const neon = {
      runtime: "agy",
      provider: "antigravity-subscription",
      model: "gemini-4-neon-medium",
      state: "ready" as const,
    }

    test("one chain for every kind, at the same efforts, is one group", () => {
      const groups = groupChains([
        { kind: "broad", entries: [opus, neon] },
        { kind: "narrow", entries: [opus, neon] },
        { kind: "quick", entries: [opus, neon] },
      ])
      expect(groups).toHaveLength(1)
      expect(groups.map((g) => g.kinds)[0]).toEqual(["broad", "narrow", "quick"])
      expect(groups.map((g) => chainGroupLabel(g, 3))).toEqual(["All Task kinds"])
    })

    test("different chains keep a group each, and two equal kinds share one", () => {
      const groups = groupChains([
        { kind: "broad", entries: [opus, neon] },
        { kind: "narrow", entries: [neon, opus] },
        { kind: "quick", entries: [opus, neon] },
      ])
      expect(groups.map((g) => g.kinds)).toEqual([["broad", "quick"], ["narrow"]])
      expect(groups.map((g) => chainGroupLabel(g, 3))).toEqual(["Broad · Quick", "Narrow"])
    })

    // Scenario (issue #2155): the same models at another effort are another chain, so the kinds keep their own
    // groups and each shows its entries' efforts.
    test("the same models at another effort keep their own group", () => {
      const groups = groupChains([
        { kind: "broad", entries: [{ ...opus, effort: "xhigh" }, neon] },
        { kind: "narrow", entries: [{ ...opus, effort: "xhigh" }, neon] },
        { kind: "quick", entries: [{ ...opus, effort: "low" }, neon] },
      ])
      expect(groups.map((g) => g.kinds)).toEqual([["broad", "narrow"], ["quick"]])
    })
  })

  // Scenario (issue #2155): each entry names the effort it runs with; one whose runtime and model take none names none.
  test("an entry's effort reads as its badge", () => {
    expect(entryEffort({ effort: "xhigh" })).toBe("Extra High effort")
    expect(entryEffort({ effort: "medium" })).toBe("Medium effort")
    expect(entryEffort({})).toBeNull()
  })
})
