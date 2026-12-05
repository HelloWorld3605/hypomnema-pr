import type {
  RoleRoutingChain,
  RoleRoutingEntry,
  RoleRoutingRole,
  TaskKind,
} from "@/api/generated/types.gen"
import { restLabel, restTone, type Tone } from "@/features/models/models-state"
import { modelIsId, modelName } from "@/lib/model-name"

import { effortLabel } from "./profiles-state"

// What the Agents page shows of a role's routing chains (issue #2021): the chains read from the server's
// GET /role-routing/chains endpoint (never the built-in YAML), with each model's full name and each unavailable
// provider's reason worded as on the Accounts (Models) page.

const kindLabels: Record<TaskKind, string> = {
  broad: "Broad",
  narrow: "Narrow",
  quick: "Quick",
}

// taskKindLabel is a Task kind as a section heading names it.
export function taskKindLabel(kind: TaskKind) {
  return kindLabels[kind]
}

// roleChainsOf finds the chains of one role from the server's role routing list.
export function roleChainsOf(
  roles: RoleRoutingRole[] | undefined,
  role: string,
): RoleRoutingChain[] | undefined {
  return roles?.find((r) => r.role === role)?.chains
}

// entryModelTitle is a chain entry's model as people read it: the full name its vendor or catalog lists it by
// (display_name, issues #1750 and #2021), else its id formatted by modelName.
export function entryModelTitle(entry: Pick<RoleRoutingEntry, "model" | "display_name">) {
  return entry.display_name || modelName(entry.model)
}

// entryModelIsId reports whether the model is shown as its raw id (so it uses the code font).
export function entryModelIsId(entry: Pick<RoleRoutingEntry, "model" | "display_name">) {
  return !entry.display_name && modelIsId(entry.model)
}

export type EntryReason = { label: string; tone: Tone; why?: string }

// entryUnavailable is why a chain entry's provider cannot serve right now, matching the Accounts page's states
// (web/src/features/models/models-state.ts: subscriptionState and apiProviderState); null when it can serve now.
export function entryUnavailable(
  entry: Pick<RoleRoutingEntry, "state" | "cooling_until" | "cooling_code" | "cooling_reason">,
  now = Date.now(),
): EntryReason | null {
  switch (entry.state) {
    case "ready":
      return null
    case "no_account":
      return { label: "No account", tone: "warning" }
    case "cooling":
      return {
        label: entry.cooling_until
          ? restLabel(entry.cooling_code, entry.cooling_until, now, entry.cooling_reason)
          : "Resting",
        tone: restTone(entry.cooling_code),
        why: entry.cooling_reason,
      }
    case "disabled":
      return { label: "Off", tone: "outline" }
    case "workspace_deactivated":
      return { label: "Workspace deactivated", tone: "destructive" }
    case "needs_verification":
      return { label: "Needs verification", tone: "destructive" }
    case "needs_sign_in":
      return { label: "Needs sign-in", tone: "destructive" }
    case "no_key":
      return { label: "No key", tone: "warning" }
  }
}

// entryEffort is the effort a chain entry runs with, as its badge says it beside the model (issue #2155): each entry
// carries its own, as every rung of an oh-my-opencode chain names its reasoning level
// (docs/guide/agent-model-matching.md:102-157). Null when the entry's runtime and model take none.
export function entryEffort(entry: Pick<RoleRoutingEntry, "effort">) {
  return entry.effort ? `${effortLabel(entry.effort)} effort` : null
}

export type ChainGroup = {
  // kinds lists the Task kinds that share this chain, in the server's order.
  kinds: TaskKind[]
  entries: RoleRoutingEntry[]
}

const entryKey = (e: RoleRoutingEntry) => `${e.runtime}/${e.provider}/${e.model}/${e.effort ?? ""}`

// groupChains merges the Task kinds whose chains list the same entries, at the same efforts, in the same order, so a
// role that runs every kind on one chain shows it once (issues #2130 and #2155; owner, 2026-12-05). Kinds that differ
// keep their own group.
export function groupChains(chains: RoleRoutingChain[]): ChainGroup[] {
  const groups: ChainGroup[] = []
  const byKey = new Map<string, ChainGroup>()
  for (const chain of chains) {
    const key = chain.entries.map(entryKey).join("|")
    const group = byKey.get(key)
    if (group) {
      group.kinds.push(chain.kind)
    } else {
      const next = { kinds: [chain.kind], entries: chain.entries }
      byKey.set(key, next)
      groups.push(next)
    }
  }
  return groups
}

// chainGroupLabel names the kinds a group serves: "All Task kinds" when one group holds every chain of the role.
export function chainGroupLabel(group: ChainGroup, total: number) {
  if (group.kinds.length > 1 && group.kinds.length === total) return "All Task kinds"
  return group.kinds.map(taskKindLabel).join(" · ")
}
