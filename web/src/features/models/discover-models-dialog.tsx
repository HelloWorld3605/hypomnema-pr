import { Download, RefreshCw, Search } from "lucide-react"
import { useMemo, useState } from "react"

import type { Provider } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { ErrorAlert } from "@/components/error-alert"
import { said } from "@/lib/said"

import { providerWithAddedModelsSource } from "./api-provider-state"
import { useApplyProvider, useDiscoverProviderModels } from "./use-models"

type FilterMode = "all" | "available" | "added"

// DiscoverModelsDialog fetches upstream /models for a compatible provider, lets the owner search and filter
// by available/added state, and multi-select models to import (From: 9router-go ModelImportPreview.svelte).
export function DiscoverModelsDialog({ provider }: { provider: Provider }) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  const [filter, setFilter] = useState<FilterMode>("available")
  const [selected, setSelected] = useState<Set<string>>(() => new Set())
  const [discovered, setDiscovered] = useState<string[]>([])

  const discover = useDiscoverProviderModels(provider.name)
  const apply = useApplyProvider(provider.name)

  const existing = useMemo(() => new Set(provider.models), [provider.models])

  function fetchModels() {
    discover.mutate(undefined, {
      onSuccess: (res) => {
        setDiscovered(res.models)
      },
    })
  }

  function handleOpenChange(next: boolean) {
    setOpen(next)
    if (next) {
      setSearch("")
      setFilter("available")
      setSelected(new Set())
      apply.reset()
      discover.reset()
      fetchModels()
    }
  }

  const counts = useMemo(() => {
    let added = 0
    let available = 0
    for (const id of discovered) {
      if (existing.has(id)) added++
      else available++
    }
    return { all: discovered.length, available, added }
  }, [discovered, existing])

  const visible = useMemo(() => {
    const query = search.trim().toLowerCase()
    return discovered.filter((id) => {
      const isAdded = existing.has(id)
      if (filter === "available" && isAdded) return false
      if (filter === "added" && !isAdded) return false
      if (query && !id.toLowerCase().includes(query)) return false
      return true
    })
  }, [discovered, existing, filter, search])

  const visibleAvailable = useMemo(
    () => visible.filter((id) => !existing.has(id)),
    [visible, existing],
  )

  function toggleOne(id: string) {
    setSelected((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  function selectAllVisible() {
    setSelected((prev) => {
      const next = new Set(prev)
      for (const id of visibleAvailable) next.add(id)
      return next
    })
  }

  function clearSelection() {
    setSelected(new Set())
  }

  function handleAddSelected() {
    const toAdd = [...selected]
    if (toAdd.length === 0) return

    const source = providerWithAddedModelsSource(provider, toAdd)
    apply.mutate(source, {
      onSuccess: () => {
        setOpen(false)
        said(`Added ${toAdd.length} model${toAdd.length === 1 ? "" : "s"} to ${provider.name}`)
      },
    })
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogTrigger
        render={
          <Button variant="outline" size="sm">
            <Download data-icon="inline-start" />
            Discover models
          </Button>
        }
      />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Discover models from {provider.name}</DialogTitle>
          <DialogDescription>
            Fetch available models from the upstream /models endpoint and choose which ones to add.
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <div className="flex flex-col gap-3">
            <div className="flex items-center gap-2">
              <div className="flex flex-1 items-center gap-2">
                <Search className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                <Input
                  aria-label="Search models"
                  placeholder="Filter models…"
                  value={search}
                  onChange={(event) => setSearch(event.target.value)}
                />
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={discover.isPending}
                onClick={fetchModels}
              >
                {discover.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <RefreshCw data-icon="inline-start" />
                )}
                Refresh
              </Button>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-2">
              <fieldset className="flex items-center gap-1" aria-label="Filter by status">
                {(
                  [
                    ["all", `All (${counts.all})`],
                    ["available", `Available (${counts.available})`],
                    ["added", `Added (${counts.added})`],
                  ] as const
                ).map(([mode, label]) => (
                  <Button
                    key={mode}
                    type="button"
                    size="xs"
                    variant={filter === mode ? "secondary" : "ghost"}
                    onClick={() => setFilter(mode)}
                  >
                    {label}
                  </Button>
                ))}
              </fieldset>
              {visibleAvailable.length > 0 && (
                <div className="flex items-center gap-1">
                  <Button type="button" size="xs" variant="ghost" onClick={selectAllVisible}>
                    Select visible ({visibleAvailable.length})
                  </Button>
                  {selected.size > 0 && (
                    <Button type="button" size="xs" variant="ghost" onClick={clearSelection}>
                      Clear
                    </Button>
                  )}
                </div>
              )}
            </div>

            <ErrorAlert error={discover.error ?? apply.error} />

            {discover.isPending ? (
              <div className="flex items-center justify-center gap-2 py-8 text-sm text-muted-foreground">
                <Spinner />
                <span>Fetching upstream models…</span>
              </div>
            ) : visible.length === 0 ? (
              <p className="py-8 text-center text-sm text-muted-foreground">
                {discovered.length === 0
                  ? "No models returned by upstream."
                  : "No models match this filter."}
              </p>
            ) : (
              <div className="max-h-64 overflow-y-auto rounded-lg border">
                <ul className="divide-y">
                  {visible.map((id) => {
                    const isAdded = existing.has(id)
                    const checked = selected.has(id)
                    return (
                      <li key={id} className="flex items-center justify-between gap-2 px-3 py-2">
                        <label className="flex min-w-0 flex-1 cursor-pointer items-center gap-2.5 text-sm">
                          <Checkbox
                            checked={isAdded || checked}
                            disabled={isAdded}
                            aria-label={id}
                            onCheckedChange={() => {
                              if (!isAdded) toggleOne(id)
                            }}
                          />
                          <span className="truncate font-mono text-xs">{id}</span>
                        </label>
                        {isAdded && <Badge variant="outline">Added</Badge>}
                      </li>
                    )
                  })}
                </ul>
              </div>
            )}
          </div>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="button"
            disabled={selected.size === 0 || apply.isPending}
            onClick={handleAddSelected}
          >
            {apply.isPending && <Spinner data-icon="inline-start" />}
            Add {selected.size > 0 ? `${selected.size} ` : ""}selected
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
