import { Skeleton } from "@/components/ui/skeleton"

// Layout-matched loading skeletons (from Orca's ArtifactsPageSkeleton, issue #2221).
// Each wraps Skeleton in a sized flex container so callers never restyle the primitive.

export function TableSkeleton({
  rows = 5,
  columns = 4,
  label = "Loading…",
}: {
  rows?: number
  columns?: number
  label?: string
}) {
  return (
    <output aria-busy="true" className="block overflow-hidden rounded-lg border">
      <span className="sr-only">{label}</span>
      <div className="flex items-center gap-4 border-b bg-muted/30 px-3 py-2.5">
        {Array.from({ length: columns }, (_, col) => (
          <div key={col} className={col === 0 ? "flex h-3.5 flex-[2]" : "flex h-3.5 flex-1"}>
            <Skeleton style={{ flex: 1 }} />
          </div>
        ))}
      </div>
      <div className="divide-y">
        {Array.from({ length: rows }, (_, row) => (
          <div key={row} className="flex items-center gap-4 px-3 py-3">
            {Array.from({ length: columns }, (_, col) => (
              <div key={col} className={col === 0 ? "flex h-4 flex-[2]" : "flex h-4 flex-1"}>
                <Skeleton style={{ flex: 1 }} />
              </div>
            ))}
          </div>
        ))}
      </div>
    </output>
  )
}

export function ListSkeleton({ rows = 4, label = "Loading…" }: { rows?: number; label?: string }) {
  return (
    <output aria-busy="true" className="flex flex-col gap-3">
      <span className="sr-only">{label}</span>
      {Array.from({ length: rows }, (_, row) => (
        <div
          key={row}
          className="flex items-center justify-between gap-4 rounded-xl border bg-card px-4 py-3.5"
        >
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <div className="flex h-4 w-44 max-w-full">
              <Skeleton style={{ flex: 1 }} />
            </div>
            <div className="flex h-3 w-72 max-w-full">
              <Skeleton style={{ flex: 1 }} />
            </div>
          </div>
          <div className="flex h-6 w-16 shrink-0">
            <Skeleton style={{ flex: 1 }} />
          </div>
        </div>
      ))}
    </output>
  )
}

export function DetailSkeleton({
  sections = 2,
  label = "Loading…",
}: {
  sections?: number
  label?: string
}) {
  return (
    <output aria-busy="true" className="flex flex-col gap-4">
      <span className="sr-only">{label}</span>
      {Array.from({ length: sections }, (_, section) => (
        <div key={section} className="flex flex-col gap-3 rounded-xl border bg-card p-4">
          <div className="flex h-4 w-36">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-3.5 w-full">
            <Skeleton style={{ flex: 1 }} />
          </div>
          <div className="flex h-3.5 w-3/4">
            <Skeleton style={{ flex: 1 }} />
          </div>
        </div>
      ))}
    </output>
  )
}
