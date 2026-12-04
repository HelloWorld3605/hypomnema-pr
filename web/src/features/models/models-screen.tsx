import { useMutation } from "@tanstack/react-query"
import {
  ArrowDown,
  ArrowUp,
  CalendarDays,
  CalendarPlus,
  ChevronDown,
  Crown,
  ExternalLink,
  Gift,
  Hourglass,
  KeyRound,
  Mail,
  MonitorSmartphone,
  Network,
  Play,
  Plug,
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
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
} from "@/components/ui/code-block"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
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
import { SettingsSection, SettingsPage } from "@/components/settings-page"
import { said } from "@/lib/said"
import { since } from "@/lib/time"

import { AccountSignInDialog, type SignInRuntime } from "./account-sign-in"
import {
  accountRefused,
  accountState,
  apiProvidersOf,
  credentialLine,
  inUse,
  lifetime,
  limitsWhy,
  needsFix,
  resetLabel,
  subscriptionState,
  subscriptionsOf,
  freeProvidersOf,
  freeProviders,
  tryDue,
  type Subscription,
  type Tone,
  until,
  workspaceGroups,
  workspaceOff,
  workspaceWords,
  type WorkspaceGroup,
  usageLimitRest,
} from "./models-state"
import { ProviderModels } from "./provider-models"
import { modelRowsOf, modelsText } from "./provider-models-state"
import {
  useAccountLimits,
  useAccounts,
  useBindAccountEgress,
  useGatewayEgress,
  useSetAntigravityMode,
  useSetNodeEgress,
  useSetProviderEgress,
  useTestAccountEgress,
  useGatewayModels,
  useProviders,
  useRefreshAccounts,
  useRefreshLimits,
  useRereadLimits,
  useShowLimits,
} from "./use-models"

// ModelsScreen is where the owner sees where models come from and looks after the accounts they are served
// from (issue #199). Each provider, a subscription or one reached with a key, is one row, closed, that says who it
// is, its account or how many, how many models and one status, as OpenClaw's model providers do
// (ui/src/pages/model-providers/provider-row.tsx:509-608, ProviderRow); open, its accounts come first and then its
// models (issue #1401), as 9router's provider page has its connections and its models (providers/[id]/page.js).
// Each model is listed once, inside the provider that serves it, with what the gateway tells a client of it; the
// section "Gateway models" listed them a second time until then.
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
      description="Where models come from: the subscriptions and providers the gateway serves agents from."
    >
      <ErrorAlert error={accounts.error ?? providers.error ?? gatewayModels.error} />
      {loading ? (
        <p className="py-10 text-center text-sm text-muted-foreground">Loading…</p>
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
              <ProviderList>
                {subscriptions.map((subscription) => (
                  <SubscriptionRow
                    key={subscription.provider.name}
                    subscription={subscription}
                    gateway={gateway}
                  />
                ))}
              </ProviderList>
            )}
          </SettingsSection>

          {free.length > 0 && (
            <SettingsSection
              id="free-providers"
              icon={Gift}
              title="Free providers"
              note="Served by the gateway with no account and no key."
            >
              <ProviderList>
                {free.map((provider) => (
                  <FreeProviderRow key={provider.name} provider={provider} gateway={gateway} />
                ))}
              </ProviderList>
            </SettingsSection>
          )}

          {apis.length > 0 && (
            <SettingsSection
              id="api-providers"
              icon={Plug}
              title="API providers"
              note="Providers reached with a key from the Vault."
            >
              <ProviderList>
                {apis.map((provider) => (
                  <ApiProviderRow key={provider.name} provider={provider} gateway={gateway} />
                ))}
              </ProviderList>
            </SettingsSection>
          )}

          <EgressPool />
        </>
      )}
    </SettingsPage>
  )
}

function ProviderList({ children }: { children: ReactNode }) {
  return (
    <ul className="flex flex-col divide-y overflow-hidden rounded-xl border bg-card">{children}</ul>
  )
}

// ProviderRow is one provider, closed by default, as OpenClaw's ProviderRow: its mark and name, one line of what it
// is signed in with and how many models it has, and one status. It starts open when a credential needs the owner
// (startsOpen); a click always wins, as OpenClaw's `expanded() ?? startsOpen()` (provider-row.tsx:558-568). A row
// opened for a fix stays open once it is fixed, until the owner closes it, so it does not fold away under the owner,
// as OpenClaw's stays open while its change's message shows (startsOpen's `message()`). The row's detail is mounted
// only while it is open, as OpenClaw's <Show when={open()}>, so a closed row reads no limits.
function ProviderRow({
  kind,
  name,
  meta,
  status,
  startsOpen,
  children,
}: {
  kind: string
  name: string
  meta: (string | undefined)[]
  status?: { label: string; tone: Tone }
  startsOpen: boolean
  children: ReactNode
}) {
  const [expanded, setExpanded] = useState<boolean>()
  const [neededFix, setNeededFix] = useState(startsOpen)
  if (startsOpen && !neededFix) setNeededFix(true)
  const open = expanded ?? neededFix
  const parts = meta.filter(Boolean)

  return (
    <li data-testid="provider-row" data-open={open || undefined}>
      <Collapsible open={open} onOpenChange={setExpanded}>
        {/* The row's head is a plain button that spans the row, as docked-work.tsx's trigger and OpenClaw's
            summary button are: its words wrap or truncate, which Button's do not. */}
        <CollapsibleTrigger
          render={
            <button
              type="button"
              aria-label={[name, ...parts, status?.label].filter(Boolean).join(", ")}
              className="flex w-full min-w-0 items-center gap-3 px-3 py-2.5 text-start outline-none hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
            />
          }
        >
          <ProviderMark kind={kind} className="size-6 shrink-0" />
          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span className="truncate text-sm font-medium">{name}</span>
            {parts.length > 0 && (
              <span className="truncate text-xs text-muted-foreground">{parts.join(" · ")}</span>
            )}
          </span>
          {status && <Badge variant={status.tone}>{status.label}</Badge>}
          <ChevronDown
            aria-hidden
            className="size-4 shrink-0 text-muted-foreground transition-transform [[data-panel-open]_&]:rotate-180"
          />
        </CollapsibleTrigger>
        <CollapsibleContent>
          <div className="flex flex-col gap-3 border-t px-3 pt-3 pb-3">{children}</div>
        </CollapsibleContent>
      </Collapsible>
    </li>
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

// SubscriptionRow is one subscription: closed, its accounts in one line, its models' count and whether it serves
// now; open, a switch for all its accounts at once (9router's card toggle, providers/page.js: it sets every
// connection of the provider), its accounts, and then the models it offers.
function SubscriptionRow({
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
  // The accounts of a deactivated workspace are shown together, each workspace a group (issue #1414); the others
  // as before. Each keeps its place in the order the gateway tries them.
  const groups = workspaceGroups(accounts)
  const serving = accounts.filter((account) => !workspaceOff(account))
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
  const rows = modelRowsOf(provider, gateway)

  const change = useMutation({
    mutationFn: async (next: boolean) => {
      // Only the accounts that are not as asked are changed.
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
    <ProviderRow
      kind={provider.kind}
      name={subscription.name}
      meta={[credentialLine(accounts), modelsText(rows)]}
      status={state}
      startsOpen={needsFix(accounts)}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">{subscription.account}</span>
        <span className="flex flex-wrap items-center justify-end gap-2">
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
        </span>
      </div>
      <ErrorAlert error={change.error} />
      <EgressControl provider={provider} />
      <AntigravityModeControl provider={provider} />
      {groups.map((group) => (
        <WorkspaceGroupBox key={group.workspace} group={group}>
          {group.accounts.map((account) => row(account))}
        </WorkspaceGroupBox>
      ))}
      {serving.length > 0 && <ItemGroup>{serving.map((account) => row(account))}</ItemGroup>}
      <ProviderModels provider={provider} rows={rows} />
    </ProviderRow>
  )
}

// WorkspaceGroupBox is the accounts of one ChatGPT workspace OpenAI deactivated (issue #1414): what happened, what the
// owner can do, and "Check again", which reads the limits of one of them once and shows the answer without turning
// any on. ChatGPT refuses every account of the workspace alike, and sub2api stops them together
// (openai_team_linked_error.go); only a workspace owner reactivates it (help.openai.com/en/articles/9101499). Neither
// "Add credits" nor a limit reset is offered: neither brings them back. The layout is inferred.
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

// CheckAnswer is what "Check again" read: ChatGPT still refuses the workspace, or answers for it again, which turns
// nothing on.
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

// AccountRow is one account: where it stands in the order, who it is, the one thing wrong with it, and what the
// owner can do: take it out of use, and remove it when it was signed in here.
// The runtimes whose account is a key the owner pastes: OpenCode Go (issue #854) and OpenRouter (issue #1216).
const keyRuntimes = ["opencode_go", "openrouter", "qoder"]

function AccountRow({
  account,
  order,
  last,
  subscription: owner,
}: {
  account: Account
  order: number
  // last: no account stands after it.
  last: boolean
  subscription: Subscription
}) {
  const refresh = useRefreshAccounts()
  const subscription = owner.name
  const state = accountState(account)

  // 9router moves a connection up and down the same way (providers/[id]/page.js).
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
    // An account the owner turned off is dimmed. One off for a cause only he ends (issues #1414, #1763) is not: its
    // badge already says so, and its off note, since when, how long it lived and the provider's words, keeps the
    // contrast small text needs (4.5:1, WCAG 1.4.3), which the card's opacity took away (review of PR #1768).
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
            {account.label}
            {/* An account named by its e-mail shows it once. */}
            {account.email && account.email !== account.label && (
              <span className="inline-flex items-center gap-1 font-normal text-muted-foreground">
                <Mail className="size-3" aria-hidden />
                {account.email}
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
              {/* When it was added (issue #1763), as sub2api's account list shows each one's created time. */}
              <span title={new Date(account.created_at).toLocaleString()}>
                <Fact icon={CalendarPlus}>Added {until(account.created_at)}</Fact>
              </span>
            </span>
          </ItemDescription>
          <OffNote account={account} />
          <AccountEgress account={account} provider={subscription} />
          {state?.action && account.cooling_until && (
            <RestAction action={state.action} until={account.cooling_until} />
          )}
          <VerificationNote account={account} />
          <AppealNote account={account} />
          <LimitBars account={account} />
          <ErrorAlert error={change.error ?? move.error} />
        </ItemContent>
        <div className="self-start">
          <ItemActions>
            <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <label htmlFor={id} className="inline-flex items-center gap-1">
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
            {/* A pasted key is not signed in again: a new key is a new account. */}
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
                title={`Remove ${account.label}${account.email ? ` (${account.email})` : ""}?`}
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

// EgressControl is one provider's egress-pool switch (issue #1825): off, its requests leave from the control plane;
// on, each subscription account is bound to a node and leaves through it.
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
      <label htmlFor={id} className="inline-flex items-center gap-1.5">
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

// AntigravityModeControl is how an Antigravity provider's turns are served (issue #1867): by the official agy CLI on
// the egress pool's nodes, the default, or by the control plane's direct call. Both use the same accounts, so the
// switch needs no new sign-in. Other providers have no mode and show nothing.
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
      <label htmlFor={`antigravity-mode-${provider.name}`}>Served by</label>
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

// AccountEgress says where one account's requests leave and lets the owner test it or fix it to a node (issue #1825).
// Automatic is the assignment the control plane makes: the node with the fewest accounts of the runtime.
function AccountEgress({ account, provider }: { account: Account; provider: string }) {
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
      <span className="inline-flex items-center gap-1">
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
          .filter((n) => n.in_pool)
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

// OffNote is an account taken out of use for a cause only the owner ends (issues #1414, #1763): since when, how long it
// served from when it was added, and, for one its provider refused for good, the provider's words, which a phone
// cannot read from the badge's title. The words are the owner's request (issue #1763, row 3).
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

// RestAction is what the owner does to end a rest that does not end by itself (issue #1335, row 4): a refused sign-in
// or spent credits. The gateway passes the account over for the usage wait, since asking it sooner changes nothing,
// as OpenClaw keeps a billing failure off (docs/research/2026-11-13-gateway-features.md:70-72).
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

// VerificationNote is an account Google wants verified (issue #822): when Google asked, when the gateway tries it
// again, and a button that opens Google's latest link, where the owner verifies it. opencode-antigravity-auth shows
// the link with the account (PR #338, "Shows verification URL in account details"); CLIProxyAPI#6182 asks for the
// same on its quota page. Signing in again, beside it, clears the mark.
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

// AppealNote is an account Google suspended for its terms (issue #1841): the link to appeal it is kept on the
// account and shown here, never in a log, as OmniRoute keeps the extracted verification link on the connection
// and CLIProxyAPI the appeal metadata on the quarantined credential.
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

// AppealButton opens Google's appeal page in a new tab.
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

// VerifyButton opens Google's link in a new tab: the verification is Google's page, signed in as the account.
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

// LimitBars are an account's limits: a meter a window with the part used and when it starts again, as the
// Machines page shows a machine's shares (components/meter.tsx, after Beszel) and as 9router's quota cards
// (usage/components/ProviderLimits), T3 Code's limits (usage/UsageLimits.tsx) and Orca's status bar do for a
// subscription. Only an account signed in here can be asked. An account with nothing to show has no bars, and a
// line says so when the reading failed; bars of an earlier reading say under when they were read why they were not
// read again (issue #1198); the button asks the vendor now.
// On a phone a bar goes under its name, and the time it starts again stays on one line (issue #242).
function LimitBars({ account }: { account: Account }) {
  const limits = useAccountLimits(account.id, account.sign_in === "active")
  const refresh = useRefreshLimits(account.id)
  const data = limits.data

  if (!data || data.unavailable === "not_given" || data.unavailable === "sign_in") return null
  // The verification note says it, with the link, when the account's list already has the mark.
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
  // An account of a deactivated workspace is not read again, and a reset brings it nothing (issue #1414).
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
            className="grid max-w-md grid-cols-1 items-center gap-x-2 gap-y-1 sm:grid-cols-[10.5rem_minmax(0,1fr)] sm:gap-y-0"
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

// UseAgain puts an account that rests on a used-up limit back in use now, when its quota came back another way than a
// reset used here, such as one used on the vendor's site (issue #1438), as OmniRoute's "Clear cooldown"
// (useProviderConnections.ts handleClearCooldown) and CLIProxyAPI's quota reset let the owner do. The server reads the
// limits again first and changes nothing unless every window has quota left; then it says why, here.
function UseAgain({ account }: { account: Account }) {
  const refresh = useRefreshAccounts()
  const reread = useRereadLimits()

  const end = useMutation({
    mutationFn: () => endAccountUsageLimit({ path: { account_id: account.id } }),
    onSuccess: async () => {
      await refresh()
      said(`${account.label} is in use again`)
    },
    // The server read the limits again and keeps that reading a minute: the bars show it.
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

// LimitResets says how many limit resets an account has and lists them one by one, each with what it starts again
// (issue #841): Anthropic gives ordinary resets for the 5 hours and the week and Fable's for Fable's week, as omp
// and 9router list a grant with its label and clears. A reset starts used-up limits again at once and does not come
// back, so the owner is asked first, as Orca asks (status-bar/CodexResetCredits.tsx) and as T3 Code's "Use reset"
// does.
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

// ResetGrant is one grant of resets with its own Use. The request's id is made once a dialog and sent again on a
// retry, so a second click never uses a second reset (9router-go's idempotency key).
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
          // A reset whose reading shows the quota back puts the account in use again (issue #1438).
          await refresh()
        }}
        onDone={() => setRequestId(crypto.randomUUID())}
        done={`A limit reset of ${account.label} was used`}
      />
    </p>
  )
}

// grantName is a grant as the page calls it: the vendor's label, or what kind of reset it is by what it starts again.
function grantName(grant: AccountLimitResetGrant) {
  if (grant.label) return grant.label
  if (grant.clears.some((w) => w.toLowerCase() === "week (fable)")) return "Fable reset"

  return "Limit reset"
}

// windowName is a window as the page calls it: the server's name with a capital.
function windowName(name: string) {
  return name.charAt(0).toUpperCase() + name.slice(1)
}

// StateIcon says what kind of state a badge is: resting, off, or something the owner must look at.
function StateIcon({ tone }: { tone: Tone }) {
  if (tone === "warning") return <Timer aria-hidden />
  if (tone === "outline") return <Power aria-hidden />

  return <TriangleAlert aria-hidden />
}

// planName is a plan as its vendor writes it: the server keeps the vendor's lower-case word.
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

// FreeProviderRow is a provider served with no account and no key (OpenCode Free, issue #1750): closed, those plain
// facts and its models' count, and the status Free, as 9router's ProviderCard marks a noAuth provider ready with a
// green badge and its page shows no connections ([id]/page.js isFreeNoAuth); open, its models.
function FreeProviderRow({ provider, gateway }: { provider: Provider; gateway: GatewayModel[] }) {
  const rows = modelRowsOf(provider, gateway)

  return (
    <ProviderRow
      kind={provider.kind}
      name={freeProviders[provider.kind] ?? provider.name}
      meta={["No account, no key", modelsText(rows)]}
      status={{ label: "Free", tone: "success" }}
      startsOpen={false}
    >
      <span className="text-xs text-muted-foreground">
        Free models, served by the gateway with no account and no key.
      </span>
      <EgressControl provider={provider} />
      <ProviderModels provider={provider} rows={rows} />
    </ProviderRow>
  )
}

// ApiProviderRow is a provider reached with a key: closed, where its key is kept, never the key, and its models'
// count; open, its address and its models.
function ApiProviderRow({ provider, gateway }: { provider: Provider; gateway: GatewayModel[] }) {
  const rows = modelRowsOf(provider, gateway)

  return (
    <ProviderRow
      kind={provider.kind}
      name={provider.name}
      meta={[provider.api_key_ref, modelsText(rows)]}
      startsOpen={false}
    >
      <span className="text-xs text-muted-foreground">
        {provider.kind === "anthropic" ? "Anthropic API" : "OpenAI-compatible API"}
        {provider.base_url && ` · ${provider.base_url}`}
      </span>
      {provider.api_key_ref && (
        <Item variant="muted" size="sm">
          <ItemContent>
            <ItemTitle>
              <KeyRound className="size-3.5" aria-hidden />
              API key
              <span className="font-mono text-xs font-normal text-muted-foreground">
                {provider.api_key_ref}
              </span>
            </ItemTitle>
          </ItemContent>
        </Item>
      )}
      <ProviderModels provider={provider} rows={rows} />
    </ProviderRow>
  )
}
