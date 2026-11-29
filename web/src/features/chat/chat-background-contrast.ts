// Adapted from OpenClaw, ui/src/components/session-background-contrast.ts (MIT).
// Copyright (c) 2026 OpenClaw Foundation. See web/THIRD_PARTY_NOTICES.md.
import { backgroundImageOpacityLimit } from "./chat-background-opacity"

// Chat prose, timeline labels and links that are painted directly on the chat surface.
const foregrounds = [
  "var(--foreground)",
  "color-mix(in oklab, var(--foreground) 90%, transparent)",
  "color-mix(in oklab, var(--foreground) 80%, transparent)",
  "var(--muted-foreground)",
  "var(--secondary-label)",
  "var(--info-foreground)",
]

export function readChatBackgroundOpacity(element: HTMLElement): number {
  const canvas = document.createElement("canvas")
  canvas.width = canvas.height = 1
  const pixels = canvas.getContext("2d", { willReadFrequently: true })
  if (!pixels) return 0

  const probe = document.createElement("span")
  probe.style.cssText = "position:absolute;visibility:hidden;pointer-events:none"
  element.append(probe)
  try {
    const color = (value: string) => {
      pixels.clearRect(0, 0, 1, 1)
      pixels.fillStyle = value
      pixels.fillRect(0, 0, 1, 1)
      return [...pixels.getImageData(0, 0, 1, 1).data]
    }
    const surface = color(getComputedStyle(element).backgroundColor)
    if (surface[3] !== 255) return 0

    const text = foregrounds.map((token) => {
      probe.style.color = token
      return color(getComputedStyle(probe).color)
    })
    const opacity = backgroundImageOpacityLimit(surface.slice(0, 3), text)
    return getComputedStyle(element).colorScheme === "light" ? opacity * 0.65 : opacity
  } finally {
    probe.remove()
  }
}
