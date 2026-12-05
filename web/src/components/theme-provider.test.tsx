import { fireEvent, render, screen } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { ThemeProvider, useTheme } from "./theme-provider"

function ThemeProbe() {
  const { theme } = useTheme()
  return <output data-testid="theme">{theme}</output>
}

beforeEach(() => {
  localStorage.clear()
  document.documentElement.classList.remove("light", "dark")
  Object.defineProperty(window, "matchMedia", {
    writable: true,
    value: vi.fn<(query: string) => MediaQueryList>().mockImplementation((query) => ({
      matches: true,
      media: query,
      onchange: null,
      addEventListener: vi.fn<() => void>(),
      removeEventListener: vi.fn<() => void>(),
      addListener: vi.fn<() => void>(),
      removeListener: vi.fn<() => void>(),
      dispatchEvent: vi.fn<() => boolean>(() => false),
    })),
  })
})

describe("ThemeProvider keyboard shortcut", () => {
  it("toggles theme on bare d keypress", () => {
    render(
      <ThemeProvider defaultTheme="dark" disableTransitionOnChange={false}>
        <ThemeProbe />
      </ThemeProvider>,
    )

    expect(screen.getByTestId("theme")).toHaveTextContent("dark")
    fireEvent.keyDown(window, { key: "d" })
    expect(screen.getByTestId("theme")).toHaveTextContent("light")
  })

  it("ignores Shift+D, defaultPrevented events, and editable targets", () => {
    render(
      <ThemeProvider defaultTheme="dark" disableTransitionOnChange={false}>
        <ThemeProbe />
        <input aria-label="Search" />
      </ThemeProvider>,
    )

    fireEvent.keyDown(window, { key: "D", shiftKey: true })
    expect(screen.getByTestId("theme")).toHaveTextContent("dark")

    const prevented = new KeyboardEvent("keydown", { key: "d", cancelable: true })
    prevented.preventDefault()
    window.dispatchEvent(prevented)
    expect(screen.getByTestId("theme")).toHaveTextContent("dark")

    fireEvent.keyDown(screen.getByRole("textbox", { name: "Search" }), { key: "d" })
    expect(screen.getByTestId("theme")).toHaveTextContent("dark")
  })

  it.each(["dialog", "menu", "alertdialog"] as const)("ignores d while a %s is open", (role) => {
    render(
      <ThemeProvider defaultTheme="dark" disableTransitionOnChange={false}>
        <ThemeProbe />
        <div role={role}>
          <button type="button">Delete</button>
        </div>
      </ThemeProvider>,
    )

    fireEvent.keyDown(screen.getByRole("button", { name: "Delete" }), { key: "d" })
    expect(screen.getByTestId("theme")).toHaveTextContent("dark")

    fireEvent.keyDown(document.body, { key: "d" })
    expect(screen.getByTestId("theme")).toHaveTextContent("dark")
  })
})
