import { AlertTriangle, ArrowRight, Pencil, Plus, Route, Search, Trash2 } from "lucide-react"
import { Fragment, useState } from "react"

import type { GatewayModel } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ModelMark, ProviderMark } from "@/components/icons/model-mark"
import { SettingsPage } from "@/components/settings-page"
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
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { said } from "@/lib/said"

import { ComboSheet } from "./combo-sheet"
import { comboRowsOf, matchesComboFilter, targetKey, type ComboRow } from "./combos-state"
import { shortTokens } from "./gateway-models-state"
import { useDeleteGatewayModel, useGatewayModels, useProviders } from "./use-models"

// CombosScreen is Settings -> Combos (/settings/combos): manages gateway-table models (custom aliases and
// multi-target ordered fallback chains), learned from 9router-go and OmniRoute's Combos UI.
export function CombosScreen() {
  const gatewayModels = useGatewayModels()
  const providers = useProviders()
  const remove = useDeleteGatewayModel()

  const [query, setQuery] = useState("")
  const [sheetOpen, setSheetOpen] = useState(false)
  const [editing, setEditing] = useState<GatewayModel | undefined>(undefined)
  const [deleting, setDeleting] = useState<GatewayModel | null>(null)

  const loading = gatewayModels.isPending || providers.isPending
  const rows = comboRowsOf(gatewayModels.data ?? [], providers.data ?? [])
  const filtered = rows.filter((row) => matchesComboFilter(row, query))

  const openCreate = () => {
    setEditing(undefined)
    setSheetOpen(true)
  }

  const openEdit = (model: GatewayModel) => {
    setEditing(model)
    setSheetOpen(true)
  }

  const confirmDelete = async () => {
    if (!deleting) return
    const name = deleting.name
    await remove.mutateAsync(name)
    setDeleting(null)
    said(`Deleted combo ${name}`)
  }

  return (
    <TooltipProvider>
      <SettingsPage
        title="Combos"
        wide
        description="Custom model aliases and ordered fallback chains served by the model gateway. Targets are tried in priority order when one is unavailable or rate-limited."
        actions={
          <Button onClick={openCreate}>
            <Plus data-icon="inline-start" />
            New combo
          </Button>
        }
      >
        <ErrorAlert error={gatewayModels.error ?? providers.error} />

        {loading ? (
          <p className="py-10 text-center text-sm text-muted-foreground">Loading…</p>
        ) : rows.length === 0 ? (
          <Empty>
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <Route />
              </EmptyMedia>
              <EmptyTitle>No combos yet</EmptyTitle>
              <EmptyDescription>
                Create a combo to expose a stable model alias backed by one or more provider targets
                in fallback order.
              </EmptyDescription>
            </EmptyHeader>
            <EmptyContent>
              <Button onClick={openCreate}>
                <Plus data-icon="inline-start" />
                New combo
              </Button>
            </EmptyContent>
          </Empty>
        ) : (
          <div className="flex flex-col gap-4">
            <div className="w-72 max-w-full">
              <InputGroup>
                <InputGroupAddon>
                  <Search />
                </InputGroupAddon>
                <InputGroupInput
                  value={query}
                  onChange={(event) => setQuery(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key !== "Escape" || !query) return
                    event.stopPropagation()
                    setQuery("")
                  }}
                  placeholder="Filter combos or targets…"
                  aria-label="Filter combos"
                  spellCheck={false}
                />
              </InputGroup>
            </div>

            {filtered.length === 0 ? (
              <p className="py-6 text-center text-sm text-muted-foreground">
                No combos match &ldquo;{query.trim()}&rdquo;.
              </p>
            ) : (
              <div className="flex flex-col gap-3" data-testid="combos-list">
                {filtered.map((row) => (
                  <ComboCard
                    key={row.model.name}
                    row={row}
                    onEdit={() => openEdit(row.model)}
                    onDelete={() => {
                      remove.reset()
                      setDeleting(row.model)
                    }}
                  />
                ))}
              </div>
            )}
          </div>
        )}

        <ComboSheet
          open={sheetOpen}
          onOpenChange={setSheetOpen}
          editing={editing}
          providers={providers.data ?? []}
          gatewayModels={gatewayModels.data ?? []}
        />

        <AlertDialog
          open={deleting !== null}
          onOpenChange={(open) => {
            if (!open && !remove.isPending) setDeleting(null)
          }}
        >
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Delete combo {deleting?.name}?</AlertDialogTitle>
              <AlertDialogDescription>
                Clients requesting <span className="font-mono">{deleting?.name}</span> will no
                longer be served by this fallback chain.
              </AlertDialogDescription>
            </AlertDialogHeader>
            <ErrorAlert error={remove.error} />
            <AlertDialogFooter>
              <AlertDialogCancel disabled={remove.isPending}>Cancel</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={remove.isPending}
                onClick={(event) => {
                  event.preventDefault()
                  void confirmDelete()
                }}
              >
                {remove.isPending && <Spinner data-icon="inline-start" />}
                Delete combo
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </SettingsPage>
    </TooltipProvider>
  )
}

function ComboCard({
  row,
  onEdit,
  onDelete,
}: {
  row: ComboRow
  onEdit: () => void
  onDelete: () => void
}) {
  const { model, targets, staleCount } = row
  const ctxValue = model.attributes.context_window.value
  const maxOutValue = model.attributes.max_output.value
  const staleReasons = targets.filter((t) => t.stale && t.reason).map((t) => t.reason!)

  return (
    <Card size="sm" data-testid="combo-card" data-combo={model.name}>
      <CardHeader>
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <ModelMark
            name={model.targets[0]?.upstream_model ?? model.name}
            className="size-4 shrink-0"
          />
          <CardTitle>
            <span className="truncate font-mono">{model.name}</span>
          </CardTitle>
          <Badge variant="outline">
            {targets.length === 1 ? "1 target" : `${targets.length} targets`}
          </Badge>
          {staleCount > 0 && (
            <Tooltip>
              <TooltipTrigger
                render={
                  <Badge variant="warning" data-testid="combo-stale-badge">
                    <AlertTriangle data-icon="inline-start" />
                    {staleCount === 1 ? "1 stale target" : `${staleCount} stale targets`}
                  </Badge>
                }
              />
              <TooltipContent>
                <div className="flex flex-col gap-1">
                  {staleReasons.map((reason) => (
                    <span key={reason}>{reason}</span>
                  ))}
                </div>
              </TooltipContent>
            </Tooltip>
          )}
          {ctxValue !== undefined && <Badge variant="secondary">{shortTokens(ctxValue)} ctx</Badge>}
          {maxOutValue !== undefined && (
            <Badge variant="secondary">{shortTokens(maxOutValue)} out</Badge>
          )}
        </div>
        <CardAction>
          <div className="flex items-center gap-1">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={`Edit ${model.name}`}
              onClick={onEdit}
            >
              <Pencil data-icon="inline-start" />
              Edit
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={`Delete ${model.name}`}
              onClick={onDelete}
            >
              <Trash2 />
            </Button>
          </div>
        </CardAction>
      </CardHeader>

      <CardContent>
        <div className="flex flex-wrap items-center gap-1.5" aria-label="Target priority chain">
          {targets.map((health, index) => {
            const label = targetKey(health.target)
            const pill = (
              <Badge variant={health.stale ? "warning" : "outline"} data-testid="combo-target-pill">
                <span className="font-mono text-muted-foreground">{index + 1}.</span>
                {health.providerKind && (
                  <ProviderMark kind={health.providerKind} className="size-3.5 shrink-0" />
                )}
                <span className="font-mono">{label}</span>
                {health.stale && <AlertTriangle data-icon="inline-end" />}
              </Badge>
            )

            return (
              <Fragment key={`${label}-${index}`}>
                {index > 0 && (
                  <ArrowRight
                    className="size-3.5 shrink-0 text-muted-foreground"
                    aria-hidden="true"
                  />
                )}
                {health.stale && health.reason ? (
                  <Tooltip>
                    <TooltipTrigger render={pill} />
                    <TooltipContent>{health.reason}</TooltipContent>
                  </Tooltip>
                ) : (
                  pill
                )}
              </Fragment>
            )
          })}
        </div>
      </CardContent>
    </Card>
  )
}
