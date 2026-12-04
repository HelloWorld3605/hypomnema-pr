// Deterministic formatting and sessionStorage persistence for line-level Task diff review comments
// (issue #1981). Learned from t3code (apps/web/src/reviewCommentContext.ts:52-59, 494-515) and Orca
// (src/shared/file-review/diff-comments-format.ts:8-40, diff-comment-types.ts:23-44).

// Mirrors internal/controlplane/orchestration/limits.go:MaxFollowUpText (20,000 runes).
const MAX_REVIEW_MESSAGE_RUNES = 20_000

export type ReviewCommentSide = "old" | "new"

export interface ReviewDraftComment {
  readonly id: string
  readonly filePath: string
  readonly side: ReviewCommentSide
  readonly startLine: number
  readonly endLine: number
  readonly excerpt: string
  readonly text: string
  readonly createdAt: number
}

export function newReviewId(prefix = "rc"): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return `${prefix}_${crypto.randomUUID()}`
  }

  return `${prefix}_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`
}

export function newClientMsgId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID()
  }

  return `msg-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`
}

// formatReviewCommentFence wraps contents in a Markdown fence strictly longer than any backtick run
// inside contents (t3code reviewCommentContext.ts:52-59).
export function formatReviewCommentFence(language: string, contents: string): string {
  let longestBacktickRun = 0
  for (const match of contents.matchAll(/`+/g)) {
    if (match[0].length > longestBacktickRun) {
      longestBacktickRun = match[0].length
    }
  }
  const fence = "`".repeat(Math.max(3, longestBacktickRun + 1))

  return `${fence}${language}\n${contents.trimEnd()}\n${fence}`
}

export function formatLineRangeLabel(
  side: ReviewCommentSide,
  startLine: number,
  endLine: number,
): string {
  const lo = Math.min(startLine, endLine)
  const hi = Math.max(startLine, endLine)
  const range = lo === hi ? `L${lo}` : `L${lo}-L${hi}`

  return `${range} (${side})`
}

interface ParsedDiffRow {
  readonly kind: "context" | "add" | "delete"
  readonly oldLine: number | null
  readonly newLine: number | null
  readonly raw: string
}

const HUNK_HEADER_RE = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/

// extractDiffExcerpt slices the matching hunk lines for (side, startLine..endLine) from a unified diff
// patch, returning a compact diff block with its @@ header. Returns "" when no lines match.
export function extractDiffExcerpt(
  patch: string,
  side: ReviewCommentSide,
  startLine: number,
  endLine: number,
): string {
  if (!patch) return ""
  const lo = Math.min(startLine, endLine)
  const hi = Math.max(startLine, endLine)
  const lines = patch.replaceAll("\r\n", "\n").split("\n")

  const rows: ParsedDiffRow[] = []
  let inHunk = false
  let oldLine = 0
  let newLine = 0

  for (const line of lines) {
    const header = HUNK_HEADER_RE.exec(line)
    if (header) {
      inHunk = true
      oldLine = Number.parseInt(header[1] ?? "0", 10)
      newLine = Number.parseInt(header[3] ?? "0", 10)
      continue
    }
    if (!inHunk) continue
    if (line.startsWith("diff --git ") || line.startsWith("--- ") || line.startsWith("+++ ")) {
      inHunk = false
      continue
    }
    if (line.startsWith("\\")) {
      continue
    }
    if (line.startsWith("+")) {
      rows.push({ kind: "add", oldLine: null, newLine, raw: line })
      newLine += 1
    } else if (line.startsWith("-")) {
      rows.push({ kind: "delete", oldLine, newLine: null, raw: line })
      oldLine += 1
    } else if (line.startsWith(" ")) {
      rows.push({ kind: "context", oldLine, newLine, raw: line })
      oldLine += 1
      newLine += 1
    }
  }

  let firstMatch = -1
  let lastMatch = -1
  for (let i = 0; i < rows.length; i += 1) {
    const row = rows[i]
    if (!row) continue
    const lineNum = side === "old" ? row.oldLine : row.newLine
    if (lineNum !== null && lineNum >= lo && lineNum <= hi) {
      if (firstMatch < 0) firstMatch = i
      lastMatch = i
    }
  }

  if (firstMatch < 0 || lastMatch < 0) return ""

  const selected = rows.slice(firstMatch, lastMatch + 1)
  const oldNums = selected.map((r) => r.oldLine).filter((n): n is number => n !== null)
  const newNums = selected.map((r) => r.newLine).filter((n): n is number => n !== null)
  const oldStart = oldNums[0] ?? 0
  const newStart = newNums[0] ?? 0

  return [
    `@@ -${oldStart},${oldNums.length} +${newStart},${newNums.length} @@`,
    ...selected.map((r) => r.raw),
  ].join("\n")
}

function runeLength(value: string): number {
  let count = 0
  for (const _ of value) {
    count += 1
  }

  return count
}

function sliceRunes(value: string, maxRunes: number): string {
  if (maxRunes <= 0) return ""
  let count = 0
  let byteIndex = 0
  for (const ch of value) {
    if (count >= maxRunes) break
    count += 1
    byteIndex += ch.length
  }

  return value.slice(0, byteIndex)
}

function formatSingleCommentBlock(
  comment: ReviewDraftComment,
  index: number,
  maxExcerptRunes: number,
): string {
  const label = formatLineRangeLabel(comment.side, comment.startLine, comment.endLine)
  const heading = `### ${index + 1}. \`${comment.filePath}\` — ${label}`
  const trimmedComment = comment.text.trim()
  const rawExcerpt = comment.excerpt.trimEnd()

  if (!rawExcerpt || maxExcerptRunes <= 0) {
    return `${heading}\n${trimmedComment}`
  }

  const excerpt =
    runeLength(rawExcerpt) > maxExcerptRunes
      ? `${sliceRunes(rawExcerpt, Math.max(0, maxExcerptRunes - 16)).trimEnd()}\n… (excerpt trimmed)`
      : rawExcerpt

  return `${heading}\n${formatReviewCommentFence("diff", excerpt)}\n${trimmedComment}`
}

// formatReviewCommentsForWorker renders batched review comments into a single deterministic message body
// safely bounded under MaxFollowUpText (20,000 runes). When over budget, excerpts are trimmed before
// falling back to a hard clamp.
export function formatReviewCommentsForWorker(
  comments: readonly ReviewDraftComment[],
  maxRunes = MAX_REVIEW_MESSAGE_RUNES,
): { body: string; truncated: boolean } {
  if (comments.length === 0) {
    return { body: "", truncated: false }
  }

  const header =
    comments.length === 1
      ? "Line-level review comment:"
      : `Line-level review comments (${comments.length}):`

  const build = (maxExcerptRunes: number) =>
    `${header}\n\n${comments.map((c, i) => formatSingleCommentBlock(c, i, maxExcerptRunes)).join("\n\n")}`

  const full = build(Number.POSITIVE_INFINITY)
  if (runeLength(full) <= maxRunes) {
    return { body: full, truncated: false }
  }

  // Try progressively smaller excerpt budgets while keeping all file paths, line ranges, and comment text.
  for (const excerptBudget of [1200, 600, 240, 0]) {
    const candidate = build(excerptBudget)
    if (runeLength(candidate) <= maxRunes) {
      return { body: candidate, truncated: true }
    }
  }

  // Even without excerpts, the comments themselves exceed maxRunes: hard-clamp with a clear suffix.
  const suffix = "\n… (truncated to fit message limit)"
  const suffixRunes = runeLength(suffix)
  const withoutExcerpts = build(0)
  const clamped =
    maxRunes > suffixRunes
      ? `${sliceRunes(withoutExcerpts, maxRunes - suffixRunes).trimEnd()}${suffix}`
      : sliceRunes(withoutExcerpts, maxRunes)

  return { body: clamped, truncated: true }
}

const STORAGE_KEY_PREFIX = "hypomnema.task-review-comments.v1:"

function storageKey(taskId: string): string {
  return `${STORAGE_KEY_PREFIX}${taskId}`
}

function isValidDraftComment(value: unknown): value is ReviewDraftComment {
  if (!value || typeof value !== "object") return false
  const c = value as Record<string, unknown>

  return (
    typeof c.id === "string" &&
    typeof c.filePath === "string" &&
    (c.side === "old" || c.side === "new") &&
    typeof c.startLine === "number" &&
    typeof c.endLine === "number" &&
    typeof c.excerpt === "string" &&
    typeof c.text === "string" &&
    typeof c.createdAt === "number"
  )
}

export function loadReviewComments(taskId: string): ReviewDraftComment[] {
  if (typeof window === "undefined" || !window.sessionStorage) return []
  try {
    const raw = window.sessionStorage.getItem(storageKey(taskId))
    if (!raw) return []
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []

    return parsed.filter(isValidDraftComment)
  } catch {
    return []
  }
}

export function saveReviewComments(taskId: string, comments: readonly ReviewDraftComment[]): void {
  if (typeof window === "undefined" || !window.sessionStorage) return
  try {
    if (comments.length === 0) {
      window.sessionStorage.removeItem(storageKey(taskId))
    } else {
      window.sessionStorage.setItem(storageKey(taskId), JSON.stringify(comments))
    }
  } catch {
    // Ignore storage quota or private-mode errors.
  }
}

export function clearReviewComments(taskId: string): void {
  saveReviewComments(taskId, [])
}
