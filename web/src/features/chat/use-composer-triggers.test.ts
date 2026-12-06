import { describe, expect, test } from "vitest"

import {
  completeMention,
  composerMentionQuery,
  composerSlashQuery,
  filterMentionOptions,
  filterSlashSkills,
  formatQuotedSelection,
  isBuiltinSlashCommand,
  removeSlashQuery,
  serializeComposerMessage,
  type ComposerMentionOption,
  type ComposerSkillOption,
} from "./use-composer-triggers"

describe("composerSlashQuery", () => {
  test("triggers on `/` at start of line or after leading whitespace", () => {
    expect(composerSlashQuery("/")).toEqual({ start: 0, end: 1, query: "" })
    expect(composerSlashQuery("/rev")).toEqual({ start: 0, end: 4, query: "rev" })
    expect(composerSlashQuery("  /rev")).toEqual({ start: 0, end: 6, query: "rev" })
    expect(composerSlashQuery("hello\n/rev")).toEqual({ start: 6, end: 10, query: "rev" })
  })

  test("never false-triggers on mid-path `/foo/bar`, URLs, or mid-sentence slashes", () => {
    expect(composerSlashQuery("/foo/bar")).toBeNull()
    expect(composerSlashQuery("check /foo/bar")).toBeNull()
    expect(composerSlashQuery("check /rev")).toBeNull()
    expect(composerSlashQuery("yes / no")).toBeNull()
    expect(composerSlashQuery("https://example.com")).toBeNull()
    expect(composerSlashQuery("/ ")).toBeNull()
  })

  test("returns null for non-collapsed selection or caret mid-word", () => {
    expect(composerSlashQuery("/rev", 1, 4)).toBeNull()
    expect(composerSlashQuery("/review", 4, 4)).toBeNull()
  })
})

describe("isBuiltinSlashCommand", () => {
  test("matches exact built-in commands case-insensitively with optional whitespace", () => {
    expect(isBuiltinSlashCommand("/new")).toBe(true)
    expect(isBuiltinSlashCommand("/NEW")).toBe(true)
    expect(isBuiltinSlashCommand("  /new  ")).toBe(true)
    expect(isBuiltinSlashCommand("/stop")).toBe(true)
    expect(isBuiltinSlashCommand("/STOP")).toBe(true)
  })

  test("does not match partial prefixes, longer commands, or multi-line drafts", () => {
    expect(isBuiltinSlashCommand("/ne")).toBe(false)
    expect(isBuiltinSlashCommand("/news")).toBe(false)
    expect(isBuiltinSlashCommand("/new-chat")).toBe(false)
    expect(isBuiltinSlashCommand("/sto")).toBe(false)
    expect(isBuiltinSlashCommand("hello\n/new")).toBe(false)
    expect(isBuiltinSlashCommand("")).toBe(false)
  })
})

describe("composerMentionQuery", () => {
  test("triggers at start of text, after whitespace, or after CJK text", () => {
    expect(composerMentionQuery("@")).toEqual({ start: 0, end: 1, query: "" })
    expect(composerMentionQuery("@bui")).toEqual({ start: 0, end: 4, query: "bui" })
    expect(composerMentionQuery("ask @bui")).toEqual({ start: 4, end: 8, query: "bui" })
    expect(composerMentionQuery("请@bui")).toEqual({ start: 1, end: 5, query: "bui" })
  })

  test("never triggers inside email addresses", () => {
    expect(composerMentionQuery("user@example.com")).toBeNull()
    expect(composerMentionQuery("foo@bar")).toBeNull()
  })
})

describe("filtering and formatting helpers", () => {
  const skills: ComposerSkillOption[] = [
    { name: "deploy", description: "Ship release artifacts" },
    { name: "code-review", description: "Review pull requests" },
    { name: "review-docs", description: "Audit repository docs" },
  ]

  const mentions: ComposerMentionOption[] = [
    { kind: "bot", id: "bot_1", name: "Builder", subtitle: "Bot" },
    { kind: "bot", id: "bot_2", name: "QA Reviewer", subtitle: "Bot" },
    { kind: "routine", id: "rtn_1", name: "Daily Review", subtitle: "Routine" },
  ]

  test("ranks skill name prefix above substring and description matches", () => {
    expect(filterSlashSkills(skills, "rev").map((s) => s.name)).toEqual([
      "review-docs",
      "code-review",
    ])
    expect(filterSlashSkills(skills, "release").map((s) => s.name)).toEqual(["deploy"])
  })

  test("filters mentions across bots and routines with word-prefix ranking", () => {
    expect(filterMentionOptions(mentions, "rev").map((m) => m.name)).toEqual([
      "QA Reviewer",
      "Daily Review",
    ])
    expect(filterMentionOptions(mentions, "bui").map((m) => m.name)).toEqual(["Builder"])
  })

  test("removes slash query and completes mentions cleanly", () => {
    expect(removeSlashQuery("/rev check this", { start: 0, end: 4, query: "rev" })).toEqual({
      text: "check this",
      caret: 0,
    })
    expect(
      completeMention("ask @bui", { start: 4, end: 8, query: "bui" }, { name: "Builder" }),
    ).toEqual({
      text: "ask @Builder ",
      caret: 13,
    })
  })

  test("serializes selected skill prefix and formats markdown blockquotes", () => {
    expect(serializeComposerMessage("check PR #1", { name: "code-review" })).toBe(
      "/code-review\ncheck PR #1",
    )
    expect(serializeComposerMessage("", { name: "code-review" })).toBe("/code-review")
    expect(serializeComposerMessage("hello", null)).toBe("hello")
    expect(formatQuotedSelection("line one\n\nline two")).toBe("> line one\n>\n> line two")
  })
})
