import type { DecisionAnswer, DecisionModelLink } from "@/api/generated/types.gen"

import { restLabel, restTone, type Tone } from "./models-state"

// What the Decisions page shows of each decision model (issue #1751), worked out from the list the server gives in
// order, in the Images page's words (images-state.ts): a model that can be asked is "Ready", one of OpenRouter with no
// key in use has "No account", one that rests says until when; and the page's example, the request 9Router's example
// card shows for System One (GenericExampleCard.js: the state, a question, and the curl with the key's place).

export type DecisionState = { label: string; tone: Tone; why: string }

// decisionState is a model's badge: what it is now, and why when pointed at.
export function decisionState(link: DecisionModelLink, now = Date.now()): DecisionState {
  const provider = link.provider_name ?? link.provider

  switch (link.state) {
    case "resting":
      return {
        label: link.resting_until
          ? restLabel(link.cooling_code ?? "rate_limit", link.resting_until, now)
          : "Rate limited",
        tone: restTone(link.cooling_code),
        why:
          link.cooling_reason ??
          (link.accounts === undefined
            ? `${provider} refused it for a limit; it is not asked until the time it named.`
            : `Each ${provider} key that may ask it reached its limit and rests until the time ${provider} named.`),
      }
    case "not_set_up":
      return {
        label: "No account",
        tone: "outline",
        why: `No ${provider} key is added here and in use. Add one on the Models page.`,
      }
    case "unavailable":
      return {
        label: "Not available",
        tone: "outline",
        why: link.unavailable_reason ?? "It cannot be asked on this control plane.",
      }
    case "ready":
      return {
        label: "Ready",
        tone: "success",
        why: "A request that names no model asks it in its turn.",
      }
  }
}

const count = new Intl.NumberFormat()
const dollars = new Intl.NumberFormat(undefined, {
  style: "currency",
  currency: "USD",
  maximumFractionDigits: 4,
})

// accountsText says what the model is asked with: its provider's keys, or none.
export function accountsText(link: DecisionModelLink) {
  if (link.accounts === undefined) return "No key needed"

  return link.accounts === 1 ? "1 account" : `${count.format(link.accounts)} accounts`
}

// usageText is this control plane's decisions today and this month (UTC), failures said only when there are some,
// and what the month's cost when it cost something.
export function usageText(usage: DecisionModelLink["usage"]) {
  const part = (label: string, t: DecisionModelLink["usage"]["today"]) =>
    `${label} ${count.format(t.answered)}${t.failed > 0 ? ` (+${count.format(t.failed)} failed)` : ""}`
  const spent = usage.month_dollars ? ` · ${dollars.format(usage.month_dollars)}` : ""

  return `${part("Today", usage.today)} · ${part("this month", usage.month)}${spent}`
}

// exampleState is the example's conversation, made up: the live check's triage (issue #1216).
export const exampleState = "Customer: are you coming on Friday? Owner: (no answer yet)"

// exampleAsk is a System One request with one choice question about state, with no model: it is asked of the order.
export function exampleAsk(state: string) {
  return {
    state,
    questions: {
      status: {
        type: "choice",
        instructions: "Does this conversation wait on a reply from the owner?",
        criteria: {
          needs_reply: "The other side asked something the owner has not answered.",
          done: "Nothing is left to answer.",
        },
      },
    },
  }
}

// curlOf is the request as a tool sends it to the gateway, with a gateway key's place, as 9Router's card shows it
// ("Bearer YOUR_KEY"). The body is quoted for a POSIX shell.
export function curlOf(origin: string, ask: object) {
  const body = JSON.stringify(ask, null, 2).replaceAll("'", `'\\''`)

  return [
    `curl -X POST ${origin}/v1/systemone \\`,
    `  -H "Authorization: Bearer YOUR_GATEWAY_KEY" \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -d '${body}'`,
  ].join("\n")
}

export type AnswerRow = {
  question: string
  choice?: string
  // options are the probabilities by option, the likeliest first.
  options: { option: string; probability: number }[]
  confidence?: number
}

// answerRows are each question's answer: its choice, its options' probabilities and its confidence, as far as the
// model gave them.
export function answerRows(answer: DecisionAnswer): AnswerRow[] {
  return Object.entries(answer.answers).map(([question, a]) => {
    const probabilities =
      a.probabilities && typeof a.probabilities === "object"
        ? (a.probabilities as Record<string, unknown>)
        : {}

    return {
      question,
      choice: typeof a.choice === "string" ? a.choice : undefined,
      options: Object.entries(probabilities)
        .filter((entry): entry is [string, number] => typeof entry[1] === "number")
        .map(([option, probability]) => ({ option, probability }))
        .sort((x, y) => y.probability - x.probability),
      confidence: typeof a.confidence === "number" ? a.confidence : undefined,
    }
  })
}

const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 0 })

export function percentText(p: number) {
  return percent.format(p)
}

// costText is what the answer cost, as its provider said: "Free" for nothing, small sums to the millionth.
export function costText(cost: number | undefined) {
  if (cost === undefined) return "Not said"
  if (cost === 0) return "Free"

  return new Intl.NumberFormat(undefined, {
    style: "currency",
    currency: "USD",
    maximumSignificantDigits: 3,
  }).format(cost)
}

// paidTryNote warns before Try can reach a paid model in the order (issue #1762): "will" when no free model is
// ready ahead of a ready paid model, "may" when a reachable paid model sits later in the fallback chain.
export function paidTryNote(
  links: DecisionModelLink[] | undefined,
): { kind: "will" | "may"; text: string } | undefined {
  if (!links || links.length === 0) return undefined

  const firstReady = links.find((l) => l.state === "ready")
  if (firstReady && !firstReady.free) {
    return {
      kind: "will",
      text: `Will ask paid ${firstReady.model_name ?? firstReady.model} (no free model is ready).`,
    }
  }

  const paid = links.find((l) => !l.free && (l.state === "ready" || l.state === "resting"))
  if (paid) {
    return {
      kind: "may",
      text: `May fall back to paid ${paid.model_name ?? paid.model} if earlier free models cannot answer.`,
    }
  }

  return undefined
}
