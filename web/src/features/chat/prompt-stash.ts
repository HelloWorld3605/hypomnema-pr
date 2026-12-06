import { useSyncExternalStore } from "react"

import type { ComposerSkillOption } from "./use-composer-triggers"

// Durable prompt stash in localStorage, after t3code's promptStashStore.ts (MIT, Copyright (c) 2026
// T3 Tools Inc., https://github.com/pingdotgg/t3code; apps/web/src/promptStashStore.ts:16-31,90-109):
// - Up to MAX_STASH_ENTRIES (100) stashed drafts stored under one localStorage key.
// - Writes synchronously before clearing the composer so a failed/full write never drops user text.
// - Reads latest storage before every mutation and listens to cross-tab storage events so other
//   tabs' stashes and removals survive.

export const PROMPT_STASH_STORAGE_KEY = "hypomnema:prompt-stash:v1"
export const MAX_STASH_ENTRIES = 100

export type PromptStashEntry = {
  id: string
  createdAt: string
  text: string
  skill?: ComposerSkillOption
  chatKey?: string
  botName?: string
}

export type StashPromptInput = {
  text: string
  skill?: ComposerSkillOption
  chatKey?: string
  botName?: string
}

export type StashPromptResult = {
  entry: PromptStashEntry | null
  full: boolean
  written: boolean
  durable: boolean
}

const listeners = new Set<() => void>()
const emptyEntries: readonly PromptStashEntry[] = []

let initialized = false
let snapshot: readonly PromptStashEntry[] = emptyEntries

function resolveStorage(): { storage: Storage | null; durable: boolean } {
  try {
    if (typeof globalThis.localStorage !== "undefined") {
      return { storage: globalThis.localStorage, durable: true }
    }
  } catch {
    // Accessing localStorage can throw SecurityError in restricted environments.
  }

  return { storage: null, durable: false }
}

function isSkill(value: unknown): value is ComposerSkillOption {
  if (!value || typeof value !== "object") return false
  const { name, description } = value as Record<string, unknown>

  return typeof name === "string" && typeof description === "string"
}

function parseEntry(value: unknown): PromptStashEntry | null {
  if (!value || typeof value !== "object") return null
  const { id, createdAt, text, skill, chatKey, botName } = value as Record<string, unknown>
  if (typeof id !== "string" || typeof createdAt !== "string" || typeof text !== "string") {
    return null
  }

  return {
    id,
    createdAt,
    text,
    ...(isSkill(skill) && { skill }),
    ...(typeof chatKey === "string" && { chatKey }),
    ...(typeof botName === "string" && { botName }),
  }
}

function readStoredEntries(): readonly PromptStashEntry[] | null {
  const { storage } = resolveStorage()
  if (!storage) return null
  try {
    const raw = storage.getItem(PROMPT_STASH_STORAGE_KEY)
    if (typeof raw !== "string" || raw.length === 0) return []
    const parsed: unknown = JSON.parse(raw)
    const entries = Array.isArray(parsed)
      ? parsed
      : parsed && typeof parsed === "object" && "entries" in parsed
        ? (parsed as { entries?: unknown }).entries
        : null
    if (!Array.isArray(entries)) return []

    return entries.map(parseEntry).filter((entry): entry is PromptStashEntry => entry !== null)
  } catch {
    return null
  }
}

// Clear the composer only after a durable write; debounce cannot confirm durability
// (t3code promptStashStore.ts:90-109).
function persistEntries(entries: readonly PromptStashEntry[]): {
  written: boolean
  durable: boolean
} {
  const { storage, durable } = resolveStorage()
  if (!storage) {
    return { written: true, durable: false }
  }
  try {
    storage.setItem(
      PROMPT_STASH_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        entries,
      }),
    )

    return { written: true, durable }
  } catch {
    return { written: false, durable: false }
  }
}

function notify() {
  for (const listener of listeners) {
    listener()
  }
}

function setSnapshot(next: readonly PromptStashEntry[]) {
  snapshot = next.length === 0 ? emptyEntries : next
  initialized = true
  notify()
}

function latestEntries(): readonly PromptStashEntry[] {
  const stored = readStoredEntries()
  if (stored !== null) return stored

  return snapshot
}

function makeId(): string {
  if (
    typeof globalThis.crypto !== "undefined" &&
    typeof globalThis.crypto.randomUUID === "function"
  ) {
    return globalThis.crypto.randomUUID()
  }

  return `stash_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`
}

export function syncPromptStash() {
  const stored = readStoredEntries()
  setSnapshot(stored ?? emptyEntries)
}

export function stashPrompt(input: StashPromptInput): StashPromptResult {
  const current = latestEntries()
  if (current.length >= MAX_STASH_ENTRIES) {
    return { entry: null, full: true, written: false, durable: false }
  }

  const entry: PromptStashEntry = {
    id: makeId(),
    createdAt: new Date().toISOString(),
    text: input.text,
    ...(input.skill && { skill: input.skill }),
    ...(input.chatKey && { chatKey: input.chatKey }),
    ...(input.botName && { botName: input.botName }),
  }

  const next = [entry, ...current]
  const { written, durable } = persistEntries(next)
  if (!written) {
    return { entry: null, full: false, written: false, durable: false }
  }

  setSnapshot(next)

  return { entry, full: false, written: true, durable }
}

export function takeStashedPrompt(id: string): {
  entry: PromptStashEntry | null
  durable: boolean
} {
  const current = latestEntries()
  const entry = current.find((candidate) => candidate.id === id) ?? null
  if (!entry) return { entry: null, durable: true }

  const next = current.filter((candidate) => candidate.id !== id)
  const { durable } = persistEntries(next)
  setSnapshot(next)

  return { entry, durable }
}

export function removeStashedPrompt(id: string): boolean {
  const { entry } = takeStashedPrompt(id)

  return entry !== null
}

function getSnapshot(): readonly PromptStashEntry[] {
  if (!initialized) {
    const stored = readStoredEntries()
    snapshot = stored && stored.length > 0 ? stored : emptyEntries
    initialized = true
  }

  return snapshot
}

function getServerSnapshot(): readonly PromptStashEntry[] {
  return emptyEntries
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener)

  return () => {
    listeners.delete(listener)
  }
}

export function usePromptStash(): readonly PromptStashEntry[] {
  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot)
}

const page = globalThis as { addEventListener?: Window["addEventListener"] }
page.addEventListener?.("storage", (event) => {
  if (event.key !== PROMPT_STASH_STORAGE_KEY && event.key !== null) return
  syncPromptStash()
})
