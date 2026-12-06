import { useQueryClient } from "@tanstack/react-query"
import { KeyRound, RefreshCw, ShieldAlert, X } from "lucide-react"
import { useState } from "react"

import { listProvidersQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import type { Bot, ChatMessage } from "@/api/generated/types.gen"
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { AccountSignInDialog } from "@/features/models/account-sign-in"
import { useAccounts, useProviders, useRefreshAccounts } from "@/features/models/use-models"
import { McpSignInDialog } from "@/features/settings/mcp-sign-in-dialog"
import { SignInDialog } from "@/features/settings/service-sign-in-dialog"
import { useRefreshServices, useServices } from "@/features/settings/use-integrations"
import { useRefreshSecrets, useSecrets } from "@/features/settings/use-secrets"
import { everyCall } from "@/lib/query-keys"
import { cn } from "@/lib/utils"

import { InlineSecretSheet } from "./inline-secret-sheet"
import { detectAuthIssues } from "./provider-auth-state"

// ProviderAuthBanner surfaces provider account sign-in errors, expired integration/MCP OAuth sessions, and missing
// Vault secrets directly in the chat dock above the composer (issue #2207).
//
// From:
// - .tmp/t3code/apps/web/src/components/chat/ProviderStatusBanner.tsx:137-246 (inline provider auth banner above
//   composer with 1-click Sign in + Refresh + keyed Dismiss)
// - .tmp/rakazo/apps/web/src/pages/shell/chat/message-cards.tsx:332-438 (inline Authorize action for expired/missing
//   OAuth/MCP auth without leaving the chat)
export function ProviderAuthBanner({
  chatProvider,
  bot,
  messages,
}: {
  chatProvider: string
  bot?: Partial<Pick<Bot, "connections">>
  messages: readonly ChatMessage[]
}) {
  const queryClient = useQueryClient()
  const providers = useProviders()
  const accounts = useAccounts()
  const services = useServices()
  const secrets = useSecrets()
  const refreshAccounts = useRefreshAccounts()
  const refreshServices = useRefreshServices()
  const refreshSecrets = useRefreshSecrets()
  const [dismissed, setDismissed] = useState<ReadonlySet<string>>(() => new Set())
  const [refreshing, setRefreshing] = useState(false)

  const issues = detectAuthIssues({
    chatProvider,
    providers: providers.data ?? [],
    accounts: accounts.data ?? [],
    services: services.data ?? [],
    bot,
    messages,
    secrets: secrets.data,
  }).filter((issue) => !dismissed.has(issue.key))

  if (issues.length === 0) return null

  function dismiss(key: string) {
    setDismissed((prev) => {
      const next = new Set(prev)
      next.add(key)
      return next
    })
  }

  async function refreshAll() {
    if (refreshing) return
    setRefreshing(true)
    try {
      await Promise.all([
        refreshAccounts(),
        refreshServices(),
        refreshSecrets(),
        queryClient.invalidateQueries({ queryKey: everyCall(listProvidersQueryKey()) }),
      ])
    } finally {
      setRefreshing(false)
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-2" data-testid="provider-auth-banner">
      {issues.map((issue) => {
        const Icon = issue.kind === "secret" ? KeyRound : ShieldAlert

        return (
          <Alert key={issue.key} variant="destructive">
            <Icon aria-hidden="true" />
            <AlertTitle>
              <span className="block break-words">{issue.title}</span>
            </AlertTitle>
            <AlertDescription>
              <div className="flex min-w-0 flex-col gap-2">
                <p className="break-words">{issue.description}</p>
                <div className="flex flex-wrap items-center gap-2">
                  {issue.kind === "provider" && (
                    <AccountSignInDialog
                      runtime={issue.runtime}
                      name={issue.name}
                      account={issue.account}
                      trigger={
                        <Button type="button" size="xs">
                          Sign in
                        </Button>
                      }
                    />
                  )}
                  {issue.kind === "integration" && issue.service.kind === "oauth" && (
                    <SignInDialog
                      service={issue.service}
                      connection={issue.connection}
                      trigger={
                        <Button type="button" size="xs">
                          Sign in again
                        </Button>
                      }
                    />
                  )}
                  {issue.kind === "integration" && issue.service.kind === "mcp" && (
                    <McpSignInDialog
                      service={issue.service}
                      connection={issue.connection}
                      trigger={
                        <Button type="button" size="xs">
                          Authorize
                        </Button>
                      }
                    />
                  )}
                  {issue.kind === "secret" && (
                    <InlineSecretSheet
                      defaultName={issue.secretName}
                      onSaved={() => dismiss(issue.key)}
                      trigger={
                        <Button type="button" size="xs">
                          Add secret
                        </Button>
                      }
                    />
                  )}
                  <Button
                    type="button"
                    size="xs"
                    variant="outline"
                    disabled={refreshing}
                    aria-label="Refresh status"
                    onClick={() => void refreshAll()}
                  >
                    <RefreshCw
                      data-icon="inline-start"
                      className={cn(refreshing && "animate-spin motion-reduce:animate-none")}
                    />
                    {refreshing ? "Refreshing…" : "Refresh"}
                  </Button>
                </div>
              </div>
            </AlertDescription>
            <AlertAction>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label={`Dismiss ${issue.title}`}
                onClick={() => dismiss(issue.key)}
              >
                <X />
              </Button>
            </AlertAction>
          </Alert>
        )
      })}
    </div>
  )
}
