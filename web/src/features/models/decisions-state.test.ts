import { describe, expect, it } from "vitest"

import type { DecisionModelLink } from "@/api/generated/types.gen"

import {
  accountsText,
  answerRows,
  costText,
  curlOf,
  decisionState,
  exampleAsk,
  paidTryNote,
  usageText,
} from "./decisions-state"
import { until } from "./models-state"

const now = new Date("2026-12-02T09:00:00Z").getTime()
const none = { today: { answered: 0, failed: 0 }, month: { answered: 0, failed: 0 } }

const link = (more: Partial<DecisionModelLink>): DecisionModelLink => ({
  model: "openrouter/typesafe/jev-1.13",
  model_name: "TypeSafe: Jev 1.13",
  provider: "openrouter",
  provider_kind: "openrouter",
  provider_name: "OpenRouter",
  free: false,
  state: "ready",
  accounts: 1,
  usage: none,
  ...more,
})

describe("a decision model", () => {
  it("says its state, and why when pointed at", () => {
    expect(decisionState(link({})).label).toBe("Ready")

    const rest = "2026-12-02T09:20:00Z"
    const keyless = decisionState(
      link({
        state: "resting",
        resting_until: rest,
        accounts: undefined,
        provider_name: "OpenCode Free",
      }),
      now,
    )
    expect(keyless.label).toBe(`Rate limited until ${until(rest, now)}`)
    expect(keyless.why).toBe(
      "OpenCode Free refused it for a limit; it is not asked until the time it named.",
    )

    const spent = decisionState(
      link({
        state: "resting",
        resting_until: rest,
        cooling_code: "usage_limit",
        cooling_reason: "Out of credits",
      }),
      now,
    )
    expect(spent.label).toBe(`Usage limit, resets ${until(rest, now)}`)
    expect(spent.why).toBe("Out of credits")

    const unset = decisionState(link({ state: "not_set_up", accounts: 0 }))
    expect(unset.label).toBe("No account")
    expect(unset.why).toContain("No OpenRouter key")

    const gone = decisionState(
      link({ state: "unavailable", unavailable_reason: `no provider "gone"` }),
    )
    expect(gone.label).toBe("Not available")
    expect(gone.why).toBe(`no provider "gone"`)
  })

  it("says what it is asked with and what it answered", () => {
    expect(accountsText(link({ accounts: undefined }))).toBe("No key needed")
    expect(accountsText(link({ accounts: 1 }))).toBe("1 account")
    expect(accountsText(link({ accounts: 2 }))).toBe("2 accounts")

    expect(usageText(none)).toBe("Today 0 · this month 0")
    expect(
      usageText({
        today: { answered: 2, failed: 1 },
        month: { answered: 9, failed: 1 },
        month_dollars: 0.0032,
      }),
    ).toBe("Today 2 (+1 failed) · this month 9 (+1 failed) · $0.0032")
  })
})

describe("the example", () => {
  it("is a choice question with no model, as a tool sends it with a key", () => {
    const ask = exampleAsk("It's Friday")
    expect(ask).not.toHaveProperty("model")
    expect(ask.questions.status.type).toBe("choice")

    const curl = curlOf("https://hypo.example", ask)
    expect(curl).toContain("curl -X POST https://hypo.example/v1/systemone")
    expect(curl).toContain(`-H "Authorization: Bearer YOUR_GATEWAY_KEY"`)
    // A quote in the state is quoted for the shell.
    expect(curl).toContain(`"state": "It'\\''s Friday"`)
  })

  it("reads an answer: the choice, the options the likeliest first, the model and the cost", () => {
    const rows = answerRows({
      model: "jev-1.13-free",
      answers: {
        status: {
          choice: "needs_reply",
          probabilities: { done: 0.09, needs_reply: 0.91 },
          confidence: 0.91,
        },
      },
      usage: { input_tokens: 374, output_tokens: 48, cost: 0 },
    })
    expect(rows).toEqual([
      {
        question: "status",
        choice: "needs_reply",
        options: [
          { option: "needs_reply", probability: 0.91 },
          { option: "done", probability: 0.09 },
        ],
        confidence: 0.91,
      },
    ])

    expect(costText(0)).toBe("Free")
    expect(costText(0.0000157)).toBe("$0.0000157")
    expect(costText(undefined)).toBe("Not said")
  })

  it("warns when Try can reach a paid model in the order", () => {
    const freeReady = link({
      model: "opencode-free/jev-1.13-free",
      model_name: "Jev 1.13 Free",
      free: true,
      state: "ready",
      accounts: undefined,
    })
    const freeResting = link({
      model: "openrouter/perplexity/pplx-decider-v1.3:free",
      model_name: "Perplexity: Decider V1.3 (free)",
      free: true,
      state: "resting",
    })
    const paidReady = link({ free: false, state: "ready" })
    const paidUnset = link({ free: false, state: "not_set_up", accounts: 0 })

    expect(paidTryNote(undefined)).toBeUndefined()
    expect(paidTryNote([freeReady, paidUnset])).toBeUndefined()
    expect(paidTryNote([freeReady, paidReady])).toEqual({
      kind: "may",
      text: "May fall back to paid TypeSafe: Jev 1.13 if earlier free models cannot answer.",
    })
    expect(paidTryNote([freeResting, paidReady])).toEqual({
      kind: "will",
      text: "Will ask paid TypeSafe: Jev 1.13 (no free model is ready).",
    })
  })
})
