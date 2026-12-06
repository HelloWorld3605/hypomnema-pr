import { useId, useMemo, useState, type KeyboardEvent } from "react"

import { useBots } from "@/features/bots/use-bots"
import { useRoutines } from "@/features/routines/use-routines"
import { useBuiltinSkills, useSkills } from "@/features/skills/use-skills"

// Composer `/` skill picker and `@` mention trigger, after rakazo's use-composer-triggers.ts
// (apps/web/src/pages/shell/composer/use-composer-triggers.ts:29-153), composer-slash.ts
// (packages/core/src/composer/composer-slash.ts:46-87), and composer-mentions.ts
// (packages/core/src/composer/composer-mentions.ts:106-198).

export type ComposerSkillOption = {
  name: string
  description: string
}

export type ComposerMentionOption = {
  kind: "bot" | "routine"
  id: string
  name: string
  subtitle?: string
}

export type TriggerQuery = {
  start: number
  end: number
  query: string
}

// A mention starts at the start of text, after whitespace, or after CJK prose so email addresses
// like `user@example.com` never open the picker (rakazo composer-mentions.ts:106-109).
const PARTIAL_MENTION =
  /(?:^|\s|[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}])@([\p{L}\p{M}\p{N}_-]*)$/u

const TRAILING_WORD_CHAR = /^(?:[\p{L}\p{N}_-]|\.[\p{L}\p{N}_])/u
const TRAILING_MENTION_CHARS = /^[\p{L}\p{M}\p{N}_-]*/u

// Built-in chat commands (internal/controlplane/channels/channels.go:126-127, chat-body.tsx:156):
// an exact built-in command wins over `/` skill suggestions on Enter (issue #2231).
const BUILTIN_SLASH_COMMANDS = new Set(["/new", "/stop"])

export function isBuiltinSlashCommand(text: string): boolean {
  return BUILTIN_SLASH_COMMANDS.has(text.trim().toLowerCase())
}

// Detects `/` at the start of a line (only optional whitespace before `/` on that line) and with
// no further `/` or whitespace in the query, so mid-sentence paths like `/foo/bar` and URLs never
// false-trigger (rakazo composer-slash.ts:46-63).
export function composerSlashQuery(
  text: string,
  selectionStart = text.length,
  selectionEnd = selectionStart,
): TriggerQuery | null {
  if (selectionStart !== selectionEnd || selectionStart < 0 || selectionStart > text.length) {
    return null
  }
  if (TRAILING_WORD_CHAR.test(text.slice(selectionStart))) return null

  const lineStart = text.lastIndexOf("\n", selectionStart - 1) + 1
  const lineToCaret = text.slice(lineStart, selectionStart)
  const leading = /^([ \t]*)\/([^\s/]*)$/.exec(lineToCaret)
  if (!leading) return null

  const slashAt = lineStart + leading[1]!.length
  const query = leading[2] ?? ""
  const start = text.slice(0, slashAt).trim() === "" ? 0 : slashAt

  return { start, end: selectionStart, query }
}

// Detects `@query` at a collapsed caret on a word boundary (rakazo composer-mentions.ts:114-161).
export function composerMentionQuery(
  text: string,
  selectionStart = text.length,
  selectionEnd = selectionStart,
): TriggerQuery | null {
  if (selectionStart !== selectionEnd || selectionStart < 0 || selectionStart > text.length) {
    return null
  }
  const match = PARTIAL_MENTION.exec(text.slice(0, selectionStart))
  if (!match) return null

  const query = match[1] ?? ""
  const start = selectionStart - query.length - 1
  const rest = TRAILING_MENTION_CHARS.exec(text.slice(selectionStart))?.[0] ?? ""

  return { start, end: selectionStart + rest.length, query }
}

function normalizedWords(value: string): string[] {
  return value.normalize("NFKD").replace(/\p{M}/gu, "").toLowerCase().split(/\s+/).filter(Boolean)
}

export function filterSlashSkills(
  skills: readonly ComposerSkillOption[],
  query: string,
  limit = 8,
): ComposerSkillOption[] {
  const needle = query.trim().toLowerCase()
  if (!needle) return skills.slice(0, limit)

  const scored = skills.flatMap((skill, index) => {
    const name = skill.name.toLowerCase()
    const desc = skill.description.toLowerCase()
    let score = 0
    if (name.startsWith(needle)) score = 3
    else if (name.includes(needle)) score = 2
    else if (desc.includes(needle)) score = 1
    else return []

    return [{ skill, index, score }]
  })

  return scored
    .sort((a, b) => b.score - a.score || a.index - b.index)
    .slice(0, limit)
    .map(({ skill }) => skill)
}

export function filterMentionOptions(
  options: readonly ComposerMentionOption[],
  query: string,
  limit = 10,
): ComposerMentionOption[] {
  const words = normalizedWords(query)
  if (words.length === 0) return options.slice(0, limit)

  const scored = options.flatMap((option, index) => {
    const nameWords = normalizedWords(option.name)
    const name = nameWords.join(" ")
    let score = 0
    for (const word of words) {
      if (nameWords.some((w) => w.startsWith(word))) score += 2
      else if (name.includes(word)) score += 1
      else return []
    }

    return [{ option, index, score }]
  })

  return scored
    .sort((a, b) => b.score - a.score || a.index - b.index)
    .slice(0, limit)
    .map(({ option }) => option)
}

export function removeSlashQuery(
  text: string,
  query: TriggerQuery,
): { text: string; caret: number } {
  const spaced = text[query.end] === " " && (query.start === 0 || /\s/.test(text[query.start - 1]!))
  const end = query.end + (spaced ? 1 : 0)

  return {
    text: text.slice(0, query.start) + text.slice(end),
    caret: query.start,
  }
}

export function completeMention(
  text: string,
  query: TriggerQuery,
  mention: Pick<ComposerMentionOption, "name">,
): { text: string; caret: number } {
  const suffix = text.slice(query.end)
  const token = `@${mention.name}`
  const separator = suffix.length === 0 || !/^\s/.test(suffix) ? " " : ""

  return {
    text: `${text.slice(0, query.start)}${token}${separator}${suffix}`,
    caret: query.start + token.length + (separator || suffix.startsWith(" ") ? 1 : 0),
  }
}

// Keep inline mentions in the draft; only a selected skill chip prepends `/<name>` (rakazo
// composer-slash.ts:16-20).
export function serializeComposerMessage(
  text: string,
  skill: Pick<ComposerSkillOption, "name"> | null,
): string {
  const body = text.trim()
  if (!skill) return body

  return body.length > 0 ? `/${skill.name}\n${body}` : `/${skill.name}`
}

export function formatQuotedSelection(text: string): string {
  const trimmed = text.trim()
  if (!trimmed) return ""

  return trimmed
    .split(/\r?\n/)
    .map((line) => (line.length > 0 ? `> ${line}` : ">"))
    .join("\n")
}

function clampIndex(index: number, length: number): number {
  if (length <= 0) return 0
  if (index < 0) return 0
  if (index >= length) return length - 1

  return index
}

// Reads the owner's skills, built-in skills, Bots, and Routines from existing queries so chat
// composers can offer `/` skill and `@` mention completions.
export function useComposerCatalog(): {
  skills: ComposerSkillOption[]
  mentions: ComposerMentionOption[]
} {
  const ownerSkills = useSkills().data
  const builtinSkills = useBuiltinSkills().data
  const bots = useBots().data
  const routines = useRoutines().data

  const skills = useMemo(() => {
    const seen = new Set<string>()
    const list: ComposerSkillOption[] = []
    for (const s of ownerSkills ?? []) {
      if (seen.has(s.name)) continue
      seen.add(s.name)
      list.push({ name: s.name, description: s.latest.description })
    }
    for (const b of builtinSkills ?? []) {
      if (seen.has(b.name)) continue
      seen.add(b.name)
      list.push({ name: b.name, description: b.description })
    }

    return list
  }, [ownerSkills, builtinSkills])

  const mentions = useMemo(() => {
    const list: ComposerMentionOption[] = []
    for (const b of bots ?? []) {
      list.push({ kind: "bot", id: b.id, name: b.name, subtitle: "Bot" })
    }
    for (const r of routines ?? []) {
      list.push({ kind: "routine", id: r.id, name: r.name, subtitle: "Routine" })
    }

    return list
  }, [bots, routines])

  return { skills, mentions }
}

export function useComposerTriggers({
  text,
  skills = [],
  mentions = [],
  onTextChange,
}: {
  text: string
  skills?: readonly ComposerSkillOption[]
  mentions?: readonly ComposerMentionOption[]
  onTextChange: (next: string, caret: number) => void
}) {
  const [selectedSkill, setSelectedSkill] = useState<ComposerSkillOption | null>(null)
  const [slashQuery, setSlashQuery] = useState<TriggerQuery | null>(null)
  const [mentionQuery, setMentionQuery] = useState<TriggerQuery | null>(null)
  const [highlightIndex, setHighlightIndex] = useState(0)
  const listboxId = useId()

  const mentionOptions = useMemo(
    () => (mentionQuery ? filterMentionOptions(mentions, mentionQuery.query) : []),
    [mentionQuery, mentions],
  )
  const slashOptions = useMemo(
    () => (slashQuery && !selectedSkill ? filterSlashSkills(skills, slashQuery.query) : []),
    [slashQuery, selectedSkill, skills],
  )

  const mentionOpen = mentionQuery !== null && mentionOptions.length > 0
  const slashOpen = !mentionOpen && slashQuery !== null && slashOptions.length > 0
  const openKind: "mention" | "slash" | null = mentionOpen ? "mention" : slashOpen ? "slash" : null
  const optionCount = mentionOpen ? mentionOptions.length : slashOpen ? slashOptions.length : 0
  const activeIndex = clampIndex(highlightIndex, optionCount)
  const activeOptionId = openKind ? `${listboxId}-option-${activeIndex}` : undefined

  function syncFromField(value: string, start: number, end: number) {
    const nextMention = composerMentionQuery(value, start, end)
    const nextSlash = selectedSkill ? null : composerSlashQuery(value, start, end)
    if (
      nextMention?.query !== mentionQuery?.query ||
      nextMention?.start !== mentionQuery?.start ||
      nextSlash?.query !== slashQuery?.query ||
      nextSlash?.start !== slashQuery?.start
    ) {
      setHighlightIndex(0)
    }
    setMentionQuery(nextMention)
    setSlashQuery(nextSlash)
  }

  function pickSkill(skill: ComposerSkillOption) {
    if (!slashQuery) return
    const removed = removeSlashQuery(text, slashQuery)
    setSelectedSkill(skill)
    setSlashQuery(null)
    setHighlightIndex(0)
    onTextChange(removed.text, removed.caret)
  }

  function removeSkill() {
    setSelectedSkill(null)
  }

  function selectSkill(skill: ComposerSkillOption | null) {
    setSelectedSkill(skill)
    setSlashQuery(null)
    setHighlightIndex(0)
  }

  function pickMention(mention: ComposerMentionOption) {
    if (!mentionQuery) return
    const completed = completeMention(text, mentionQuery, mention)
    setMentionQuery(null)
    setHighlightIndex(0)
    onTextChange(completed.text, completed.caret)
  }

  function dismiss() {
    setSlashQuery(null)
    setMentionQuery(null)
    setHighlightIndex(0)
  }

  function reset() {
    setSelectedSkill(null)
    setSlashQuery(null)
    setMentionQuery(null)
    setHighlightIndex(0)
  }

  function handleKeyDown(event: KeyboardEvent<HTMLTextAreaElement>): boolean {
    if (event.nativeEvent.isComposing) return false

    if (event.key === "Backspace" && text.length === 0 && selectedSkill !== null) {
      event.preventDefault()
      removeSkill()

      return true
    }

    if (!openKind) return false

    if (event.key === "ArrowDown") {
      event.preventDefault()
      setHighlightIndex((activeIndex + 1) % optionCount)

      return true
    }
    if (event.key === "ArrowUp") {
      event.preventDefault()
      setHighlightIndex((activeIndex - 1 + optionCount) % optionCount)

      return true
    }
    if ((event.key === "Enter" && !event.shiftKey) || event.key === "Tab") {
      if (event.key === "Enter" && openKind === "slash" && isBuiltinSlashCommand(text)) {
        return false
      }
      event.preventDefault()
      if (openKind === "mention") {
        const picked = mentionOptions[activeIndex]
        if (picked) pickMention(picked)
      } else {
        const picked = slashOptions[activeIndex]
        if (picked) pickSkill(picked)
      }

      return true
    }
    if (event.key === "Escape") {
      event.preventDefault()
      dismiss()

      return true
    }

    return false
  }

  return {
    listboxId,
    openKind,
    slashOptions,
    mentionOptions,
    activeIndex,
    activeOptionId,
    selectedSkill,
    setHighlightIndex,
    syncFromField,
    pickSkill,
    removeSkill,
    selectSkill,
    pickMention,
    dismiss,
    reset,
    handleKeyDown,
  }
}
