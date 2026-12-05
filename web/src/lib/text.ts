export function firstLine(text: string, max = 120) {
  const line = text.trim().split("\n")[0] ?? ""

  return line.length > max ? `${line.slice(0, max - 1)}…` : line
}

const failureClassLabels: Record<string, string> = {
  worker_error: "worker error",
  start_failed: "failed to start",
  rate_limited: "rate limited",
  policy_refusal: "policy refusal",
  needs_auth: "needs sign-in",
  lease_lost: "connection lost",
  exited_unreported: "exited unexpectedly",
  stop_timeout: "stop timed out",
  context_overflow: "context limit reached",
  dependency_failed: "dependency failed",
  dispatch_unknown: "worker state unknown",
}

const failureClassRe = new RegExp(`\\b(${Object.keys(failureClassLabels).join("|")})\\b`, "gu")

// humanizeFailureText replaces raw snake_case failure-class enums inside user-facing text.
export function humanizeFailureText(text: string): string {
  return text.replace(failureClassRe, (token) => failureClassLabels[token] ?? token)
}

// humanizeKind turns a snake_case evidence or status kind (e.g. "pull_request") into sentence case ("Pull request").
export function humanizeKind(kind: string): string {
  const words = kind.replace(/_/gu, " ").trim()

  return words ? words[0]!.toUpperCase() + words.slice(1) : kind
}
