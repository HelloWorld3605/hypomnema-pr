// Reloads the page when Vite fails to load a dynamic chunk after a redeploy, with a 10-second sessionStorage guard
// to prevent reload loops. From Coder (site/src/utils/staleChunkReload.ts:12-35).

const RELOAD_TIMESTAMP_STORAGE_KEY = "preload-reload"
const RELOAD_GUARD_MS = 10_000

let reloadPending = false

export interface StaleChunkReloadOptions {
  reload?: () => void
  now?: () => number
}

export function registerStaleChunkReload(options?: StaleChunkReloadOptions): () => void {
  const reload = options?.reload ?? (() => window.location.reload())
  const now = options?.now ?? (() => Date.now())

  const onPreloadError = () => {
    try {
      const lastReloadAt = window.sessionStorage.getItem(RELOAD_TIMESTAMP_STORAGE_KEY)
      const current = now()

      if (lastReloadAt && current - Number(lastReloadAt) <= RELOAD_GUARD_MS) {
        return
      }

      window.sessionStorage.setItem(RELOAD_TIMESTAMP_STORAGE_KEY, String(current))
    } catch {
      // Storage unavailable (e.g. restricted sandbox); avoid an unguarded reload loop.
      return
    }

    reloadPending = true
    reload()
  }

  window.addEventListener("vite:preloadError", onPreloadError)

  return () => {
    window.removeEventListener("vite:preloadError", onPreloadError)
    reloadPending = false
  }
}

// Reports whether a stale-chunk reload is underway. Vite dispatches `vite:preloadError` synchronously before
// rethrowing the import error, so this is already true when the failed import reaches an error boundary.
export function isStaleChunkReloadPending(): boolean {
  return reloadPending
}
