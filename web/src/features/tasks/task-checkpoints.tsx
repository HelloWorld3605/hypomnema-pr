import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { FileDiff, History, RotateCcw, Undo2 } from "lucide-react"
import { useState } from "react"

import "@/api/client"
import {
  diffTaskCheckpointOptions,
  listDispatchItemsQueryKey,
  listTaskCheckpointsOptions,
  listTaskCheckpointsQueryKey,
  rewindTaskMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import type {
  TaskCheckpoint,
  TaskCheckpointPhase,
  TaskCheckpointStatus,
  TaskRewindResult,
} from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { callsOf } from "@/lib/query-keys"
import { since } from "@/lib/time"

import { useRefreshTasks } from "./task-actions"

const phaseLabel: Record<TaskCheckpointPhase, string> = {
  pre: "Before turn",
  post: "After turn",
  pre_rewind: "Before rewind",
}

const statusVariant: Record<TaskCheckpointStatus, "secondary" | "outline" | "destructive"> = {
  ready: "secondary",
  stale: "outline",
  missing: "destructive",
}

function shortOid(oid: string): string {
  return oid.length > 8 ? oid.slice(0, 8) : oid
}

// TaskCheckpoints lists turn-level hidden Git snapshots for a repo-backed Task, lets the owner inspect a
// checkpoint's diff, safely rewind the managed worktree (disabled while a Dispatch is active), and undo a
// rewind via the newest ready pre_rewind checkpoint (issue #1980).
export function TaskCheckpoints({
  taskId,
  active,
  enabled,
}: {
  taskId: string
  active: boolean
  enabled: boolean
}) {
  const queryClient = useQueryClient()
  const refresh = useRefreshTasks()

  const [diffId, setDiffId] = useState<number | null>(null)
  const [confirmTarget, setConfirmTarget] = useState<TaskCheckpoint | null>(null)
  const [lastRewind, setLastRewind] = useState<TaskRewindResult | null>(null)

  const checkpointsQuery = useQuery({
    ...listTaskCheckpointsOptions({ path: { task_id: taskId } }),
    enabled,
  })

  const rewind = useMutation({
    ...rewindTaskMutation(),
    onSuccess: (result) => {
      setLastRewind(result)
      setConfirmTarget(null)
      void queryClient.invalidateQueries({
        queryKey: listTaskCheckpointsQueryKey({ path: { task_id: taskId } }),
      })
      void queryClient.invalidateQueries({
        predicate: callsOf(listDispatchItemsQueryKey({ path: { dispatch_id: "" } })),
      })
      refresh()
    },
  })

  const checkpoints = checkpointsQuery.data?.data ?? []
  if (!enabled || (!checkpointsQuery.isError && checkpoints.length === 0)) {
    return null
  }

  // Newest ready pre_rewind checkpoint enables one-click Undo rewind.
  const undoTarget = [...checkpoints]
    .reverse()
    .find((cp) => cp.phase === "pre_rewind" && cp.status === "ready")

  return (
    <section aria-label="Checkpoints">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h3 className="flex items-center gap-1.5 text-2xs font-medium tracking-wider text-muted-foreground uppercase">
          <History className="size-3.5" aria-hidden />
          Checkpoints
        </h3>

        {undoTarget && (
          <Button
            type="button"
            variant="outline"
            size="xs"
            disabled={active || rewind.isPending}
            title={
              active ? "Wait for the active worker to finish before undoing a rewind" : undefined
            }
            onClick={() => {
              rewind.reset()
              setConfirmTarget(undoTarget)
            }}
          >
            <Undo2 className="size-3" aria-hidden />
            Undo rewind
          </Button>
        )}
      </div>

      {checkpointsQuery.error && <ErrorAlert error={checkpointsQuery.error} />}

      {lastRewind && (
        <output
          aria-live="polite"
          className="mb-2.5 block rounded-lg border bg-muted/40 px-3 py-2 text-xs text-foreground/88"
        >
          <p className="font-medium">
            Rewound worktree to checkpoint #{lastRewind.target_checkpoint.id} (
            {phaseLabel[lastRewind.target_checkpoint.phase]},{" "}
            <span className="font-mono">{shortOid(lastRewind.target_checkpoint.commit_oid)}</span>).
            Undo checkpoint #{lastRewind.undo_checkpoint.id} saved.
          </p>
          {lastRewind.already_pushed && (
            <p className="mt-1 text-muted-foreground">
              Commits were already pushed to the branch. HEAD and commit history were preserved
              without a force-push; your worktree files now match the selected checkpoint on top of
              HEAD.
            </p>
          )}
        </output>
      )}

      {active && (
        <p className="mb-2 text-xs text-muted-foreground">
          Rewind is disabled while the worker is active.
        </p>
      )}

      <ul className="flex flex-col gap-1.5">
        {checkpoints.map((cp) => {
          const showingDiff = diffId === cp.id
          const canRewind = !active && cp.status !== "missing" && !rewind.isPending
          const rewindDisabledReason = active
            ? "Wait for the active worker to finish before rewinding"
            : cp.status === "missing"
              ? "This checkpoint ref is missing on the node"
              : undefined

          return (
            <li key={cp.id} className="rounded-lg border bg-card/50 px-3 py-2 text-xs">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-medium text-foreground">
                  #{cp.id} · {phaseLabel[cp.phase]}
                </span>
                <Badge variant={statusVariant[cp.status]}>{cp.status}</Badge>
                <span className="font-mono text-2xs text-muted-foreground">
                  {shortOid(cp.commit_oid)}
                </span>
                <span className="text-2xs text-muted-foreground">{since(cp.created_at)}</span>

                <div className="ms-auto flex items-center gap-1.5">
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    aria-expanded={showingDiff}
                    onClick={() => setDiffId(showingDiff ? null : cp.id)}
                  >
                    <FileDiff className="size-3" aria-hidden />
                    {showingDiff ? "Hide diff" : "Diff"}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    disabled={!canRewind}
                    title={rewindDisabledReason}
                    onClick={() => {
                      rewind.reset()
                      setConfirmTarget(cp)
                    }}
                  >
                    <RotateCcw className="size-3" aria-hidden />
                    Rewind to here
                  </Button>
                </div>
              </div>

              {showingDiff && <CheckpointDiffPreview taskId={taskId} checkpointId={cp.id} />}
            </li>
          )
        })}
      </ul>

      <AlertDialog
        open={confirmTarget !== null}
        onOpenChange={(open) => {
          if (!open) {
            setConfirmTarget(null)
            rewind.reset()
          }
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {confirmTarget?.phase === "pre_rewind"
                ? `Undo rewind using checkpoint #${confirmTarget.id}?`
                : `Rewind worktree to checkpoint #${confirmTarget?.id ?? ""}?`}
            </AlertDialogTitle>
            <AlertDialogDescription>
              Restores the Task&apos;s managed worktree files to{" "}
              {confirmTarget
                ? `${phaseLabel[confirmTarget.phase].toLowerCase()} (${shortOid(confirmTarget.commit_oid)})`
                : "this checkpoint"}
              . HEAD and pushed commit history are never rewritten (no force-push), and a new
              pre_rewind checkpoint is captured first so you can undo this rewind.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <ErrorAlert error={rewind.error} />
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              disabled={rewind.isPending || !confirmTarget}
              focusableWhenDisabled={rewind.isPending}
              onClick={() => {
                if (!confirmTarget) return
                rewind.mutate({
                  path: { task_id: taskId },
                  body: { checkpoint_id: confirmTarget.id },
                })
              }}
            >
              {rewind.isPending && <Spinner data-icon="inline-start" />}
              {confirmTarget?.phase === "pre_rewind" ? "Undo rewind" : "Rewind worktree"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </section>
  )
}

function CheckpointDiffPreview({ taskId, checkpointId }: { taskId: string; checkpointId: number }) {
  const diffQuery = useQuery(
    diffTaskCheckpointOptions({
      path: { task_id: taskId, checkpoint_id: checkpointId },
    }),
  )

  if (diffQuery.isPending) {
    return (
      <div className="mt-2 flex items-center gap-1.5 text-xs text-muted-foreground">
        <Spinner />
        Loading diff…
      </div>
    )
  }

  if (diffQuery.error) {
    return (
      <div className="mt-2">
        <ErrorAlert error={diffQuery.error} />
      </div>
    )
  }

  const diff = diffQuery.data
  if (!diff || (diff.files.length === 0 && !diff.patch)) {
    return (
      <p className="mt-2 rounded-md border border-dashed px-2.5 py-2 text-xs text-muted-foreground">
        No file changes in this checkpoint.
      </p>
    )
  }

  return (
    <div className="mt-2 flex flex-col gap-2 border-t pt-2">
      {diff.files.length > 0 && (
        <ul className="flex flex-col gap-1">
          {diff.files.map((f) => (
            <li
              key={f.path}
              className="flex flex-wrap items-center justify-between gap-2 font-mono text-2xs"
            >
              <span className="min-w-0 break-all text-foreground/90">{f.path}</span>
              <span className="shrink-0 tabular-nums">
                {f.binary ? (
                  <span className="text-muted-foreground">binary</span>
                ) : (
                  <>
                    <span className="text-done">+{f.additions}</span>{" "}
                    <span className="text-destructive">-{f.deletions}</span>
                  </>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}

      {diff.patch && (
        <pre className="max-h-64 overflow-x-auto overflow-y-auto rounded-md bg-muted/50 p-2 font-mono text-2xs leading-relaxed text-foreground/90">
          {diff.patch}
        </pre>
      )}

      {diff.truncated && (
        <p className="text-2xs text-muted-foreground">
          Patch output was truncated to fit the preview size limit.
        </p>
      )}
    </div>
  )
}
