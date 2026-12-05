import type { AnnotationSide, DiffLineAnnotation, SelectedLineRange } from "@pierre/diffs"
import { PatchDiff } from "@pierre/diffs/react"
import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  AlertTriangle,
  ArrowUp,
  Check,
  ChevronDown,
  ChevronRight,
  Clock,
  FileCode2,
  PanelLeft,
  RefreshCw,
  Trash2,
} from "lucide-react"
import { useEffect, useRef, useState, useSyncExternalStore } from "react"

import "@/api/client"
import { getTaskDiffOptions, getTaskDiffQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import { sendTaskMessage } from "@/api/generated/sdk.gen"
import type {
  Run,
  TaskDetail,
  TaskMessage,
  TaskMessageMode,
  TaskWorktreeDiffChangeType,
  TaskWorktreeDiffFile,
  TaskWorktreeDiffScope,
} from "@/api/generated/types.gen"
import { DiffCommentAnnotation } from "@/components/diffs/diff-comment-annotation"
import { DiffWorkerPoolProvider } from "@/components/diffs/diff-worker-pool-provider"
import { ErrorAlert } from "@/components/error-alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { errorText } from "@/lib/server-error"

import {
  clearReviewComments,
  extractDiffExcerpt,
  formatLineRangeLabel,
  formatReviewCommentsForWorker,
  loadReviewComments,
  newClientMsgId,
  newReviewId,
  saveReviewComments,
  type ReviewCommentSide,
  type ReviewDraftComment,
} from "./review-comment-format"
import { useRefreshTasks } from "./task-actions"

const INITIAL_FILE_COUNT = 4
const WIDE_MEDIA_QUERY = "(min-width: 920px)"

const filePathCollator = new Intl.Collator(undefined, {
  numeric: true,
  sensitivity: "base",
})

const deliveryModes: { value: TaskMessageMode; label: string }[] = [
  { value: "auto", label: "Auto" },
  { value: "steer", label: "Steer" },
  { value: "follow_up", label: "After turn" },
  { value: "restart", label: "Restart" },
]

const changeTypeMeta: Record<
  TaskWorktreeDiffChangeType,
  { badge: string; label: string; variant: "default" | "secondary" | "destructive" | "outline" }
> = {
  new: { badge: "A", label: "Added", variant: "secondary" },
  change: { badge: "M", label: "Modified", variant: "outline" },
  deleted: { badge: "D", label: "Deleted", variant: "destructive" },
  "rename-pure": { badge: "R", label: "Renamed", variant: "outline" },
  "rename-changed": { badge: "R", label: "Renamed", variant: "outline" },
}

const DIFF_SURFACE_UNSAFE_CSS = `
:host {
  --diffs-font-family: var(--font-mono);
  --diffs-font-size: 12px;
  --diffs-line-height: 1.5;
}
[data-diffs] {
  border-radius: 0;
}
`

function subscribeWide(onChange: () => void): () => void {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
    return () => {}
  }
  const mql = window.matchMedia(WIDE_MEDIA_QUERY)
  mql.addEventListener("change", onChange)

  return () => mql.removeEventListener("change", onChange)
}

function getWideSnapshot(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
    return false
  }

  return window.matchMedia(WIDE_MEDIA_QUERY).matches
}

function subscribeDarkTheme(onChange: () => void): () => void {
  if (typeof document === "undefined" || typeof MutationObserver === "undefined") {
    return () => {}
  }
  const observer = new MutationObserver(onChange)
  observer.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ["class"],
  })

  return () => observer.disconnect()
}

function getDarkThemeSnapshot(): "dark" | "light" {
  if (typeof document === "undefined") return "light"

  return document.documentElement.classList.contains("dark") ? "dark" : "light"
}

function deliveryLabel(message: TaskMessage): string {
  if (message.status === "promoted_followup") return "Promoted to follow-up"
  if (message.status === "acked") return "Delivered to worker"
  if (message.mode === "restart") return "Restarting worker with review"
  if (message.mode === "follow_up") return "Queued for after this turn"
  if (message.status === "sent") return "Sent to worker"

  return "Queued for worker"
}

interface PendingDraft {
  readonly filePath: string
  readonly side: ReviewCommentSide
  readonly startLine: number
  readonly endLine: number
  readonly excerpt: string
}

interface FileAnnotationEntry {
  readonly kind: "draft" | "comment"
  readonly id: string
  readonly rangeLabel: string
  readonly text: string
}

interface FileAnnotationGroup {
  readonly entries: FileAnnotationEntry[]
}

function toAnnotationSide(side: ReviewCommentSide): AnnotationSide {
  return side === "old" ? "deletions" : "additions"
}

function fromSelectionRange(range: SelectedLineRange): {
  side: ReviewCommentSide
  startLine: number
  endLine: number
} {
  const rawSide = range.endSide ?? range.side ?? "additions"

  return {
    side: rawSide === "deletions" ? "old" : "new",
    startLine: Math.min(range.start, range.end),
    endLine: Math.max(range.start, range.end),
  }
}

function appendAnnotation(
  annotations: DiffLineAnnotation<FileAnnotationGroup>[],
  side: AnnotationSide,
  lineNumber: number,
  entry: FileAnnotationEntry,
): DiffLineAnnotation<FileAnnotationGroup>[] {
  const idx = annotations.findIndex((a) => a.side === side && a.lineNumber === lineNumber)
  if (idx < 0) {
    return [...annotations, { side, lineNumber, metadata: { entries: [entry] } }]
  }

  return annotations.map((a, i) =>
    i === idx ? { ...a, metadata: { entries: [...a.metadata.entries, entry] } } : a,
  )
}

function buildFileAnnotations(
  filePath: string,
  comments: readonly ReviewDraftComment[],
  pendingDraft: PendingDraft | null,
): DiffLineAnnotation<FileAnnotationGroup>[] {
  let annotations: DiffLineAnnotation<FileAnnotationGroup>[] = []

  for (const comment of comments) {
    if (comment.filePath !== filePath) continue
    annotations = appendAnnotation(annotations, toAnnotationSide(comment.side), comment.endLine, {
      kind: "comment",
      id: comment.id,
      rangeLabel: formatLineRangeLabel(comment.side, comment.startLine, comment.endLine),
      text: comment.text,
    })
  }

  if (pendingDraft && pendingDraft.filePath === filePath) {
    annotations = appendAnnotation(
      annotations,
      toAnnotationSide(pendingDraft.side),
      pendingDraft.endLine,
      {
        kind: "draft",
        id: "draft",
        rangeLabel: formatLineRangeLabel(
          pendingDraft.side,
          pendingDraft.startLine,
          pendingDraft.endLine,
        ),
        text: "",
      },
    )
  }

  return annotations
}

// TaskChangesTab shows a repo-backed Task's worktree diff (GET /tasks/{task_id}/diff) with lazy
// per-file patch loading, inline @pierre/diffs rendering, line-level review comment drafts persisted
// in sessionStorage, and batched submission to the worker via POST /tasks/{task_id}/messages (#1981).
export function TaskChangesTab({
  taskId,
  runStatus,
  taskStatus,
  canSteerLive,
}: {
  taskId: string
  runStatus: Run["status"]
  taskStatus: TaskDetail["status"]
  canSteerLive: boolean
}) {
  const queryClient = useQueryClient()
  const refreshTasks = useRefreshTasks()
  const isWide = useSyncExternalStore(subscribeWide, getWideSnapshot, () => false)
  const themeType = useSyncExternalStore<"dark" | "light">(
    subscribeDarkTheme,
    getDarkThemeSnapshot,
    () => "light",
  )

  const [scope, setScope] = useState<TaskWorktreeDiffScope>("branch")
  const [preferredView, setPreferredView] = useState<"unified" | "split">("unified")
  const [showFileList, setShowFileList] = useState(true)
  const [collapsedFiles, setCollapsedFiles] = useState<Record<string, boolean>>({})
  const [extraRequested, setExtraRequested] = useState<{
    scope: TaskWorktreeDiffScope
    paths: string[]
  }>({ scope: "branch", paths: [] })

  const [comments, setComments] = useState<ReviewDraftComment[]>(() => loadReviewComments(taskId))
  const [pendingDraft, setPendingDraft] = useState<PendingDraft | null>(null)
  const [mode, setMode] = useState<TaskMessageMode>("auto")
  const [receipt, setReceipt] = useState<TaskMessage | null>(null)
  const clientMsgId = useRef<string>(newClientMsgId())
  const fileCardRefs = useRef<Map<string, HTMLElement>>(new Map())

  useEffect(() => {
    saveReviewComments(taskId, comments)
  }, [taskId, comments])

  const diffStyle: "unified" | "split" = isWide ? preferredView : "unified"

  const metadataQuery = useQuery(
    getTaskDiffOptions({
      path: { task_id: taskId },
      query: { scope, metadata_only: true },
    }),
  )

  const sortedFiles = (metadataQuery.data?.files ?? []).toSorted((a, b) =>
    filePathCollator.compare(a.path, b.path),
  )

  const nonBinaryFiles = sortedFiles.filter((f) => !f.binary)
  const autoPaths = nonBinaryFiles.slice(0, INITIAL_FILE_COUNT).map((f) => f.path)
  const manualPaths = extraRequested.scope === scope ? extraRequested.paths : []
  const requestedSet = new Set([...autoPaths, ...manualPaths])
  const requestedPaths = nonBinaryFiles.filter((f) => requestedSet.has(f.path)).map((f) => f.path)

  const patchQueries = useQueries({
    queries: requestedPaths.map((filePath) =>
      getTaskDiffOptions({
        path: { task_id: taskId },
        query: { scope, path: filePath },
      }),
    ),
  })

  const patchByPath = new Map(
    requestedPaths.map((filePath, index) => [filePath, patchQueries[index]] as const),
  )

  const unloadedNonBinaryPaths = nonBinaryFiles
    .filter((f) => !requestedSet.has(f.path))
    .map((f) => f.path)

  const requestPaths = (paths: string[]) => {
    if (paths.length === 0) return
    setExtraRequested((current) => {
      const existing = current.scope === scope ? current.paths : []
      const next = [...new Set([...existing, ...paths])]

      return { scope, paths: next }
    })
  }

  const handleLoadNext = () => {
    requestPaths(unloadedNonBinaryPaths.slice(0, INITIAL_FILE_COUNT))
  }

  const handleSelectFileInList = (file: TaskWorktreeDiffFile) => {
    if (!file.binary && !requestedSet.has(file.path)) {
      requestPaths([file.path])
    }
    setCollapsedFiles((prev) => ({ ...prev, [file.path]: false }))
    const element = fileCardRefs.current.get(file.path)
    element?.scrollIntoView({ behavior: "smooth", block: "start" })
  }

  const handleRefresh = () => {
    void queryClient.invalidateQueries({
      queryKey: getTaskDiffQueryKey({
        path: { task_id: taskId },
        query: { scope, metadata_only: true },
      }),
    })
    for (const filePath of requestedPaths) {
      void queryClient.invalidateQueries({
        queryKey: getTaskDiffQueryKey({
          path: { task_id: taskId },
          query: { scope, path: filePath },
        }),
      })
    }
  }

  const sendReview = useMutation({
    mutationFn: () => {
      const { body } = formatReviewCommentsForWorker(comments)

      return sendTaskMessage({
        path: { task_id: taskId },
        body: {
          body,
          mode: canSteerLive ? mode : "auto",
          client_msg_id: clientMsgId.current,
        },
      })
    },
    onSuccess: ({ data }) => {
      setComments([])
      clearReviewComments(taskId)
      setPendingDraft(null)
      setReceipt(data)
      clientMsgId.current = newClientMsgId()
      refreshTasks()
    },
  })

  const mutateComments = (updater: (prev: ReviewDraftComment[]) => ReviewDraftComment[]) => {
    setComments(updater)
    if (sendReview.isError) {
      sendReview.reset()
      clientMsgId.current = newClientMsgId()
    }
  }

  const handleOpenDraft = (filePath: string, patch: string, range: SelectedLineRange | null) => {
    if (!range) return
    const { side, startLine, endLine } = fromSelectionRange(range)
    const excerpt = extractDiffExcerpt(patch, side, startLine, endLine)
    setPendingDraft({ filePath, side, startLine, endLine, excerpt })
  }

  const handleAddDraftComment = (text: string) => {
    if (!pendingDraft) return
    const next: ReviewDraftComment = {
      id: newReviewId(),
      filePath: pendingDraft.filePath,
      side: pendingDraft.side,
      startLine: pendingDraft.startLine,
      endLine: pendingDraft.endLine,
      excerpt: pendingDraft.excerpt,
      text,
      createdAt: Date.now(),
    }
    mutateComments((prev) => [...prev, next])
    setPendingDraft(null)
  }

  const handleEditComment = (commentId: string, nextText: string) => {
    mutateComments((prev) => prev.map((c) => (c.id === commentId ? { ...c, text: nextText } : c)))
  }

  const handleDeleteComment = (commentId: string) => {
    mutateComments((prev) => prev.filter((c) => c.id !== commentId))
  }

  const commentCountsByFile = new Map<string, number>()
  for (const c of comments) {
    commentCountsByFile.set(c.filePath, (commentCountsByFile.get(c.filePath) ?? 0) + 1)
  }

  const totalAdditions = sortedFiles.reduce((sum, f) => sum + f.additions, 0)
  const totalDeletions = sortedFiles.reduce((sum, f) => sum + f.deletions, 0)

  const disabledReason =
    runStatus !== "open"
      ? "Run is closed; review comments cannot be sent."
      : taskStatus === "failed" || taskStatus === "canceled"
        ? "Task has ended; review comments cannot be sent."
        : null

  const canSend = comments.length > 0 && disabledReason === null && !sendReview.isPending
  const delivered = receipt?.status === "acked" || receipt?.status === "promoted_followup"

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Toolbar: scope toggle, view toggle, file list toggle, summary stats, refresh */}
      <div className="flex shrink-0 flex-wrap items-center gap-2 border-b bg-background px-4 py-2">
        <fieldset aria-label="Diff scope" className="inline-flex rounded-md border p-0.5">
          <Button
            type="button"
            variant={scope === "branch" ? "secondary" : "ghost"}
            size="xs"
            aria-pressed={scope === "branch"}
            onClick={() => {
              setScope("branch")
              setPendingDraft(null)
            }}
          >
            Branch
          </Button>
          <Button
            type="button"
            variant={scope === "working_tree" ? "secondary" : "ghost"}
            size="xs"
            aria-pressed={scope === "working_tree"}
            onClick={() => {
              setScope("working_tree")
              setPendingDraft(null)
            }}
          >
            Working tree
          </Button>
        </fieldset>

        {isWide && (
          <fieldset aria-label="Diff layout" className="inline-flex rounded-md border p-0.5">
            <Button
              type="button"
              variant={diffStyle === "unified" ? "secondary" : "ghost"}
              size="xs"
              aria-pressed={diffStyle === "unified"}
              onClick={() => setPreferredView("unified")}
            >
              Unified
            </Button>
            <Button
              type="button"
              variant={diffStyle === "split" ? "secondary" : "ghost"}
              size="xs"
              aria-pressed={diffStyle === "split"}
              onClick={() => setPreferredView("split")}
            >
              Split
            </Button>
          </fieldset>
        )}

        {isWide && sortedFiles.length > 0 && (
          <Button
            type="button"
            variant={showFileList ? "secondary" : "ghost"}
            size="xs"
            aria-pressed={showFileList}
            aria-label="Toggle changed files list"
            onClick={() => setShowFileList((prev) => !prev)}
          >
            <PanelLeft className="size-3.5" aria-hidden />
            Files
          </Button>
        )}

        <div className="ms-auto flex items-center gap-2 text-xs text-muted-foreground tabular-nums">
          {metadataQuery.data && (
            <>
              <span>
                {sortedFiles.length} {sortedFiles.length === 1 ? "file" : "files"}
              </span>
              <span className="text-done">+{totalAdditions}</span>
              <span className="text-destructive">-{totalDeletions}</span>
            </>
          )}
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            aria-label="Refresh diff"
            disabled={metadataQuery.isFetching}
            onClick={handleRefresh}
          >
            <RefreshCw
              className={metadataQuery.isFetching ? "size-3.5 animate-spin" : "size-3.5"}
              aria-hidden
            />
          </Button>
        </div>
      </div>

      {/* Main diff body: optional file sidebar + scrollable file diff list */}
      <div className="flex min-h-0 flex-1 overflow-hidden">
        {isWide && showFileList && sortedFiles.length > 0 && (
          <aside
            aria-label="Changed files"
            className="w-60 shrink-0 overflow-y-auto border-r bg-muted/20 p-2"
          >
            <ul className="flex flex-col gap-0.5">
              {sortedFiles.map((file) => {
                const meta = changeTypeMeta[file.change_type]
                const count = commentCountsByFile.get(file.path) ?? 0

                return (
                  <li key={file.path}>
                    <button
                      type="button"
                      onClick={() => handleSelectFileInList(file)}
                      className="flex w-full items-center gap-1.5 rounded-md px-2 py-1.5 text-left text-xs hover:bg-accent"
                    >
                      <span
                        className="w-3 shrink-0 font-mono text-2xs font-semibold text-muted-foreground"
                        title={meta.label}
                      >
                        {meta.badge}
                      </span>
                      <span className="min-w-0 flex-1 truncate font-mono text-2xs text-foreground">
                        {file.path}
                      </span>
                      {count > 0 && <Badge variant="secondary">{count}</Badge>}
                    </button>
                  </li>
                )
              })}
            </ul>
          </aside>
        )}

        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          {metadataQuery.isPending && (
            <output className="flex flex-col gap-3 py-2">
              <span className="sr-only">Loading worktree changes</span>
              {[0, 1].map((idx) => (
                <div key={idx} className="overflow-hidden rounded-lg border bg-card">
                  <div className="flex items-center gap-2 border-b bg-muted/30 px-3 py-2.5">
                    <div className="flex size-3.5 shrink-0">
                      <Skeleton style={{ flex: 1 }} />
                    </div>
                    <div className="flex h-3.5 w-48">
                      <Skeleton style={{ flex: 1 }} />
                    </div>
                    <div className="ms-auto flex h-4 w-16">
                      <Skeleton style={{ flex: 1 }} />
                    </div>
                  </div>
                  <div className="flex flex-col gap-2 px-3 py-3">
                    <div className="flex h-3.5 w-11/12">
                      <Skeleton style={{ flex: 1 }} />
                    </div>
                    <div className="flex h-3.5 w-4/5">
                      <Skeleton style={{ flex: 1 }} />
                    </div>
                    <div className="flex h-3.5 w-3/5">
                      <Skeleton style={{ flex: 1 }} />
                    </div>
                  </div>
                </div>
              ))}
            </output>
          )}

          {metadataQuery.error && <ErrorAlert error={metadataQuery.error} />}

          {metadataQuery.data?.incomplete && (
            <output className="mb-3 flex items-start gap-2 rounded-lg border border-border bg-muted/50 px-3 py-2 text-xs text-muted-foreground">
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
              <span>Untracked files exceeded the diff cap and were omitted from this preview.</span>
            </output>
          )}

          {metadataQuery.data && sortedFiles.length === 0 && (
            <div className="rounded-xl border border-dashed px-4 py-8 text-center text-sm text-muted-foreground">
              No changes found for {scope === "branch" ? "this branch" : "the working tree"}.
            </div>
          )}

          {sortedFiles.length > 0 && (
            <DiffWorkerPoolProvider>
              <div className="flex flex-col gap-3">
                {sortedFiles.map((file) => {
                  const meta = changeTypeMeta[file.change_type]
                  const collapsed = collapsedFiles[file.path] === true
                  const patchQuery = patchByPath.get(file.path)
                  const isRequested = requestedSet.has(file.path)
                  const fileCommentCount = commentCountsByFile.get(file.path) ?? 0
                  const filePatch = patchQuery?.data?.patch ?? ""
                  const fileTruncated = patchQuery?.data?.truncated === true
                  const annotations = buildFileAnnotations(file.path, comments, pendingDraft)
                  const selectedLines: SelectedLineRange | null =
                    pendingDraft && pendingDraft.filePath === file.path
                      ? {
                          start: pendingDraft.startLine,
                          end: pendingDraft.endLine,
                          side: toAnnotationSide(pendingDraft.side),
                          endSide: toAnnotationSide(pendingDraft.side),
                        }
                      : null

                  return (
                    <section
                      key={file.path}
                      ref={(node) => {
                        if (node) fileCardRefs.current.set(file.path, node)
                        else fileCardRefs.current.delete(file.path)
                      }}
                      aria-label={file.path}
                      className="overflow-hidden rounded-lg border bg-card"
                    >
                      <header className="flex flex-wrap items-center gap-2 border-b bg-muted/30 px-3 py-2">
                        <button
                          type="button"
                          aria-expanded={!collapsed}
                          onClick={() =>
                            setCollapsedFiles((prev) => ({
                              ...prev,
                              [file.path]: !collapsed,
                            }))
                          }
                          className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                        >
                          {collapsed ? (
                            <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />
                          ) : (
                            <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />
                          )}
                          <FileCode2
                            className="size-3.5 shrink-0 text-muted-foreground"
                            aria-hidden
                          />
                          <span className="min-w-0 truncate font-mono text-xs font-medium text-foreground">
                            {file.previous_path
                              ? `${file.previous_path} → ${file.path}`
                              : file.path}
                          </span>
                        </button>

                        <div className="flex shrink-0 flex-wrap items-center gap-1.5 text-xs tabular-nums">
                          <Badge variant={meta.variant}>{meta.label}</Badge>
                          {file.binary ? (
                            <Badge variant="outline">Binary</Badge>
                          ) : (
                            <>
                              <span className="font-mono text-2xs text-done">
                                +{file.additions}
                              </span>
                              <span className="font-mono text-2xs text-destructive">
                                -{file.deletions}
                              </span>
                            </>
                          )}
                          {fileTruncated && <Badge variant="outline">Truncated</Badge>}
                          {fileCommentCount > 0 && (
                            <Badge variant="secondary">
                              {fileCommentCount} {fileCommentCount === 1 ? "comment" : "comments"}
                            </Badge>
                          )}
                        </div>
                      </header>

                      {!collapsed && (
                        <div>
                          {file.binary ? (
                            <p className="px-3 py-4 text-xs text-muted-foreground">
                              Binary file — inline diff preview is unavailable.
                            </p>
                          ) : !isRequested ? (
                            <div className="flex items-center justify-between gap-3 px-3 py-3 text-xs text-muted-foreground">
                              <span>Diff not loaded yet.</span>
                              <Button
                                type="button"
                                variant="outline"
                                size="xs"
                                onClick={() => requestPaths([file.path])}
                              >
                                Load diff
                              </Button>
                            </div>
                          ) : patchQuery?.isPending ? (
                            <output className="flex flex-col gap-2 px-3 py-3">
                              <span className="sr-only">Loading diff</span>
                              <div className="flex h-3.5 w-11/12">
                                <Skeleton style={{ flex: 1 }} />
                              </div>
                              <div className="flex h-3.5 w-5/6">
                                <Skeleton style={{ flex: 1 }} />
                              </div>
                              <div className="flex h-3.5 w-4/5">
                                <Skeleton style={{ flex: 1 }} />
                              </div>
                              <div className="flex h-3.5 w-2/3">
                                <Skeleton style={{ flex: 1 }} />
                              </div>
                            </output>
                          ) : patchQuery?.error ? (
                            <div className="p-3">
                              <ErrorAlert error={patchQuery.error} />
                            </div>
                          ) : !filePatch.trim() ? (
                            <p className="px-3 py-4 text-xs text-muted-foreground">
                              No textual line changes to display.
                            </p>
                          ) : (
                            <div className="overflow-x-auto">
                              <PatchDiff<FileAnnotationGroup>
                                patch={filePatch}
                                lineAnnotations={annotations}
                                selectedLines={selectedLines}
                                options={{
                                  diffStyle,
                                  theme: { dark: "pierre-dark", light: "pierre-light" },
                                  themeType,
                                  disableFileHeader: true,
                                  overflow: "scroll",
                                  enableLineSelection: true,
                                  enableGutterUtility: true,
                                  unsafeCSS: DIFF_SURFACE_UNSAFE_CSS,
                                  onLineSelectionEnd: (range) =>
                                    handleOpenDraft(file.path, filePatch, range),
                                  onGutterUtilityClick: (range) =>
                                    handleOpenDraft(file.path, filePatch, range),
                                }}
                                renderAnnotation={(annotation) => (
                                  <div className="flex flex-col">
                                    {annotation.metadata.entries.map((entry) => (
                                      <DiffCommentAnnotation
                                        key={entry.id}
                                        kind={entry.kind}
                                        rangeLabel={entry.rangeLabel}
                                        text={entry.text}
                                        onSave={(value) => {
                                          if (entry.kind === "draft") {
                                            handleAddDraftComment(value)
                                          } else {
                                            handleEditComment(entry.id, value)
                                          }
                                        }}
                                        onCancel={() => setPendingDraft(null)}
                                        onDelete={
                                          entry.kind === "comment"
                                            ? () => handleDeleteComment(entry.id)
                                            : undefined
                                        }
                                      />
                                    ))}
                                  </div>
                                )}
                              />
                              {fileTruncated && (
                                <p className="border-t bg-muted/30 px-3 py-1.5 text-2xs text-muted-foreground">
                                  Patch output was truncated at the 512 KiB preview cap.
                                </p>
                              )}
                            </div>
                          )}
                        </div>
                      )}
                    </section>
                  )
                })}

                {unloadedNonBinaryPaths.length > 0 && (
                  <div className="flex justify-center pt-1">
                    <Button type="button" variant="outline" size="sm" onClick={handleLoadNext}>
                      Load next {Math.min(INITIAL_FILE_COUNT, unloadedNonBinaryPaths.length)} (
                      {unloadedNonBinaryPaths.length} remaining)
                    </Button>
                  </div>
                )}
              </div>
            </DiffWorkerPoolProvider>
          )}
        </div>
      </div>

      {/* Sticky bottom review bar */}
      <footer
        aria-label="Review comments bar"
        className="shrink-0 border-t bg-background px-4 py-2.5"
      >
        {receipt && !sendReview.error && (
          <output
            aria-live="polite"
            className="mb-2 flex min-w-0 items-center gap-1.5 rounded-lg bg-muted/50 px-2.5 py-1.5 text-xs text-muted-foreground"
          >
            {delivered ? (
              <Check className="size-3.5 shrink-0 text-done" aria-hidden />
            ) : (
              <Clock className="size-3.5 shrink-0" aria-hidden />
            )}
            <span className="shrink-0 font-medium text-foreground/80">
              {deliveryLabel(receipt)}
            </span>
          </output>
        )}

        {sendReview.error && (
          <p role="alert" className="mb-2 text-xs text-destructive">
            Not sent: {errorText(sendReview.error)}
          </p>
        )}

        <div className="flex flex-wrap items-center gap-2">
          {comments.length === 0 ? (
            <span className="text-xs text-muted-foreground">
              Click or drag line numbers in a diff to add line-level review comments.
            </span>
          ) : (
            <>
              <span className="text-xs font-medium text-foreground tabular-nums">
                {comments.length} {comments.length === 1 ? "review comment" : "review comments"}
              </span>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                disabled={sendReview.isPending}
                onClick={() => mutateComments(() => [])}
              >
                <Trash2 className="size-3" aria-hidden />
                Clear
              </Button>
            </>
          )}

          {disabledReason && comments.length > 0 && (
            <span className="text-xs text-muted-foreground">{disabledReason}</span>
          )}

          <div className="ms-auto flex flex-wrap items-center gap-2">
            {canSteerLive && comments.length > 0 && (
              <Select
                value={mode}
                disabled={sendReview.isPending}
                onValueChange={(value) => {
                  if (value) setMode(value as TaskMessageMode)
                }}
              >
                <SelectTrigger size="sm" aria-label="Review delivery mode">
                  <SelectValue>{deliveryModes.find((m) => m.value === mode)?.label}</SelectValue>
                </SelectTrigger>
                <SelectContent align="end">
                  {deliveryModes.map((m) => (
                    <SelectItem key={m.value} value={m.value}>
                      {m.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}

            <Button
              type="button"
              size="sm"
              disabled={!canSend}
              focusableWhenDisabled={sendReview.isPending}
              title={disabledReason ?? undefined}
              onClick={() => sendReview.mutate()}
            >
              {sendReview.isPending ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <ArrowUp className="size-3.5" aria-hidden />
              )}
              Send to worker
            </Button>
          </div>
        </div>
      </footer>
    </div>
  )
}
