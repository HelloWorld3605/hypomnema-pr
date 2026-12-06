import { describe, expect, test } from "vitest"

import {
  INTEGRATIONS_TABS,
  MODELS_TABS,
  SETTINGS_NAV_GROUPS,
  isSectionActive,
  searchSettings,
} from "./settings-search"

describe("SETTINGS_NAV_GROUPS", () => {
  test("consolidates Settings into 4 clean groups with no colliding Agents label", () => {
    expect(SETTINGS_NAV_GROUPS.map((g) => g.name)).toEqual([
      "General",
      "AI & Gateway",
      "Connections",
      "Workers",
    ])
    expect(SETTINGS_NAV_GROUPS[0]?.heading).toBeUndefined()

    const byGroup = Object.fromEntries(
      SETTINGS_NAV_GROUPS.map((g) => [g.name, g.sections.map((s) => s.label)]),
    )
    expect(byGroup).toEqual({
      General: ["General"],
      "AI & Gateway": ["Models", "Gateway keys", "Usage"],
      Connections: ["Integrations", "Channels", "Shared links", "Vault"],
      Workers: ["Skills", "Repositories", "Worker profiles", "Machines"],
    })
  })

  test("exposes all folded tabs for Models and Integrations", () => {
    expect(MODELS_TABS.map((t) => t.to)).toEqual([
      "/settings/models",
      "/settings/web-search",
      "/settings/images",
      "/settings/audio",
      "/settings/decisions",
    ])
    expect(INTEGRATIONS_TABS.map((t) => t.to)).toEqual([
      "/settings/integrations",
      "/settings/muse",
      "/settings/social-listening",
    ])
  })
})

describe("isSectionActive", () => {
  const section = (to: string) => {
    const found = SETTINGS_NAV_GROUPS.flatMap((g) => g.sections).find((s) => s.to === to)
    if (!found) throw new Error(`missing section ${to}`)
    return found
  }
  const models = section("/settings/models")
  const gatewayKeys = section("/settings/gateway-keys")
  const integrations = section("/settings/integrations")
  const machines = section("/settings/machines")

  test("marks Models active on folded AI capability routes and provider detail routes", () => {
    expect(isSectionActive(models, "/settings/models")).toBe(true)
    expect(isSectionActive(models, "/settings/models/claude")).toBe(true)
    expect(isSectionActive(models, "/settings/web-search")).toBe(true)
    expect(isSectionActive(models, "/settings/images")).toBe(true)
    expect(isSectionActive(models, "/settings/audio")).toBe(true)
    expect(isSectionActive(models, "/settings/decisions")).toBe(true)
    expect(isSectionActive(models, "/settings/usage")).toBe(false)
  })

  test("marks Integrations active on Muse and Social listening", () => {
    expect(isSectionActive(integrations, "/settings/integrations")).toBe(true)
    expect(isSectionActive(integrations, "/settings/muse")).toBe(true)
    expect(isSectionActive(integrations, "/settings/social-listening")).toBe(true)
    expect(isSectionActive(integrations, "/settings/channels")).toBe(false)
  })

  test("marks Gateway keys active on /settings/connect", () => {
    expect(isSectionActive(gatewayKeys, "/settings/gateway-keys")).toBe(true)
    expect(isSectionActive(gatewayKeys, "/settings/connect")).toBe(true)
  })

  test("matches direct routes and nested paths", () => {
    expect(isSectionActive(machines, "/settings/machines")).toBe(true)
    expect(isSectionActive(machines, "/settings/agents")).toBe(false)
  })
})

describe("searchSettings", () => {
  test("returns empty array for blank queries", () => {
    expect(searchSettings("")).toEqual([])
    expect(searchSettings("   ")).toEqual([])
  })

  test("matches folded tabs and keywords directly", () => {
    expect(searchSettings("audio")[0]?.to).toBe("/settings/audio")
    expect(searchSettings("muse")[0]?.to).toBe("/settings/muse")
    expect(searchSettings("vault")[0]?.to).toBe("/settings/vault")
    expect(searchSettings("theme")[0]?.to).toBe("/settings/general")
    expect(searchSettings("proxy").map((r) => r.to)).toEqual(
      expect.arrayContaining(["/settings/models", "/settings/integrations"]),
    )
    expect(searchSettings("worker").map((r) => r.to)).toEqual(
      expect.arrayContaining(["/settings/agents", "/settings/machines"]),
    )
    expect(searchSettings("connect")[0]?.to).toBe("/settings/connect")
  })

  test("supports multi-word queries across parent, group, and keywords", () => {
    const matches = searchSettings("models audio")
    expect(matches.map((r) => r.to)).toEqual(["/settings/audio"])
  })

  test("returns empty array when nothing matches", () => {
    expect(searchSettings("nonexistent-xyz-setting")).toEqual([])
  })
})
