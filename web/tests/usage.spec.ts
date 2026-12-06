import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// The Usage page of Settings (issue #199, step 4), built, against a fake client API, on a phone and a desktop.

const now = Date.now()
const iso = (ms: number) => new Date(ms).toISOString()
const hour = 3_600_000

const counts = (
  requests: number,
  failed: number,
  prompt: number,
  cached: number,
  out: number,
  more: Partial<
    Record<
      | "web_searches"
      | "audio_seconds"
      | "characters"
      | "images"
      | "cost_micros"
      | "estimated_requests"
      | "estimated_prompt_tokens",
      number
    >
  > = {},
) => ({
  requests,
  failed,
  prompt_tokens: prompt,
  measured_prompt_tokens: prompt - (more.estimated_prompt_tokens ?? 0),
  estimated_requests: 0,
  estimated_prompt_tokens: 0,
  cached_tokens: cached,
  completion_tokens: out,
  reasoning_tokens: Math.round(out / 5),
  cost_micros: Math.round(prompt * 0.6 + out * 12),
  unpriced: failed > 5 ? 1 : 0,
  web_searches: 0,
  audio_seconds: 0,
  characters: 0,
  images: 0,
  ...more,
})

// The speed of the text models by provider and model, and by account (issue #856): from the requests, with p50 and
// p95; from the ledger, averages.
const speed = (
  provider: string,
  model: string,
  requests: number,
  ok: number,
  failed: number,
  ttft: number,
  latency: number,
  tps: number,
  exact: boolean,
  account?: { id: string; label: string; runtime: string },
  noAccount = 0,
) => ({
  provider,
  model,
  requests,
  ok,
  failed,
  client_gone: requests - ok - failed - noAccount,
  no_account: noAccount,
  success_rate: ok / (ok + failed),
  cost_micros: (requests - noAccount) * 4200,
  exact,
  ...(exact
    ? {
        ttft_p50_ms: ttft,
        ttft_p95_ms: Math.round(ttft * 3.1),
        latency_p50_ms: latency,
        latency_p95_ms: Math.round(latency * 2.6),
      }
    : {}),
  ttft_avg_ms: Math.round(ttft * 1.2),
  latency_avg_ms: Math.round(latency * 1.3),
  tokens_per_second: tps,
  ...(account
    ? { account_id: account.id, account_label: account.label, runtime: account.runtime }
    : {}),
})

function usage(period: string) {
  const ledger = period === "90d" || period === "12m"
  const day =
    period === "24h" ? 1 : period === "7d" ? 7 : period === "30d" ? 30 : period === "90d" ? 90 : 365
  const hourly = period === "24h"
  const monthly = period === "12m"
  const n = hourly ? 24 : monthly ? 12 : day
  const size = hourly ? hour : 24 * hour
  const start = Math.floor(now / size) * size - (n - 1) * size
  const month = new Date(now)
  const monthStart = (i: number) =>
    iso(Date.UTC(month.getUTCFullYear(), month.getUTCMonth() - (11 - i), 1))

  return {
    since: monthly ? monthStart(0) : iso(start),
    until: iso(now),
    bucket_seconds: monthly ? 30 * 86400 : size / 1000,
    ledger,
    by_provider: [
      speed(
        "claude-subscription",
        "claude-opus-5-5",
        201 * day,
        196 * day,
        2 * day,
        1840,
        21_400,
        58.4,
        !ledger,
      ),
      speed(
        "codex-subscription",
        "gpt-6.1-sol",
        298 * day,
        142 * day,
        6 * day,
        920,
        14_800,
        96.2,
        !ledger,
        undefined,
        148 * day,
      ),
      speed("openrouter", "deepseek-v4", 48 * day, 41 * day, 7 * day, 3100, 38_000, 31.7, !ledger),
      speed(
        "antigravity-subscription",
        "claude-sonnet-4-6",
        61 * day,
        60 * day,
        1 * day,
        1250,
        11_900,
        74.9,
        !ledger,
      ),
    ],
    speed_by_account: [
      speed("claude-subscription", "", 201 * day, 196 * day, 2 * day, 1840, 21_400, 58.4, !ledger, {
        id: "acc_1",
        label: "kept",
        runtime: "claude",
      }),
      speed("codex-subscription", "", 150 * day, 142 * day, 6 * day, 920, 14_800, 96.2, !ledger, {
        id: "acc_2",
        label: "chatgpt@example.com",
        runtime: "codex",
      }),
    ],
    totals: counts(412 * day, 9 * day, 18_400_000 * day, 15_100_000 * day, 310_000 * day, {
      web_searches: 37 * day,
      audio_seconds: 754 * day,
      characters: 4_120 * day,
      images: 6 * day,
      estimated_requests: 6 * day,
      estimated_prompt_tokens: 900_000 * day,
    }),
    buckets: Array.from({ length: n }, (_, i) => ({
      start: monthly ? monthStart(i) : iso(start + i * size),
      counts: counts(
        10 + (i % 5) * 4,
        i % 7 === 3 ? 2 : 0,
        400_000 + ((i * 97_000) % 600_000),
        300_000 + ((i * 71_000) % 450_000),
        6_000 + ((i * 1300) % 9000),
      ),
    })),
    by_model: [
      {
        id: "claude-opus-5-5",
        name: "claude-opus-5-5",
        effort: "high",
        counts: counts(201, 2, 11_200_000, 9_800_000, 160_000),
      },
      {
        id: "gemini-4-neon-low",
        name: "gemini-4-neon-low",
        base: "gemini-4-neon",
        effort: "low",
        counts: counts(12, 0, 1_100_000, 900_000, 20_000),
      },
      {
        id: "gemini-4-neon-medium",
        name: "gemini-4-neon-medium",
        base: "gemini-4-neon",
        effort: "medium",
        counts: counts(30, 1, 2_400_000, 2_000_000, 50_000),
      },
      {
        id: "gemini-4-neon-high",
        name: "gemini-4-neon-high",
        base: "gemini-4-neon",
        effort: "high",
        counts: counts(9, 0, 800_000, 600_000, 30_000),
      },
      {
        id: "gpt-6.1-sol",
        name: "gpt-6.1-sol",
        counts: counts(298, 6, 5_900_000, 4_700_000, 120_000, {
          estimated_requests: 6,
          estimated_prompt_tokens: 900_000,
        }),
      },
      {
        id: "claude-sonnet",
        name: "claude-sonnet",
        counts: counts(61, 1, 1_300_000, 600_000, 30_000),
      },
      {
        id: "web/search",
        name: "web/search",
        counts: counts(31, 1, 0, 0, 0, { web_searches: 30, cost_micros: 240_000 }),
      },
      { id: "web/fetch", name: "web/fetch", counts: counts(12, 2, 0, 0, 0) },
      {
        id: "audio/stt-async-v5",
        name: "audio/stt-async-v5",
        counts: counts(3, 0, 0, 0, 0, { audio_seconds: 754, cost_micros: 20_945 }),
      },
      {
        id: "image/gpt-image-2",
        name: "image/gpt-image-2",
        counts: counts(4, 0, 0, 0, 0, { images: 6, cost_micros: 498_000 }),
      },
    ],
    by_key: [
      {
        id: "gwk_1",
        name: "claude-code-laptop",
        counts: counts(240, 3, 12_000_000, 10_500_000, 190_000),
      },
      {
        id: "gwk_2",
        name: "chat-pi",
        counts: counts(172, 6, 6_400_000, 4_600_000, 120_000, {
          estimated_requests: 6,
          estimated_prompt_tokens: 900_000,
        }),
      },
    ],
    by_account: [
      {
        id: "acc_1",
        name: "kept",
        runtime: "claude",
        counts: counts(201, 2, 11_200_000, 9_800_000, 160_000),
      },
      {
        id: "acc_2",
        name: "chatgpt@example.com",
        runtime: "codex",
        counts: counts(150, 6, 5_900_000, 4_700_000, 120_000, {
          estimated_requests: 6,
          estimated_prompt_tokens: 900_000,
        }),
      },
    ],
  }
}

const request = (i: number, over: Record<string, unknown> = {}) => ({
  id: `gwu_${i}`,
  created_at: iso(now - i * 4 * 60_000),
  key_id: "gwk_1",
  key_name: "claude-code-laptop",
  model: "claude-opus-5-5",
  provider: "claude-subscription",
  upstream_model: "claude-opus-5-5",
  account_id: "acc_1",
  account_label: "kept",
  stream: true,
  attempts: 1,
  outcome: "ok",
  status: 200,
  prompt_tokens: 19_871,
  cached_tokens: 19_661,
  completion_tokens: 412,
  reasoning_tokens: 40,
  cache_write_tokens: 120,
  cache_write_1h_tokens: 100,
  cost_micros: 9_120,
  priced_model: "claude-opus-5-5",
  estimated: false,
  source: "gateway",
  duration_ms: 2400,
  ttft_ms: 610,
  tokens_per_second: 230.8,
  ...over,
})

// Two turns of a native agy worker (issue #2118): agy called Google from the node, which reported each turn's
// consumption as it ended; the gateway never saw them.
const agyTurn = (i: number, over: Record<string, unknown> = {}) =>
  request(i, {
    key_id: "gwk_9",
    key_name: "dispatch-7f3k2q9x1m4n8p6r5t0v2w4y6z8",
    model: "antigravity-subscription/gemini-4-neon-high",
    model_base: "gemini-4-neon",
    effort: "high",
    provider: "antigravity-subscription",
    upstream_model: "gemini-4-neon-high",
    account_id: "acc_3",
    account_label: "agy-main",
    stream: false,
    source: "worker",
    prompt_tokens: 51_240,
    cached_tokens: 50_000,
    completion_tokens: 300,
    reasoning_tokens: 120,
    cache_write_tokens: 40,
    cache_write_1h_tokens: 0,
    cost_micros: 31_400,
    priced_model: "gemini-4-neon",
    duration_ms: 61_000,
    ttft_ms: undefined,
    tokens_per_second: undefined,
    ...over,
  })

const agyTurns = [
  agyTurn(10),
  agyTurn(11, {
    prompt_tokens: 70_800,
    cached_tokens: 70_000,
    completion_tokens: 90,
    duration_ms: 9_000,
  }),
]

const usageLimitError = "The usage limit has been reached. Try again in 2 hours."

const refused = request(2, {
  model: "gpt-6.1-sol",
  provider: "codex-subscription",
  upstream_model: "gpt-6.1-sol",
  account_id: "acc_2",
  account_label: "chatgpt@example.com",
  outcome: "upstream_error",
  status: 429,
  error: usageLimitError,
  prompt_tokens: 0,
  cached_tokens: 0,
  completion_tokens: 0,
  duration_ms: 640,
  cost_micros: undefined,
  priced_model: undefined,
})

const policyRefusal = {
  ...refused,
  id: "gwu_25",
  created_at: iso(now - 25 * 4 * 60_000),
  status: 400,
  error: "The provider refused this request for its safety policy.",
  refusal: "policy_refusal",
}

const noAccount = request(24, {
  model: "gpt-6.1-sol",
  provider: "codex-subscription",
  upstream_model: "gpt-6.1-sol",
  account_id: undefined,
  account_label: undefined,
  outcome: "no_account",
  status: 429,
  error: "No account was free.",
  prompt_tokens: 0,
  cached_tokens: 0,
  completion_tokens: 0,
  reasoning_tokens: 0,
  cost_micros: undefined,
  priced_model: undefined,
  ttft_ms: undefined,
  tokens_per_second: undefined,
})

// The other kinds a request may be (issue #723): a model that searched the web itself, a search, a page read that
// was refused, a recording heard, speech spoken and images made.
const kinds = [
  request(4, { web_searches: 3, cost_micros: 39_120 }),
  request(5, {
    key_name: "chat-pi",
    model: "web/search",
    provider: "tavily",
    upstream_model: "",
    account_id: undefined,
    account_label: undefined,
    stream: false,
    prompt_tokens: 0,
    cached_tokens: 0,
    completion_tokens: 0,
    reasoning_tokens: 0,
    cache_write_tokens: 0,
    cache_write_1h_tokens: 0,
    web_searches: 1,
    cost_micros: 8000,
    priced_model: "tavily/search",
    duration_ms: 1300,
  }),
  request(6, {
    key_name: "chat-pi",
    model: "web/fetch",
    provider: "",
    upstream_model: "",
    account_id: undefined,
    account_label: undefined,
    stream: false,
    outcome: "upstream_error",
    status: 0,
    error: "the page could not be read: it answered 403 Forbidden",
    prompt_tokens: 0,
    cached_tokens: 0,
    completion_tokens: 0,
    reasoning_tokens: 0,
    cache_write_tokens: 0,
    cache_write_1h_tokens: 0,
    cost_micros: undefined,
    priced_model: undefined,
    duration_ms: 900,
  }),
  request(7, {
    key_name: "chat-pi",
    model: "audio/stt-async-v5",
    provider: "soniox",
    upstream_model: "stt-async-v5",
    account_id: undefined,
    account_label: undefined,
    stream: false,
    prompt_tokens: 0,
    cached_tokens: 0,
    completion_tokens: 0,
    reasoning_tokens: 0,
    cache_write_tokens: 0,
    cache_write_1h_tokens: 0,
    audio_seconds: 90,
    cost_micros: 2500,
    priced_model: "soniox/stt-async-v5",
    duration_ms: 14_000,
  }),
  request(8, {
    key_name: "chat-pi",
    model: "audio/eleven_multilingual_v2",
    provider: "elevenlabs",
    upstream_model: "eleven_multilingual_v2",
    account_id: undefined,
    account_label: undefined,
    stream: false,
    prompt_tokens: 0,
    cached_tokens: 0,
    completion_tokens: 0,
    reasoning_tokens: 0,
    cache_write_tokens: 0,
    cache_write_1h_tokens: 0,
    characters: 1200,
    cost_micros: 96_000,
    priced_model: "elevenlabs/eleven_multilingual_v2",
    duration_ms: 3_100,
  }),
  request(9, {
    model: "image/gpt-image-2",
    provider: "codex",
    upstream_model: "gpt-image-2",
    account_label: "chatgpt@example.com",
    stream: false,
    prompt_tokens: 40,
    cached_tokens: 0,
    completion_tokens: 4160,
    images: 2,
    cost_micros: 166_000,
    priced_model: "gpt-image-2",
    duration_ms: 48_000,
  }),
]

async function fakeServer(
  page: Page,
  empty = false,
  workers = true,
  tasksMode: "default" | "paginated" | "error" = "default",
) {
  const asked: string[] = []

  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

    switch (`${route.request().method()} ${path}`) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /gateway/usage": {
        const period = url.searchParams.get("period") ?? "24h"
        asked.push(`usage ${period}`)
        const body = usage(period)

        return json(
          empty
            ? {
                ...body,
                totals: counts(0, 0, 0, 0, 0),
                by_model: [],
                by_key: [],
                by_account: [],
                by_provider: [],
                speed_by_account: [],
              }
            : body,
        )
      }
      case "GET /gateway/usage/tasks": {
        const model = url.searchParams.get("model") ?? ""
        const accountId = url.searchParams.get("account_id") ?? ""
        const offset = Number(url.searchParams.get("offset") ?? 0)
        asked.push(`tasks ${model || "all"} ${accountId || "all"} ${offset}`)
        if (tasksMode === "error") {
          return route.fulfill({
            status: 503,
            contentType: "application/json",
            body: JSON.stringify({
              code: "unavailable",
              message: "usage store temporarily unavailable",
            }),
          })
        }
        const all = [
          {
            id: "dispatch:dsp_demo_1",
            kind: "dispatch",
            task_id: "tsk_demo_1",
            task_title: "Add exponential backoff to charge retries",
            repository: "acme/payments",
            runtime: "claude",
            model: "claude-opus-5-5",
            model_count: 2,
            provider: "claude-subscription",
            account_id: "acc_demo_1",
            account_label: "work@example.com",
            account_runtime: "claude",
            account_count: 1,
            started_at: iso(now - 38 * 60_000),
            last_active_at: iso(now - 2 * 60_000),
            duration_ms: 36 * 60_000,
            requests: 42,
            gateway_requests: 42,
            worker_turns: 0,
            failed: 1,
            prompt_tokens: 1_240_000,
            cached_tokens: 980_000,
            cache_write_tokens: 84_000,
            completion_tokens: 38_400,
            reasoning_tokens: 12_200,
            cost_micros: 1_840_000,
            unpriced: 0,
            running: true,
          },
          {
            id: "dispatch:dsp_demo_2",
            kind: "dispatch",
            task_id: "tsk_demo_2",
            task_title: "Verify webhook HMAC header before JSON decode",
            repository: "acme/checkout",
            runtime: "agy",
            model: "antigravity/gemini-4-neon",
            model_count: 1,
            provider: "antigravity",
            account_id: "acc_demo_2",
            account_label: "neon@example.com",
            account_runtime: "agy",
            account_count: 1,
            started_at: iso(now - 54 * 60_000),
            last_active_at: iso(now - 14 * 60_000),
            duration_ms: 40 * 60_000,
            requests: 2,
            gateway_requests: 0,
            worker_turns: 2,
            failed: 0,
            prompt_tokens: 680_000,
            cached_tokens: 510_000,
            cache_write_tokens: 42_000,
            completion_tokens: 24_100,
            reasoning_tokens: 9_600,
            cost_micros: 720_000,
            unpriced: 0,
            running: false,
          },
          {
            id: "chat:cht_demo_1",
            kind: "chat",
            chat_id: "cht_demo_1",
            chat_title: "Release readiness checklist",
            bot_name: "Ops Assistant",
            runtime: "pi",
            model: "claude-sonnet-5-5",
            model_count: 1,
            provider: "claude-subscription",
            account_id: "acc_demo_1",
            account_label: "work@example.com",
            account_runtime: "claude",
            account_count: 1,
            started_at: iso(now - 95 * 60_000),
            last_active_at: iso(now - 25 * 60_000),
            duration_ms: 70 * 60_000,
            requests: 9,
            gateway_requests: 9,
            worker_turns: 0,
            failed: 0,
            prompt_tokens: 185_000,
            cached_tokens: 120_000,
            cache_write_tokens: 18_000,
            completion_tokens: 11_200,
            reasoning_tokens: 1_800,
            cost_micros: 310_000,
            unpriced: 0,
            running: false,
          },
        ]
        if (tasksMode === "paginated" && offset > 0) {
          return json({
            data: [
              {
                id: "dispatch:dsp_demo_older",
                kind: "dispatch",
                task_id: "tsk_demo_older",
                task_title: "Backfill invoice tax rounding",
                repository: "acme/billing",
                runtime: "claude",
                model: "claude-opus-5-5",
                model_count: 1,
                provider: "claude-subscription",
                account_id: "acc_demo_1",
                account_label: "work@example.com",
                account_runtime: "claude",
                account_count: 1,
                started_at: iso(now - 5 * hour),
                last_active_at: iso(now - 4 * hour),
                duration_ms: hour,
                requests: 14,
                gateway_requests: 14,
                worker_turns: 0,
                failed: 0,
                prompt_tokens: 410_000,
                cached_tokens: 290_000,
                cache_write_tokens: 21_000,
                completion_tokens: 15_200,
                reasoning_tokens: 4_100,
                cost_micros: 610_000,
                unpriced: 0,
                running: false,
              },
            ],
            has_more: false,
          })
        }
        const data = all.filter(
          (row) => (!model || row.model === model) && (!accountId || row.account_id === accountId),
        )
        return json({ data, has_more: tasksMode === "paginated" && offset === 0 })
      }
      case "GET /gateway/usage/requests": {
        const failed =
          url.searchParams.get("failed") === "true" || url.searchParams.get("status") === "failed"
        const offset = Number(url.searchParams.get("offset") ?? 0)
        const source = url.searchParams.get("source")
        asked.push(`requests ${failed ? "failed" : "all"} ${offset}`)
        if (source) asked.push(`source ${source}`)
        const truncated = request(3, {
          key_name: "chat-pi",
          model: "claude-sonnet",
          provider: "antigravity-subscription",
          upstream_model: "claude-sonnet-4-6",
          account_label: "zeromail",
          duration_ms: 1900,
          outcome: "truncated",
          error: "no event for 5m",
        })
        const all = [
          request(1),
          refused,
          truncated,
          ...kinds,
          ...(workers ? agyTurns : []),
          noAccount,
          policyRefusal,
        ]
        const data = failed
          ? [refused, truncated, kinds[2], policyRefusal]
          : offset === 0
            ? all
            : [request(60)]

        return json({
          data: source ? data.filter((r) => r.source === source) : data,
          has_more: !failed && offset === 0 && !source,
        })
      }
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return asked
}

const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

// Scenario: the owner opens the Usage page. It shows the day's totals, the tokens an hour, the models with their
// marks and names, and the latest requests with where each went and how it ended.
test("the owner sees what the gateway served today", async ({ page, isMobile }) => {
  await fakeServer(page)
  await page.goto("/settings/usage")

  await expect(page.getByRole("heading", { name: "Usage" })).toBeVisible()
  await expect(page.getByText("Requests", { exact: true }).first()).toBeVisible()
  await expect(page.getByLabel("Totals")).toContainText("412")
  await expect(page.getByLabel("Totals")).toContainText("86% of measured input")
  const estimates = page.getByRole("button", { name: "6 requests estimated, 900k input tokens" })
  await expect(estimates).toBeVisible()
  if (isMobile) await estimates.evaluate((element) => element.scrollIntoView({ block: "end" }))
  await shot(page, "usage-estimated-cache")
  const tokens = page.getByRole("heading", { name: "Tokens an hour" })
  await expect(tokens).toBeVisible()
  await tokens.evaluate((element) => element.scrollIntoView({ block: "center" }))
  await shot(page, "usage-tokens")
  const opus = page
    .getByRole("table", { name: "Usage by model" })
    .getByRole("row", { name: "claude-opus-5-5" })
  await expect(opus).toContainText("Claude Opus 5.5")
  await expect(opus).toContainText("11.2M")
  await expect(page.getByRole("table", { name: "Usage by model" })).toContainText(
    "94% of measured input",
  )
  await expect(opus.getByRole("cell").nth(1)).toHaveText("High")

  // Three Neon variants are one row with a level for each, and expand to a row for each level (issue #2174).
  const byModel = page.getByRole("table", { name: "Usage by model" })
  await expect(byModel.getByRole("columnheader", { name: "Effort" })).toBeVisible()
  const neon = byModel.getByRole("row", { name: "gemini-4-neon", exact: true })
  await expect(neon.getByRole("cell").nth(0)).toContainText("Gemini 4 Neon")
  await expect(neon.getByRole("cell").nth(1)).toHaveText("Low, Medium, High")
  await expect(byModel.getByRole("row", { name: "gemini-4-neon Low" })).toHaveCount(0)
  await expect(
    byModel.getByRole("row", { name: "gpt-6.1-sol" }).getByRole("cell").nth(1),
  ).toHaveText("—")
  await byModel.scrollIntoViewIfNeeded()
  await shot(page, "usage-by-model-grouped")

  await neon.getByRole("button", { name: /Show the efforts of gemini-4-neon/ }).click()
  await expect(byModel.getByRole("row", { name: "gemini-4-neon Low" })).toContainText(
    "gemini-4-neon-low",
  )
  await expect(
    byModel.getByRole("row", { name: "gemini-4-neon Low" }).getByRole("cell").nth(1),
  ).toHaveText("Low")
  await expect(
    byModel.getByRole("row", { name: "gemini-4-neon High" }).getByRole("cell").nth(1),
  ).toHaveText("High")
  await shot(page, "usage-by-model-effort")
  await page.getByRole("tab", { name: "By Bot and key" }).click()
  await expect(page.getByRole("table", { name: "Usage by Bot and key" })).toContainText(
    "84% of measured input",
  )
  await page.getByRole("tab", { name: "By account" }).click()
  await expect(page.getByRole("table", { name: "Usage by account" })).toContainText(
    "94% of measured input",
  )
  await page.getByRole("tab", { name: "By model" }).click()
  await expect(page.getByLabel("Totals")).toContainText("API cost")

  const requests = page.getByRole("table", { name: "Requests" })
  await expect(requests.getByRole("row")).toHaveCount(14)
  await expect(requests).toContainText(policyRefusal.error)
  await expect(page.getByRole("heading", { name: "Safety refusals" })).toHaveCount(0)
  await expect(requests).toContainText("Refused")
  await expect(requests).toContainText("chatgpt@example.com")
  expect(await fits(page)).toBe(true)
  if (!isMobile) {
    await estimates.hover()
    await expect(
      page.getByText("Estimates are included in totals, but not in the cache share."),
    ).toBeVisible()
  }
})

// Scenario (issue #723, decisions 3.2 to 3.6): each kind of request is counted in its own unit. The totals add the
// web searches, the audio heard, the characters spoken and the images; a search's row leads with the mark of the
// provider that answered and says "1 search", a page read leads with a globe and its refusal shows in the row, a
// recording says the seconds heard, speech the characters, an image request its images, and a model that searched
// its searches beside its tokens. The page fits a phone, in the light theme and the dark.
test("the owner sees each kind of request in its own unit", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/usage")

  const totals = page.getByLabel("Totals")
  await expect(totals).toContainText("Web searches37")
  await expect(totals).toContainText("Audio heard12 min 34 s")
  await expect(totals).toContainText("Characters spoken4.12k")
  await expect(totals).toContainText("Images6")

  const byModel = page.getByRole("table", { name: "Usage by model" })
  await expect(byModel.getByRole("row", { name: "web/search" })).toContainText("30 searches")
  await expect(byModel.getByRole("row", { name: "audio/stt-async-v5" })).toContainText(
    "12 min 34 s heard",
  )
  await expect(byModel.getByRole("row", { name: "image/gpt-image-2" })).toContainText("6 images")

  const requests = page.getByRole("table", { name: "Requests" })
  const row = (model: RegExp) => requests.getByRole("row", { name: model })
  await expect(row(/^Claude Opus 5\.5 at/).nth(1)).toContainText("+3 searches")
  await expect(row(/^web\/search/)).toContainText("1 search")
  await expect(row(/^web\/search/)).toContainText("$0.008")
  await expect(row(/^web\/fetch/)).toContainText(
    "the page could not be read: it answered 403 Forbidden",
  )
  await expect(row(/^audio\/stt/)).toContainText("1 min 30 s heard")
  await expect(row(/^audio\/eleven/)).toContainText("1,200 characters spoken")
  await expect(row(/^image\//)).toContainText("2 images")

  // Each leads with its provider's mark: Tavily's, a globe for a page, Soniox's microphone, ElevenLabs's.
  await expect(
    row(/^web\/search/)
      .locator("svg")
      .first(),
  ).toBeVisible()
  await expect(row(/^web\/fetch/).locator("svg.lucide-globe")).toBeVisible()
  await expect(row(/^audio\/stt/).locator("svg.lucide-mic")).toBeVisible()
  expect(await fits(page)).toBe(true)

  await page.evaluate(`localStorage.setItem("theme", "light")`)
  await page.reload()
  await expect(page.locator("html")).not.toHaveClass(/dark/)
  await expect(page.getByRole("table", { name: "Requests" })).toContainText("1 search")
  await shot(page, "usage-units-light")
  await requests.scrollIntoViewIfNeeded()
  await shot(page, "usage-units-requests-light")

  await page.evaluate(`localStorage.setItem("theme", "dark")`)
  await page.reload()
  await expect(page.locator("html")).toHaveClass(/dark/)
  await expect(page.getByRole("table", { name: "Requests" })).toContainText("1 search")
  await shot(page, "usage-units-dark")
  await page.getByRole("table", { name: "Requests" }).scrollIntoViewIfNeeded()
  await shot(page, "usage-units-requests-dark")
})

// Scenario: the owner looks at the week by account, then at the failures, and opens the one Codex refused: its
// message is there, with where it went.
test("the owner finds why a request failed", async ({ page }) => {
  const asked = await fakeServer(page)
  await page.goto("/settings/usage")

  await page.getByRole("button", { name: "7 days" }).click()
  await expect(page.getByRole("heading", { name: "Tokens a day" })).toBeVisible()
  await page.getByRole("tab", { name: "By account" }).click()
  await expect(page.getByRole("table", { name: "Usage by account" })).toContainText("kept")

  await page.getByRole("button", { name: "Failed", exact: true }).click()
  const requests = page.getByRole("table", { name: "Requests" })
  await expect(requests.getByRole("row")).toHaveCount(5)
  const reason = requests.getByText("no event for 5m", { exact: true })
  await expect(reason).toBeVisible()
  await reason.scrollIntoViewIfNeeded()
  await shot(page, "usage-stream-reason")
  await requests.getByRole("row").filter({ hasText: usageLimitError }).click()

  const sheet = page.getByRole("dialog")
  await expect(sheet).toContainText("The provider answered 429")
  await expect(sheet).toContainText("The usage limit has been reached")
  await expect(sheet).toContainText("chatgpt@example.com")
  await expect(sheet).toContainText("API cost")
  await page.waitForTimeout(300)
  await shot(page, "usage-request")

  expect(asked).toContain("usage 7d")
  expect(asked).toContain("requests failed 0")
})

// Scenario (issue #856): the owner compares the providers. The Performance table says, by provider and model,
// how many requests each served, the share answered, the time to the first token and of the whole call with their
// p95, and the tokens a second; by account the same for each subscription account. A streamed request's sheet says
// its time to first token and its speed.
test("the owner compares the providers' speed and reliability", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/usage")

  const table = page.getByRole("table", { name: "Performance by provider and model" })
  await table.scrollIntoViewIfNeeded()
  const opus = table.getByRole("row", { name: "claude-subscription claude-opus-5-5" })
  await expect(opus).toContainText("99.0%")
  await expect(opus).toContainText("1.84 s")
  await expect(opus).toContainText("p95 5.7 s")
  await expect(opus).toContainText("58.4 tok/s")
  await expect(table.getByRole("row", { name: "openrouter deepseek-v4" })).toContainText("7 failed")
  expect(await fits(page)).toBe(true)
  await page.getByRole("heading", { name: "Performance" }).scrollIntoViewIfNeeded()
  await shot(page, "usage-performance")

  await page.getByRole("tab", { name: "By subscription account" }).click()
  await expect(
    page.getByRole("table", { name: "Performance by account" }).getByRole("row", { name: "kept" }),
  ).toContainText("21.4 s")

  await page.getByRole("table", { name: "Requests" }).getByRole("row").nth(1).click()
  const sheet = page.getByRole("dialog")
  await expect(sheet).toContainText("First token610 ms")
  await expect(sheet).toContainText("Speed231 tok/s, after the first token")
  await page.waitForTimeout(300)
  await shot(page, "usage-request-speed")
})

test("the models page shows account refusals apart from provider failures", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/usage")
  const table = page.getByRole("table", { name: "Performance by provider and model" })
  const codex = table.getByRole("row", { name: "codex-subscription gpt-6.1-sol" })
  await expect(codex.getByRole("cell").nth(2)).toHaveText("95.9%6 failed")
  await expect(codex.getByRole("cell").nth(3)).toHaveText("148")
  await page.getByRole("heading", { name: "Performance" }).scrollIntoViewIfNeeded()
  await table.getByRole("columnheader", { name: "No account free" }).scrollIntoViewIfNeeded()
  await shot(page, "models-no-account")

  const requests = page.getByRole("table", { name: "Requests" })
  await requests.getByRole("row", { name: /GPT/ }).filter({ hasText: "No account free" }).click()
  const sheet = page.getByRole("dialog")
  await expect(sheet).toContainText("No account could serve this request")
  await expect(sheet).not.toContainText("The provider answered")
})

// Scenario (issue #856): the owner looks at the last 12 months. They are read from the daily ledger: a bar a
// month, a note that says so, the speed as averages without p95, and no list of requests, kept 31 days.
test("the owner reads a year from the daily ledger", async ({ page }) => {
  const asked = await fakeServer(page)
  await page.goto("/settings/usage")

  await page.getByRole("button", { name: "12 months" }).click()
  await expect(page.getByRole("heading", { name: "Tokens a month" })).toBeVisible()
  await expect(page.getByText("Read from the daily totals")).toBeVisible()
  const opus = page
    .getByRole("table", { name: "Performance by provider and model" })
    .getByRole("row", { name: "claude-subscription claude-opus-5-5" })
  await expect(opus).toContainText("2.21 s")
  await expect(opus).not.toContainText("p95")
  await expect(page.getByText("Each request is kept 31 days.")).toBeVisible()
  await expect(page.getByRole("table", { name: "Requests" })).toHaveCount(0)
  expect(asked).toContain("usage 12m")
  expect(asked.filter((a) => a.startsWith("requests"))).toEqual(["requests all 0"])
  expect(await fits(page)).toBe(true)
  await shot(page, "usage-year")
  await page.getByRole("heading", { name: "Performance" }).scrollIntoViewIfNeeded()
  await shot(page, "usage-year-performance")
})

// Scenario: older requests come a page at a time.
test("the owner pages to older requests", async ({ page }) => {
  const asked = await fakeServer(page)
  await page.goto("/settings/usage")

  await page.getByRole("button", { name: "Older" }).click()
  await expect(page.getByRole("table", { name: "Requests" }).getByRole("row")).toHaveCount(2)
  await expect(page.getByRole("button", { name: "Newer" })).toBeEnabled()
  expect(asked).toContain("requests all 50")
})

// Scenario (issue #2118): a native agy worker's turns are rows beside the gateway's requests, each with the account
// it ran under, its tokens and its cost, and the source says the worker reported it. The source filter narrows the
// list to the worker's turns or to the gateway's requests.
test("the owner tells a native agy worker's turns from the gateway's requests", async ({
  page,
  isMobile,
}) => {
  const asked = await fakeServer(page)
  await page.goto("/settings/usage")

  const requests = page.getByRole("table", { name: "Requests" })
  await expect(requests.getByRole("columnheader", { name: "Effort" })).toBeVisible()
  const turn = requests.getByRole("row", { name: /Gemini 4 Neon/ }).first()
  await expect(turn).toContainText("Worker")
  await expect(turn).toContainText("agy-main")
  // The variant shows as its base model with its level in the Effort column (issue #2174).
  await expect(turn.getByRole("cell").nth(1)).toHaveText("Gemini 4 Neon")
  await expect(turn.getByRole("cell").nth(2)).toHaveText("High")
  await expect(turn).not.toContainText("gemini-4-neon-high")
  await expect(turn).toContainText("dispatch-7f3k2q9x1m4n8p6r5t0v2w4y6z8")
  const opusReq = requests.getByRole("row", { name: /Claude Opus 5.5/ }).first()
  await expect(opusReq).toContainText("Gateway")
  await expect(opusReq.getByRole("cell").nth(2)).toHaveText("—")

  // Show the Effort column on both desktop and phone before scrolling over to Source.
  await turn.getByRole("cell").nth(2).scrollIntoViewIfNeeded()
  await shot(page, "usage-requests-effort")

  // Open the worker turn's sheet to verify its base title, full asked-for id and effort.
  await turn.click()
  const sheet = page.getByRole("dialog")
  await expect(sheet).toContainText("Gemini 4 Neon")
  await expect(sheet).toContainText("EffortHigh")
  await expect(sheet).toContainText("Asked forantigravity-subscription/gemini-4-neon-high")
  await page.waitForTimeout(300)
  await shot(page, "usage-request-effort")
  await page.keyboard.press("Escape")
  await expect(sheet).toHaveCount(0)

  // The Source column, scrolled to where the table overflows a narrow screen.
  await turn.getByText("Worker").scrollIntoViewIfNeeded()
  await shot(page, "usage-worker-rows")

  const source = page.getByRole("combobox", { name: "Filter by source" })
  await source.click()
  await page.getByRole("option", { name: "Worker" }).click()
  await expect(requests.getByRole("row")).toHaveCount(3)
  await expect(requests).not.toContainText("Gateway")
  expect(asked).toContain("source worker")
  await expect(page.getByRole("button", { name: "Clear filters (1)" })).toBeVisible()
  await requests.getByText("Worker").first().scrollIntoViewIfNeeded()
  if (isMobile) await source.scrollIntoViewIfNeeded()
  await shot(page, "usage-source-worker")

  await source.click()
  await page.getByRole("option", { name: "Gateway" }).click()
  await expect(requests).not.toContainText("Worker")
  expect(asked).toContain("source gateway")
  expect(await fits(page)).toBe(true)
})

// Scenario (issue #2118): with no native agy worker in the period, filtering to the workers' turns says none matches.
test("with no worker turn the source filter says none matches", async ({ page }) => {
  await fakeServer(page, false, false)
  await page.goto("/settings/usage")

  await page.getByRole("combobox", { name: "Filter by source" }).click()
  await page.getByRole("option", { name: "Worker" }).click()
  const empty = page.getByText("No request matches the current filters.")
  await expect(empty).toBeVisible()
  await empty.scrollIntoViewIfNeeded()
  await shot(page, "usage-source-empty")
})

// Scenario (issue #2168): the owner switches to the By Task view next to Requests to compare Dispatches (both
// gateway requests and native agy worker turns) and Bot chats side by side, on desktop and phone.
test("the owner compares Tasks and chats in the By Task view", async ({ page, isMobile }) => {
  const asked = await fakeServer(page)
  await page.goto("/settings/usage")

  const tab = page.getByRole("tab", { name: "By Task" })
  await tab.scrollIntoViewIfNeeded()
  await tab.click()

  if (isMobile) {
    const cards = page.getByLabel("Usage by Task cards")
    await expect(cards).toContainText("Add exponential backoff to charge retries")
    await expect(cards).toContainText("Running")
    await expect(cards).toContainText("2 turns")
    await expect(cards).toContainText("Ops Assistant")
    await expect(cards).toContainText("Release readiness checklist")
    await expect(cards.locator("article").first().locator("time")).toHaveCount(2)
    await expect(cards).not.toContainText("dsp_demo_1")
    await expect(cards).not.toContainText("tsk_demo_1")
    await expect(cards).not.toContainText("cht_demo_1")
    await cards.scrollIntoViewIfNeeded()
  } else {
    const table = page.getByRole("table", { name: "Usage by Task" })
    await expect(table).toContainText("Add exponential backoff to charge retries")
    await expect(table).toContainText("Running")
    await expect(table).toContainText("2 turns")
    await expect(table).toContainText("Ops Assistant")
    await expect(table).toContainText("Release readiness checklist")
    await expect(table).not.toContainText("dsp_demo_1")
    await expect(table).not.toContainText("tsk_demo_1")
    await expect(table).not.toContainText("cht_demo_1")
    await table.scrollIntoViewIfNeeded()
  }

  expect(asked).toContain("tasks all all 0")
  expect(await fits(page)).toBe(true)
  await shot(page, "usage-by-task")

  // Filtered state: narrow to claude-opus-5-5.
  const modelFilter = page.getByRole("combobox", { name: "Filter tasks by model" })
  await modelFilter.scrollIntoViewIfNeeded()
  await modelFilter.click()
  await page.getByRole("option", { name: "Claude Opus 5.5" }).click()
  await expect(page.getByRole("button", { name: "Clear filters (1)" })).toBeVisible()
  const region = isMobile
    ? page.getByLabel("Usage by Task cards")
    : page.getByRole("table", { name: "Usage by Task" })
  await expect(region).toContainText("Add exponential backoff to charge retries")
  await expect(region).not.toContainText("Release readiness checklist")
  expect(asked).toContain("tasks claude-opus-5-5 all 0")
  await modelFilter.scrollIntoViewIfNeeded()
  await shot(page, "usage-by-task-filtered")

  // Empty state: narrow to a model with no Task or chat rows.
  await modelFilter.click()
  await page.getByRole("option", { name: /GPT.*6\.1/i }).click()
  await expect(region).toContainText("No Task or chat matches the current filters.")
  await modelFilter.scrollIntoViewIfNeeded()
  await shot(page, "usage-by-task-empty")
})

test("the owner pages through older By Task rows", async ({ page, isMobile }) => {
  const asked = await fakeServer(page, false, true, "paginated")
  await page.goto("/settings/usage")

  const tab = page.getByRole("tab", { name: "By Task" })
  await tab.scrollIntoViewIfNeeded()
  await tab.click()

  const older = page.getByRole("button", { name: "Older" })
  const newer = page.getByRole("button", { name: "Newer" })
  await expect(older).toBeEnabled()
  await expect(newer).toBeDisabled()
  await older.click()

  const region = isMobile
    ? page.getByLabel("Usage by Task cards")
    : page.getByRole("table", { name: "Usage by Task" })
  await expect(region).toContainText("Backfill invoice tax rounding")
  await expect(newer).toBeEnabled()
  await expect(older).toBeDisabled()
  expect(asked).toContain("tasks all all 50")
  expect(await fits(page)).toBe(true)
  await newer.scrollIntoViewIfNeeded()
  await shot(page, "usage-by-task-paginated")
})

test("the owner sees an error when By Task fails to load", async ({ page }) => {
  await fakeServer(page, false, true, "error")
  await page.goto("/settings/usage")

  const tab = page.getByRole("tab", { name: "By Task" })
  await tab.scrollIntoViewIfNeeded()
  await tab.click()

  const alert = page.getByText("usage store temporarily unavailable")
  await expect(alert).toBeVisible({ timeout: 15_000 })
  expect(await fits(page)).toBe(true)
  await tab.scrollIntoViewIfNeeded()
  await shot(page, "usage-by-task-error")
})

// With nothing served, the page says what will show.
test("with nothing served the page says so", async ({ page }) => {
  await fakeServer(page, true)
  await page.goto("/settings/usage")

  await expect(page.getByText("Nothing served in this period")).toBeVisible()
  await shot(page, "usage-empty")
})
