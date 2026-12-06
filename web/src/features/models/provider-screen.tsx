import { useMutation } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  ArrowDown,
  ArrowLeft,
  ArrowUp,
  Box,
  CalendarDays,
  CalendarPlus,
  Crown,
  ExternalLink,
  Globe,
  Hourglass,
  KeyRound,
  Mail,
  MonitorSmartphone,
  Network,
  Play,
  Plus,
  Power,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  Timer,
  Trash2,
  TriangleAlert,
  Users,
  type LucideIcon,
} from "lucide-react"
import { useState, type ReactNode } from "react"

import "@/api/client"
import {
  checkAccountWorkspace,
  disableAccount,
  enableAccount,
  endAccountUsageLimit,
  moveAccount,
  redeemAccountLimitReset,
  removeAccount,
} from "@/api/generated/sdk.gen"
import type {
  Account,
  AccountLimits,
  AccountLimitResetGrant,
  AccountLimitResets,
  GatewayModel,
  Provider,
} from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import { Switch } from "@/components/ui/switch"
import { ProviderMark } from "@/components/icons/model-mark"
import { Meter } from "@/components/meter"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { DetailSkeleton } from "@/components/screen-skeleton"
import { SettingsPage, SettingsSection } from "@/components/settings-page"
import { usePrivacyMask } from "@/hooks/use-privacy"
import { formatAccountLabel } from "@/lib/privacy"
import { said } from "@/lib/said"
import { since } from "@/lib/time"

import { AccountSignInDialog, type SignInRuntime } from "./account-sign-in"
import { DiscoverModelsDialog } from "./discover-models-dialog"
import { EditApiProviderDialog } from "./edit-api-provider"
import { PrivacyToggle } from "./privacy-toggle"
import {
  accountRefused,
  accountState,
  apiProviderState,
  apiProvidersOf,
  freeProvidersOf,
  inUse,
  lifetime,
  limitsWhy,
  providerDisplayName,
  resetLabel,
  subscriptionState,
  subscriptionsOf,
  tryDue,
  type Subscription,
  type Tone,
  until,
  usageLimitRest,
  workspaceGroups,
  workspaceOff,
  workspaceWords,
  type WorkspaceGroup,
} from "./models-state"
import { ProviderModels } from "./provider-models"
import { modelRowsOf, modelsText } from "./provider-models-state"
import {
  useAccountLimits,
  useAccounts,
  useBindAccountEgress,
  useDeleteProvider,
  useGatewayEgress,
  useGatewayModels,
  useProviders,
  useRefreshAccounts,
  useRefreshLimits,
  useRereadLimits,
  useSetAntigravityMode,
  useSetProviderEgress,
  useShowLimits,
  useTestAccountEgress,
} from "./use-models"

// ProviderScreen is one provider's dedicated detail page (/settings/models/$provider, issue #1971), following
// 9router-go's ProviderDetailView.svelte (back link, provider header with toggle, connections/access, and models)
// and Hypomnema's Settings child-route pattern (SkillScreen).
export function ProviderScreen({ name }: { name: string }) {
  const accounts = useAccounts()
  const providers = useProviders()
  const gatewayModels = useGatewayModels()

  const loading = accounts.isPending || providers.isPending
  const error = accounts.error ?? providers.error ?? gatewayModels.error
  const allProviders = providers.data ?? []
  const allAccounts = accounts.data ?? []
  const gateway = gatewayModels.data ?? []

  if (loading) {
    return (
      <SettingsPage title={name} wide>
        <Back />
        <DetailSkeleton />
      </SettingsPage>
    )
  }

  if (error) {
    return (
      <SettingsPage title={name} wide>
        <Back />
        <ErrorAlert error={error} />
      </SettingsPage>
    )
  }

  const subscription = subscriptionsOf(allProviders, allAccounts).find(
    (s) => s.provider.name === name,
  )
  if (subscription) {
    return <SubscriptionDetail subscription={subscription} gateway={gateway} />
  }

  const free = freeProvidersOf(allProviders).find((p) => p.name === name)
  if (free) {
    return <FreeProviderDetail provider={free} gateway={gateway} />
  }

  const api = apiProvidersOf(allProviders).find((p) => p.name === name)
  if (api) {
    return <ApiProviderDetail provider={api} gateway={gateway} />
  }

  return (
    <SettingsPage title={name} wide>
      <Back />
      <p className="py-10 text-center text-sm text-muted-foreground">
        This provider could not be found.
      </p>
    </SettingsPage>
  )
}

function Back() {
  return (
    <Link
      to="/settings/models"
      className="-mt-1 inline-flex w-fit items-center gap-1.5 text-sm text-muted-foreground hover:text-foreground"
    >
      <ArrowLeft className="size-4" aria-hidden />
      Models
    </Link>
  )
}

function SubscriptionDetail({
  subscription,
  gateway,
}: {
  subscription: Subscription
  gateway: GatewayModel[]
}) {
  const { provider, accounts } = subscription
  const refresh = useRefreshAccounts()
  const state = subscriptionState(accounts)
  const on = inUse(accounts)
  const id = `use-${provider.name}`
  const groups = workspaceGroups(accounts)
  const serving = accounts.filter((account) => !workspaceOff(account))
  const rows = modelRowsOf(provider, gateway)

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

  const row = (account: Account) => {
    const index = accounts.indexOf(account)

    return (
      <AccountRow
        key={account.id}
        account={account}
        order={index + 1}
        last={index === accounts.length - 1}
        subscription={subscription}
      />
    )
  }

  return (
    <SettingsPage
      title={subscription.name}
      wide
      description={subscription.account}
      actions={
        <>
          <PrivacyToggle />
          <AccountSignInDialog
            runtime={subscription.runtime as SignInRuntime}
            name={subscription.name}
            trigger={
              <Button variant="outline" size="sm">
                <Plus data-icon="inline-start" />
                Add account
              </Button>
            }
          />
          {accounts.length > 0 && (
            <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <label htmlFor={id} className="inline-flex items-center gap-1">
                <Power className="size-3" aria-hidden />
                In use
              </label>
              <Switch
                id={id}
                size="sm"
                checked={on}
                disabled={change.isPending}
                onCheckedChange={(next) => change.mutate(next)}
              />
            </span>
          )}
        </>
      }
    >
      <div className="flex flex-wrap items-center gap-2.5">
        <Back />
        <ProviderMark kind={provider.kind} className="size-5 shrink-0" />
        <Badge variant={state.tone}>{state.label}</Badge>
      </div>

      <ErrorAlert error={change.error} />

      <SettingsSection
        id="access"
        icon={Users}
        title="Accounts"
        note="The gateway uses the first account in order that is in use and not resting."
      >
        <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
          <EgressControl provider={provider} />
          <AntigravityModeControl provider={provider} />
        </div>
        {groups.map((group) => (
          <WorkspaceGroupBox key={group.workspace} group={group}>
            {group.accounts.map((account) => row(account))}
          </WorkspaceGroupBox>
        ))}
        {serving.length > 0 && <ItemGroup>{serving.map((account) => row(account))}</ItemGroup>}
        {accounts.length === 0 && (
          <p className="text-sm text-muted-foreground">
            No accounts yet. Use Add account above to sign one in.
          </p>
        )}
      </SettingsSection>

      {rows.length > 0 && (
        <SettingsSection id="models" icon={Box} title="Models" note={modelsText(rows)}>
          <ProviderModels provider={provider} rows={rows} />
        </SettingsSection>
      )}
    </SettingsPage>
  )
}

function FreeProviderDetail({
  provider,
  gateway,
}: {
  provider: Provider
  gateway: GatewayModel[]
}) {
  const rows = modelRowsOf(provider, gateway)
  const displayName = providerDisplayName(provider)

  return (
    <SettingsPage
      title={displayName}
      wide
      description="Free models, served by the gateway with no account and no key."
    >
      <div className="flex flex-wrap items-center gap-2.5">
        <Back />
        <ProviderMark kind={provider.kind} className="size-5 shrink-0" />
        <Badge variant="success">Free</Badge>
      </div>

      <SettingsSection id="access" icon={KeyRound} title="Access" note="No account, no key.">
        <EgressControl provider={provider} />
      </SettingsSection>

      {rows.length > 0 && (
        <SettingsSection id="models" icon={Box} title="Models" note={modelsText(rows)}>
          <ProviderModels provider={provider} rows={rows} />
        </SettingsSection>
      )}
    </SettingsPage>
  )
}

function ApiProviderDetail({ provider, gateway }: { provider: Provider; gateway: GatewayModel[] }) {
  const navigate = useNavigate()
  const removeProvider = useDeleteProvider()
  const rows = modelRowsOf(provider, gateway)
  const state = apiProviderState(provider)
  const kindLabel =
    provider.kind === "anthropic"
      ? "Anthropic API"
      : provider.kind === "anthropic_compatible"
        ? "Anthropic-compatible API"
        : "OpenAI-compatible API"
  const customHeaderEntries = Object.entries(provider.custom_headers ?? {})

  return (
    <SettingsPage
      title={provider.name}
      wide
      description={kindLabel}
      actions={
        <div className="flex flex-wrap items-center gap-2">
          <DiscoverModelsDialog provider={provider} />
          <EditApiProviderDialog provider={provider} />
          <ConfirmDialog
            trigger={
              <Button variant="outline" size="sm" aria-label={`Delete ${provider.name}`}>
                <Trash2 data-icon="inline-start" />
                Delete
              </Button>
            }
            title={`Delete ${provider.name}?`}
            consequence="This removes the provider and its models. If a bot, chat, profile, or gateway model still references it, deletion will be refused."
            action="Delete provider"
            run={() => removeProvider.mutateAsync(provider.name)}
            onDone={() => navigate({ to: "/settings/models" })}
            done={`${provider.name} was deleted`}
          />
        </div>
      }
    >
      <div className="flex flex-wrap items-center gap-2.5">
        <Back />
        <ProviderMark kind={provider.kind} className="size-5 shrink-0" />
        <Badge variant={state.tone}>{state.label}</Badge>
        {provider.kind === "openai_compatible" && provider.api_type === "responses" && (
          <Badge variant="outline">Responses API</Badge>
        )}
      </div>

      <SettingsSection
        id="access"
        icon={KeyRound}
        title="Access"
        note="Endpoint, Vault key reference, and outbound header overrides. The key value stays in the Vault."
      >
        <ItemGroup>
          {provider.base_url && (
            <Item variant="muted" size="sm">
              <ItemContent>
                <ItemTitle>
                  <Globe className="size-3.5 text-muted-foreground" aria-hidden />
                  Endpoint
                  <span className="font-mono text-xs font-normal text-muted-foreground">
                    {provider.base_url}
                  </span>
                </ItemTitle>
              </ItemContent>
            </Item>
          )}
          <Item variant="muted" size="sm">
            <ItemContent>
              <ItemTitle>
                <KeyRound className="size-3.5 text-muted-foreground" aria-hidden />
                API key
                <span className="font-mono text-xs font-normal text-muted-foreground">
                  {provider.api_key_ref || "Not set"}
                </span>
              </ItemTitle>
            </ItemContent>
          </Item>
          {customHeaderEntries.length > 0 && (
            <Item variant="muted" size="sm">
              <ItemContent>
                <ItemTitle>
                  Custom headers
                  <span className="font-mono text-xs font-normal text-muted-foreground">
                    {customHeaderEntries.map(([k]) => k).join(", ")}
                  </span>
                </ItemTitle>
              </ItemContent>
            </Item>
          )}
        </ItemGroup>
      </SettingsSection>

      {rows.length > 0 && (
        <SettingsSection id="models" icon={Box} title="Models" note={modelsText(rows)}>
          <ProviderModels provider={provider} rows={rows} />
        </SettingsSection>
      )}
    </SettingsPage>
  )
}

// WorkspaceGroupBox is the accounts of one ChatGPT workspace OpenAI deactivated (issue #1414): what happened, what the
// owner can do, and "Check again", which reads the limits of one of them once and shows the answer without turning
// any on.
function WorkspaceGroupBox({ group, children }: { group: WorkspaceGroup; children: ReactNode }) {
  const check = useMutation({
    mutationFn: async () => {
      const answer = await checkAccountWorkspace({
        path: { account_id: group.accounts[0]!.id },
        throwOnError: true,
      })

      return answer.data
    },
  })
  const count = group.accounts.length

  return (
    <section
      className="flex flex-col gap-2 rounded-lg border border-destructive/40 p-2"
      aria-label={`${workspaceWords.label}: ${count === 1 ? "1 account" : `${count} accounts`}`}
      data-testid="workspace-group"
    >
      <div className="flex flex-col gap-1 px-1 text-xs">
        <p className="flex items-center gap-1.5 font-medium text-destructive">
          <ShieldAlert className="size-3.5 shrink-0" aria-hidden />
          {workspaceWords.label}
        </p>
        <p className="text-muted-foreground">
          {workspaceWords.action}.{" "}
          {count === 1 ? "This account is" : `These ${count} accounts share the workspace and are`}{" "}
          out of use{group.at ? ` since ${until(group.at)}` : ""} until you turn{" "}
          {count === 1 ? "it" : "them"} on: nothing turns {count === 1 ? "it" : "them"} on by
          itself, and adding credits or using a limit reset does not help.
        </p>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            size="xs"
            focusableWhenDisabled={check.isPending}
            disabled={check.isPending}
            onClick={() => check.mutate()}
          >
            <RefreshCw
              data-icon="inline-start"
              className={check.isPending ? "animate-spin" : undefined}
            />
            Check again
          </Button>
          {check.data && <CheckAnswer answer={check.data} />}
        </div>
        <ErrorAlert error={check.error} />
      </div>
      <ItemGroup>{children}</ItemGroup>
    </section>
  )
}

function CheckAnswer({ answer }: { answer: AccountLimits }) {
  const text =
    answer.unavailable === "workspace_deactivated"
      ? "ChatGPT still refuses this workspace."
      : answer.unavailable === undefined && answer.windows.length > 0
        ? "ChatGPT answers for this workspace again. The accounts stay off until you turn them on."
        : (answer.detail ?? "The check did not get an answer.")

  return (
    <output className="text-muted-foreground" data-testid="workspace-check">
      {text}
    </output>
  )
}

const keyRuntimes = ["opencode_go", "openrouter", "qoder"]

function AccountRow({
  account,
  order,
  last,
  subscription: owner,
}: {
  account: Account
  order: number
  last: boolean
  subscription: Subscription
}) {
  const { masked } = usePrivacyMask()
  const refresh = useRefreshAccounts()
  const subscription = owner.name
  const state = accountState(account)
  const displayLabel = formatAccountLabel(account.label, masked)
  const displayEmail = account.email ? formatAccountLabel(account.email, masked) : undefined

  const move = useMutation({
    mutationFn: (direction: "up" | "down") =>
      moveAccount({ path: { account_id: account.id }, body: { direction } }),
    onSuccess: refresh,
  })
  const here = account.sign_in !== undefined
  const id = `use-${account.id}`

  const change = useMutation({
    mutationFn: (next: boolean) =>
      (next ? enableAccount : disableAccount)({ path: { account_id: account.id } }),
    onSuccess: async (_, next) => {
      await refresh()
      said(next ? `${account.label} is in use` : `${account.label} is out of use`)
    },
  })

  return (
    <div className={account.status === "disabled" && !account.off_code ? "opacity-70" : undefined}>
      <Item variant="muted" size="sm" aria-label={`${subscription} account ${account.label}`}>
        <span className="flex items-center gap-0.5 self-start">
          <span
            className="pe-0.5 text-xs text-muted-foreground tabular-nums"
            title="The gateway tries the accounts in this order"
          >
            #{order}
          </span>
          <Button
            variant="ghost"
            size="icon-xs"
            aria-label={`Move ${account.label} up`}
            title="Try this account earlier"
            focusableWhenDisabled={move.isPending}
            disabled={order === 1 || move.isPending}
            onClick={() => move.mutate("up")}
          >
            <ArrowUp />
          </Button>
          <Button
            variant="ghost"
            size="icon-xs"
            aria-label={`Move ${account.label} down`}
            title="Try this account later"
            focusableWhenDisabled={move.isPending}
            disabled={last || move.isPending}
            onClick={() => move.mutate("down")}
          >
            <ArrowDown />
          </Button>
        </span>
        <ItemContent>
          <ItemTitle>
            {displayLabel}
            {displayEmail && account.email !== account.label && (
              <span className="inline-flex items-center gap-1 font-normal text-muted-foreground">
                <Mail className="size-3" aria-hidden />
                {displayEmail}
              </span>
            )}
          </ItemTitle>
          <ItemDescription>
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
              {state && (
                <Badge variant={state.tone} title={state.why}>
                  <StateIcon tone={state.tone} />
                  {state.label}
                </Badge>
              )}
              {account.plan && <Fact icon={Crown}>{planName(account.plan)}</Fact>}
              <Fact icon={here ? KeyRound : MonitorSmartphone}>
                {here ? "Signed in here" : "Signed in on a machine"}
              </Fact>
              <span title={new Date(account.created_at).toLocaleString()}>
                <Fact icon={CalendarPlus}>Added {until(account.created_at)}</Fact>
              </span>
            </span>
          </ItemDescription>
          <OffNote account={account} />
          <AccountEgress account={account} provider={owner.provider.name} />
          {state?.action && account.cooling_until && (
            <RestAction action={state.action} until={account.cooling_until} />
          )}
          <VerificationNote account={account} />
          <AppealNote account={account} />
          <LimitBars account={account} />
          <ErrorAlert error={change.error ?? move.error} />
        </ItemContent>
        <div className="shrink-0 self-start">
          <ItemActions>
            <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <label htmlFor={id} className="inline-flex items-center gap-1 whitespace-nowrap">
                <Power className="size-3" aria-hidden />
                In use
              </label>
              <Switch
                id={id}
                size="sm"
                checked={account.status === "active"}
                disabled={change.isPending}
                onCheckedChange={(next) => change.mutate(next)}
              />
            </span>
            {here && !keyRuntimes.includes(owner.runtime) && (
              <AccountSignInDialog
                runtime={owner.runtime as SignInRuntime}
                name={subscription}
                account={account}
                trigger={
                  <Button variant="ghost" size="sm" aria-label={`Sign ${account.label} in again`}>
                    <RefreshCw data-icon="inline-start" />
                    Sign in again
                  </Button>
                }
              />
            )}
            {here && (
              <ConfirmDialog
                trigger={
                  <Button variant="ghost" size="sm" aria-label={`Remove ${account.label}`}>
                    <Trash2 data-icon="inline-start" />
                    Remove
                  </Button>
                }
                title={`Remove ${displayLabel}${displayEmail ? ` (${displayEmail})` : ""}?`}
                consequence={`Its sign-in is deleted from Hypomnema. Work that runs under it now ends with an error; later work uses the next ${subscription} account.`}
                action="Remove"
                run={() => removeAccount({ path: { account_id: account.id } })}
                onDone={refresh}
                done={`${account.label} was removed`}
              />
            )}
          </ItemActions>
        </div>
      </Item>
    </div>
  )
}

function EgressControl({ provider }: { provider: Provider }) {
  const egress = useGatewayEgress()
  const change = useSetProviderEgress()
  const enabled = egress.data?.providers.find((p) => p.provider === provider.name)?.enabled ?? false
  const id = `egress-${provider.name}`

  return (
    <div
      className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"
      data-testid="egress-control"
    >
      <label htmlFor={id} className="inline-flex items-center gap-1.5 whitespace-nowrap">
        <Network className="size-3" aria-hidden />
        Egress pool
      </label>
      <Switch
        id={id}
        size="sm"
        checked={enabled}
        disabled={change.isPending}
        onCheckedChange={(next) => change.mutate({ provider: provider.name, enabled: next })}
      />
      <ErrorAlert error={change.error} />
    </div>
  )
}

function AntigravityModeControl({ provider }: { provider: Provider }) {
  const egress = useGatewayEgress()
  const change = useSetAntigravityMode()
  const mode = egress.data?.providers.find((p) => p.provider === provider.name)?.antigravity_mode

  if (!mode) return null

  return (
    <div
      className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"
      data-testid="antigravity-mode"
    >
      <label htmlFor={`antigravity-mode-${provider.name}`} className="whitespace-nowrap">
        Served by
      </label>
      <select
        id={`antigravity-mode-${provider.name}`}
        className="h-7 rounded-md border bg-transparent px-2 text-xs"
        value={mode}
        disabled={change.isPending}
        onChange={(event) =>
          change.mutate({
            provider: provider.name,
            mode: event.target.value === "direct" ? "direct" : "agy",
          })
        }
      >
        <option value="agy">agy on the nodes</option>
        <option value="direct">Direct from the control plane</option>
      </select>
      <ErrorAlert error={change.error} />
    </div>
  )
}

export function AccountEgress({ account, provider }: { account: Account; provider: string }) {
  const egress = useGatewayEgress()
  // In agy mode an account's turns run on any pool node (issue #1867), so the sticky binding does not apply.
  const agy =
    egress.data?.providers.find((p) => p.provider === provider)?.antigravity_mode === "agy"
  const bind = useBindAccountEgress()
  const test = useTestAccountEgress()
  const nodes = egress.data?.nodes ?? []
  const node = nodes.find((n) => n.id === account.egress_node_id)
  const answer = test.data?.data

  return (
    <span
      className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground"
      data-testid="account-egress"
    >
      <span className="inline-flex items-center gap-1 whitespace-nowrap">
        <Network className="size-3" aria-hidden />
        {agy ? (
          "Egress: runs on the pool's nodes"
        ) : (
          <>
            Egress: {node?.name ?? "direct"}
            {account.egress_pinned && " (fixed)"}
          </>
        )}
      </span>
      <select
        aria-label={`Egress node of ${account.label}`}
        className="h-7 rounded-md border bg-transparent px-2 text-xs"
        value={account.egress_node_id ?? ""}
        disabled={bind.isPending}
        onChange={(event) => bind.mutate({ accountId: account.id, nodeId: event.target.value })}
      >
        <option value="">Automatic</option>
        {nodes
          .filter((n) => n.in_pool && (n.active || n.connected))
          .map((n) => (
            <option key={n.id} value={n.id}>
              {n.name}
            </option>
          ))}
      </select>
      <Button
        variant="ghost"
        size="xs"
        disabled={test.isPending}
        onClick={() => test.mutate(account.id)}
      >
        Test egress
      </Button>
      {answer && <span className="tabular-nums">IP {answer.ip}</span>}
      <ErrorAlert error={bind.error ?? test.error} />
    </span>
  )
}

function OffNote({ account }: { account: Account }) {
  if (!account.off_code || !account.off_at) return null

  return (
    <div className="flex flex-col gap-0.5 text-xs text-muted-foreground" data-testid="account-off">
      <p className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="text-destructive">Off since {until(account.off_at)}</span>
        <Fact icon={Hourglass}>Lived {lifetime(account.created_at, account.off_at)}</Fact>
      </p>
      {accountRefused(account) && account.off_reason && (
        <p className="break-words">{account.off_reason}</p>
      )}
    </div>
  )
}

function RestAction({ action, until: iso }: { action: string; until: string }) {
  return (
    <p className="text-xs text-muted-foreground" data-testid="rest-action">
      <TriangleAlert
        className="me-1 inline size-3 shrink-0 align-[-0.125rem] text-destructive"
        aria-hidden
      />
      <span className="font-medium text-foreground">{action}</span>: the gateway passes it over
      until {until(iso)}, as asking it sooner changes nothing.
    </p>
  )
}

function VerificationNote({ account }: { account: Account }) {
  const verification = account.verification
  if (!verification) return null

  return (
    <p
      className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground"
      data-testid="verification"
    >
      <span>
        <ShieldAlert
          className="me-1 inline size-3 shrink-0 align-[-0.125rem] text-destructive"
          aria-hidden
        />
        Google asked to verify it {since(verification.asked_at)}.{" "}
        {tryDue(verification)
          ? "The next request tries it again."
          : `Next retry ${until(verification.next_try_at)}.`}
      </span>
      {verification.url && <VerifyButton label={account.label} url={verification.url} />}
    </p>
  )
}

function AppealNote({ account }: { account: Account }) {
  if (!account.appeal_url) return null

  return (
    <p
      className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground"
      data-testid="appeal"
    >
      <span>
        <TriangleAlert
          className="me-1 inline size-3 shrink-0 align-[-0.125rem] text-destructive"
          aria-hidden
        />
        Google suspended it for its terms.
      </span>
      <AppealButton label={account.label} url={account.appeal_url} />
    </p>
  )
}

function AppealButton({ label, url }: { label: string; url: string }) {
  return (
    <Button
      variant="outline"
      size="xs"
      nativeButton={false}
      render={
        <a
          href={url}
          target="_blank"
          rel="noreferrer noopener"
          aria-label={`Appeal ${label} to Google`}
        />
      }
    >
      <ExternalLink data-icon="inline-start" />
      Appeal
    </Button>
  )
}

function VerifyButton({ label, url }: { label: string; url: string }) {
  return (
    <Button
      variant="outline"
      size="xs"
      nativeButton={false}
      render={
        <a
          href={url}
          target="_blank"
          rel="noreferrer noopener"
          aria-label={`Verify ${label} with Google`}
        />
      }
    >
      <ExternalLink data-icon="inline-start" />
      Verify
    </Button>
  )
}

function LimitBars({ account }: { account: Account }) {
  const limits = useAccountLimits(account.id, account.sign_in === "active")
  const refresh = useRefreshLimits(account.id)
  const data = limits.data

  if (!data || data.unavailable === "not_given" || data.unavailable === "sign_in") return null
  if (data.unavailable === "verification" && account.verification) return null

  const again = (
    <Button
      variant="ghost"
      size="icon-xs"
      aria-label={`Read the limits of ${account.label} again`}
      title="Read the limits again"
      focusableWhenDisabled={refresh.isPending}
      disabled={refresh.isPending}
      onClick={() => refresh.mutate()}
    >
      <RefreshCw className={refresh.isPending ? "animate-spin" : undefined} />
    </Button>
  )

  const why = limitsWhy(data)
  const off = workspaceOff(account)
  const readAgain = off ? null : again

  if (data.windows.length === 0) {
    const unavailable = (
      <p
        className="flex items-center gap-1.5 text-xs text-muted-foreground"
        title={data.detail}
        data-testid="limits-unavailable"
      >
        <TriangleAlert className="size-3 shrink-0" aria-hidden />
        {limitsWhy(data)}
        {data.verification_url ? (
          <VerifyButton label={account.label} url={data.verification_url} />
        ) : (
          readAgain
        )}
      </p>
    )
    if (!usageLimitRest(account)) return unavailable

    return (
      <div className="flex flex-col gap-1 text-xs">
        {unavailable}
        <UseAgain account={account} />
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-1 pt-0.5 text-xs" data-testid="limits">
      {data.windows.map((window) => {
        const reset = resetLabel(window.resets_at)
        return (
          <div
            key={window.name}
            className="grid max-w-lg grid-cols-1 items-center gap-x-2 gap-y-1 sm:grid-cols-[10.5rem_minmax(0,1fr)] sm:gap-y-0"
          >
            <span className="inline-flex items-center gap-1 text-muted-foreground">
              {window.name.startsWith("week") ? (
                <CalendarDays className="size-3 shrink-0" aria-hidden />
              ) : (
                <Timer className="size-3 shrink-0" aria-hidden />
              )}
              <span className="truncate">{windowName(window.name)}</span>
            </span>
            <Meter
              label={`${windowName(window.name)} used by ${account.label}`}
              value={window.used_percent}
              connected={account.status === "active"}
              title={`${Math.round(100 - window.used_percent)}% left`}
            />
            {reset && (
              <span className="whitespace-nowrap text-muted-foreground sm:col-start-2">
                {reset}
              </span>
            )}
          </div>
        )
      })}
      {data.resets && !off && <LimitResets account={account} resets={data.resets} />}
      {usageLimitRest(account) && <UseAgain account={account} />}
      <p className="flex items-center gap-1 text-2xs text-muted-foreground">
        {data.read_at ? `Used, read ${since(data.read_at)}` : "Used"}
        {readAgain}
      </p>
      {why && (
        <p
          className="flex items-start gap-1 text-2xs text-muted-foreground"
          title={data.detail}
          data-testid="limits-stale"
        >
          <TriangleAlert className="mt-px size-3 shrink-0" aria-hidden />
          {why}
        </p>
      )}
    </div>
  )
}

function UseAgain({ account }: { account: Account }) {
  const refresh = useRefreshAccounts()
  const reread = useRereadLimits()

  const end = useMutation({
    mutationFn: () => endAccountUsageLimit({ path: { account_id: account.id } }),
    onSuccess: async () => {
      await refresh()
      said(`${account.label} is in use again`)
    },
    onSettled: () => reread(account.id),
  })

  return (
    <div className="flex flex-col gap-1" data-testid="use-again">
      <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-1 text-muted-foreground">
        Quota back at the vendor?
        <Button
          variant="outline"
          size="xs"
          aria-label={`Use ${account.label} again now`}
          title="Reads the limits again, and uses the account now if every window has quota left"
          focusableWhenDisabled={end.isPending}
          disabled={end.isPending}
          onClick={() => end.mutate()}
        >
          <Play data-icon="inline-start" />
          Use again now
        </Button>
      </span>
      <ErrorAlert error={end.error} />
    </div>
  )
}

function LimitResets({ account, resets }: { account: Account; resets: AccountLimitResets }) {
  return (
    <div className="flex flex-col gap-1 text-xs text-muted-foreground" data-testid="limit-resets">
      <span className="inline-flex items-center gap-1">
        <RotateCcw className="size-3 shrink-0" aria-hidden />
        {resets.available === 1 ? "1 limit reset left" : `${resets.available} limit resets left`}
      </span>
      {resets.grants.map((grant) => (
        <ResetGrant key={grant.id} account={account} grant={grant} />
      ))}
    </div>
  )
}

function ResetGrant({ account, grant }: { account: Account; grant: AccountLimitResetGrant }) {
  const show = useShowLimits(account.id)
  const refresh = useRefreshAccounts()
  const [requestId, setRequestId] = useState(() => crypto.randomUUID())
  const name = grantName(grant)
  const clears = grant.clears.map(windowName).join(", ")

  return (
    <p className="flex flex-wrap items-center gap-x-2 gap-y-1 pl-4" data-testid="reset-grant">
      <span>
        <span className="text-foreground">{name}</span>
        {` · ${grant.available} left`}
        {clears && ` · starts ${clears} again`}
        {grant.expires_at && ` · ends ${until(grant.expires_at)}`}
      </span>
      <ConfirmDialog
        trigger={
          <Button variant="outline" size="xs" aria-label={`Use ${name} of ${account.label}`}>
            Use
          </Button>
        }
        title={`Use ${name} of ${account.label}?`}
        consequence={`It starts ${clears || "the account's used-up limits"} again now. A reset that is used does not come back: ${
          grant.available === 1
            ? "this is the last of these"
            : `${grant.available - 1} of these will be left`
        }. If none of those limits is used up, the vendor refuses and nothing is spent.`}
        action="Use a reset"
        run={async () => {
          const after = await redeemAccountLimitReset({
            path: { account_id: account.id },
            body: { request_id: requestId, grant_id: grant.id },
          })

          show(after.data)
          await refresh()
        }}
        onDone={() => setRequestId(crypto.randomUUID())}
        done={`A limit reset of ${account.label} was used`}
      />
    </p>
  )
}

function grantName(grant: AccountLimitResetGrant) {
  if (grant.label) return grant.label
  if (grant.clears.some((w) => w.toLowerCase() === "week (fable)")) return "Fable reset"

  return "Limit reset"
}

function windowName(name: string) {
  return name.charAt(0).toUpperCase() + name.slice(1)
}

function StateIcon({ tone }: { tone: Tone }) {
  if (tone === "warning") return <Timer aria-hidden />
  if (tone === "outline") return <Power aria-hidden />

  return <TriangleAlert aria-hidden />
}

function planName(plan: string) {
  return plan.charAt(0).toUpperCase() + plan.slice(1)
}

function Fact({ icon: Icon, children }: { icon: LucideIcon; children: ReactNode }) {
  return (
    <span className="inline-flex items-center gap-1 whitespace-nowrap">
      <Icon className="size-3" aria-hidden />
      {children}
    </span>
  )
}
