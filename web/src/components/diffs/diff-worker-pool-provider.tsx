import { WorkerPoolContext } from "@pierre/diffs/react"
import { WorkerPoolManager } from "@pierre/diffs/worker"
// oxlint-disable-next-line import/default -- Vite's ?worker query synthesizes a default Worker constructor export.
import DiffsWorker from "@pierre/diffs/worker/worker.js?worker"
import { useSyncExternalStore, type ReactNode } from "react"

// Shared off-thread Shiki worker pool for @pierre/diffs (Apache-2.0), adapted from t3code's
// DiffWorkerPoolProvider.tsx. Uses the pure-JS highlighter ("shiki-js") to satisfy Hypomnema's
// no-WebAssembly CSP and falls back to undefined in environments without Web Workers (jsdom/Vitest).

const DIFF_WORKER_IDLE_TTL_MS = 30_000

function resolvePoolSize(): number {
  const cores =
    typeof navigator === "undefined" ? 4 : Math.max(1, navigator.hardwareConcurrency || 4)

  return Math.max(2, Math.min(4, Math.floor(cores / 2)))
}

let sharedPool:
  | {
      readonly pool: WorkerPoolManager
      consumers: number
      idleTimer: ReturnType<typeof setTimeout> | undefined
    }
  | undefined

function createSharedPool() {
  const pool = new WorkerPoolManager(
    {
      workerFactory: () => new DiffsWorker(),
      poolSize: resolvePoolSize(),
      totalASTLRUCacheSize: 160,
    },
    {
      theme: { dark: "pierre-dark", light: "pierre-light" },
      preferredHighlighter: "shiki-js",
      tokenizeMaxLineLength: 1_000,
      useTokenTransformer: true,
    },
  )

  return {
    pool,
    consumers: 0,
    idleTimer: undefined as ReturnType<typeof setTimeout> | undefined,
  }
}

function subscribeSharedPool(onStoreChange: () => void): () => void {
  if (typeof window === "undefined" || typeof Worker === "undefined") {
    return () => {}
  }

  let entry = sharedPool
  if (!entry) {
    try {
      entry = createSharedPool()
      sharedPool = entry
    } catch {
      return () => {}
    }
  }

  if (entry.idleTimer !== undefined) {
    clearTimeout(entry.idleTimer)
    entry.idleTimer = undefined
  }
  entry.consumers += 1
  onStoreChange()

  return () => {
    entry.consumers -= 1
    if (entry.consumers > 0) return
    entry.idleTimer = setTimeout(() => {
      entry.idleTimer = undefined
      entry.pool.terminate()
      if (sharedPool === entry) {
        sharedPool = undefined
      }
    }, DIFF_WORKER_IDLE_TTL_MS)
  }
}

function getPoolSnapshot(): WorkerPoolManager | undefined {
  return sharedPool?.pool
}

function getServerSnapshot(): WorkerPoolManager | undefined {
  return undefined
}

export function DiffWorkerPoolProvider({ children }: { children?: ReactNode }) {
  const workerPool = useSyncExternalStore(subscribeSharedPool, getPoolSnapshot, getServerSnapshot)

  return <WorkerPoolContext value={workerPool}>{children}</WorkerPoolContext>
}
