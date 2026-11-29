// copyText puts a text on this device's clipboard: the Clipboard API, then the selection's copy for a browser
// without it (a phone on plain HTTP). It never throws.
//
// Adapted from OpenMausBot (src/lib/copy-text.ts, Apache License 2.0, Copyright 2026 Milind Soni and OpenMausBot
// contributors; third_party/openmausbot/). Changed: text only, with no desktop bridge and no feedback state.

export type CopyResult = "copied" | "failed"

// A write that never settles is given up on; Chromium refuses a write from a page without the focus at once.
const writeTimeoutMs = 3000

function writeWeb(text: string): Promise<boolean> {
  return new Promise((resolve) => {
    let done = false
    const finish = (ok: boolean) => {
      if (done) return
      done = true
      clearTimeout(timer)
      resolve(ok)
    }
    const timer = setTimeout(() => finish(false), writeTimeoutMs)

    try {
      if (!navigator.clipboard?.writeText) {
        finish(false)

        return
      }
      Promise.resolve(navigator.clipboard.writeText(text)).then(
        () => finish(true),
        () => finish(false),
      )
    } catch {
      finish(false)
    }
  })
}

// writeLegacy copies a selected text area's text, which a browser without the Clipboard API still allows.
function writeLegacy(text: string): boolean {
  if (!document.body || typeof document.execCommand !== "function") return false

  const active = document.activeElement as HTMLElement | null
  const area = document.createElement("textarea")
  area.value = text
  area.setAttribute("readonly", "")
  area.style.position = "fixed"
  area.style.left = "-9999px"
  try {
    document.body.appendChild(area)
    area.select()
    area.setSelectionRange(0, text.length)

    return document.execCommand("copy")
  } catch {
    return false
  } finally {
    area.remove()
    active?.focus?.({ preventScroll: true })
  }
}

export async function copyText(text: string): Promise<CopyResult> {
  if (await writeWeb(text)) return "copied"

  return writeLegacy(text) ? "copied" : "failed"
}
