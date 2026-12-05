import { Link, useLocation, useRouter, type ErrorComponentProps } from "@tanstack/react-router"
import { Check, Copy, RotateCcw } from "lucide-react"
import { useState } from "react"

import { Button, buttonVariants } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { isStaleChunkReloadPending } from "@/lib/stale-chunk-reload"

function errorMessage(error: unknown): string | undefined {
  if (error instanceof Error && error.message) return error.message
  if (typeof error === "string" && error) return error
  return undefined
}

function isChunkLoadError(error: unknown): boolean {
  const message = errorMessage(error) ?? ""
  return (
    message.includes("Failed to fetch dynamically imported module") ||
    message.includes("Importing a module script failed") ||
    message.includes("error loading dynamically imported module")
  )
}

function formatErrorReport(error: unknown, pathname: string): string {
  const lines = [`Path: ${pathname}`]
  if (error instanceof Error) {
    lines.push(`${error.name}: ${error.message}`)
    if (error.stack) lines.push(error.stack)
  } else if (error !== undefined && error !== null) {
    lines.push(String(error))
  } else {
    lines.push("Unknown error")
  }
  return lines.join("\n")
}

// RouteErrorView is the root and default TanStack Router error boundary.
// From t3code (apps/web/src/routes/__root.tsx:257-294) and Coder (GlobalErrorBoundary.tsx).
export function RouteErrorView({ error, reset }: ErrorComponentProps) {
  const router = useRouter()
  const pathname = useLocation({ select: (location) => location.pathname })
  const [copied, setCopied] = useState(false)

  if (isStaleChunkReloadPending()) {
    return (
      <main className="flex h-dvh w-full items-center justify-center bg-background">
        <Spinner />
      </main>
    )
  }

  const message = errorMessage(error) ?? "An unexpected error occurred."
  const report = formatErrorReport(error, pathname)

  const copy = () => {
    if (!navigator.clipboard?.writeText) return
    void navigator.clipboard.writeText(report).then(() => {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 2000)
    })
  }

  return (
    <main
      role="alert"
      className="flex min-h-dvh w-full items-center justify-center bg-background p-6"
    >
      <div className="flex w-full max-w-lg flex-col gap-5">
        <div className="flex flex-col gap-1.5">
          <h1 className="text-lg font-medium text-foreground">Something went wrong</h1>
          <p className="text-sm text-muted-foreground">{message}</p>
        </div>

        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            onClick={() => {
              if (isChunkLoadError(error)) {
                window.location.reload()
                return
              }
              reset()
              void router.invalidate()
            }}
          >
            <RotateCcw data-icon="inline-start" aria-hidden="true" />
            Try again
          </Button>
          <Button size="sm" variant="outline" onClick={() => window.location.reload()}>
            Reload app
          </Button>
          <Button size="sm" variant="outline" onClick={copy}>
            {copied ? (
              <Check data-icon="inline-start" aria-hidden="true" />
            ) : (
              <Copy data-icon="inline-start" aria-hidden="true" />
            )}
            {copied ? "Copied" : "Copy error"}
          </Button>
        </div>

        <div className="overflow-hidden rounded-lg border border-border/70 bg-background/55">
          <p className="px-3 py-1.5 text-xs font-medium text-muted-foreground">Error details</p>
          <pre className="max-h-64 overflow-auto border-t border-border/70 bg-background/80 px-3 py-2 font-mono text-xs whitespace-pre-wrap text-foreground/85">
            {report}
          </pre>
        </div>
      </div>
    </main>
  )
}

// RouteNotFoundView handles unmatched routes cleanly.
// From t3code (apps/web/src/routes/__root.tsx:122-141).
export function RouteNotFoundView() {
  return (
    <main className="flex min-h-0 min-w-0 flex-1 items-center justify-center p-6">
      <div className="flex max-w-sm flex-col items-center gap-4 text-center">
        <h1 className="text-lg font-medium text-foreground">Page not found</h1>
        <p className="text-sm text-muted-foreground">
          This link does not point to a page in Hypomnema.
        </p>
        <Link to="/" replace className={buttonVariants()}>
          Go home
        </Link>
      </div>
    </main>
  )
}
