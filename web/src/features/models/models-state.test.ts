import { describe, expect, it } from "vitest"

import type { Account, Provider } from "@/api/generated/types.gen"

import {
  accountState,
  credentialLine,
  creditsSpent,
  inUse,
  lifetime,
  limitsWhy,
  needsFix,
  resetLabel,
  restLabel,
  subscriptionState,
  subscriptionsOf,
  freeProvidersOf,
  apiProvidersOf,
  tryDue,
  until,
  workspaceGroups,
  usageLimitRest,
} from "./models-state"

const now = new Date("2026-11-12T10:00:00Z").getTime()
const later = "2026-11-12T12:00:00Z"
const earlier = "2026-11-12T09:00:00Z"

const account = (id: string, more: Partial<Account> = {}): Account => ({
  id,
  runtime: "codex",
  label: id,
  status: "active",
  position: 1,
  sign_in: "active",
  created_at: "2026-11-10T08:00:00Z",
  ...more,
})

const provider = (name: string, kind: Provider["kind"], models: string[] = []): Provider => ({
  name,
  kind,
  models,
  hidden_models: [],
  source: "",
  updated_at: later,
})

describe("why an account rests", () => {
  // Issue #1305, row 6: the code in words, with when it ends; the provider's words stay as the title.
  it("says each code in words", () => {
    const at = until(later, now)
    const cases = [
      ["usage_limit", `Usage limit, resets ${at}`, "warning", undefined],
      ["rate_limit", `Rate limited until ${at}`, "warning", undefined],
      ["billing", `Credits spent until ${at}`, "warning", "Add credits"],
      ["auth", `Key refused until ${at}`, "destructive", "Sign in again"],
      ["overloaded", `Provider overloaded until ${at}`, "warning", undefined],
      ["unknown", `Resting until ${at}`, "warning", undefined],
    ] as const

    for (const [code, label, tone, action] of cases) {
      const words =
        code === "billing"
          ? "Your credit balance is too low"
          : "5-hour usage limit reached. Resets in 2hr 15min."
      expect(
        accountState(
          account("a", { cooling_until: later, cooling_code: code, cooling_reason: words }),
          now,
        ),
      ).toEqual({ label, tone, why: words, action })
    }
  })

  it("says only that it rests when the server names no code", () => {
    expect(restLabel(undefined, later, now)).toBe(`Resting until ${until(later, now)}`)
  })

  // Issue #1335, row 4: a refused sign-in or spent credits rest for the usage wait and do not end by themselves, so
  // the account says what the owner does; an OpenCode key is replaced, not signed in again (issues #854, #965).
  it("says what to do when only the owner can end the rest", () => {
    const resting = (code: Account["cooling_code"], runtime = "claude", reason?: string) =>
      accountState(
        account("a", { runtime, cooling_until: later, cooling_code: code, cooling_reason: reason }),
        now,
      )?.action

    expect(resting("auth")).toBe("Sign in again")
    expect(resting("auth", "opencode_go")).toBe("Add a new key")
    expect(resting("billing", "claude", "Your credit balance is too low")).toBe("Add credits")
    for (const code of ["usage_limit", "rate_limit", "overloaded", "unknown"] as const) {
      expect(resting(code)).toBeUndefined()
    }
  })
})

describe("an account's state", () => {
  it("is nothing while the gateway can use the account", () => {
    expect(accountState(account("a"), now)).toBeNull()
    // A rest that is over is no rest.
    expect(accountState(account("a", { cooling_until: earlier }), now)).toBeNull()
  })

  it("names the one thing wrong, the worst first", () => {
    const resting = { cooling_until: later, cooling_reason: "rate limit" }

    expect(accountState(account("a", resting), now)).toMatchObject({
      tone: "warning",
      why: "rate limit",
    })
    // An account that needs a sign-in cannot serve even when its rest ends.
    expect(accountState(account("a", { ...resting, sign_in: "login_required" }), now)?.label).toBe(
      "Needs sign-in",
    )
    // One Google wants verified (issue #822) says so, with Google's words, before a rest.
    const verification = {
      url: "https://accounts.google.com/signin/continue?plt=1",
      message: "Verify your account to continue.",
      asked_at: earlier,
      next_try_at: later,
    }
    expect(accountState(account("a", { ...resting, verification }), now)).toEqual({
      label: "Needs verification",
      tone: "destructive",
      why: "Verify your account to continue.",
    })
    expect(
      accountState(account("a", { verification, sign_in: "login_required" }), now)?.label,
    ).toBe("Needs sign-in")
    // Its next try is due once its time has come.
    expect(tryDue(verification, now)).toBe(false)
    expect(tryDue({ next_try_at: earlier }, now)).toBe(true)
    // One the owner turned off says so, whatever else is wrong with it.
    expect(
      accountState(account("a", { ...resting, sign_in: "login_required", status: "disabled" }), now)
        ?.label,
    ).toBe("Off")
  })
})

describe("a subscription", () => {
  it("has the accounts of its runtime, in the gateway's order", () => {
    const [codex, claude] = subscriptionsOf(
      [
        provider("codex-subscription", "codex_subscription"),
        provider("claude-subscription", "claude_subscription"),
        provider("openrouter", "openai_compatible"),
      ],
      [
        account("second", { position: 2 }),
        account("first", { position: 1 }),
        account("other", { runtime: "claude" }),
      ],
    )

    expect(codex?.accounts.map((a) => a.id)).toEqual(["first", "second"])
    expect(claude?.accounts.map((a) => a.id)).toEqual(["other"])
    expect(claude?.name).toBe("Claude")
  })

  it("gives OpenCode Go its own keys and no other runtime's", () => {
    const [go] = subscriptionsOf(
      [provider("opencode-go", "opencode_go")],
      [account("go-key", { runtime: "opencode_go" }), account("claude-key", { runtime: "claude" })],
    )

    expect(go).toMatchObject({
      name: "OpenCode Go",
      account: "OpenCode Go key",
      runtime: "opencode_go",
    })
    expect(go?.accounts.map((a) => a.id)).toEqual(["go-key"])
  })

  it("puts the OpenRouter keys under OpenRouter, a provider of its own kind (issue #1216)", () => {
    const [router] = subscriptionsOf(
      [provider("openrouter", "openrouter")],
      [
        account("router-key", { runtime: "openrouter" }),
        account("go-key", { runtime: "opencode_go" }),
      ],
    )

    expect(router).toMatchObject({
      name: "OpenRouter",
      account: "OpenRouter key",
      runtime: "openrouter",
    })
    expect(router?.accounts.map((a) => a.id)).toEqual(["router-key"])
  })

  it("puts the Qoder tokens under Qoder, whose refused token is replaced by a new one (issue #1736)", () => {
    const [qoder] = subscriptionsOf(
      [provider("qoder", "qoder")],
      [
        account("qoder-pat", { runtime: "qoder" }),
        account("router-key", { runtime: "openrouter" }),
      ],
    )

    expect(qoder).toMatchObject({ name: "Qoder", account: "Qoder token", runtime: "qoder" })
    expect(qoder?.accounts.map((a) => a.id)).toEqual(["qoder-pat"])
  })

  it("serves while one account can, and says why when none can", () => {
    const resting = account("r", { cooling_until: later })
    const signedOut = account("s", { sign_in: "login_required" })
    const off = account("o", { status: "disabled" })

    expect(subscriptionState([], now).label).toBe("No account")
    expect(subscriptionState([resting, account("ok")], now).label).toBe("Serving")
    expect(subscriptionState([resting, signedOut], now).label).toBe("Resting")
    expect(subscriptionState([signedOut, off], now).label).toBe("Needs sign-in")
    expect(subscriptionState([off], now).label).toBe("Off")

    const toVerify = account("v", {
      verification: { asked_at: earlier, next_try_at: later, url: "https://accounts.google.com/x" },
    })
    expect(subscriptionState([toVerify, account("ok")], now).label).toBe("Serving")
    expect(subscriptionState([toVerify, signedOut], now).label).toBe("Needs verification")
  })

  it("is in use while any of its accounts is", () => {
    expect(inUse([account("a", { status: "disabled" }), account("b")])).toBe(true)
    expect(inUse([account("a", { status: "disabled" })])).toBe(false)
  })
})

describe("why an account's limits are not fresh", () => {
  const windows = [{ name: "5 hours", used_percent: 40 }]

  it("says nothing of a fresh reading", () => {
    expect(limitsWhy({ windows, read_at: earlier }, now)).toBeNull()
  })

  it("says when a resting account is read again", () => {
    expect(limitsWhy({ windows, unavailable: "resting", retry_at: later }, now)).toBe(
      `The vendor asked to wait: read again at ${until(later, now)}.`,
    )
  })

  it("says to sign in again when the vendor refused the token", () => {
    expect(limitsWhy({ windows, unavailable: "refused" }, now)).toContain("sign it in again")
  })

  it("says the reading failed, beside the last windows or without them", () => {
    expect(limitsWhy({ windows, unavailable: "failed" }, now)).toBe("Reading them again failed.")
    expect(limitsWhy({ windows: [], unavailable: "failed" }, now)).toBe(
      "Its limits could not be read.",
    )
  })
})

describe("resetLabel (issue #1949)", () => {
  it("omits empty, invalid, and epoch-0 or earlier timestamps", () => {
    for (const bad of [
      undefined,
      null,
      "",
      0,
      -1000,
      "1970-01-01T00:00:00Z",
      "1969-12-31T23:59:59Z",
      "0001-01-01T00:00:00Z",
      "not-a-date",
    ]) {
      expect(resetLabel(bad, now)).toBe("")
    }
  })

  it("formats a positive reset timestamp", () => {
    expect(resetLabel(later, now)).toBe(`resets ${until(later, now)}`)
  })
})

// Issue #1414, row 7: OpenAI's 402 covers spent credits, a payment refused and a deactivated workspace. "Add credits"
// needs a code or words that say credits or a balance are spent; a bare 402 is "Payment or workspace problem".
describe("a 402", () => {
  const rest = (reason?: string) =>
    accountState(
      account("a", { cooling_until: later, cooling_code: "billing", cooling_reason: reason }),
      now,
    )

  it("says Add credits only when credits are said to be spent", () => {
    expect(rest("insufficient_quota: You exceeded your current quota")?.action).toBe("Add credits")
    expect(rest("Insufficient balance")?.action).toBe("Add credits")
    expect(creditsSpent("billing_error: refused")).toBe(true)
  })

  it("is a payment or workspace problem when nothing says credits", () => {
    for (const reason of [
      undefined,
      "Payment Required",
      "the model's provider reported an error",
    ]) {
      expect(rest(reason)).toEqual({
        label: `Payment or workspace problem until ${until(later, now)}`,
        tone: "warning",
        why: reason,
        action: undefined,
      })
    }
  })
})

// Issue #1414, row 5: an account of a deactivated workspace says so, with what the owner can do, never "Add credits";
// the accounts of one workspace are one group, and the subscription says why none serves.
describe("a deactivated workspace", () => {
  const off = (id: string, workspace: string, at = earlier) =>
    account(id, {
      status: "disabled",
      off_code: "workspace_deactivated",
      off_reason: "deactivated_workspace",
      off_at: at,
      workspace,
    })

  it("names the workspace's deactivation, not Off or credits", () => {
    expect(accountState(off("a", "ws-1"), now)).toEqual({
      label: "Workspace deactivated by OpenAI",
      tone: "destructive",
      why: "deactivated_workspace",
      action: "Ask the workspace owner to check OpenAI's email and billing",
    })
  })

  it("groups the accounts by workspace", () => {
    const groups = workspaceGroups([
      off("a", "ws-1", later),
      account("b"),
      off("c", "ws-2"),
      off("d", "ws-1"),
    ])

    expect(groups.map((g) => [g.workspace, g.accounts.map((a) => a.id), g.at])).toEqual([
      ["ws-1", ["a", "d"], earlier],
      ["ws-2", ["c"], earlier],
    ])
  })

  it("is why the subscription serves no longer", () => {
    expect(subscriptionState([off("a", "ws-1"), off("b", "ws-1")], now)).toEqual({
      label: "Workspace deactivated",
      tone: "destructive",
    })
    expect(subscriptionState([off("a", "ws-1"), account("b")], now).label).toBe("Serving")
  })

  it("says its limits are an old reading", () => {
    expect(limitsWhy({ windows: [], unavailable: "workspace_deactivated" }, now)).toBe(
      "Its workspace was deactivated: its limits are not read.",
    )
    expect(
      limitsWhy(
        {
          windows: [{ name: "5 hours", used_percent: 3 }],
          unavailable: "workspace_deactivated",
          read_at: earlier,
        },
        now,
      ),
    ).toBe("Its workspace was deactivated: these are its limits as last read, not read again.")
  })

  it("opens its provider's row: only the owner brings it back", () => {
    expect(needsFix([account("ok"), off("a", "ws-1")], now)).toBe(true)
  })
})

// Issue #1763: Anthropic refused a Claude account for good; it is off alone, says so with Anthropic's words, and
// counts how long it served from when it was added to when it went off.
describe("an account refused for good", () => {
  const refused = account("a", {
    runtime: "claude",
    status: "disabled",
    off_code: "account_refused",
    off_reason: "permission_error: This organization has been disabled.",
    off_at: "2026-11-12T12:20:00Z",
    created_at: "2026-11-10T08:05:00Z",
  })

  it("names the refusal, with the provider's words, not Off", () => {
    expect(accountState(refused, now)).toEqual({
      label: "Refused for good",
      tone: "destructive",
      why: "permission_error: This organization has been disabled.",
    })
  })

  it("opens its provider's row: only the owner brings it back", () => {
    expect(needsFix([account("ok"), refused], now)).toBe(true)
  })

  it("lived from when it was added to when it went off, in days and hours, or hours and minutes", () => {
    expect(lifetime(refused.created_at, refused.off_at!)).toBe("2d 4h")
    expect(lifetime("2026-11-12T07:00:00Z", "2026-11-12T12:12:59Z")).toBe("5h 12m")
    expect(lifetime("2026-11-12T12:00:00Z", "2026-11-12T12:45:30Z")).toBe("45m")
    expect(lifetime("2026-11-12T12:00:00Z", "2026-11-12T11:00:00Z")).toBe("0m")
  })
})

describe("a provider's row (issue #1401)", () => {
  it("starts open on a credential only the owner can fix, not on a rest that ends by itself", () => {
    const verification = { asked_at: earlier, next_try_at: later }
    const fix = [
      account("a", { sign_in: "login_required" }),
      account("b", { sign_in: "no_tokens" }),
      account("c", { verification }),
      account("d", { cooling_until: later, cooling_code: "auth" }),
    ]
    for (const broken of fix) expect(needsFix([account("ok"), broken], now)).toBe(true)

    const passing = [
      account("e", { cooling_until: later, cooling_code: "usage_limit" }),
      account("f", { cooling_until: later, cooling_code: "rate_limit" }),
      account("g", { cooling_until: later, cooling_code: "billing" }),
      // An account the owner took out of use is not the owner's to fix now.
      account("h", { status: "disabled", sign_in: "login_required" }),
      // A refused key's rest that is over is not either.
      account("i", { cooling_until: earlier, cooling_code: "auth" }),
    ]
    for (const fine of passing) expect(needsFix([fine], now)).toBe(false)
    expect(needsFix([], now)).toBe(false)
  })

  it("names its one account, or says how many", () => {
    expect(credentialLine([account("work")])).toBe("work")
    expect(credentialLine([account("work"), account("spare")])).toBe("2 accounts")
    expect(credentialLine([])).toBeUndefined()
  })
})

describe("an account the owner may use again now", () => {
  it("is one in use that rests on a used-up limit", () => {
    const rests = { cooling_until: later, cooling_code: "usage_limit" } as const
    expect(usageLimitRest(account("a", rests), now)).toBe(true)
    expect(usageLimitRest(account("a", { ...rests, cooling_until: earlier }), now)).toBe(false)
    expect(usageLimitRest(account("a", { ...rests, status: "disabled" }), now)).toBe(false)
    for (const code of ["rate_limit", "billing", "auth", "overloaded", "unknown"] as const) {
      expect(usageLimitRest(account("a", { ...rests, cooling_code: code }), now)).toBe(false)
    }
  })
})

// Scenario (issue #1750): OpenCode Free has no account and no key, so neither the subscriptions nor the API providers
// keep it; it is a free provider of its own.
describe("the free providers", () => {
  const of = (name: string, kind: string) => ({ name, kind, models: [] }) as unknown as Provider
  const providers = [
    of("opencode-free", "opencode_free"),
    of("opencode-go", "opencode_go"),
    of("router", "openai_compatible"),
  ]

  it("are OpenCode Free alone, which no other list keeps", () => {
    expect(freeProvidersOf(providers).map((p) => p.name)).toEqual(["opencode-free"])
    expect(subscriptionsOf(providers, []).map((s) => s.provider.name)).toEqual(["opencode-go"])
    expect(apiProvidersOf(providers).map((p) => p.name)).toEqual(["router"])
  })
})
