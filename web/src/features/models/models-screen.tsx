import { useMutation } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { Gift, Network, Plug, Users } from "lucide-react"
import type { ReactNode } from "react"

import "@/api/client"
import { disableAccount, enableAccount } from "@/api/generated/sdk.gen"
import type { GatewayModel, Provider } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
} from "@/components/ui/code-block"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Switch } from "@/components/ui/switch"
import { ProviderMark } from "@/components/icons/model-mark"
import { ErrorAlert } from "@/components/error-alert"
import { ListSkeleton } from "@/components/screen-skeleton"
import { SettingsPage, SettingsSection, SettingsTabs } from "@/components/settings-page"
import { MODELS_TABS } from "@/components/settings-search"
import { usePrivacyMask } from "@/hooks/use-privacy"
import { formatAccountLabel } from "@/lib/privacy"
import { said } from "@/lib/said"
import { cn } from "@/lib/utils"

import { CircuitBreakers } from "./circuit-breakers"
import { AddProviderDialog } from "./edit-api-provider"
import {
  apiProviderState,
  apiProvidersOf,
  credentialLine,
  freeProvidersOf,
  inUse,
  needsFix,
  providerDisplayName,
  subscriptionState,
  subscriptionsOf,
  type Subscription,
  type Tone,
} from "./models-state"
import { PrivacyToggle } from "./privacy-toggle"
import { modelRowsOf, modelsText } from "./provider-models-state"
import {
  useAccounts,
  useGatewayEgress,
  useGatewayModels,
  useProviders,
  useRefreshAccounts,
  useSetNodeEgress,
} from "./use-models"

// ModelsScreen is the overview of Settings -> Models (/settings/models, issue #1971): a responsive grid of provider
// cards grouped by Subscriptions, Free providers and API providers, following 9router-go's ProvidersOverviewGrid.svelte
// and ProviderCard.svelte and Hypomnema's own Settings card pattern (AgentsScreen, SkillsScreen). Clicking a card
// opens /settings/models/$provider; limits are read only on the provider's detail page.
export function ModelsScreen() {
  const accounts = useAccounts()
  const providers = useProviders()
  const gatewayModels = useGatewayModels()

  const subscriptions = subscriptionsOf(providers.data ?? [], accounts.data ?? [])
  const apis = apiProvidersOf(providers.data ?? [])
  const free = freeProvidersOf(providers.data ?? [])
  const gateway = gatewayModels.data ?? []
  const loading = accounts.isPending || providers.isPending

  return (
    <SettingsPage
      title="Models"
      wide
      description="Where models come from: the subscriptions and providers the gateway serves agents from."
      actions={<PrivacyToggle />}
      tabs={<SettingsTabs items={MODELS_TABS} active="/settings/models" label="Models sections" />}
    >
      <ErrorAlert error={accounts.error ?? providers.error ?? gatewayModels.error} />
      {loading ? (
        <ListSkeleton rows={4} />
      ) : (
        <>
          <SettingsSection
            id="subscriptions"
            icon={Users}
            title="Subscriptions"
            note="Accounts signed in on the control plane or on a machine. The gateway uses the first one in order that is in use and not resting."
          >
            {subscriptions.length === 0 ? (
              <NoSubscription />
            ) : (
              <ProviderGrid>
                {subscriptions.map((subscription) => (
                  <SubscriptionCard
                    key={subscription.provider.name}
                    subscription={subscription}
                    gateway={gateway}
                  />
                ))}
              </ProviderGrid>
            )}
          </SettingsSection>

          {free.length > 0 && (
            <SettingsSection
              id="free-providers"
              icon={Gift}
              title="Free providers"
              note="Served by the gateway with no account and no key."
            >
              <ProviderGrid>
                {free.map((provider) => (
                  <FreeProviderCard key={provider.name} provider={provider} gateway={gateway} />
                ))}
              </ProviderGrid>
            </SettingsSection>
          )}

          <SettingsSection
            id="api-providers"
            icon={Plug}
            title="API providers"
            note="OpenAI-compatible and Anthropic-compatible providers reached with a key from the Vault."
            actions={<AddProviderDialog />}
          >
            {apis.length === 0 ? (
              <Empty>
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <Plug />
                  </EmptyMedia>
                  <EmptyTitle>No API providers yet</EmptyTitle>
                  <EmptyDescription>
                    Add an OpenAI-compatible or Anthropic-compatible provider to serve its models
                    through the gateway.
                  </EmptyDescription>
                </EmptyHeader>
                <EmptyContent>
                  <AddProviderDialog />
                </EmptyContent>
              </Empty>
            ) : (
              <ProviderGrid>
                {apis.map((provider) => (
                  <ApiProviderCard key={provider.name} provider={provider} gateway={gateway} />
                ))}
              </ProviderGrid>
            )}
          </SettingsSection>

          <CircuitBreakers />

          <EgressPool />
        </>
      )}
    </SettingsPage>
  )
}

function ProviderGrid({ children }: { children: ReactNode }) {
  return <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">{children}</div>
}

// ProviderCard is one provider in the overview grid (after Hypomnema's AgentCard and 9router-go's ProviderCard.svelte):
// mark, name link spanning the card, one-line summary, status badge, and an optional stop-propagated In use switch.
function ProviderCard({
  provider,
  name,
  meta,
  status,
  attention,
  dimmed,
  toggle,
  error,
}: {
  provider: Provider
  name: string
  meta: (string | undefined)[]
  status: { label: string; tone: Tone }
  attention?: boolean
  dimmed?: boolean
  toggle?: ReactNode
  error?: unknown
}) {
  const parts = meta.filter(Boolean)

  return (
    <article
      data-testid="provider-card"
      data-provider={provider.name}
      aria-label={name}
      className={cn(
        "relative flex w-full flex-col overflow-hidden rounded-xl border bg-card text-card-foreground transition-colors hover:border-foreground/25",
        attention && "border-destructive/40",
        dimmed && "opacity-70",
      )}
    >
      <header className="flex items-center gap-2.5 border-b border-border/60 bg-muted/30 px-4 py-2.5">
        <ProviderMark kind={provider.kind} className="size-6 shrink-0" />
        <h3 className="min-w-0 flex-1 text-sm font-semibold">
          <Link
            to="/settings/models/$provider"
            params={{ provider: provider.name }}
            className="block truncate outline-none after:absolute after:inset-0 after:rounded-xl focus-visible:after:ring-2 focus-visible:after:ring-ring"
          >
            {name}
          </Link>
        </h3>
        {toggle && <div className="relative z-10 shrink-0">{toggle}</div>}
      </header>
      <div className="flex flex-1 flex-col justify-between gap-2.5 px-4 py-3">
        <p className="truncate text-xs text-muted-foreground">
          {parts.length > 0 ? parts.join(" · ") : "\u00A0"}
        </p>
        <div className="flex items-center justify-between gap-2">
          <Badge variant={status.tone}>{status.label}</Badge>
        </div>
        {error ? <ErrorAlert error={error} /> : null}
      </div>
    </article>
  )
}

function SubscriptionCard({
  subscription,
  gateway,
}: {
  subscription: Subscription
  gateway: GatewayModel[]
}) {
  const { provider, accounts } = subscription
  const { masked } = usePrivacyMask()
  const refresh = useRefreshAccounts()
  const state = subscriptionState(accounts)
  const on = inUse(accounts)
  const rows = modelRowsOf(provider, gateway)
  const id = `card-use-${provider.name}`
  const cred =
    accounts.length === 1
      ? formatAccountLabel(accounts[0]!.label, masked)
      : credentialLine(accounts)

  const change = useMutation({
    mutationFn: async (next: boolean) => {
      const others = accounts.filter((account) => (account.status === "active") !== next)

      await Promise.all(
        others.map((account) =>
          (next ? enableAccount : disableAccount)({ path: { account_id: account.id } }),
        ),
      )
    },
    onSettled: refresh,
    onSuccess: (_, next) =>
      said(
        next
          ? `${subscription.name}'s accounts are in use`
          : `${subscription.name}'s accounts are out of use`,
      ),
  })

  return (
    <ProviderCard
      provider={provider}
      name={subscription.name}
      meta={[cred, modelsText(rows)]}
      status={state}
      attention={needsFix(accounts)}
      dimmed={accounts.length > 0 && !on && !needsFix(accounts)}
      error={change.error}
      toggle={
        accounts.length > 0 ? (
          <Switch
            id={id}
            size="sm"
            aria-label={`In use: ${subscription.name}`}
            checked={on}
            disabled={change.isPending}
            onClick={(event) => event.stopPropagation()}
            onCheckedChange={(next) => change.mutate(next)}
          />
        ) : undefined
      }
    />
  )
}

function FreeProviderCard({ provider, gateway }: { provider: Provider; gateway: GatewayModel[] }) {
  const rows = modelRowsOf(provider, gateway)

  return (
    <ProviderCard
      provider={provider}
      name={providerDisplayName(provider)}
      meta={["No account, no key", modelsText(rows)]}
      status={{ label: "Free", tone: "success" }}
    />
  )
}

function ApiProviderCard({ provider, gateway }: { provider: Provider; gateway: GatewayModel[] }) {
  const rows = modelRowsOf(provider, gateway)

  return (
    <ProviderCard
      provider={provider}
      name={provider.name}
      meta={[provider.api_key_ref, modelsText(rows)]}
      status={apiProviderState(provider)}
    />
  )
}

// NoSubscription is the page with nothing signed in: Empty, as Vault and Repositories say it (after t3code's
// empty.tsx), with the command that signs one in as code that copies, the CodeBlock primitive.
function NoSubscription() {
  const command = "hypomnema accounts login claude"

  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <Users />
        </EmptyMedia>
        <EmptyTitle>No subscriptions yet</EmptyTitle>
        <EmptyDescription>Sign one in from a terminal on the control plane.</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <CodeBlock size="sm">
          <CodeBlockActions>
            <CodeBlockCopyButton value={command} />
          </CodeBlockActions>
          <CodeBlockContent>{command}</CodeBlockContent>
        </CodeBlock>
      </EmptyContent>
    </Empty>
  )
}

// EgressPool is the nodes the pool may use (issue #1825): a node the owner leaves out takes no provider's egress,
// and its accounts are rebound to another.
function EgressPool() {
  const egress = useGatewayEgress()
  const change = useSetNodeEgress()
  const nodes = egress.data?.nodes ?? []

  return (
    <SettingsSection
      id="egress-pool"
      icon={Network}
      title="Egress pool"
      note="Machines a provider's requests may leave through. A node left out is passed over, and its accounts are rebound."
    >
      {nodes.length === 0 ? (
        <p className="text-sm text-muted-foreground">No machine is paired yet.</p>
      ) : (
        <ul className="flex flex-col divide-y overflow-hidden rounded-xl border bg-card">
          {nodes.map((node) => (
            <li key={node.id} className="flex items-center justify-between gap-3 px-3 py-2.5">
              <span className="flex min-w-0 flex-col">
                <span className="truncate text-sm font-medium">{node.name}</span>
                <span className="text-xs text-muted-foreground">
                  {node.connected ? "Connected" : "Offline"} · {node.bound} accounts
                </span>
              </span>
              <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
                <label
                  htmlFor={`egress-node-${node.id}`}
                  className="inline-flex items-center gap-1"
                >
                  In pool
                </label>
                <Switch
                  id={`egress-node-${node.id}`}
                  size="sm"
                  checked={node.in_pool}
                  disabled={change.isPending}
                  onCheckedChange={(next) => change.mutate({ nodeId: node.id, enabled: next })}
                />
              </span>
            </li>
          ))}
        </ul>
      )}
      <ErrorAlert error={egress.error ?? change.error} />
    </SettingsSection>
  )
}
