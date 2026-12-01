import { createCodePlugin } from "@streamdown/code"
import type { ThemeRegistrationRaw } from "shiki"
import githubLight from "shiki/themes/github-light.mjs"

// codePlugin colours the code of every Markdown view (the chat, a folder's file, an artifact) with one pair of
// Shiki themes, so code reads the same in each (issue #1474). Dark is github-dark-default, whose comments read on
// the dark code surface (#1466); light is github-light with each syntax colour darkened to 4.5:1, as t3code darkens
// pierre-light (apps/web/src/lib/readableSyntaxTheme.ts, MIT, Copyright (c) 2026 T3 Tools Inc.).

const minContrast = 4.5
// The darkest light code surface is github-light's background of a changed line (#ffebda, luminance 0.857),
// rounded down for margin; the code block (--secondary) and the other diff backgrounds are lighter.
const darkestSurfaceLuminance = 0.85

function channelLuminance(channel: number) {
  const value = channel / 255
  return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
}

function luminance([r, g, b]: number[]) {
  return (
    0.2126 * channelLuminance(r!) + 0.7152 * channelLuminance(g!) + 0.0722 * channelLuminance(b!)
  )
}

const rgbOf = (color: string) =>
  /^#[0-9a-f]{6}$/i.test(color)
    ? [1, 3, 5].map((start) => Number.parseInt(color.slice(start, start + 2), 16))
    : undefined

// darkened darkens a #rrggbb colour in steps that keep its hue until it reads at 4.5:1 against a lighter colour of
// the given luminance.
function darkened(color: string, against: number) {
  let rgb = rgbOf(color)
  if (!rgb) return color
  const reads = (rgb: number[]) => (against + 0.05) / (luminance(rgb) + 0.05) >= minContrast
  if (reads(rgb)) return color
  while (!reads(rgb)) rgb = rgb.map((channel) => Math.floor(channel * 0.96))
  return `#${rgb.map((channel) => channel.toString(16).padStart(2, "0")).join("")}`
}

// Each syntax colour is darkened until it reads on light code. A scope with a dark fill of its own
// (carriage-return, untracked markup) draws light text on it: its fill is darkened until that text reads instead.
export const readableLightTheme: ThemeRegistrationRaw = {
  ...githubLight,
  name: "hypomnema-light",
  tokenColors: githubLight.tokenColors?.map((rule) => {
    const { foreground, background } = rule.settings
    if (!foreground) return rule
    const fill = background && rgbOf(background)
    if (fill && luminance(fill) < darkestSurfaceLuminance) {
      const text = rgbOf(foreground)
      return text
        ? {
            ...rule,
            settings: { ...rule.settings, background: darkened(background, luminance(text)) },
          }
        : rule
    }
    return {
      ...rule,
      settings: { ...rule.settings, foreground: darkened(foreground, darkestSurfaceLuminance) },
    }
  }),
}

export const codePlugin = createCodePlugin({ themes: [readableLightTheme, "github-dark-default"] })
