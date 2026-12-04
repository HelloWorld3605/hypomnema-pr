import { useState } from "react"

import type { AgentCli, CoordinatorSyncStatus } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { RuntimeMark } from "@/components/icons/runtime-mark"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { said } from "@/lib/said"
import { since } from "@/lib/time"

import { cliNames, downloadNote } from "./agent-clis-state"
import {
  useAgentCliChoice,
  useAgentCliRetry,
  useAgentCliSwitch,
  useAgentClis,
} from "./use-agent-clis"

// AgentClis is the Machines page's section for the agent CLIs every machine keeps (issue #919): one switch for the
// fleet, after Orca's switch for its managed runtimes' updates (managed-runtime-installation.ts, updatesEnabled),
// and for each CLI the version machines are told, the latest release found and the owner's choice, Automatic or a
// version a machine used before (Coder's exact version), with Orca's "Try again" for a release machines gave up on
// (AgentCliUpdateButton.tsx). A machine's own failed update is on its card (machines-columns.tsx, "Updates").
// Only the owner reads it: for another token the section is left out.
export function AgentClis() {
  const fleet = useAgentClis()
  const turn = useAgentCliSwitch()
  const [asking, setAsking] = useState(false)

  if (!fleet.data) return null

  const { on, clis, coordinator } = fleet.data

  return (
    <section aria-labelledby="agent-clis" className="mt-8 flex flex-col gap-3">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <h2 id="agent-clis" className="text-base font-semibold">
            Agent CLIs
          </h2>
          <p className="max-w-prose text-sm text-muted-foreground">
            {on
              ? "Every machine installs the version named here; new work uses it once it passes its checks, and running work keeps its own."
              : "Off: machines keep what this release pins, omp and opencode, and their own Claude Code and Codex. The latest releases are still looked up."}
          </p>
        </div>
        <span className="flex items-center gap-2 text-sm">
          <label htmlFor="agent-clis-on">Update automatically</label>
          <Switch
            id="agent-clis-on"
            checked={on}
            disabled={turn.isPending}
            onCheckedChange={(next) =>
              next
                ? setAsking(true)
                : turn.mutate(false, { onSuccess: () => said("Agent CLI updates are off") })
            }
          />
        </span>
      </div>
      {!asking && <ErrorAlert error={turn.error} />}
      {coordinator && <CoordinatorDriftBanner coordinator={coordinator} />}
      <ul className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        {clis.map((cli) => (
          <CliCard
            key={cli.name}
            cli={cli}
            on={on}
            coordinator={cli.name === "pi" ? coordinator : undefined}
          />
        ))}
      </ul>
      <TurnOn
        open={asking}
        clis={clis}
        pending={turn.isPending}
        error={turn.error}
        onOpenChange={(open) => {
          setAsking(open)
          if (!open) turn.reset()
        }}
        onConfirm={() =>
          turn.mutate(true, {
            onSuccess: () => {
              setAsking(false)
              said("Agent CLI updates are on")
            },
          })
        }
      />
    </section>
  )
}

// automatic is the choice that follows a CLI's latest release, the default.
const automatic = "automatic"

// choices are the versions a CLI may be held at, by their labels.
function choices(cli: AgentCli) {
  return {
    [automatic]: "Automatic",
    ...Object.fromEntries(cli.passed.map((version) => [version, version])),
  }
}

function CoordinatorDriftBanner({ coordinator }: { coordinator: CoordinatorSyncStatus }) {
  const hasDrift =
    coordinator.out_of_date_files.length > 0 ||
    (coordinator.fix_command !== undefined && coordinator.fix_command !== "")

  if (!hasDrift) return null

  return (
    <div
      role="alert"
      className="flex flex-col gap-1.5 rounded-xl border border-destructive/40 bg-destructive/10 px-4 py-3 text-sm"
    >
      <p className="font-medium">Coordinator files or pi are out of date on the control plane</p>
      {coordinator.out_of_date_files.length > 0 && (
        <p className="text-xs text-muted-foreground">
          Out of date: {coordinator.out_of_date_files.join(", ")}
        </p>
      )}
      {coordinator.fix_command && (
        <p className="text-xs text-muted-foreground">
          Run on the control plane host:{" "}
          <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-foreground">
            {coordinator.fix_command}
          </code>
        </p>
      )}
    </div>
  )
}

function CliCard({
  cli,
  on,
  coordinator,
}: {
  cli: AgentCli
  on: boolean
  coordinator?: CoordinatorSyncStatus
}) {
  const choose = useAgentCliChoice()
  const retry = useAgentCliRetry()
  const error = choose.error ?? retry.error

  return (
    <li
      data-testid="agent-cli"
      aria-label={cliNames[cli.name]}
      className="flex min-w-0 flex-col overflow-hidden rounded-xl border bg-card text-card-foreground"
    >
      <h3 className="flex items-center gap-2 border-b border-border/60 bg-muted/30 px-4 py-2 text-sm font-semibold">
        <RuntimeMark runtime={cli.name} />
        {cliNames[cli.name]}
      </h3>
      <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-3 gap-y-2 px-4 pt-3 text-sm">
        <dt className="text-muted-foreground">
          {cli.name === "pi" ? "Control plane uses" : "Machines use"}
        </dt>
        <dd className="flex min-w-0 flex-col gap-0.5">
          <span className="tabular-nums">
            {cli.target ?? (cli.name === "pi" ? "Control plane's own" : "Each machine's own")}
          </span>
          {cli.target && cli.downloads.length > 0 && (
            <span className="text-xs text-muted-foreground">{downloadNote(cli)}</span>
          )}
        </dd>
        {coordinator && (coordinator.pi_installed || coordinator.pi_error) && (
          <>
            <dt className="text-muted-foreground">Installed</dt>
            <dd className="flex min-w-0 flex-col gap-0.5">
              <span className="tabular-nums">{coordinator.pi_installed ?? "Not installed"}</span>
              {coordinator.pi_error && (
                <span role="alert" className="text-xs break-words text-destructive">
                  pi {coordinator.pi_wanted ?? ""} not used: {coordinator.pi_error}
                  {coordinator.pi_tries ? ` · ${coordinator.pi_tries} tries` : ""}
                </span>
              )}
            </dd>
          </>
        )}
        <dt className="text-muted-foreground">Latest</dt>
        <dd className="flex min-w-0 flex-col gap-0.5">
          <span className="tabular-nums">{cli.latest ?? "Not found yet"}</span>
          {cli.looked_at && (
            <span className="text-xs text-muted-foreground">Looked up {since(cli.looked_at)}</span>
          )}
          {cli.lookup_error && (
            <span role="alert" className="text-xs break-words text-destructive">
              Last lookup failed: {cli.lookup_error}
            </span>
          )}
        </dd>
      </dl>
      <div className="mt-auto flex flex-col gap-2 px-4 pt-3 pb-4">
        <div className="flex items-center justify-between gap-2">
          <Select
            items={choices(cli)}
            value={cli.fixed ?? automatic}
            disabled={choose.isPending}
            onValueChange={(next) => {
              if (!next) return
              const version = next === automatic ? "" : next
              choose.mutate(
                { name: cli.name, version },
                {
                  onSuccess: () =>
                    said(
                      version
                        ? `${cliNames[cli.name]} is held at ${version}`
                        : `${cliNames[cli.name]} follows its latest release`,
                    ),
                },
              )
            }}
          >
            <SelectTrigger size="sm" aria-label={`${cliNames[cli.name]} version`}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={automatic}>Automatic</SelectItem>
              {cli.passed.map((version) => (
                <SelectItem key={version} value={version}>
                  {version}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button
            variant="outline"
            size="xs"
            disabled={!on || retry.isPending}
            focusableWhenDisabled={retry.isPending}
            title={
              cli.name === "pi"
                ? "Try this pi release on the control plane again"
                : "Machines that gave up on this release try it again"
            }
            onClick={() =>
              retry.mutate(cli.name, {
                onSuccess: () => said(`Machines try ${cliNames[cli.name]} again`),
              })
            }
          >
            {retry.isPending && <Spinner data-icon="inline-start" />}
            Try again
          </Button>
        </div>
        {error && <ErrorAlert error={error} />}
      </div>
    </li>
  )
}

// TurnOn asks before every machine changes its CLIs, and says what each will download (the owner's yes, issue #919).
function TurnOn({
  open,
  clis,
  pending,
  error,
  onOpenChange,
  onConfirm,
}: {
  open: boolean
  clis: AgentCli[]
  pending: boolean
  error: unknown
  onOpenChange: (open: boolean) => void
  onConfirm: () => void
}) {
  return (
    <AlertDialog open={open} onOpenChange={onOpenChange}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Update the agent CLIs on every machine?</AlertDialogTitle>
          <AlertDialogDescription>
            Each machine that keeps its own copies installs these versions and its new work uses
            them. Running work keeps its own, and a machine whose install fails keeps the version it
            has. Later releases follow by themselves.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <ul className="flex flex-col gap-1 text-sm">
          {clis.map((cli) => {
            const version = cli.fixed ?? cli.latest
            return (
              <li key={cli.name} className="flex flex-wrap gap-x-2">
                <span className="font-medium">{cliNames[cli.name]}</span>
                <span className="tabular-nums">
                  {version ?? "each machine's own, until a release is found"}
                </span>
              </li>
            )
          })}
        </ul>
        <ErrorAlert error={error} />
        <AlertDialogFooter>
          <AlertDialogCancel>Keep them as they are</AlertDialogCancel>
          <AlertDialogAction focusableWhenDisabled={pending} disabled={pending} onClick={onConfirm}>
            {pending && <Spinner data-icon="inline-start" />}
            Update every machine
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
