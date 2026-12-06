import { Link } from "@tanstack/react-router"
import { BookOpen, GitBranch, KeyRound } from "lucide-react"
import { useRef, type ComponentType, type SVGProps } from "react"

import type {
  ConnectionRequest,
  ConnectionRequestDecision,
  ConnectionRequestKind,
} from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { toast } from "@/components/ui/toast"
import { useBotName } from "@/features/bots/use-bots"
import { errorText } from "@/lib/server-error"

import { handoffApprovalFocus } from "./focus-handoff"
import { useDecideConnectionRequest, usePendingConnectionRequests } from "./use-connection-requests"

// Personal messaging integrations act as the owner (internal/controlplane/orchestration/connections.go,
// ownAccountIntegrations), so their grant card reminds the owner of the runtime owner-turn and send-approval guards.
const PERSONAL_MESSAGING_INTEGRATIONS = new Set(["telegram", "whatsapp", "zalo"])

const kindMeta: Record<
  ConnectionRequestKind,
  {
    Icon: ComponentType<SVGProps<SVGSVGElement>>
    ariaPrefix: string
    detailLabel: string
    grantedToast: (target: string, bot: string) => string
  }
> = {
  connection: {
    Icon: KeyRound,
    ariaPrefix: "Connection asked for",
    detailLabel: "Access",
    grantedToast: (target, bot) => `${target} given to ${bot}`,
  },
  skill: {
    Icon: BookOpen,
    ariaPrefix: "Skill asked for",
    detailLabel: "Skill",
    grantedToast: (target, bot) => `Skill ${target} enabled for ${bot}`,
  },
  repo: {
    Icon: GitBranch,
    ariaPrefix: "Repository asked for",
    detailLabel: "Repository",
    grantedToast: (target, bot) => `Repository ${target} assigned to ${bot}`,
  },
}

function grantTarget(request: ConnectionRequest): string {
  if (request.display_label) return request.display_label
  if (request.target) return request.target

  return `${request.integration}:${request.label}`
}

// GrantRequestCard is a Bot's unified inline request for a Connection, library Skill, or unowned Repository it was not
// given (issues #471, #2230), after OpenMausBot's ApprovalCard (src/components/ApprovalCard.tsx:83-109,356-419) and
// Rakazo's McpApprovalCard (apps/mobile/components/cards/McpApprovalCard.tsx:78-117). It has exactly two answers
// (owner, 2026-11-21): Always for this Bot and Decline. Revoking lives on the Bot's page; either answer wakes the Bot
// with a notice in the chat and hands focus to the next pending card or the composer (approval-card.tsx:61-69).
export function GrantRequestCard({ request }: { request: ConnectionRequest }) {
  const decide = useDecideConnectionRequest(request)
  const bot = useBotName(request.bot)
  const cardRef = useRef<HTMLElement>(null)
  const kind: ConnectionRequestKind = request.kind ?? "connection"
  const meta = kindMeta[kind]
  const target = grantTarget(request)
  const isPersonalAccount =
    kind === "connection" && PERSONAL_MESSAGING_INTEGRATIONS.has(request.integration)

  const answer = (decision: ConnectionRequestDecision["decision"]) =>
    decide.mutate(decision, {
      onSuccess: (decided) => {
        if (decided.state === "stale") {
          toast.add({ title: `Not granted: ${decided.why ?? "the request no longer holds"}` })
        } else if (decided.state === "granted") {
          toast.add({ title: meta.grantedToast(target, bot), type: "success" })
        } else {
          toast.add({ title: "Declined", type: "success" })
        }
        // Hand focus to the next pending card or the composer before this card unmounts so focus never drops to
        // document.body (OpenMausBot PanelShell.tsx:59-63).
        const card = cardRef.current
        const active = document.activeElement
        const hadFocus =
          active === document.body || active === null || (card !== null && card.contains(active))
        if (hadFocus && card) {
          handoffApprovalFocus(card)
        }
      },
    })

  return (
    <section
      ref={cardRef}
      data-approval-card=""
      aria-label={`${meta.ariaPrefix}: ${target}`}
      className="overflow-hidden rounded-xl border border-needs-you/40 bg-card text-sm"
    >
      <header className="flex items-center gap-2 bg-needs-you-soft px-3 py-2.5 font-medium">
        <meta.Icon className="size-4 shrink-0" aria-hidden />
        <h3 className="min-w-0 flex-1 break-words">
          {bot} asks for {target}
        </h3>
        <Badge variant="warning">Waits for you</Badge>
      </header>

      <dl className="grid grid-cols-[5.5rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 px-3 py-3">
        <dt className="truncate pt-px text-xs text-muted-foreground">Bot</dt>
        <dd className="min-w-0 break-words">{bot}</dd>
        <dt className="truncate pt-px text-xs text-muted-foreground">{meta.detailLabel}</dt>
        <dd className="min-w-0 break-words">{target}</dd>
        <dt className="truncate pt-px text-xs text-muted-foreground">Reason</dt>
        <dd className="min-w-0 break-words whitespace-pre-wrap">{request.reason}</dd>
      </dl>

      {isPersonalAccount && (
        <p className="border-t bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          Personal account: reads run only on your turn; sending messages still asks your approval.
        </p>
      )}

      <footer className="flex flex-wrap items-center gap-2 border-t px-3 py-2.5">
        <Link
          to="/bots/$id"
          params={{ id: request.bot }}
          className="me-auto text-xs text-muted-foreground underline-offset-4 hover:text-foreground hover:underline"
        >
          Manage on {bot}'s page
        </Link>
        {/* The answers stay together when the footer wraps on a phone. */}
        <div className="flex items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            focusableWhenDisabled={decide.isPending}
            disabled={decide.isPending}
            onClick={() => answer("decline")}
          >
            {decide.isPending && decide.variables === "decline" && (
              <Spinner data-icon="inline-start" />
            )}
            Decline
          </Button>
          <Button
            size="sm"
            focusableWhenDisabled={decide.isPending}
            disabled={decide.isPending}
            onClick={() => answer("grant")}
          >
            {decide.isPending && decide.variables === "grant" && (
              <Spinner data-icon="inline-start" />
            )}
            Always for this Bot
          </Button>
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

// PendingConnectionRequests lists the grant requests that wait for the owner in one chat; nothing when none waits.
export function PendingConnectionRequests({ chatId }: { chatId: string }) {
  const pending = usePendingConnectionRequests(chatId)

  if (!pending.data?.length) return null

  return (
    <div className="flex flex-col gap-3">
      {pending.data.map((request) => (
        <GrantRequestCard key={request.id} request={request} />
      ))}
    </div>
  )
}
