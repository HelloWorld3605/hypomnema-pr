import type { ChatMessage } from "@/api/generated/types.gen"

const backgroundCommandWakeRe = /^Background command bg_[A-Za-z0-9_]+ /u

const movedToMainRe =
  /^Runs? (run_[A-Za-z0-9_]+(?:, run_[A-Za-z0-9_]+)*) moved to chat cht_[A-Za-z0-9_]+, the Bot's main chat now;/u
const movedFromMainRe =
  /^Runs? (run_[A-Za-z0-9_]+(?:, run_[A-Za-z0-9_]+)*) moved here from chat cht_[A-Za-z0-9_]+/u
const routedSenderRe = /^Run run_[A-Za-z0-9_]+ went to chat cht_[A-Za-z0-9_]+ of ([^,;]+),/u
const routedOwnerRe =
  /^(.+?) created run run_[A-Za-z0-9_]+ on (\S+) from its chat cht_[A-Za-z0-9_]+;/u
const assignedRunRe = /^The owner assigned run run_[A-Za-z0-9_]+ to this chat\./u

const connGrantedRe = /^Connection granted: the owner gave you ([^,]+), always for this Bot\./u
const connDeclinedRe = /^Connection declined: the owner did not give you (.+?)\.(?:\s|$)/u
const connNotGrantedRe = /^Connection not granted: (\S+) was not given, since (.+?)\.(?:\s|$)/u

const skillGrantedRe = /^Skill granted: the owner enabled skill ([^,]+), always for this Bot\./u
const skillDeclinedRe = /^Skill declined: the owner did not enable skill (.+?)\.(?:\s|$)/u
const skillNotGrantedRe = /^Skill not granted: (.+?) was not enabled, since (.+?)\.(?:\s|$)/u

const repoGrantedRe =
  /^Repository granted: the owner assigned repository ([^,]+), always for this Bot\./u
const repoDeclinedRe = /^Repository declined: the owner did not assign repository (.+?)\.(?:\s|$)/u
const repoNotGrantedRe = /^Repository not granted: (.+?) was not assigned, since (.+?)\.(?:\s|$)/u

// isHiddenSystemNotice identifies LLM-only system wake rows that should not appear in the human chat timeline.
export function isHiddenSystemNotice(m: ChatMessage): boolean {
  return m.role === "system" && m.kind === "wake" && !m.wake && backgroundCommandWakeRe.test(m.text)
}

// humanizeSystemNotice rewrites legacy or LLM-oriented system notice text into clean, human-readable copy
// with no raw run_/cht_ IDs, CLI instructions, second-person LLM prompts, or internal runtime names.
export function humanizeSystemNotice(text: string): string {
  if (text.startsWith("pi's model call failed: ")) {
    return `Model call failed: ${text.slice("pi's model call failed: ".length)}`
  }
  if (text.startsWith("pi's compaction failed: ")) {
    return `Context compaction failed: ${text.slice("pi's compaction failed: ".length)}`
  }

  let match = movedToMainRe.exec(text)
  if (match?.[1]) {
    const count = match[1].split(",").length

    return count === 1
      ? "1 run moved to this bot's main chat"
      : `${count} runs moved to this bot's main chat`
  }

  match = movedFromMainRe.exec(text)
  if (match?.[1]) {
    const count = match[1].split(",").length

    return count === 1
      ? "1 run moved here from the previous main chat"
      : `${count} runs moved here from the previous main chat`
  }

  match = routedSenderRe.exec(text)
  if (match?.[1]) {
    return `Run routed to ${match[1].trim()}'s chat`
  }

  match = routedOwnerRe.exec(text)
  if (match?.[1] && match[2]) {
    return `${match[1].trim()} routed a run on ${match[2]} to this chat`
  }

  if (assignedRunRe.test(text)) {
    return "Run assigned to this chat"
  }

  match = connGrantedRe.exec(text)
  if (match?.[1]) {
    return `Connection granted: ${match[1].trim()}`
  }

  match = connDeclinedRe.exec(text)
  if (match?.[1]) {
    return `Connection declined: ${match[1].trim()}`
  }

  match = connNotGrantedRe.exec(text)
  if (match?.[1] && match[2]) {
    return `Connection not granted: ${match[1].trim()} (${match[2].trim()})`
  }

  match = skillGrantedRe.exec(text)
  if (match?.[1]) {
    return `Skill granted: ${match[1].trim()}`
  }

  match = skillDeclinedRe.exec(text)
  if (match?.[1]) {
    return `Skill declined: ${match[1].trim()}`
  }

  match = skillNotGrantedRe.exec(text)
  if (match?.[1] && match[2]) {
    return `Skill not granted: ${match[1].trim()} (${match[2].trim()})`
  }

  match = repoGrantedRe.exec(text)
  if (match?.[1]) {
    return `Repository granted: ${match[1].trim()}`
  }

  match = repoDeclinedRe.exec(text)
  if (match?.[1]) {
    return `Repository declined: ${match[1].trim()}`
  }

  match = repoNotGrantedRe.exec(text)
  if (match?.[1] && match[2]) {
    return `Repository not granted: ${match[1].trim()} (${match[2].trim()})`
  }

  return text
}
