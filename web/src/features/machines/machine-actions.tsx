import { useMutation } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import {
  CirclePause,
  CirclePlay,
  Ellipsis,
  Gauge,
  Pencil,
  Power,
  PowerOff,
  SquareTerminal,
  Trash2,
} from "lucide-react"
import { useState } from "react"

import "@/api/client"
import { updateNodeMutation } from "@/api/generated/@tanstack/react-query.gen"
import { drainNode, removeNode, resumeNode } from "@/api/generated/sdk.gen"
import type { Node } from "@/api/generated/types.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"

import { errorText } from "@/lib/server-error"
import { machineState, noTerminal } from "./machines-state"
import { useMachinePower, useRefreshMachines } from "./use-machines"

// MachineActions is a machine's menu, after Beszel's ActionsButton (MIT, Copyright (c) 2024 henrygd,
// https://github.com/henrygd/beszel; internal/site/src/components/systems-table/systems-table-columns.tsx): Drain
// or Resume where Beszel pauses, and Remove behind a confirmation. Changed: Base UI's Menu and AlertDialog; no
// edit or copy items; a refused request shows the server's message; a provider's machine that is on can be
// stopped, and one that is stopped is started instead of drained or resumed.
export function MachineActions({ node }: { node: Node }) {
  const refresh = useRefreshMachines()
  const [removing, setRemoving] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const [limiting, setLimiting] = useState(false)
  const drained = node.status === "drained"

  const toggle = useMutation({
    mutationFn: async () =>
      drained
        ? await resumeNode({ path: { node_id: node.id } })
        : await drainNode({ path: { node_id: node.id } }),
    onSettled: refresh,
  })
  const power = useMachinePower(node)
  const state = machineState(node)
  const unreachable = noTerminal(node)
  const refused = toggle.error ?? power.error

  return (
    <div className="flex items-center justify-end gap-2">
      {refused && (
        <span role="alert" className="max-w-56 truncate text-xs font-normal text-destructive">
          {errorText(refused)}
        </span>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger
          render={<Button variant="ghost" size="icon-sm" aria-label={`Actions for ${node.name}`} />}
        >
          <Ellipsis />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" width="content">
          <DropdownMenuGroup>
            {state === "stopped" ? (
              <DropdownMenuItem onClick={() => power.mutate(true)}>
                <Power />
                Start machine
              </DropdownMenuItem>
            ) : (
              <DropdownMenuItem onClick={() => toggle.mutate()}>
                {drained ? (
                  <>
                    <CirclePlay />
                    Resume
                  </>
                ) : (
                  <>
                    <CirclePause />
                    Drain
                  </>
                )}
              </DropdownMenuItem>
            )}
            {node.machine?.state === "ready" && !node.machine.power && (
              <DropdownMenuItem onClick={() => power.mutate(false)}>
                <PowerOff />
                Stop machine
              </DropdownMenuItem>
            )}
            <DropdownMenuItem onClick={() => setRenaming(true)}>
              <Pencil />
              Rename
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => setLimiting(true)}>
              <Gauge />
              Change cap
            </DropdownMenuItem>
            {unreachable === undefined ? (
              <DropdownMenuItem
                render={
                  <Link
                    to="/machines/$nodeId/terminal"
                    params={{ nodeId: node.id }}
                    target="_blank"
                    rel="noreferrer"
                  />
                }
              >
                <SquareTerminal />
                Terminal
              </DropdownMenuItem>
            ) : (
              <DropdownMenuItem disabled title={unreachable}>
                <SquareTerminal />
                <span className="flex flex-col">
                  Terminal
                  <span className="max-w-48 text-xs whitespace-normal text-muted-foreground">
                    {unreachable}
                  </span>
                </span>
              </DropdownMenuItem>
            )}
          </DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuItem variant="destructive" onClick={() => setRemoving(true)}>
              <Trash2 />
              Remove
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>

      <RemoveMachine node={node} open={removing} onOpenChange={setRemoving} />
      {renaming && <RenameMachine node={node} onClose={() => setRenaming(false)} />}
      {limiting && <LimitMachine node={node} onClose={() => setLimiting(false)} />}
    </div>
  )
}

// RemoveMachine is the confirmation before a machine is removed, and the removal. A refusal shows the server's
// message and keeps the dialog open.
export function RemoveMachine({
  node,
  open,
  onOpenChange,
}: {
  node: Node
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const refresh = useRefreshMachines()

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={`Remove ${node.name}?`}
      consequence={
        node.machine
          ? "Its machine is destroyed at the provider, with everything on it. This cannot be undone."
          : "Its tokens stop working and it can take no more work. This cannot be undone."
      }
      action="Remove"
      run={() => removeNode({ path: { node_id: node.id } })}
      onDone={refresh}
      done={`Removed ${node.name}.`}
    />
  )
}

// RenameMachine is the dialog that gives a machine another name, where Beszel's Edit opens its system dialog.
// Only the name changes: the machine keeps its token and what it runs. A refusal, such as a name another machine
// has, shows the server's message and keeps the dialog open.
function RenameMachine({ node, onClose }: { node: Node; onClose: () => void }) {
  const refresh = useRefreshMachines()
  const [name, setName] = useState(node.name)
  const rename = useMutation({
    ...updateNodeMutation(),
    onSuccess: async () => {
      onClose()
      await refresh()
    },
  })
  const unchanged = name.trim() === "" || name.trim() === node.name

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent showCloseButton={false}>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (!unchanged)
              rename.mutate({ path: { node_id: node.id }, body: { name: name.trim() } })
          }}
        >
          <DialogHeader>
            <DialogTitle>Rename {node.name}</DialogTitle>
          </DialogHeader>
          <Field>
            <FieldLabel htmlFor="machine-rename">Name</FieldLabel>
            <Input
              id="machine-rename"
              required
              maxLength={64}
              autoComplete="off"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
            <FieldDescription>
              Only the name changes. The machine keeps its token and what it runs.
            </FieldDescription>
          </Field>
          <ErrorAlert error={rename.error} />
          <DialogFooter>
            <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
            <Button
              type="submit"
              focusableWhenDisabled={rename.isPending}
              disabled={rename.isPending || unchanged}
            >
              {rename.isPending && <Spinner data-icon="inline-start" />}
              Rename
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// LimitMachine is the dialog that sets or clears a machine's optional cap on the Dispatches it runs at once (issues
// #660, #731), as RenameMachine changes its name and Add machine sets the number first; Nomad's node_max_allocs is
// optional the same way. Empty is no cap: the requests of its work against its size decide, and 0 is sent. The next
// Task placed goes by it; work already running goes on. A refusal shows the server's message and keeps the dialog
// open.
function LimitMachine({ node, onClose }: { node: Node; onClose: () => void }) {
  const refresh = useRefreshMachines()
  const [max, setMax] = useState(node.max_dispatches ? String(node.max_dispatches) : "")
  const change = useMutation({
    ...updateNodeMutation(),
    onSuccess: async () => {
      onClose()
      await refresh()
    },
  })
  const n = max.trim() === "" ? 0 : Number(max)
  const unchanged = !Number.isInteger(n) || n < 0 || n > 64 || n === (node.max_dispatches ?? 0)

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent showCloseButton={false}>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (!unchanged)
              change.mutate({ path: { node_id: node.id }, body: { max_dispatches: n } })
          }}
        >
          <DialogHeader>
            <DialogTitle>Cap of {node.name}</DialogTitle>
          </DialogHeader>
          <Field>
            <FieldLabel htmlFor="machine-limit">Max Dispatches</FieldLabel>
            <Input
              id="machine-limit"
              type="number"
              min={1}
              max={64}
              step={1}
              inputMode="numeric"
              placeholder="No cap"
              value={max}
              onChange={(event) => setMax(event.target.value)}
            />
            <FieldDescription>
              The most Dispatches it runs at once, besides what fits its CPUs and memory. Leave
              empty for no cap. The next Task placed goes by it; work already running goes on.
            </FieldDescription>
          </Field>
          <ErrorAlert error={change.error} />
          <DialogFooter>
            <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
            <Button
              type="submit"
              focusableWhenDisabled={change.isPending}
              disabled={change.isPending || unchanged}
            >
              {change.isPending && <Spinner data-icon="inline-start" />}
              Save
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
