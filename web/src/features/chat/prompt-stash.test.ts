import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"

import {
  MAX_STASH_ENTRIES,
  PROMPT_STASH_STORAGE_KEY,
  removeStashedPrompt,
  stashPrompt,
  syncPromptStash,
  takeStashedPrompt,
} from "./prompt-stash"

beforeEach(() => {
  window.localStorage.clear()
  syncPromptStash()
})

afterEach(() => {
  vi.restoreAllMocks()
  window.localStorage.clear()
  syncPromptStash()
})

describe("prompt-stash", () => {
  test("stashes drafts durably in localStorage, newest first, with skill and chat context", () => {
    const first = stashPrompt({
      text: "First long draft",
      chatKey: "chat:cht_1",
      botName: "Hypo",
    })
    expect(first.written).toBe(true)
    expect(first.durable).toBe(true)
    expect(first.full).toBe(false)
    expect(first.entry?.text).toBe("First long draft")
    expect(first.entry?.chatKey).toBe("chat:cht_1")
    expect(first.entry?.botName).toBe("Hypo")

    const second = stashPrompt({
      text: "Second draft with skill",
      skill: { name: "review", description: "Code review" },
      botName: "Hypo",
    })
    expect(second.written).toBe(true)

    const raw = window.localStorage.getItem(PROMPT_STASH_STORAGE_KEY)
    expect(raw).not.toBeNull()
    const parsed = JSON.parse(raw!) as {
      version: number
      entries: Array<{ text: string; skill?: { name: string } }>
    }
    expect(parsed.version).toBe(1)
    expect(parsed.entries.map((e) => e.text)).toEqual([
      "Second draft with skill",
      "First long draft",
    ])
    expect(parsed.entries[0]?.skill?.name).toBe("review")
  })

  test("enforces MAX_STASH_ENTRIES without dropping existing entries", () => {
    for (let i = 0; i < MAX_STASH_ENTRIES; i += 1) {
      const res = stashPrompt({ text: `Draft ${i}` })
      expect(res.written).toBe(true)
    }

    const overflow = stashPrompt({ text: "Overflow draft" })
    expect(overflow).toEqual({ entry: null, full: true, written: false, durable: false })

    const parsed = JSON.parse(window.localStorage.getItem(PROMPT_STASH_STORAGE_KEY)!) as {
      entries: Array<{ text: string }>
    }
    expect(parsed.entries).toHaveLength(MAX_STASH_ENTRIES)
  })

  test("does not mutate storage or report written when localStorage.setItem throws", () => {
    const initial = stashPrompt({ text: "Existing draft" })
    expect(initial.written).toBe(true)

    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Quota exceeded", "QuotaExceededError")
    })

    const failed = stashPrompt({ text: "Too large" })
    expect(failed).toEqual({ entry: null, full: false, written: false, durable: false })
  })

  test("takeStashedPrompt pops an entry and removeStashedPrompt deletes it", () => {
    const a = stashPrompt({ text: "Alpha" }).entry!
    const b = stashPrompt({ text: "Beta" }).entry!

    const taken = takeStashedPrompt(a.id)
    expect(taken.entry?.text).toBe("Alpha")
    expect(taken.durable).toBe(true)
    expect(takeStashedPrompt(a.id).entry).toBeNull()

    expect(removeStashedPrompt(b.id)).toBe(true)
    expect(removeStashedPrompt(b.id)).toBe(false)

    const parsed = JSON.parse(window.localStorage.getItem(PROMPT_STASH_STORAGE_KEY)!) as {
      entries: unknown[]
    }
    expect(parsed.entries).toEqual([])
  })

  test("syncs entries when another tab updates localStorage", () => {
    const externalEntry = {
      id: "ext-1",
      createdAt: new Date().toISOString(),
      text: "From another tab",
    }
    window.localStorage.setItem(
      PROMPT_STASH_STORAGE_KEY,
      JSON.stringify({ version: 1, entries: [externalEntry] }),
    )
    window.dispatchEvent(new StorageEvent("storage", { key: PROMPT_STASH_STORAGE_KEY }))

    const taken = takeStashedPrompt("ext-1")
    expect(taken.entry?.text).toBe("From another tab")
  })
})
