import { beforeEach, describe, expect, test } from "vitest"

import {
  clearReviewComments,
  extractDiffExcerpt,
  formatLineRangeLabel,
  formatReviewCommentFence,
  formatReviewCommentsForWorker,
  loadReviewComments,
  saveReviewComments,
  type ReviewDraftComment,
} from "./review-comment-format"

const samplePatch = [
  "diff --git a/internal/health.go b/internal/health.go",
  "--- a/internal/health.go",
  "+++ b/internal/health.go",
  "@@ -10,5 +10,6 @@ func HealthHandler(w http.ResponseWriter, r *http.Request) {",
  " \tif r.Method != http.MethodGet {",
  "-\t\tw.WriteHeader(http.StatusMethodNotAllowed)",
  "+\t\thttp.Error(w, `method not allowed`, http.StatusMethodNotAllowed)",
  "+\t\treturn",
  " \t}",
  " \tw.WriteHeader(http.StatusOK)",
].join("\n")

describe("review-comment-format", () => {
  beforeEach(() => {
    window.sessionStorage.clear()
  })

  test("formatReviewCommentFence uses dynamic backtick fences longer than content backticks", () => {
    expect(formatReviewCommentFence("diff", "+const x = 1")).toBe("```diff\n+const x = 1\n```")
    expect(formatReviewCommentFence("diff", "+const s = ```code```")).toBe(
      "````diff\n+const s = ```code```\n````",
    )
    expect(formatReviewCommentFence("diff", "+const s = ````nested````")).toBe(
      "`````diff\n+const s = ````nested````\n`````",
    )
  })

  test("formatLineRangeLabel formats single lines and normalized ranges", () => {
    expect(formatLineRangeLabel("new", 12, 12)).toBe("L12 (new)")
    expect(formatLineRangeLabel("old", 15, 11)).toBe("L11-L15 (old)")
  })

  test("extractDiffExcerpt slices matching lines on new and old sides", () => {
    const newExcerpt = extractDiffExcerpt(samplePatch, "new", 11, 12)
    expect(newExcerpt).toBe(
      [
        "@@ -0,0 +11,2 @@",
        "+\t\thttp.Error(w, `method not allowed`, http.StatusMethodNotAllowed)",
        "+\t\treturn",
      ].join("\n"),
    )

    const oldExcerpt = extractDiffExcerpt(samplePatch, "old", 11, 11)
    expect(oldExcerpt).toBe(
      ["@@ -11,1 +0,0 @@", "-\t\tw.WriteHeader(http.StatusMethodNotAllowed)"].join("\n"),
    )

    expect(extractDiffExcerpt(samplePatch, "new", 99, 100)).toBe("")
  })

  test("formatReviewCommentsForWorker formats batched comments deterministically", () => {
    const comments: ReviewDraftComment[] = [
      {
        id: "rc_1",
        filePath: "internal/health.go",
        side: "new",
        startLine: 11,
        endLine: 12,
        excerpt: "@@ -0,0 +11,2 @@\n+```raw```\n+return",
        text: "Return JSON error payload instead of plain text.",
        createdAt: 1,
      },
      {
        id: "rc_2",
        filePath: "internal/health.go",
        side: "old",
        startLine: 11,
        endLine: 11,
        excerpt: "@@ -11,1 +0,0 @@\n-\tw.WriteHeader(http.StatusMethodNotAllowed)",
        text: "Keep the Allow header on 405.",
        createdAt: 2,
      },
    ]

    const { body, truncated } = formatReviewCommentsForWorker(comments)
    expect(truncated).toBe(false)
    expect(body).toContain("Line-level review comments (2):")
    expect(body).toContain("### 1. `internal/health.go` — L11-L12 (new)")
    expect(body).toContain("````diff\n@@ -0,0 +11,2 @@\n+```raw```\n+return\n````")
    expect(body).toContain("Return JSON error payload instead of plain text.")
    expect(body).toContain("### 2. `internal/health.go` — L11 (old)")
    expect(body).toContain("Keep the Allow header on 405.")
  })

  test("formatReviewCommentsForWorker clamps safely under maxRunes", () => {
    const bigExcerpt = `+${"a".repeat(2000)}`
    const comments: ReviewDraftComment[] = [
      {
        id: "rc_1",
        filePath: "a.go",
        side: "new",
        startLine: 1,
        endLine: 1,
        excerpt: bigExcerpt,
        text: "Short review comment.",
        createdAt: 1,
      },
    ]

    const trimmed = formatReviewCommentsForWorker(comments, 400)
    expect(trimmed.truncated).toBe(true)
    expect([...trimmed.body].length).toBeLessThanOrEqual(400)
    expect(trimmed.body).toContain("Short review comment.")

    const hardClamped = formatReviewCommentsForWorker(
      [{ ...comments[0]!, text: "x".repeat(500) }],
      120,
    )
    expect(hardClamped.truncated).toBe(true)
    expect([...hardClamped.body].length).toBeLessThanOrEqual(120)
    expect(hardClamped.body).toContain("truncated to fit message limit")
  })

  test("sessionStorage helpers persist, isolate, clear, and ignore corrupt JSON", () => {
    const comment: ReviewDraftComment = {
      id: "rc_1",
      filePath: "a.ts",
      side: "new",
      startLine: 4,
      endLine: 4,
      excerpt: "@@ -0,0 +4,1 @@\n+const ok = true",
      text: "Check edge case",
      createdAt: 100,
    }

    saveReviewComments("tsk_1", [comment])
    expect(loadReviewComments("tsk_1")).toEqual([comment])
    expect(loadReviewComments("tsk_2")).toEqual([])

    clearReviewComments("tsk_1")
    expect(loadReviewComments("tsk_1")).toEqual([])

    window.sessionStorage.setItem("hypomnema.task-review-comments.v1:tsk_bad", "{broken")
    expect(loadReviewComments("tsk_bad")).toEqual([])
  })
})
