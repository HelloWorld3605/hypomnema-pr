import { MessageSquare, Pencil, Trash2 } from "lucide-react"
import { useEffect, useRef, useState } from "react"

import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"

// Inline diff review comment composer and saved comment card, adapted from t3code's
// DiffCommentAnnotation.tsx (issue #1981).

export interface DiffCommentAnnotationProps {
  kind: "draft" | "comment"
  rangeLabel: string
  text: string
  onSave: (text: string) => void
  onCancel?: () => void
  onDelete?: () => void
  submitLabel?: string
}

export function DiffCommentAnnotation({
  kind,
  rangeLabel,
  text,
  onSave,
  onCancel,
  onDelete,
  submitLabel,
}: DiffCommentAnnotationProps) {
  const [editing, setEditing] = useState(kind === "draft")
  const [draft, setDraft] = useState(text)
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)

  useEffect(() => {
    if (!editing) return
    const frame = window.requestAnimationFrame(() => {
      textareaRef.current?.focus({ preventScroll: true })
    })

    return () => window.cancelAnimationFrame(frame)
  }, [editing])

  const trimmed = draft.trim()

  const handleSave = () => {
    if (!trimmed) return
    onSave(trimmed)
    if (kind === "comment") {
      setEditing(false)
    }
  }

  const handleCancel = () => {
    if (kind === "comment") {
      setDraft(text)
      setEditing(false)
    } else {
      onCancel?.()
    }
  }

  if (!editing) {
    return (
      <div
        data-diff-comment-annotation="saved"
        className="group/comment flex min-w-0 items-start gap-2.5 border-y border-border bg-primary/5 px-3 py-2 font-sans text-foreground"
        onPointerDown={(e) => e.stopPropagation()}
      >
        <MessageSquare className="mt-0.5 size-3.5 shrink-0 text-primary" aria-hidden />
        <div className="min-w-0 flex-1">
          <p className="text-2xs font-medium text-muted-foreground">{rangeLabel}</p>
          <p className="mt-0.5 text-sm leading-relaxed whitespace-pre-wrap">{text}</p>
        </div>
        <div className="flex shrink-0 items-center gap-0.5">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            aria-label={`Edit comment on ${rangeLabel}`}
            onClick={() => {
              setDraft(text)
              setEditing(true)
            }}
          >
            <Pencil className="size-3" aria-hidden />
          </Button>
          {onDelete && (
            <Button
              type="button"
              variant="ghost"
              size="icon-xs"
              aria-label={`Delete comment on ${rangeLabel}`}
              onClick={onDelete}
            >
              <Trash2 className="size-3" aria-hidden />
            </Button>
          )}
        </div>
      </div>
    )
  }

  return (
    <div
      data-diff-comment-annotation="draft"
      className="border-y border-border bg-card px-3 py-2.5 font-sans text-foreground"
      onPointerDown={(e) => e.stopPropagation()}
    >
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <span className="text-2xs font-medium text-muted-foreground">Comment on {rangeLabel}</span>
      </div>
      <Textarea
        ref={textareaRef}
        rows={2}
        value={draft}
        aria-label={`Comment on ${rangeLabel}`}
        placeholder="Add a review comment for the worker…"
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) {
            e.stopPropagation()

            return
          }
          if (e.key === "Escape") {
            e.preventDefault()
            e.stopPropagation()
            handleCancel()

            return
          }
          if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
            e.preventDefault()
            handleSave()
          }
        }}
      />
      <div className="mt-2 flex flex-wrap items-center gap-2">
        <span className="me-auto text-2xs text-muted-foreground">Ctrl/⌘+Enter to save</span>
        <Button type="button" variant="ghost" size="xs" onClick={handleCancel}>
          Cancel
        </Button>
        <Button type="button" size="xs" disabled={!trimmed} onClick={handleSave}>
          {submitLabel ?? (kind === "draft" ? "Add comment" : "Save")}
        </Button>
      </div>
    </div>
  )
}
