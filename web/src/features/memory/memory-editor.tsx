import { useState, type ReactNode } from "react"

import type { MemoryEntry } from "@/api/generated/types.gen"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { UnsavedChangesDialog } from "@/components/unsaved-changes-dialog"
import { useUnsavedGuard } from "@/hooks/use-unsaved-guard"
import { errorText } from "@/lib/server-error"
import { since } from "@/lib/time"
import { memoryEntries, memoryUsed } from "@/features/bots/bots-state"

// MemoryEditor is a memory kept by agents, an entry a line, that the owner reads and edits by hand, as the owner
// of an agent of OpenClaw, Hermes or OpenMausBot edits its memory file: a Bot's, an agent's shared by its workers,
// and the one about the owner (issue #21). The agents write it while the owner reads: a field he has not touched
// follows what the server holds; one he is editing is kept, and says the memory changed under it. Saving replaces
// the whole memory, as OpenMausBot's "Overwrite with mine". Under the field, each entry the server holds says when it
// was last written (issue #2176), as the notes below it say theirs, so the owner sees which facts are stale; an entry
// kept before dates were is "undated".
export function MemoryEditor({
  id,
  label,
  memory,
  entries,
  limit,
  writer,
  help,
  save,
}: {
  id: string
  label: string
  // memory is what the server holds now; limit is the most characters it takes.
  memory: string
  // entries are memory's entries with when each was last written; absent from a server that does not say.
  entries?: MemoryEntry[]
  limit: number
  // writer says who else writes it, for the line shown when it changed while the owner was editing.
  writer: string
  help: ReactNode
  // save stores the owner's text and resolves to the memory as kept.
  save: {
    mutate: (text: string, options: { onSuccess: (stored: string) => void }) => void
    isPending: boolean
    error: unknown
    reset: () => void
  }
}) {
  // base is the memory the server holds, as last read or saved; draft is what the owner sees and types.
  const [base, setBase] = useState(memory)
  const [draft, setDraft] = useState(memory)

  const dirty = draft !== base
  const changedUnder = memory !== base
  if (changedUnder && !dirty) {
    setBase(memory)
    setDraft(memory)
  }
  const guard = useUnsavedGuard(dirty)

  const used = memoryUsed(dirty ? memoryEntries(draft).join("\n") : memory)
  const over = used > limit

  return (
    <form
      aria-labelledby={id}
      className="flex flex-col gap-2"
      onSubmit={(event) => {
        event.preventDefault()
        save.mutate(draft, {
          onSuccess: (stored) => {
            guard.bypass()
            setBase(stored)
            setDraft(stored)
          },
        })
      }}
    >
      <div className="flex flex-wrap items-baseline gap-x-3">
        <label id={id} htmlFor={`${id}-text`} className="text-sm font-medium">
          {label}
        </label>
        <span className={over ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>
          {used.toLocaleString("en-US")} of {limit.toLocaleString("en-US")} characters
        </span>
      </div>
      <Textarea
        id={`${id}-text`}
        rows={Math.min(12, Math.max(3, memoryEntries(draft).length + 1))}
        placeholder="Nothing kept yet."
        value={draft}
        onChange={(event) => {
          save.reset()
          setDraft(event.target.value)
        }}
      />
      <p className="text-xs text-muted-foreground">{help}</p>
      {entries && entries.length > 0 && <EntryDates id={id} entries={entries} />}
      {changedUnder && dirty && (
        <p className="text-xs text-muted-foreground">
          {writer} changed this memory while you were editing. Saving replaces it with what is here.
        </p>
      )}
      {save.error ? (
        <Alert variant="destructive">
          <AlertDescription>{errorText(save.error)}</AlertDescription>
        </Alert>
      ) : null}
      {dirty && (
        <div className="flex flex-wrap items-center justify-end gap-2">
          {!save.isPending && (
            <Button
              type="button"
              variant="ghost"
              onClick={() => {
                save.reset()
                setBase(memory)
                setDraft(memory)
              }}
            >
              Discard changes
            </Button>
          )}
          <Button
            type="submit"
            focusableWhenDisabled={save.isPending}
            disabled={save.isPending || over}
          >
            {save.isPending && <Spinner data-icon="inline-start" />}
            Save memory
          </Button>
        </div>
      )}
      <UnsavedChangesDialog guard={guard} />
    </form>
  )
}

// EntryDates lists the memory's entries as the server holds them, each with when it was last written.
function EntryDates({ id, entries }: { id: string; entries: MemoryEntry[] }) {
  return (
    <section aria-labelledby={`${id}-dates`} className="flex flex-col gap-1">
      <h3 id={`${id}-dates`} className="text-xs font-medium text-muted-foreground">
        Last written
      </h3>
      <ul className="flex flex-col gap-0.5">
        {entries.map((entry, i) => (
          <li key={`${i}-${entry.text}`} className="flex min-w-0 gap-3 text-xs">
            <span
              className="w-16 shrink-0 text-muted-foreground tabular-nums"
              title={entry.updated_at ? new Date(entry.updated_at).toLocaleString() : undefined}
            >
              {entry.updated_at ? since(entry.updated_at) : "undated"}
            </span>
            <span className="min-w-0 truncate">{entry.text}</span>
          </li>
        ))}
      </ul>
    </section>
  )
}
