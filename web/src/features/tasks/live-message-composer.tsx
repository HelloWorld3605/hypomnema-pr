import { useMutation } from "@tanstack/react-query"
import { ArrowUp, Check, Clock } from "lucide-react"
import { useRef, useState } from "react"

import "@/api/client"
import { sendTaskMessage } from "@/api/generated/sdk.gen"
import type { TaskMessage, TaskMessageMode } from "@/api/generated/types.gen"
import { Button } from "@/components/ui/button"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { errorText } from "@/lib/server-error"

import { useRefreshTasks } from "./task-actions"

const modes: { value: TaskMessageMode; label: string }[] = [
  { value: "auto", label: "Auto" },
  { value: "steer", label: "Steer" },
  { value: "follow_up", label: "After turn" },
  { value: "restart", label: "Restart" },
]

function newClientMsgId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID()
  }

  return `msg-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`
}

// deliveryLabel maps the server's durable TaskMessage state into concise inline feedback for the owner.
function deliveryLabel(message: TaskMessage): string {
  if (message.status === "promoted_followup") return "Promoted to follow-up"
  if (message.status === "acked") return "Delivered to worker"
  if (message.mode === "restart") return "Restarting worker with message"
  if (message.mode === "follow_up") return "Queued for after this turn"
  if (message.status === "sent") return "Sent to worker"

  return "Queued for worker"
}

// LiveMessageComposer lets the owner steer or queue a message for a running worker directly from its TaskPanel
// (POST /tasks/{task_id}/messages, issue #688), following t3code's t3_thread_send modes (auto, steer, follow_up,
// restart) and preserving the draft with the same client_msg_id on error for idempotent retries.
export function LiveMessageComposer({ taskId }: { taskId: string }) {
  const refresh = useRefreshTasks()
  const [body, setBody] = useState("")
  const [mode, setMode] = useState<TaskMessageMode>("auto")
  const [receipt, setReceipt] = useState<TaskMessage | null>(null)
  const clientMsgId = useRef<string>(newClientMsgId())

  const send = useMutation({
    mutationFn: () =>
      sendTaskMessage({
        path: { task_id: taskId },
        body: {
          body: body.trim(),
          mode,
          client_msg_id: clientMsgId.current,
        },
      }),
    onSuccess: ({ data }) => {
      setBody("")
      setReceipt(data)
      clientMsgId.current = newClientMsgId()
      refresh()
    },
  })

  const canSubmit = body.trim().length > 0 && !send.isPending

  const submit = () => {
    if (!canSubmit) return
    send.mutate()
  }

  const placeholder =
    mode === "follow_up"
      ? "Queue a follow-up for when this turn ends…"
      : mode === "restart"
        ? "Restart the worker with this message…"
        : "Message the running worker…"

  const delivered = receipt?.status === "acked" || receipt?.status === "promoted_followup"

  return (
    <form
      aria-label="Message the worker"
      className="shrink-0 border-t bg-background px-4 py-3"
      onSubmit={(e) => {
        e.preventDefault()
        submit()
      }}
    >
      {receipt && !send.error && (
        <output
          aria-live="polite"
          className="mb-2 flex min-w-0 items-center gap-1.5 rounded-lg bg-muted/50 px-2.5 py-1.5 text-xs text-muted-foreground"
        >
          {delivered ? (
            <Check className="size-3.5 shrink-0 text-done" aria-hidden />
          ) : (
            <Clock className="size-3.5 shrink-0" aria-hidden />
          )}
          <span className="shrink-0 font-medium text-foreground/80">{deliveryLabel(receipt)}</span>
          <span aria-hidden>·</span>
          <span className="min-w-0 truncate">{receipt.body}</span>
        </output>
      )}

      <Textarea
        aria-label="Message the worker"
        rows={2}
        value={body}
        placeholder={placeholder}
        disabled={send.isPending}
        onChange={(e) => {
          setBody(e.target.value)
          if (send.isError) {
            send.reset()
            clientMsgId.current = newClientMsgId()
          }
        }}
        onKeyDown={(e) => {
          if (e.key === "Escape" && body.length > 0) {
            e.stopPropagation()
            e.currentTarget.blur()

            return
          }
          if (e.key !== "Enter" || e.nativeEvent.isComposing) return
          if (e.metaKey || e.ctrlKey || !e.shiftKey) {
            e.preventDefault()
            submit()
          }
        }}
      />

      <div className="mt-2 flex flex-wrap items-center gap-2">
        <Select
          value={mode}
          disabled={send.isPending}
          onValueChange={(value) => {
            if (value) setMode(value as TaskMessageMode)
          }}
        >
          <SelectTrigger size="sm" aria-label="Delivery mode">
            <SelectValue>{modes.find((m) => m.value === mode)?.label}</SelectValue>
          </SelectTrigger>
          <SelectContent align="start">
            {modes.map((m) => (
              <SelectItem key={m.value} value={m.value}>
                {m.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

        {send.error ? (
          <span role="alert" className="min-w-0 flex-1 text-xs text-destructive">
            Not sent: {errorText(send.error)}
          </span>
        ) : (
          <span className="text-2xs text-muted-foreground">Enter sends · Shift+Enter new line</span>
        )}

        <span className="ms-auto">
          <Button
            type="submit"
            size="sm"
            focusableWhenDisabled={send.isPending}
            disabled={!canSubmit}
          >
            {send.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <ArrowUp className="size-3.5" aria-hidden />
            )}
            Send
          </Button>
        </span>
      </div>
    </form>
  )
}
