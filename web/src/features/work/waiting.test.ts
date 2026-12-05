import { expect, test } from "vitest"

import { chainWaits, waitingText } from "./waiting"

// Scenario: a queued Task says in one sentence why it waits (issues #660, #731). A full fleet, a request larger than
// every machine and the reasons that need someone are each said in words; a Task with no reason says nothing, and a
// reason this page does not know is still shown.
test("why a queued Task waits is said in one sentence", () => {
  expect(waitingText("nodes_full")).toBe("Waiting: every machine that can run it is busy")
  expect(waitingText("no_node_fits")).toBe(
    "Waiting: it asks for more CPU or memory than any machine that can run it has",
  )
  expect(waitingText("nodes_low_memory")).toBe(
    "Waiting: every machine that can run it is low on memory",
  )
  expect(waitingText("no_node_reaches:git.vmaps.example")).toBe(
    "Waiting: no machine reaches git.vmaps.example",
  )
  expect(waitingText("no_node_has_tool:gws")).toBe("Waiting: no machine has gws installed")
  expect(waitingText("accounts_cooling")).toBe(
    "Waiting: every account of its agent waits for its limit to reset",
  )
  expect(waitingText("usage_limit")).toBe(
    "Waiting: every account of its agent reached its usage limit",
  )
  expect(waitingText(undefined)).toBeUndefined()
  expect(waitingText("something_new")).toBe("Waiting: something_new")
})

// Scenario: a Task waits after its chain of models was tried (issue #1424). Its own entry's reason is said as before,
// and each other entry's comes on a line of its own.
test("a Task waiting on its chain says its own reason first, then each other entry's", () => {
  const reason =
    "no account free for codex-subscription/gpt-6.2-sol until 2026-12-03T15:05:14Z\n" +
    "claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)\n" +
    "opencode-go/deepseek-v4.1-flash: no account free until 2026-12-04T00:00:00Z"
  expect(waitingText(reason)).toBe(
    "Waiting: no account free for codex-subscription/gpt-6.2-sol until 2026-12-03T15:05:14Z",
  )
  expect(chainWaits(reason)).toEqual([
    "claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)",
    "opencode-go/deepseek-v4.1-flash: no account free until 2026-12-04T00:00:00Z",
  ])
  expect(waitingText("no_account\nb/two: no node or account fits")).toBe(
    "Waiting: no account can run its agent",
  )
  expect(chainWaits("nodes_full")).toEqual([])
  expect(chainWaits(undefined)).toEqual([])
})
