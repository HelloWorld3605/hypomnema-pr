import { Ellipsis, ShieldQuestion } from "lucide-react"
import { useId, useRef, type ComponentType, type SVGProps } from "react"

import type { Approval, ApprovalDecision } from "@/api/generated/types.gen"
import {
  GmailIcon,
  GoogleCalendarIcon,
  GoogleDocsIcon,
  GoogleDriveIcon,
} from "@/components/icons/brand-icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { toast } from "@/components/ui/toast"

import { readable, sessionOf, sessionScope, useDecide, usePending } from "./use-approvals"

// The mark of the service an action belongs to, by the first part of the action's id (gmail.send).
const marks: Record<string, ComponentType<SVGProps<SVGSVGElement>>> = {
  gmail: GmailIcon,
  calendar: GoogleCalendarIcon,
  drive: GoogleDriveIcon,
  docs: GoogleDocsIcon,
}

function Mark({ action }: { action: string }) {
  const Icon = marks[action.split(".")[0] ?? ""] ?? ShieldQuestion

  return <Icon className="size-4 shrink-0" aria-hidden />
}

// ApprovalCard shows one request that waits for the owner, decoded as he would read it (who a mail goes to, its
// subject and text), and takes his answer. Its parts follow Onyx's ApprovalCard and PayloadView: what is asked,
// the request as labelled lines, approve once, approve for the session, reject. As t3code's
// ComposerPendingApprovalActions.tsx, Decline and Approve are the two buttons and approving for the session waits
// in the "…" menu beside them. A request a Routine's run made has one more answer there (issue #211, after
// OpenClaw's standing grant scoped to the job): always for this Routine.
// onAnswered is told once the answer was taken, so the Inbox can move on to its next item (issue #1093).
export function ApprovalCard({
  approval,
  onAnswered,
}: {
  approval: Approval
  onAnswered?: () => void
}) {
  const decide = useDecide(approval)
  const session = sessionOf(approval)
  const scopeId = useId()
  const cardRef = useRef<HTMLElement>(null)

  const answer = (decision: ApprovalDecision["decision"], done: string) =>
    decide.mutate(decision, {
      onSuccess: () => {
        toast.add({ title: done, type: "success" })
        // Hand focus to the next pending approval card or the composer before this card unmounts
        // so focus never drops to document.body (OpenMausBot PanelShell.tsx:59-63).
        const card = cardRef.current
        const active = document.activeElement
        const hadFocus =
          active === document.body || active === null || (card !== null && card.contains(active))
        if (hadFocus && card) {
          handoffApprovalFocus(card)
        }
        onAnswered?.()
      },
    })

  return (
    <section
      ref={cardRef}
      data-approval-card=""
      aria-label={`Approval needed: ${approval.title}`}
      className="overflow-hidden rounded-xl border border-needs-you/40 bg-card text-sm"
    >
      <header className="flex items-center gap-2 bg-needs-you-soft px-3 py-2.5 font-medium">
        <Mark action={approval.action} />
        <h3 className="min-w-0 flex-1 break-words">Approval needed: {approval.title}</h3>
        <Badge variant="warning">Waits for you</Badge>
      </header>

      <dl className="grid max-h-80 grid-cols-[5.5rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 overflow-y-auto px-3 py-3">
        {approval.payload.map((field) => (
          <div key={field.label} className="contents">
            <dt className="truncate pt-px text-xs text-muted-foreground" title={field.label}>
              {readable(field.label)}
            </dt>
            <dd className="min-w-0 break-words whitespace-pre-wrap">{field.value}</dd>
          </div>
        ))}
      </dl>

      <footer className="flex flex-wrap items-center gap-2 border-t px-3 py-2.5">
        <p className="me-auto text-xs text-muted-foreground">
          {approval.integration}:{approval.label} · {approval.action_name} · asked by{" "}
          {approval.asked_by}
        </p>
        {/* The answers stay together when the footer wraps on a phone. */}
        <div className="flex items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            focusableWhenDisabled={decide.isPending}
            disabled={decide.isPending}
            onClick={() => answer("reject", "Declined")}
          >
            {decide.isPending && decide.variables === "reject" && (
              <Spinner data-icon="inline-start" />
            )}
            Decline
          </Button>
          <Button
            size="sm"
            focusableWhenDisabled={decide.isPending}
            disabled={decide.isPending}
            onClick={() => answer("approve", "Approved")}
          >
            {decide.isPending && decide.variables === "approve" && (
              <Spinner data-icon="inline-start" />
            )}
            Approve
          </Button>
          {(session || approval.routine_id) && (
            <DropdownMenu>
              <DropdownMenuTrigger
                disabled={decide.isPending}
                render={
                  <Button variant="outline" size="icon-sm" aria-label="More approval options" />
                }
              >
                <Ellipsis />
              </DropdownMenuTrigger>
              <DropdownMenuContent side="top" align="end" width="content">
                {session && (
                  <DropdownMenuItem
                    aria-labelledby={`${scopeId}-label`}
                    aria-describedby={scopeId}
                    onClick={() => answer("approve_session", `Approved for ${session}`)}
                  >
                    <span className="flex max-w-72 flex-col items-start gap-0.5">
                      <span id={`${scopeId}-label`}>Approve for {session}</span>
                      <span id={scopeId} className="text-xs text-muted-foreground">
                        {sessionScope(approval, session)}
                      </span>
                    </span>
                  </DropdownMenuItem>
                )}
                {approval.routine_id && (
                  <DropdownMenuItem
                    title={`Stop asking for "${approval.action_name}" in this Routine's later runs too, until you take it back on the Routine's page`}
                    onClick={() => answer("approve_routine", "Approved always for this Routine")}
                  >
                    Always for this Routine
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
      </footer>

      {decide.error && (
        <p role="alert" className="border-t px-3 py-2 text-xs text-destructive">
          Not answered: {errorText(decide.error)}
        </p>
      )}
    </section>
  )
}

// PendingApprovals lists what waits for the owner in one chat, for one Task or in one Routine's runs; nothing
// when nothing waits.
export function PendingApprovals({
  chatId,
  taskId,
  routineId,
}: {
  chatId?: string
  taskId?: string
  routineId?: string
}) {
  const pending = usePending({ chatId, taskId, routineId })

  if (!pending.data?.length) return null

  return (
    <div className="flex flex-col gap-3">
      {pending.data.map((approval) => (
        <ApprovalCard key={approval.id} approval={approval} />
      ))}
    </div>
  )
}

function handoffApprovalFocus(leaving: HTMLElement) {
  const cards = Array.from(document.querySelectorAll<HTMLElement>("[data-approval-card]"))
  const idx = cards.indexOf(leaving)
  const sibling = (idx >= 0 ? (cards[idx + 1] ?? cards[idx - 1]) : undefined) ?? null
  const nextButton = sibling?.querySelector<HTMLButtonElement>("button:not(:disabled)")
  if (nextButton) {
    nextButton.focus()

    return
  }
  const composer = document.querySelector<HTMLTextAreaElement>(
    'textarea[aria-label="Message"]:not(:disabled)',
  )
  composer?.focus()
}

function errorText(error: unknown) {
  if (error && typeof error === "object" && "message" in error && error.message) {
    return String(error.message)
  }

  return "the server refused. Try again."
}
