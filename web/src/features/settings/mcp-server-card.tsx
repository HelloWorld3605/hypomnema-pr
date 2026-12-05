import { useMutation } from "@tanstack/react-query"
import { Plug, RefreshCw } from "lucide-react"

import {
  checkIntegrationConnectionMutation,
  patchIntegrationConnectionMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import { deleteIntegrationConnection } from "@/api/generated/sdk.gen"
import type {
  Integration,
  IntegrationConnection,
  McpEventsStatus,
  McpServerStatus,
} from "@/api/generated/types.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { said } from "@/lib/said"

import { AgentActions } from "./agent-actions"
import { McpServerDialog } from "./mcp-server-dialog"
import { McpSignInDialog } from "./mcp-sign-in-dialog"
import { ChatsSwitch } from "./service-cards"
import { useRefreshConnectionActions, useRefreshServices } from "./use-integrations"

const states: Record<
  McpServerStatus["state"],
  { title: string; variant: "success" | "warning" | "secondary" | "destructive" }
> = {
  connected: { title: "Connected", variant: "success" },
  needs_sign_in: { title: "Needs sign-in", variant: "warning" },
  fetching_tools: { title: "Fetching tools", variant: "secondary" },
  error: { title: "Error", variant: "destructive" },
}

export function McpServerCard({
  service,
  connection,
}: {
  service: Integration
  connection: IntegrationConnection
}) {
  const path = { integration: service.id, label: connection.label }
  const services = useRefreshServices()
  const actions = useRefreshConnectionActions()
  const refresh = () => Promise.all([services(), actions(path.integration, path.label)])
  const check = useMutation({ ...checkIntegrationConnectionMutation(), onSuccess: refresh })
  const status = connection.mcp
  const state = status && states[status.state]

  return (
    <Card size="sm" data-testid="integration-card">
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-2">
            <Plug className="size-5 shrink-0 text-muted-foreground" aria-hidden />
            <span className="break-all">{connection.label}</span>
          </span>
        </CardTitle>
        <CardAction wrap>
          {state && <Badge variant={state.variant}>{state.title}</Badge>}
        </CardAction>
      </CardHeader>
      <CardContent>
        <div className="flex flex-col gap-3">
          {connection.address && (
            <p className="text-sm break-all text-muted-foreground">
              {connection.address.split("?")[0]}
            </p>
          )}
          {status?.reason && (
            <output className="text-sm wrap-anywhere text-muted-foreground">{status.reason}</output>
          )}
          {status && <ToolInventory status={status} />}
          {status?.events && <EventsLine events={status.events} />}
          {status?.state === "connected" && (
            <AgentActions service={service} connection={connection} />
          )}
          <ErrorAlert error={check.error} />
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1 border-t pt-3">
            <ChatsSwitch service={service} connection={connection} />
            {status && (
              <WorkersSwitch service={service} connection={connection} on={status.workers} />
            )}
            <div className="flex flex-wrap items-center gap-1.5 sm:ml-auto">
              {status?.auth === "oauth" && status.state !== "fetching_tools" && (
                <McpSignInDialog service={service} connection={connection} />
              )}
              <Button
                variant="outline"
                size="sm"
                disabled={check.isPending || status?.state === "fetching_tools"}
                onClick={() => check.mutate({ path })}
              >
                {check.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <RefreshCw data-icon="inline-start" />
                )}
                Check again
              </Button>
              <McpServerDialog
                service={service}
                connection={connection}
                trigger={
                  <Button variant="outline" size="sm">
                    Edit
                  </Button>
                }
              />
              <ConfirmDialog
                trigger={
                  <Button variant="ghost" size="sm">
                    Disconnect
                  </Button>
                }
                title={`Disconnect ${connection.label}?`}
                consequence="The server and its tool access will be removed from Hypomnema."
                action="Disconnect"
                run={() => deleteIntegrationConnection({ path })}
                onDone={refresh}
                done={`${connection.label} was disconnected`}
              />
            </div>
          </div>
        </div>
      </CardContent>
    </Card>
  )
}

// WorkersSwitch gives a server to every worker (issue #1772, PR 9), beside its card's "Use in chats" and drawn as it
// is: each Dispatch made after it is on is given the server with its Run's Connections, its tools keeping their
// answers. Claude Code and Codex give their user-level MCP servers to every session the same way.
function WorkersSwitch({
  service,
  connection,
  on,
}: {
  service: Integration
  connection: IntegrationConnection
  on: boolean
}) {
  const refresh = useRefreshServices()
  const id = `workers-${service.id}-${connection.label}`

  const change = useMutation({
    ...patchIntegrationConnectionMutation(),
    onSuccess: async (_, { body: { workers } }) => {
      await refresh()
      said(
        workers
          ? `Every worker gets ${connection.label}`
          : `A worker gets ${connection.label} only when its Run names it`,
      )
    },
  })

  return (
    <span className="flex items-center gap-2 text-xs text-muted-foreground">
      <label htmlFor={id} className="whitespace-nowrap">
        Give to workers
      </label>
      <Switch
        id={id}
        size="sm"
        checked={on}
        disabled={change.isPending}
        onCheckedChange={(workers) =>
          change.mutate({
            path: { integration: service.id, label: connection.label },
            body: { workers },
          })
        }
      />
    </span>
  )
}

function ToolInventory({ status }: { status: McpServerStatus }) {
  const include = status.tools_include ?? []
  const exclude = status.tools_exclude ?? []

  return (
    <div className="flex flex-col gap-2 rounded-lg bg-muted/50 p-3 text-xs">
      {status.state === "connected" && (
        <details>
          <summary className="cursor-pointer text-sm font-medium">
            {status.tools.length} {status.tools.length === 1 ? "tool" : "tools"}
          </summary>
          {status.tools.length > 0 && (
            <ul className="mt-2 flex flex-wrap gap-1.5">
              {[...new Set(status.tools)].map((tool) => (
                <li key={tool} className="min-w-0">
                  <code className="inline-block rounded-md border bg-background px-2 py-0.5 wrap-anywhere">
                    {tool}
                  </code>
                </li>
              ))}
            </ul>
          )}
        </details>
      )}
      <dl className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground">
        <div className="flex min-w-0 gap-1.5">
          <dt>Include</dt>
          <dd className="wrap-anywhere text-foreground">
            {include.length ? include.join(", ") : "All tools"}
          </dd>
        </div>
        <div className="flex min-w-0 gap-1.5">
          <dt>Exclude</dt>
          <dd className="wrap-anywhere text-foreground">
            {exclude.length ? exclude.join(", ") : "None"}
          </dd>
        </div>
      </dl>
    </div>
  )
}

const eventStates: Record<McpEventsStatus["state"], string> = {
  off: "Off",
  pending: "On, subscribing",
  no_bot: "On, but no Bot can be woken",
  unsupported: "The server offers none",
  subscribed: "Subscribed",
  error: "Failed",
}

// EventsLine says what a server's events do (issue #1772, decision 20): off, the types subscribed and the Bots they
// wake, what woke a Bot or was skipped for the rate limit, or why none are.
function EventsLine({ events }: { events: McpEventsStatus }) {
  const parts = [eventStates[events.state]]
  if (events.state === "subscribed" && events.events.length > 0)
    parts.push(events.events.join(", "))
  if (events.state === "subscribed" && events.bots.length > 0)
    parts.push(`for ${events.bots.join(", ")}`)
  if (events.delivered > 0) parts.push(`${events.delivered} woke a Bot`)
  if (events.skipped > 0) parts.push(`${events.skipped} skipped by the rate limit`)

  return (
    <dl className="flex min-w-0 gap-1.5 text-xs text-muted-foreground">
      <dt>Events</dt>
      <dd className="wrap-anywhere text-foreground">
        {parts.join(" · ")}
        {events.reason && <span className="text-muted-foreground"> ({events.reason})</span>}
      </dd>
    </dl>
  )
}
