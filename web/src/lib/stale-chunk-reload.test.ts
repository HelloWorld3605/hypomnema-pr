import { afterEach, expect, test, vi } from "vitest"

import { isStaleChunkReloadPending, registerStaleChunkReload } from "./stale-chunk-reload"

afterEach(() => {
  window.sessionStorage.clear()
  vi.restoreAllMocks()
})

test("reloads once on vite:preloadError and guards against loops within 10 seconds", () => {
  let current = 50_000
  const reload = vi.fn<() => void>()
  const unregister = registerStaleChunkReload({ reload, now: () => current })

  try {
    expect(isStaleChunkReloadPending()).toBe(false)

    window.dispatchEvent(new Event("vite:preloadError"))
    expect(reload).toHaveBeenCalledTimes(1)
    expect(isStaleChunkReloadPending()).toBe(true)

    // Within 10s guard window: must not reload again.
    current += 9_999
    window.dispatchEvent(new Event("vite:preloadError"))
    expect(reload).toHaveBeenCalledTimes(1)

    // Past 10s guard window: allowed to reload again.
    current += 2
    window.dispatchEvent(new Event("vite:preloadError"))
    expect(reload).toHaveBeenCalledTimes(2)
  } finally {
    unregister()
  }

  expect(isStaleChunkReloadPending()).toBe(false)
})

test("does not reload when sessionStorage is unavailable", () => {
  const reload = vi.fn<() => void>()
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
    throw new Error("storage blocked")
  })
  const unregister = registerStaleChunkReload({ reload })

  try {
    window.dispatchEvent(new Event("vite:preloadError"))
    expect(reload).not.toHaveBeenCalled()
    expect(isStaleChunkReloadPending()).toBe(false)
  } finally {
    unregister()
  }
})
