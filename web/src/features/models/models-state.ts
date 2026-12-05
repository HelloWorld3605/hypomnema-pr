import type { Account, AccountLimits, CoolingCode, Provider } from "@/api/generated/types.gen"

// What the Models page shows, worked out from what the server lists (issue #199). The references that keep
// subscription accounts put an account under its provider (9router's providers/[id]/ConnectionRow.js, OpenClaw's
// pages/model-providers, Orca's settings/accounts); the server lists accounts and providers apart, so they are
// joined here by the runtime an account signs in for.

// The runtime whose accounts a subscription's provider runs under.
const runtimes: Record<string, string> = {
  claude_subscription: "claude",
  codex_subscription: "codex",
  antigravity_subscription: "antigravity",
  opencode_go: "opencode_go",
  openrouter: "openrouter",
  qoder: "qoder",
}

// The name of a subscription as its vendor calls the product, and what kind of account it takes.
const subscriptions: Record<string, { name: string; account: string }> = {
  claude_subscription: { name: "Claude", account: "Claude subscription" },
  codex_subscription: { name: "Codex", account: "ChatGPT subscription" },
  antigravity_subscription: { name: "Antigravity", account: "Google subscription" },
  opencode_go: { name: "OpenCode Go", account: "OpenCode Go key" },
  openrouter: { name: "OpenRouter", account: "OpenRouter key" },
  qoder: { name: "Qoder", account: "Qoder token" },
}

export type Subscription = {
  provider: Provider
  name: string
  // account is what kind of account signs in, such as "ChatGPT subscription".
  account: string
  // runtime is what its accounts sign in for: claude, codex, antigravity, opencode_go, openrouter or qoder.
  runtime: string
  accounts: Account[]
}

// subscriptionsOf joins each subscription's provider with its accounts, in the order the gateway tries them.
export function subscriptionsOf(providers: Provider[], accounts: Account[]): Subscription[] {
  return providers
    .filter((provider) => provider.kind in runtimes)
    .map((provider) => ({
      provider,
      name: subscriptions[provider.kind]?.name ?? provider.name,
      account: subscriptions[provider.kind]?.account ?? "Subscription",
      runtime: runtimes[provider.kind] ?? "",
      accounts: accounts
        .filter((account) => account.runtime === runtimes[provider.kind])
        .toSorted((a, b) => a.position - b.position),
    }))
}

// apiProvidersOf are the providers reached with a key: no account signs in to them.
export function apiProvidersOf(providers: Provider[]): Provider[] {
  return providers.filter(
    (provider) =>
      provider.kind === "anthropic" ||
      provider.kind === "openai_compatible" ||
      provider.kind === "anthropic_compatible",
  )
}

// freeProvidersOf are the providers the gateway serves with no account and no key, which no other list keeps: OpenCode
// Free (issue #1750). 9router lists its keyless free providers in a group of their own (registry category "free" with
// noAuth, open-sse/providers/registry/opencode.js), each marked ready with no connection to add
// (src/app/(dashboard)/dashboard/providers/page.js ProviderCard, [id]/page.js isFreeNoAuth).
export function freeProvidersOf(providers: Provider[]): Provider[] {
  return providers.filter((provider) => provider.kind in freeProviders)
}

// freeProviders are the names of the keyless free providers, as their vendors call them.
const freeProviders: Record<string, string> = { opencode_free: "OpenCode Free" }

// providerDisplayName is a provider's name as shown on its card and detail page.
export function providerDisplayName(provider: Provider) {
  return subscriptions[provider.kind]?.name ?? freeProviders[provider.kind] ?? provider.name
}

// apiProviderState is an API provider's badge: whether its Vault key reference is set.
export function apiProviderState(provider: Provider): { label: string; tone: Tone } {
  return provider.api_key_ref
    ? { label: "API key", tone: "outline" }
    : { label: "No key", tone: "warning" }
}

export type Tone = "success" | "warning" | "destructive" | "outline"

// action is what the owner does to end a rest that does not end by itself (issue #1335, row 4).
export type AccountState = { label: string; tone: Tone; why?: string; action?: string } | null

const clock = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" })
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })

// until says when a rest ends, or any time on the page: the hour today, the day and the hour on another day.
export function until(iso: string, now = Date.now()) {
  const at = new Date(iso)
  const sameDay = new Date(now).toDateString() === at.toDateString()

  return sameDay ? clock.format(at) : `${day.format(at)}, ${clock.format(at)}`
}

// resetLabel formats a limit window's reset time, returning "" when absent, invalid, or at/before Unix epoch 0
// (e.g. "1970-01-01T00:00:00Z" from a vendor's zero timestamp, issue #1949).
export function resetLabel(iso: string | number | null | undefined, now = Date.now()) {
  if (iso == null || iso === "") return ""

  const at = new Date(iso)
  const ms = at.getTime()
  if (!Number.isFinite(ms) || ms <= 0) return ""

  return `resets ${until(at.toISOString(), now)}`
}

// Why an account rests, in words (issue #1305): the code the server gives, the provider's own words staying for the
// badge's title. OmniRoute and 9router-go show such a status on the connection (rate_limited, quota_exhausted,
// 9router-go internal/providers/connection_status.go); the words are the owner's (issue #1305, row 6).
const restWords: Record<CoolingCode, string> = {
  usage_limit: "Usage limit",
  rate_limit: "Rate limited",
  billing: "Credits spent",
  auth: "Key refused",
  overloaded: "Provider overloaded",
  unknown: "Resting",
}

// creditsSpent says a 402's code or words say credits or a balance are spent (issue #1414, row 7): only then is
// "Add credits" the owner's fix. OpenAI's 402 also covers a deactivated workspace or a payment refused, and the code
// that tells them apart may be missing; sub2api separates the two causes. The words are the gateway's billing words
// (cooling_code.go billingText) and the codes its billing codes, which the gateway keeps before the message.
const creditWords =
  /credit|balance|insufficient[-_\s]?quota|budget|usage_not_included|billing_error|budgetlimiterror|creditlimitexceeded/i

export function creditsSpent(reason: string | undefined) {
  return reason !== undefined && creditWords.test(reason)
}

// restLabel says why an account rests and when that ends: "Usage limit, resets 12:42 AM", "Rate limited until
// 12:42 AM", "Resting until 12:42 AM" when nothing says why. A 402 that says nothing of credits is "Payment or
// workspace problem" (issue #1414, row 7).
export function restLabel(
  code: CoolingCode | undefined,
  iso: string,
  now = Date.now(),
  reason?: string,
) {
  const at = until(iso, now)

  if (code === "usage_limit") return `${restWords.usage_limit}, resets ${at}`
  if (code === "billing" && !creditsSpent(reason)) return `Payment or workspace problem until ${at}`

  return `${restWords[code ?? "unknown"]} until ${at}`
}

// restTone is how loud a rest is: a refused key is the owner's to fix, the rest pass by themselves.
export function restTone(code: CoolingCode | undefined): Tone {
  return code === "auth" ? "destructive" : "warning"
}

// restAction is what the owner does when only the owner can end a rest (issue #1335, row 4): a refused sign-in is
// signed in again, spent credits are added; the gateway rests such an account for the usage wait, since trying it
// again changes nothing. OpenClaw keeps a billing failure off until the owner acts
// (docs/research/2026-11-13-gateway-features.md:70-72). An OpenCode key is not signed in again: a new key is a new
// account (issue #854).
function restAction(code: CoolingCode | undefined, runtime: string, reason?: string) {
  if (code === "auth") {
    if (runtime === "qoder") return "Add a new token"
    return runtime === "opencode_go" ? "Add a new key" : "Sign in again"
  }
  if (code === "billing" && creditsSpent(reason)) return "Add credits"

  return undefined
}

// The words of a deactivated workspace (issue #1414, row 5). OpenAI says only a workspace owner can reactivate it
// (help.openai.com/en/articles/9101499); it says not why, so neither does the page.
export const workspaceWords = {
  label: "Workspace deactivated by OpenAI",
  action: "Ask the workspace owner to check OpenAI's email and billing",
}

// workspaceOff reports whether ChatGPT deactivated the account's workspace: it is off until the owner turns it on.
export function workspaceOff(account: Account) {
  return account.off_code === "workspace_deactivated"
}

// accountRefused reports whether the provider refused the account for good (issue #1763): Anthropic revoked its token
// or disabled its organization. It is off, alone, until the owner turns it on.
export function accountRefused(account: Account) {
  return account.off_code === "account_refused"
}

// lifetime says how long an account served, from when it was added to when it went off (issue #1763), as the control
// plane says it (orchestration.Lifetime): "2d 4h", "5h 12m", "45m".
export function lifetime(from: string, to: string) {
  const minutes = Math.max(
    0,
    Math.floor((new Date(to).getTime() - new Date(from).getTime()) / 60_000),
  )
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)

  if (days > 0) return `${days}d ${hours}h`
  if (hours > 0) return `${hours}h ${minutes % 60}m`

  return `${minutes}m`
}

// WorkspaceGroup is the accounts of one deactivated workspace, shown together (issue #1414, row 5): they went off
// together and come back only when the owner turns them on.
export type WorkspaceGroup = { workspace: string; accounts: Account[]; at?: string }

// workspaceGroups are a subscription's accounts of deactivated workspaces, a group a workspace, in the order of their
// first account; an account with no workspace named is its own group.
export function workspaceGroups(accounts: Account[]): WorkspaceGroup[] {
  const groups = new Map<string, WorkspaceGroup>()

  for (const account of accounts) {
    if (!workspaceOff(account)) continue

    const workspace = account.workspace ?? account.id
    const group = groups.get(workspace) ?? { workspace, accounts: [] }
    group.accounts.push(account)
    if (account.off_at && (!group.at || account.off_at < group.at)) group.at = account.off_at
    groups.set(workspace, group)
  }

  return [...groups.values()]
}

// resting reports whether an account waits for a usage limit to end.
function resting(account: Account, now = Date.now()) {
  return account.cooling_until !== undefined && new Date(account.cooling_until).getTime() > now
}

// usageLimitRest reports whether an account rests on a used-up limit: the owner may put it back in use when its quota
// came back another way than a reset used here (issue #1438). A rest for any other reason is not ended by hand.
export function usageLimitRest(account: Account, now = Date.now()) {
  return (
    account.status === "active" && account.cooling_code === "usage_limit" && resting(account, now)
  )
}

// accountState is the one thing wrong with an account, the worst first: off, needing a sign-in, needing Google's
// verification, resting. An
// account in use with nothing wrong has none (9router shows a status badge a connection; Orca "Needs re-auth").
export function accountState(account: Account, now = Date.now()): AccountState {
  // Off for a cause only the owner ends (issue #1414): it says so, not "Off".
  if (workspaceOff(account)) {
    return {
      label: workspaceWords.label,
      tone: "destructive",
      why: account.off_reason,
      action: workspaceWords.action,
    }
  }

  // Refused for good by its provider (issue #1763): the provider's words are the title, as a workspace's are.
  if (accountRefused(account)) {
    return { label: "Refused for good", tone: "destructive", why: account.off_reason }
  }

  if (account.status === "disabled") return { label: "Off", tone: "outline" }

  if (account.sign_in === "login_required") {
    return {
      label: "Needs sign-in",
      tone: "destructive",
      why: "Its sign-in was refused for good.",
    }
  }

  if (account.sign_in === "no_tokens") {
    return { label: "No sign-in", tone: "destructive", why: "It has no tokens here." }
  }

  // Google wants it verified (issue #822): the gateway passes it over until its next try. The row says when, with
  // Google's link (opencode-antigravity-auth's "[needs verification]", src/tui.ts:101).
  if (account.verification) {
    return {
      label: "Needs verification",
      tone: "destructive",
      why: account.verification.message ?? "Google asks for the account to be verified.",
    }
  }

  if (resting(account, now)) {
    return {
      label: restLabel(account.cooling_code, account.cooling_until!, now, account.cooling_reason),
      tone: restTone(account.cooling_code),
      why: account.cooling_reason,
      action: restAction(account.cooling_code, account.runtime, account.cooling_reason),
    }
  }

  return null
}

// tryDue reports whether the next try of an account Google wants verified has come: the gateway may use it again.
export function tryDue(verification: { next_try_at: string }, now = Date.now()) {
  return new Date(verification.next_try_at).getTime() <= now
}

// serves reports whether the gateway can use an account now.
function serves(account: Account, now = Date.now()) {
  return accountState(account, now) === null
}

// subscriptionState is a subscription's badge: whether any of its accounts can serve now, and if none why.
export function subscriptionState(
  accounts: Account[],
  now = Date.now(),
): { label: string; tone: Tone } {
  if (accounts.length === 0) return { label: "No account", tone: "warning" }
  if (accounts.some((account) => serves(account, now))) return { label: "Serving", tone: "success" }
  if (accounts.some(workspaceOff)) return { label: "Workspace deactivated", tone: "destructive" }
  if (accounts.every((account) => account.status === "disabled"))
    return { label: "Off", tone: "outline" }
  if (accounts.some((account) => account.status === "active" && resting(account, now))) {
    return { label: "Resting", tone: "warning" }
  }
  if (accounts.some((account) => account.status === "active" && account.verification)) {
    return { label: "Needs verification", tone: "destructive" }
  }

  return { label: "Needs sign-in", tone: "destructive" }
}

// needsFix reports whether an account in use has a credential only the owner can fix: a sign-in refused or missing,
// Google's verification, or a key refused. Its provider's row starts open on it, as OpenClaw's does on a credential
// that stopped working (ui/src/pages/model-providers/provider-row.tsx:501-507, needsCredentialFix). A rest that ends
// by itself, a usage limit or a throttle, does not open it; that is inferred, as OpenClaw opens a row for broken
// credentials and work in progress only.
export function needsFix(accounts: Account[], now = Date.now()) {
  return accounts.some(
    (account) =>
      // A deactivated workspace, or an account refused for good, is off and only the owner brings it back (issues
      // #1414, #1763).
      workspaceOff(account) ||
      accountRefused(account) ||
      (account.status === "active" &&
        (account.sign_in === "login_required" ||
          account.sign_in === "no_tokens" ||
          account.verification !== undefined ||
          (resting(account, now) && account.cooling_code === "auth"))),
  )
}

// credentialLine names a closed subscription's accounts in one line: the one account, or how many there are, as
// OpenClaw's credentialLine (provider-row.tsx:509-520). With none, its status says so.
export function credentialLine(accounts: Account[]) {
  if (accounts.length === 1) return accounts[0]!.label
  if (accounts.length > 1) return `${accounts.length} accounts`

  return undefined
}

// inUse reports whether a subscription's switch is on: any of its accounts is in use (9router's card toggle is
// off when every connection of the provider is).
export function inUse(accounts: Account[]) {
  return accounts.some((account) => account.status === "active")
}

// limitsWhy says why an account's limits have no windows, or why the windows shown are an earlier reading (issue
// #1198): the vendor asked to wait, until when; it refused the token, which a new sign-in replaces, as CLIProxyAPI
// says "unauthorized" with the account and 9router-go stops dialling it; or the call failed. The server's words
// are its detail, shown on hover. Nothing when the reading is fresh.
export function limitsWhy(limits: AccountLimits, now = Date.now()): string | null {
  const earlier = limits.windows.length > 0
  switch (limits.unavailable) {
    case undefined:
    case "not_given":
    case "sign_in":
      return null
    case "resting":
      return limits.retry_at
        ? `The vendor asked to wait: read again at ${until(limits.retry_at, now)}.`
        : "The vendor asked to wait: read again in a few minutes."
    case "refused":
      return "The vendor refused its token: sign it in again. The account may be disabled."
    case "verification":
      return "Google asks for the account to be verified."
    case "workspace_deactivated":
      return earlier
        ? "Its workspace was deactivated: these are its limits as last read, not read again."
        : "Its workspace was deactivated: its limits are not read."
    default:
      return earlier ? "Reading them again failed." : "Its limits could not be read."
  }
}
