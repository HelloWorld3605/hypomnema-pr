import { ArchiveRestore, Trash2 } from "lucide-react"
import { useState } from "react"

import { buttonVariants } from "@/components/ui/button"
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover"
import { since } from "@/lib/time"
import { cn } from "@/lib/utils"

import type { PromptStashEntry } from "./prompt-stash"

function previewText(entry: PromptStashEntry): string {
  const trimmed = entry.text.trim()
  if (trimmed.length > 0) return trimmed
  if (entry.skill) return `/${entry.skill.name}`

  return "(empty draft)"
}

export function PromptStashPopover({
  entries,
  disabled,
  onRestore,
  onDelete,
}: {
  entries: readonly PromptStashEntry[]
  disabled?: boolean
  onRestore: (id: string) => void
  onDelete: (id: string) => void
}) {
  const [open, setOpen] = useState(false)

  if (entries.length === 0) return null

  const count = entries.length

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <button
            type="button"
            disabled={disabled}
            aria-label={`Stashed drafts (${count})`}
            title={`Stashed drafts (${count})`}
            className={cn(
              buttonVariants({ variant: "ghost", size: "xs" }),
              "relative gap-1 text-muted-foreground after:absolute after:-inset-1.5 after:content-['']",
            )}
          />
        }
      >
        <ArchiveRestore className="size-3.5" aria-hidden="true" />
        <span className="tabular-nums">Stashed ({count})</span>
      </PopoverTrigger>
      <PopoverContent side="top" align="start">
        <PopoverHeader>
          <PopoverTitle>Stashed drafts ({count})</PopoverTitle>
          <PopoverDescription>Click a draft to restore it into the composer.</PopoverDescription>
        </PopoverHeader>
        <ul className="flex max-h-72 flex-col gap-1 overflow-y-auto">
          {entries.map((entry) => (
            <li key={entry.id} className="flex items-start gap-1 rounded-md hover:bg-muted">
              <button
                type="button"
                className="flex min-w-0 flex-1 flex-col gap-0.5 rounded-md px-2 py-1.5 text-left text-sm focus-visible:outline-2 focus-visible:outline-ring"
                onClick={() => {
                  onRestore(entry.id)
                  setOpen(false)
                }}
              >
                <span className="line-clamp-2 break-words text-foreground">
                  {entry.skill && (
                    <span className="me-1.5 inline-block rounded bg-secondary px-1 py-0.5 font-mono text-xs text-secondary-foreground">
                      /{entry.skill.name}
                    </span>
                  )}
                  {previewText(entry)}
                </span>
                <span className="text-xs text-muted-foreground">
                  {since(entry.createdAt)}
                  {entry.botName ? ` · ${entry.botName}` : ""}
                </span>
              </button>
              <button
                type="button"
                aria-label="Delete stashed draft"
                title="Delete stashed draft"
                className={cn(
                  buttonVariants({ variant: "ghost", size: "icon-xs" }),
                  "me-1 mt-1 shrink-0 text-muted-foreground hover:text-destructive",
                )}
                onClick={() => onDelete(entry.id)}
              >
                <Trash2 className="size-3.5" aria-hidden="true" />
              </button>
            </li>
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  )
}
