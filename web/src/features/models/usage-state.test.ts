import { describe, expect, it } from "vitest"

import type { GatewayPerformance, GatewayUsageCounts } from "@/api/generated/types.gen"

import {
  cost,
  duration,
  effortLabel,
  effortsOf,
  modelRows,
  type ModelRow,
  money,
  percent,
  rate,
  requestPeriod,
  share,
  speed,
  successTone,
  tiles,
  tokens,
  units,
  unitsOf,
  workUsage,
} from "./usage-state"

describe("tokens", () => {
  it("says a count short without losing its zeros", () => {
    expect(tokens(950)).toBe("950")
    expect(tokens(750_000)).toBe("750k")
    expect(tokens(310_000)).toBe("310k")
    expect(tokens(12_300)).toBe("12.3k")
    expect(tokens(1_500_000)).toBe("1.5M")
    expect(tokens(18_400_000)).toBe("18.4M")
    expect(tokens(1_000_000)).toBe("1M")
  })
})

describe("money", () => {
  it("says micro-dollars as dollars, and a set partly unpriced", () => {
    expect(money(0)).toBe("$0")
    expect(money(94)).toBe("<$0.0001")
    expect(money(120)).toBe("$0.0001")
    expect(money(12_300)).toBe("$0.0123")
    expect(money(12_340_000)).toBe("$12.34")
    expect(money(1_234_000_000)).toBe("$1,234")
    const counts = {
      requests: 2,
      failed: 0,
      prompt_tokens: 1,
      measured_prompt_tokens: 1,
      estimated_requests: 0,
      estimated_prompt_tokens: 0,
      cached_tokens: 0,
      completion_tokens: 1,
      reasoning_tokens: 0,
      web_searches: 0,
      audio_seconds: 0,
      characters: 0,
      images: 0,
    }
    expect(cost({ ...counts, cost_micros: 12_340_000, unpriced: 1 })).toBe("$12.34+")
    expect(cost({ ...counts, cost_micros: 0, unpriced: 2 })).toBe("No price")
  })
})

describe("share and duration", () => {
  it("say a part and a time", () => {
    expect(share(1, 4)).toBe("25%")
    expect(share(1, 0)).toBe("")
    expect(duration(640)).toBe("640 ms")
    expect(duration(2400)).toBe("2.4 s")
    expect(duration(65_000)).toBe("1 min 5 s")
  })
})

// Issue #723, decision 3.2: each kind in its own unit.
describe("units", () => {
  const row = {
    model: "web/search",
    outcome: "ok" as const,
  }

  it("says what a request used that is not tokens", () => {
    expect(units({ ...row, web_searches: 1 })).toBe("1 search")
    expect(units({ ...row, model: "web/fetch" })).toBe("1 page")
    expect(units({ ...row, model: "web/fetch", outcome: "upstream_error" })).toBe("")
    expect(units({ ...row, model: "audio/stt-async-v5", audio_seconds: 90 })).toBe(
      "1 min 30 s heard",
    )
    expect(units({ ...row, model: "audio/eleven_multilingual_v2", characters: 1200 })).toBe(
      "1,200 characters spoken",
    )
    expect(units({ ...row, model: "image/gpt-image-2", images: 2 })).toBe("2 images")
    expect(units({ ...row, model: "sol", web_searches: 3 })).toBe("+3 searches")
    expect(units({ ...row, model: "sol" })).toBe("")
    // A search that failed searched nothing.
    expect(units({ ...row, outcome: "upstream_error" })).toBe("")
  })

  it("adds a set's units up, and gives each a tile when the period used any", () => {
    const counts = {
      requests: 6,
      failed: 0,
      prompt_tokens: 10,
      measured_prompt_tokens: 10,
      estimated_requests: 0,
      estimated_prompt_tokens: 0,
      cached_tokens: 0,
      completion_tokens: 5,
      reasoning_tokens: 0,
      cost_micros: 106_500,
      unpriced: 0,
      web_searches: 4,
      audio_seconds: 45.5,
      characters: 1200,
      images: 1,
    }

    expect(unitsOf(counts)).toBe("4 searches, 45.5 s heard, 1,200 characters spoken, 1 image")
    expect(tiles(counts).map((t) => `${t.label}: ${t.value}`)).toEqual([
      "Requests: 6",
      "Failed: 0",
      "Tokens in: 10",
      "From cache: 0",
      "Tokens out: 5",
      "Reasoning: 0",
      "Web searches: 4",
      "Audio heard: 45.5 s",
      "Characters spoken: 1.2k",
      "Images: 1",
      "API cost: $0.1065",
    ])

    const quiet = { ...counts, web_searches: 0, audio_seconds: 0, characters: 0, images: 0 }
    expect(unitsOf(quiet)).toBe("")
    expect(tiles(quiet)).toHaveLength(7)

    const mixed = {
      ...quiet,
      prompt_tokens: 40,
      estimated_requests: 1,
      estimated_prompt_tokens: 30,
      cached_tokens: 8,
    }
    expect(tiles(mixed).find((tile) => tile.label === "From cache")?.detail).toBe(
      "80% of measured input",
    )
    expect(tiles(quiet).find((tile) => tile.label === "From cache")?.detail).toBe(
      "0% of measured input",
    )
    const unknown = { ...mixed, measured_prompt_tokens: 0, cached_tokens: 0 }
    expect(tiles(unknown).find((tile) => tile.label === "From cache")?.detail).toBeUndefined()
  })
})

describe("performance", () => {
  const row: GatewayPerformance = {
    provider: "claude-subscription",
    model: "claude-opus-5-5",
    requests: 12,
    ok: 10,
    failed: 1,
    client_gone: 1,
    no_account: 0,
    cost_micros: 120,
    exact: true,
    success_rate: 10 / 11,
    ttft_p50_ms: 640,
    ttft_p95_ms: 1900,
    latency_p50_ms: 12_400,
    latency_p95_ms: 30_000,
    ttft_avg_ms: 700,
    latency_avg_ms: 13_000,
    tokens_per_second: 84.25,
  }

  it("says the medians from the requests and the averages from the ledger", () => {
    expect(speed(row)).toEqual({ ttft: "640 ms", latency: "12.4 s", rate: "84.3 tok/s" })
    expect(speed({ ...row, exact: false })).toEqual({
      ttft: "700 ms",
      latency: "13 s",
      rate: "84.3 tok/s",
    })
    expect(speed({ ...row, ttft_p50_ms: undefined, tokens_per_second: undefined })).toEqual({
      ttft: "—",
      latency: "12.4 s",
      rate: "—",
    })
  })

  it("says a success rate and its tone", () => {
    expect(percent(10 / 11)).toBe("90.9%")
    expect(percent(1)).toBe("100%")
    expect(percent(undefined)).toBe("—")
    expect(successTone(0.995)).toBe("success")
    expect(successTone(0.96)).toBe("warning")
    expect(successTone(0.5)).toBe("destructive")
    expect(rate(312.4)).toBe("312 tok/s")
  })

  it("lists the requests only of the periods they are kept for", () => {
    expect(requestPeriod("30d")).toBe("30d")
    expect(requestPeriod("90d")).toBeUndefined()
    expect(requestPeriod("12m")).toBeUndefined()
  })
})

describe("workUsage", () => {
  const none = {
    dispatches: 1,
    gateway_dispatches: 0,
    requests: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    cached_tokens: 0,
    reasoning_tokens: 0,
    cache_write_tokens: 0,
    cost_micros: 0,
    unpriced: 0,
    reported: { input: 0, output: 0, cache_read: 0, cache_write: 0 },
  }

  it("says the gateway's cost and the tokens a runtime reported", () => {
    expect(workUsage(undefined)).toBeUndefined()
    expect(workUsage(none)).toBeUndefined()
    expect(
      workUsage({
        ...none,
        requests: 3,
        prompt_tokens: 1_200_000,
        completion_tokens: 30_000,
        cost_micros: 4_210_000,
        unpriced: 1,
        reported: { input: 1200, output: 300, cache_read: 9000, cache_write: 0 },
      }),
    ).toBe(
      "$4.21+ at API prices · 1.2M in, 30k out · 3 requests · 10.2k in, 300 out as its runtime reported",
    )
  })
})

const counts = (requests: number, prompt = 0): GatewayUsageCounts => ({
  requests,
  failed: 0,
  prompt_tokens: prompt,
  cached_tokens: 0,
  measured_prompt_tokens: prompt,
  estimated_requests: 0,
  estimated_prompt_tokens: 0,
  completion_tokens: 0,
  reasoning_tokens: 0,
  web_searches: 0,
  audio_seconds: 0,
  characters: 0,
  images: 0,
  cost_micros: 0,
  unpriced: 0,
})

const group = (id: string, effort: string | undefined, c: GatewayUsageCounts, base?: string) => ({
  id,
  name: id,
  base,
  effort,
  counts: c,
})

const firstRow = (rows: ModelRow[]): ModelRow => {
  const [row] = rows
  if (!row) throw new Error("no row")
  return row
}

describe("modelRows", () => {
  it("groups the variants of one model under its base, with their efforts", () => {
    const rows = modelRows([
      group("gemini-4-neon-low", "low", counts(2, 10), "gemini-4-neon"),
      group("gemini-4-neon-medium", "medium", counts(3, 20), "gemini-4-neon"),
      group("gemini-4-neon-high", "high", counts(1, 5), "gemini-4-neon"),
    ])

    expect(rows).toHaveLength(1)
    expect(firstRow(rows).base).toBe("gemini-4-neon")
    expect(firstRow(rows).counts.requests).toBe(6)
    expect(firstRow(rows).counts.prompt_tokens).toBe(35)
    expect(effortsOf(firstRow(rows))).toBe("Low, Medium, High")
    expect(firstRow(rows).parts.map((p) => p.id)).toEqual([
      "gemini-4-neon-low",
      "gemini-4-neon-medium",
      "gemini-4-neon-high",
    ])
  })

  it("shows a Claude row with the effort its requests asked for", () => {
    const rows = modelRows([group("claude-opus-5-5", "high", counts(4))])

    expect(rows).toHaveLength(1)
    expect(effortsOf(firstRow(rows))).toBe("High")
  })

  it("shows a dash for a row with no effort", () => {
    const rows = modelRows([group("small", undefined, counts(1))])

    expect(effortsOf(firstRow(rows))).toBe("—")
    expect(effortLabel(undefined)).toBe("—")
    expect(effortLabel("xhigh")).toBe("Xhigh")
  })

  it("does not group a model whose name merely holds -high elsewhere", () => {
    // The server names no base for it: only a variant of an Antigravity model has one.
    const rows = modelRows([
      group("my-high-model", undefined, counts(1)),
      group("gemini-4-neon-high", "high", counts(1), "gemini-4-neon"),
      group("other-high-speed", undefined, counts(1)),
    ])

    expect(rows.map((r) => r.base)).toEqual(["my-high-model", "gemini-4-neon", "other-high-speed"])
  })

  it("keeps the efforts of one model apart in its parts", () => {
    const rows = modelRows([
      group("claude-opus-5-5", "low", counts(1)),
      group("claude-opus-5-5", "", counts(2)),
    ])

    expect(rows).toHaveLength(1)
    expect(firstRow(rows).parts).toHaveLength(2)
    expect(effortsOf(firstRow(rows))).toBe("Low, —")
  })
})
