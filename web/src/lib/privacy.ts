// Account privacy masking helpers for screen sharing, learned from 9router-go's lib/privacy.ts
// (idempotent email masking + cross-tab localStorage sync) and OmniRoute's shared/utils/maskEmail.ts
// (masking both local part and domain while preserving TLD).

const STORAGE_KEY = "hypomnema:mask-accounts"

const EMAIL_RE = /(\*{0,3}[a-zA-Z0-9_.+-]+)@([a-zA-Z0-9-]+\.[a-zA-Z0-9-.]+)/g

function maskPart(value: string): string {
  if (value.includes("***")) return value
  if (value.length <= 2) return `${value[0] ?? ""}***`
  return `${value.slice(0, 2)}***`
}

function maskDomain(domain: string): string {
  if (domain.includes("***")) return domain
  const lastDot = domain.lastIndexOf(".")
  if (lastDot <= 0) return maskPart(domain)
  const host = domain.slice(0, lastDot)
  const tld = domain.slice(lastDot)
  return `${maskPart(host)}${tld}`
}

// maskEmail masks every email address in a string (e.g. "alice@example.com" -> "al***@ex***.com").
// Idempotent: already-masked addresses containing "***" are left unchanged.
export function maskEmail(text: string | null | undefined): string {
  if (!text) return ""
  return text.replace(EMAIL_RE, (match, user: string, domain: string) => {
    if (user.includes("***") || domain.includes("***")) return match
    return `${maskPart(user)}@${maskDomain(domain)}`
  })
}

// maskIdentifier masks an account email or plain account identifier (e.g. "work-pro" -> "wo***").
// Idempotent: values already containing "***" are left unchanged.
export function maskIdentifier(text: string | null | undefined): string {
  if (!text) return ""
  const trimmed = text.trim()
  if (!trimmed) return ""
  if (EMAIL_RE.test(trimmed)) {
    EMAIL_RE.lastIndex = 0
    return maskEmail(trimmed)
  }
  EMAIL_RE.lastIndex = 0
  if (trimmed.includes("***")) return trimmed
  return maskPart(trimmed)
}

// formatAccountLabel returns the raw label when masking is off, or a masked form when on.
export function formatAccountLabel(text: string | null | undefined, masked: boolean): string {
  if (!text) return ""
  return masked ? maskIdentifier(text) : text
}

type Listener = () => void

const listeners = new Set<Listener>()
let storageBound = false

function readStoredMask(): boolean {
  if (typeof window === "undefined") return false
  try {
    return window.localStorage.getItem(STORAGE_KEY) === "true"
  } catch {
    return false
  }
}

function notify() {
  for (const listener of listeners) listener()
}

function ensureStorageListener() {
  if (storageBound || typeof window === "undefined") return
  storageBound = true
  window.addEventListener("storage", (event) => {
    if (event.key !== STORAGE_KEY) return
    notify()
  })
}

export function getPrivacyMask(): boolean {
  return readStoredMask()
}

export function setPrivacyMask(masked: boolean): void {
  if (typeof window !== "undefined") {
    try {
      window.localStorage.setItem(STORAGE_KEY, String(masked))
    } catch {
      // Ignore storage quota / private-mode errors.
    }
  }
  notify()
}

export function subscribePrivacyMask(listener: Listener): () => void {
  ensureStorageListener()
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}
