import type {
  RoleRoutingChain,
  RoleRoutingEntry,
  RoleRoutingRole,
  TaskKind,
} from "@/api/generated/types.gen"
import { restLabel, restTone, type Tone } from "@/features/models/models-state"
import { modelIsId, modelName } from "@/lib/model-name"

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
