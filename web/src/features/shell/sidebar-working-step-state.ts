import { useEffect, useRef, useState, useSyncExternalStore } from "react"

import type { Chat } from "@/api/generated/types.gen"
import { toolPhrase } from "@/features/chat/tool-row"

// Live step narration helpers for a busy Bot row in the sidebar (issue #2187), after OpenMausBot's
// SidebarWorkingStep (Apache License 2.0, https://github.com/milind-soni/OpenMausBot;
// src/components/SidebarWorkingStep.tsx:7-39) and turn-status store (src/state/turn-status.ts:4-80).

// How long a sidebar line holds one phrase before it may show the next, so a busy Bot's row does not flicker.
export const SIDEBAR_PHRASE_HOLD_MS = 5000

const MAX_LIVE_CHATS = 200
const liveSteps = new Map<string, string>()
const listeners = new Map<string, Set<() => void>>()

function emit(chatId: string) {
  for (const listener of Array.from(listeners.get(chatId) ?? [])) listener()
}

// noteChatLiveStep records the current human-friendly step phrase for a streamed chat; passing undefined clears it.
export function noteChatLiveStep(chatId: string, phrase: string | undefined): void {
  const current = liveSteps.get(chatId)
  if (phrase === undefined) {
    if (current === undefined) return
    liveSteps.delete(chatId)
    emit(chatId)
    return
  }
  const trimmed = phrase.trim()
  if (!trimmed) {
    if (current === undefined) return
    liveSteps.delete(chatId)
    emit(chatId)
    return
  }
  if (current === trimmed) return
  liveSteps.delete(chatId)
  liveSteps.set(chatId, trimmed)
  if (liveSteps.size > MAX_LIVE_CHATS) {
    const oldest = liveSteps.keys().next().value
    if (oldest !== undefined) liveSteps.delete(oldest)
  }
  emit(chatId)
}

// clearChatLiveSteps resets the in-memory live step store (used by unit tests).
export function clearChatLiveSteps(): void {
  const ids = Array.from(liveSteps.keys())
  liveSteps.clear()
  for (const id of ids) emit(id)
}

function subscribeLiveStep(chatId: string | undefined, onStoreChange: () => void): () => void {
  if (!chatId) return () => {}
  let set = listeners.get(chatId)
  if (!set) {
    set = new Set()
    listeners.set(chatId, set)
  }
  set.add(onStoreChange)
  return () => {
    set?.delete(onStoreChange)
    if (set?.size === 0) listeners.delete(chatId)
  }
}

export function useChatLiveStep(chatId: string | undefined): string | undefined {
  return useSyncExternalStore(
    (onStoreChange) => subscribeLiveStep(chatId, onStoreChange),
    () => (chatId ? liveSteps.get(chatId) : undefined),
    () => undefined,
  )
}

// formatLiveToolPhrase turns a running tool call into a compact 1-line sidebar narration phrase.
export function formatLiveToolPhrase(name: string, args?: Record<string, unknown>): string {
  const { verb, target } = toolPhrase(name, args)
  return verb ? `${verb} ${target}` : target
}

// useHeldText returns `text`, changing at most once per `holdMs`: a newer value waits out the rest of the hold, and
// the last one wins. Clearing (undefined: the step ended) or starting from idle shows at once, so a finished Bot
// never still says it is working.
export function useHeldText<T extends string | undefined>(
  text: T,
  holdMs = SIDEBAR_PHRASE_HOLD_MS,
): T {
  const [shown, setShown] = useState(text)
  const shownAt = useRef<number | null>(null)

  useEffect(() => {
    if (shownAt.current === null) shownAt.current = Date.now()
    if (text === shown) return
    const show = () => {
      shownAt.current = Date.now()
      setShown(text)
    }
    const wait = shownAt.current + holdMs - Date.now()
    if (wait <= 0 || text === undefined || shown === undefined) {
      show()
      return
    }
    const timer = setTimeout(show, wait)
    return () => clearTimeout(timer)
  }, [text, shown, holdMs])

  return shown
}

// workingThreadId picks the chat a busy Bot's row speaks for: its home chat when it is working, else the first
// working chat of the Bot, else its home chat.
export function workingThreadId(
  home: string | undefined,
  chats: readonly Pick<Chat, "id" | "working">[],
): string | undefined {
  if (home && chats.some((c) => c.id === home && c.working)) return home
  return chats.find((c) => c.working)?.id ?? home
}
