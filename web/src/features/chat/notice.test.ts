import { describe, expect, test } from "vitest"

import type { ChatMessage } from "@/api/generated/types.gen"

import { humanizeSystemNotice, isHiddenSystemNotice } from "./notice"

describe("humanizeSystemNotice", () => {
  test("rewrites run-custody, routing, adoption, connection, and legacy failure notices without raw IDs or pi", () => {
    const cases: Array<[string, string]> = [
      [
        "Runs run_a, run_b moved to chat cht_main, the Bot's main chat now; their events wake that chat.",
        "2 runs moved to this bot's main chat",
      ],
      [
        "Run run_a moved to chat cht_main, the Bot's main chat now; their events wake that chat.",
        "1 run moved to this bot's main chat",
      ],
      [
        "Runs run_a, run_b, run_c moved here from chat cht_old when this chat became the Bot's main chat; this chat coordinates them now and their events wake it. Read each one's current Tasks, unanswered questions and review evidence before acting: hypomnema runs show <run> --json",
        "3 runs moved here from the previous main chat",
      ],
      [
        "Run run_a went to chat cht_atlas of Atlas, which owns org/repo; that chat plans and coordinates it, and its events wake it.",
        "Run routed to Atlas's chat",
      ],
      [
        "Scout created run run_a on org/repo from its chat cht_scout; it is yours, since this Bot owns org/repo. Read its objective, plan its Tasks and coordinate it to its end: hypomnema runs show run_a --json",
        "Scout routed a run on org/repo to this chat",
      ],
      [
        "The owner assigned run run_a to this chat. Read its current Tasks, unanswered questions and review evidence before acting: hypomnema runs show run_a --json",
        "Run assigned to this chat",
      ],
      [
        "Connection granted: the owner gave you google:work, always for this Bot. Go on with what you asked it for.",
        "Connection granted: google:work",
      ],
      [
        "Connection declined: the owner did not give you github:prod. Do not ask for it again now; go on without it, or tell the owner what it would take.",
        "Connection declined: github:prod",
      ],
      [
        "Connection not granted: slack:ops was not given, since the integration was removed. Do not ask for it again now; go on without it, or tell the owner what it would take.",
        "Connection not granted: slack:ops (the integration was removed)",
      ],
      [
        "Skill granted: the owner enabled skill code-review, always for this Bot. Go on with what you asked it for.",
        "Skill granted: code-review",
      ],
      [
        "Skill declined: the owner did not enable skill code-review. Do not ask for it again now; go on without it, or tell the owner what it would take.",
        "Skill declined: code-review",
      ],
      [
        "Skill not granted: code-review was not enabled, since the skill was removed. Do not ask for it again now; go on without it, or tell the owner what it would take.",
        "Skill not granted: code-review (the skill was removed)",
      ],
      [
        "Repository granted: the owner assigned repository github.com/kl3inIT/hypomnema, always for this Bot. Go on with what you asked it for.",
        "Repository granted: github.com/kl3inIT/hypomnema",
      ],
      [
        "Repository declined: the owner did not assign repository github.com/kl3inIT/hypomnema. Do not ask for it again now; go on without it, or tell the owner what it would take.",
        "Repository declined: github.com/kl3inIT/hypomnema",
      ],
      [
        "Repository not granted: github.com/kl3inIT/hypomnema was not assigned, since the repository is already owned by another bot. Do not ask for it again now; go on without it, or tell the owner what it would take.",
        "Repository not granted: github.com/kl3inIT/hypomnema (the repository is already owned by another bot)",
      ],
      ["pi's model call failed: overloaded", "Model call failed: overloaded"],
      ["pi's compaction failed: session too small", "Context compaction failed: session too small"],
    ]

    for (const [raw, want] of cases) {
      const got = humanizeSystemNotice(raw)
      expect(got).toBe(want)
      expect(got).not.toContain("run_")
      expect(got).not.toContain("cht_")
      expect(got).not.toContain("hypomnema runs show")
      expect(got).not.toContain("pi's")
    }
  })
})

describe("isHiddenSystemNotice", () => {
  test("hides LLM-only background command wakes while keeping normal notices", () => {
    const bg: ChatMessage = {
      seq: 1,
      chat_id: "cht_1",
      role: "system",
      kind: "wake",
      text: "Background command bg_0123456789ab exited with code 0 after 12s:\ndone",
      created_at: "2026-11-09T10:00:00Z",
    }
    const normal: ChatMessage = {
      seq: 2,
      chat_id: "cht_1",
      role: "system",
      kind: "failed",
      text: "Model call failed: overloaded",
      created_at: "2026-11-09T10:01:00Z",
    }

    expect(isHiddenSystemNotice(bg)).toBe(true)
    expect(isHiddenSystemNotice(normal)).toBe(false)
  })
})
