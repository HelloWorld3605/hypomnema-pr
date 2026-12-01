import githubLight from "shiki/themes/github-light.mjs"
import { describe, expect, it } from "vitest"

import { codePlugin, readableLightTheme } from "./code-plugin"

function luminance(color: string) {
  const [r, g, b] = [1, 3, 5].map((start) => {
    const value = Number.parseInt(color.slice(start, start + 2), 16) / 255
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  }) as [number, number, number]
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(a: string, b: string) {
  const [x, y] = [luminance(a), luminance(b)]
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05)
}

// What light code sits on: the code block (--secondary, zinc-50), Shiki's editor background and the token
// backgrounds of github-light's diff scopes.
const lightSurfaces = ["#fafafa", "#ffffff", "#ffeef0", "#f0fff4", "#ffebda"]

const rules = (theme: typeof githubLight) =>
  (theme.tokenColors ?? []).flatMap(({ scope, settings }) =>
    settings.foreground ? [{ scope, ...settings, foreground: settings.foreground }] : [],
  )

describe("code plugin", () => {
  it("highlights light code at 4.5:1 on every light code surface", () => {
    for (const { scope, foreground, background } of rules(readableLightTheme)) {
      // A scope with a dark fill draws light text on it and keeps github-light's colours (the next test).
      if (background && !lightSurfaces.includes(background)) continue
      for (const surface of background ? [background] : lightSurfaces) {
        expect
          .soft(
            contrast(foreground, surface),
            `${JSON.stringify(scope)} ${foreground} on ${surface}`,
          )
          .toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it("keeps github-light's hues and tells its colors apart", () => {
    const base = rules(githubLight)
    const readable = rules(readableLightTheme)
    expect(readable.map(({ scope }) => scope)).toEqual(base.map(({ scope }) => scope))
    const distinct = (list: typeof base) => new Set(list.map(({ foreground }) => foreground)).size
    expect(distinct(readable)).toBe(distinct(base))
    const filled = (list: typeof base) =>
      list.filter(({ background }) => background && !lightSurfaces.includes(background))
    expect(filled(readable)).toEqual(filled(base))
  })

  it("pairs the light theme with github-dark-default", () => {
    const [light, dark] = codePlugin.getThemes()
    expect(light).toBe(readableLightTheme)
    expect(dark).toBe("github-dark-default")
  })
})
