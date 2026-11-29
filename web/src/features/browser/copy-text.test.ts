import { afterEach, describe, expect, it, vi } from "vitest"

import { copyText } from "./copy-text"

const clipboard = (writeText: (text: string) => Promise<void>) =>
  vi.spyOn(navigator, "clipboard", "get").mockReturnValue({ writeText } as unknown as Clipboard)

// jsdom has no execCommand; the device's own is stood for.
const execCommand = (works: boolean) => {
  const run = vi.fn(() => works)
  Object.defineProperty(document, "execCommand", { value: run, configurable: true })

  return run
}

afterEach(() => {
  Reflect.deleteProperty(document, "execCommand")
})

describe("copying what the page copied to this device", () => {
  it("writes it to the device's clipboard", async () => {
    const writeText = vi.fn(async () => undefined)
    clipboard(writeText)
    const legacy = execCommand(true)

    expect(await copyText("sk-made-up-1375")).toBe("copied")
    expect(writeText).toHaveBeenCalledWith("sk-made-up-1375")
    expect(legacy).not.toHaveBeenCalled()
  })

  it("falls back to the selection's copy when the clipboard refuses, and says when both refuse", async () => {
    clipboard(async () => {
      throw new DOMException("Document is not focused.", "NotAllowedError")
    })
    const legacy = execCommand(true)

    expect(await copyText("sk-made-up-1375")).toBe("copied")
    expect(legacy).toHaveBeenCalledWith("copy")
    expect(document.querySelector("textarea")).toBeNull()

    execCommand(false)
    expect(await copyText("sk-made-up-1375")).toBe("failed")
  })

  it("gives up on a write that never settles", async () => {
    vi.useFakeTimers()
    clipboard(() => new Promise(() => undefined))
    execCommand(false)

    const result = copyText("sk-made-up-1375")
    await vi.advanceTimersByTimeAsync(3000)
    expect(await result).toBe("failed")
    vi.useRealTimers()
  })
})
