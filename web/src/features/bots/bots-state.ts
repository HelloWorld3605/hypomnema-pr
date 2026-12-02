import { modelName } from "@/lib/model-name"
import type {
  AllowList,
  Bot,
  BotSettings,
  BotVersion,
  ConnectionScope,
  Model,
  ToolPreset,
} from "@/api/generated/types.gen"
import { modelTitle } from "@/features/agents/model-choices"
import { modelKey, splitModel } from "@/features/agents/profiles-state"
import { toolEntries } from "@/features/tools/tools-state"

// What the Bots pages say about a Bot, apart from how they draw it.

// mainBotOf is the id of the main Bot among those read, the one that is always there and that a chat talks with
// when none is named; "" before they are read. The server says which it is (Bot.main), so nothing here names it.
export function mainBotOf(bots: Pick<Bot, "id" | "main">[] | undefined) {
  return bots?.find((bot) => bot.main)?.id ?? ""
}

// pickedBotOf is the Bot a new chat talks with, of the one picked (issue #466): until the Bots are read, the one picked
// stands; one the list does not have, a draft's from before, is the main Bot.
export function pickedBotOf(bots: Pick<Bot, "id" | "main">[] | undefined, picked: string) {
  return !bots || bots.some((bot) => bot.id === picked) ? picked : mainBotOf(bots)
}

// A Named is a Bot or a removed Bot as the Bots' list gives it: its id and its name.
type Named = Pick<Bot, "id" | "name">

// removedBot is what a Bot removed since is called when its name is not known (issue #1139), as GitHub shows a
// deleted account as "ghost": never its id.
const removedBot = "A removed Bot"

// botNameOf is what the Bot of an id is called (issue #466): its name; a Bot removed since by the name it had,
// "Thư ký (removed)", as Slack names a deactivated member, or "A removed Bot" when that is not known (issue #1139);
// its id only while the Bots are read, and nothing for no id.
export function botNameOf(bots: { data: Named[]; removed?: Named[] } | undefined, id: string) {
  if (!bots || !id) return id

  const live = bots.data.find((bot) => bot.id === id)
  if (live) return live.name

  const gone = bots.removed?.find((bot) => bot.id === id)

  return gone ? `${gone.name} (removed)` : removedBot
}

// maxName is the longest a Bot's name may be, as the server's rule (orchestration/bots.go, botName): trimmed, 1 to
// 64 characters, any letters.
const maxName = 64

// defaultBotModel is the model of a Bot that names none (owner, 2026-11-15): Claude Opus 5.5 under the Claude
// subscription, which pi is given as its default (clientcli pisettings.go, piDefaultModel).
export const defaultBotModel = "claude-opus-5-5"

// defaultModelLabel says which model a Bot with none runs on.
export const defaultModelLabel = `Default (${modelName(defaultBotModel)})`

// modelLine is a Bot's model as a card says it: its full name among the models (issue #1750), or the default.
export function modelLine(bot: Pick<Bot, "model" | "provider">, models: Model[] = []) {
  return bot.model ? modelTitle(models, bot.provider ?? "", bot.model) : defaultModelLabel
}

// memoryEntries is a Bot's memory as a list: one entry a line.
export function memoryEntries(memory: string) {
  return memory
    .split("\n")
    .map((entry) => entry.trim())
    .filter(Boolean)
}

// memoryUsed counts the memory's characters as the server does: Unicode code points, the newlines between
// entries included.
export function memoryUsed(memory: string) {
  return [...memory].length
}

// memoryLine says how full the memory is: "120 of 2,200 characters".
export function memoryLine(bot: Pick<Bot, "memory" | "memory_limit">) {
  return `${memoryUsed(bot.memory).toLocaleString("en")} of ${bot.memory_limit.toLocaleString("en")} characters`
}

// A Draft is a Bot as its form holds it. model is "provider/name", a bare name, or "" for the default (Claude Opus 5.5).
// skills and skillsOff are the skills the Bot adds and the ones for everyone it turns off (issue #21); tools and
// toolsOff the Hypomnema tools it keeps and turns off (issue #536).
export type Draft = {
  name: string
  model: string
  fallbacks: string[]
  effort: string
  instructions: string
  skills: string[]
  skillsOff: string[]
  preset: ToolPreset
  tools: string[]
  toolsOff: string[]
}

export const emptyDraft: Draft = {
  name: "",
  model: "",
  fallbacks: [],
  effort: "",
  instructions: "",
  skills: [],
  skillsOff: [],
  preset: "full",
  tools: [],
  toolsOff: [],
}

export function draftOf(bot: Bot): Draft {
  return {
    name: bot.name,
    model: modelKey(bot.provider ?? "", bot.model ?? ""),
    fallbacks: bot.fallbacks ?? [],
    effort: bot.effort ?? "",
    instructions: bot.instructions,
    skills: bot.skills,
    skillsOff: bot.skills_off,
    preset: bot.preset ?? "full",
    tools: bot.tools,
    toolsOff: bot.tools_off,
  }
}

export function sameDraft(a: Draft, b: Draft) {
  return (
    a.name === b.name &&
    a.model === b.model &&
    a.fallbacks.join() === b.fallbacks.join() &&
    a.effort === b.effort &&
    a.instructions === b.instructions &&
    a.skills.join() === b.skills.join() &&
    a.skillsOff.join() === b.skillsOff.join() &&
    a.tools.join() === b.tools.join() &&
    a.toolsOff.join() === b.toolsOff.join() &&
    a.preset === b.preset
  )
}

// settingsOf is the draft as PUT /bots/{bot_id} and POST /bots take it. The server replaces what it is given, so what the draft
// leaves empty is left out and falls back to the default model; the skills and tools are always given, the form holds
// them.
export function settingsOf(draft: Draft, models: Model[]): BotSettings {
  const model = draft.model ? splitModel(draft.model, models) : { provider: "", name: "" }

  return {
    ...(model.provider && { provider: model.provider }),
    ...(model.name && { model: model.name }),
    ...(draft.effort && { effort: draft.effort }),
    instructions: draft.instructions.trim(),
    skills: draft.skills,
    skills_off: draft.skillsOff,
    preset: draft.preset,
    tools: toolEntries(draft.tools),
    tools_off: toolEntries(draft.toolsOff),
  }
}

// nameProblem says what keeps a name from being a Bot's, in the form's own words; the server checks the rest.
export function nameProblem(name: string, taken: string[]): string | null {
  const trimmed = name.trim()

  if (!trimmed) return "Give the Bot a name."
  if ([...trimmed].length > maxName) return `A name is at most ${maxName} characters.`
  if (taken.includes(trimmed)) return "A Bot has this name already."

  return null
}

// problem says what keeps a new Bot from being made.
export function problem(draft: Draft, taken: string[]): string | null {
  return nameProblem(draft.name, taken)
}

// keptSettings is a Bot's stored model and instructions as PUT /bots/{bot_id} takes them, so that a change of one list
// replaces nothing else; the skills and the other list are left out and the server keeps them.
export function keptSettings(bot: Bot): BotSettings {
  return {
    ...(bot.provider && { provider: bot.provider }),
    ...(bot.model && { model: bot.model }),
    ...(bot.effort && { effort: bot.effort }),
    instructions: bot.instructions,
  }
}

// scopeList is a Bot's scope of a Connection as the access card's list (issue #562): not limited without a scope,
// else its dashboards by number.
export function scopeList(scopes: Record<string, ConnectionScope>, use: string): AllowList {
  const scope = scopes[use]
  if (!scope) return { limited: false, names: [] }

  return { limited: true, names: scope.dashboards.map(String) }
}

// withScope is a Bot's scopes with one Connection's as the card sets it: none when not limited, else the
// dashboards switched on. The others stay as they are, since the PUT replaces the scopes whole.
export function withScope(
  scopes: Record<string, ConnectionScope>,
  use: string,
  list: AllowList,
): Record<string, ConnectionScope> {
  const { [use]: _was, ...others } = scopes
  if (!list.limited) return others

  return { ...others, [use]: { dashboards: list.names.map(Number) } }
}

// allowed is what a Bot's list names that is not among the items shown: kept on the list, though gone since, as
// OpenMausBot keeps the scope of an app no longer connected.
export function allowed(list: AllowList, items: { name: string }[]): string[] {
  if (!list.limited) return []

  return list.names.filter((name) => !items.some((item) => item.name === name))
}

// withName is a list's names with one switched on or off, in the order they were added.
export function withName(names: string[], name: string, on: boolean): string[] {
  const rest = names.filter((n) => n !== name)

  return on ? [...rest, name] : rest
}

// gatewayModels are the models the gateway serves, the only ones a Bot's fallbacks may name (issue #877).
export function gatewayModels(models: Model[]) {
  return models.filter(
    (model) =>
      model.kind === "model_gateway" ||
      model.kind.endsWith("_subscription") ||
      model.kind === "opencode_go" ||
      model.kind === "qoder",
  )
}

// versionWho says how a Bot's version was saved, and by whom (issue #1336).
export function versionWho(v: BotVersion) {
  switch (v.source) {
    case "before_versions":
      return "What it had before versions"
    case "restore":
      return v.saved_by === "main_bot" ? "Restored by the main Bot" : "Restored by you"
    case "undo":
      return "Undone by you"
    default:
      return v.saved_by === "main_bot" ? "Saved by the main Bot" : "Saved by you"
  }
}

// versionLines are a version's settings as a list of terms: the model, its effort and fallbacks, the skills and the
// tools. The instructions are shown whole beside them.
export function versionLines(s: BotSettings): [string, string][] {
  const model = s.model ? modelKey(s.provider ?? "", s.model) : defaultModelLabel
  const lines: [string, string][] = [["Model", s.effort ? `${model} (${s.effort})` : model]]
  if (s.fallbacks?.length) lines.push(["Fallbacks", s.fallbacks.join(", ")])
  if (s.skills?.length) lines.push(["Skills", s.skills.join(", ")])
  if (s.skills_off?.length) lines.push(["Skills off", s.skills_off.join(", ")])
  lines.push(["Tools", s.preset === "report" ? "Report" : "Full"])
  if (s.tools?.length) lines.push(["Tools added", s.tools.join(", ")])
  if (s.tools_off?.length) lines.push(["Tools off", s.tools_off.join(", ")])

  return lines
}
