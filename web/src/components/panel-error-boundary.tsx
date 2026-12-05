import { Check, CircleAlert, Copy, RotateCcw } from "lucide-react"
import { Component, type ErrorInfo, type ReactNode, useState } from "react"

import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { isStaleChunkReloadPending } from "@/lib/stale-chunk-reload"

interface PanelErrorBoundaryProps {
  name?: string
  resetKey?: string | number
  children: ReactNode
}

interface PanelErrorBoundaryState {
  error: Error | null
  prevResetKey: string | number | undefined
}

// PanelErrorBoundary isolates render errors in heavy or third-party panels (diffs, PDF, DOCX, Monaco, MCP apps,
// Grid panes) so a throw in one panel never white-screens the rest of the app.
// From Coder (GlobalErrorBoundary.tsx) and t3code (routes/__root.tsx:257-294).
export class PanelErrorBoundary extends Component<
  PanelErrorBoundaryProps,
  PanelErrorBoundaryState
> {
  override state: PanelErrorBoundaryState = {
    error: null,
    prevResetKey: this.props.resetKey,
  }

  static getDerivedStateFromError(error: unknown): Partial<PanelErrorBoundaryState> {
    return { error: error instanceof Error ? error : new Error(String(error)) }
  }

  static getDerivedStateFromProps(
    props: PanelErrorBoundaryProps,
    state: PanelErrorBoundaryState,
  ): Partial<PanelErrorBoundaryState> | null {
    if (props.resetKey !== state.prevResetKey) {
      return { error: null, prevResetKey: props.resetKey }
    }
    return null
  }

  override componentDidCatch(_error: Error, _info: ErrorInfo) {
    // Error is rendered in the fallback UI; no-op keeps React satisfied.
  }

  private handleReset = () => {
    this.setState({ error: null })
  }

  override render() {
    const { error } = this.state
    if (!error) return this.props.children

    if (isStaleChunkReloadPending()) {
      return (
        <div className="flex min-h-0 flex-1 items-center justify-center p-6">
          <Spinner />
        </div>
      )
    }

    return <PanelErrorFallback name={this.props.name} error={error} onReset={this.handleReset} />
  }
}

function PanelErrorFallback({
  name,
  error,
  onReset,
}: {
  name?: string
  error: Error
  onReset: () => void
}) {
  const [copied, setCopied] = useState(false)
  const report = [name ? `Panel: ${name}` : null, `${error.name}: ${error.message}`, error.stack]
    .filter(Boolean)
    .join("\n")

  const copy = () => {
    if (!navigator.clipboard?.writeText) return
    void navigator.clipboard.writeText(report).then(() => {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 2000)
    })
  }

  return (
    <div
      role="alert"
      className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 p-6 text-center"
    >
      <CircleAlert className="size-6 text-destructive" aria-hidden="true" />
      <div className="flex max-w-md flex-col gap-1">
        <p className="text-sm font-medium text-foreground">
          {name ? `${name} ran into an error` : "Something went wrong"}
        </p>
        {error.message && (
          <p className="line-clamp-3 text-xs text-muted-foreground">{error.message}</p>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-center gap-2">
        <Button size="sm" variant="outline" onClick={onReset}>
          <RotateCcw data-icon="inline-start" aria-hidden="true" />
          Try again
        </Button>
        <Button size="sm" variant="ghost" onClick={copy}>
          {copied ? (
            <Check data-icon="inline-start" aria-hidden="true" />
          ) : (
            <Copy data-icon="inline-start" aria-hidden="true" />
          )}
          {copied ? "Copied" : "Copy error"}
        </Button>
      </div>
    </div>
  )
}
