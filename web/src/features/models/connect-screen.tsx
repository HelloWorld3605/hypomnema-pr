import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { Code2, KeyRound, TriangleAlert } from "lucide-react"
import { useId, useState } from "react"

import "@/api/client"
import { getGatewayToolConfigOptions } from "@/api/generated/@tanstack/react-query.gen"
import type { GatewayKey, GatewayTool } from "@/api/generated/types.gen"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button, buttonVariants } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogPanel,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Field, FieldLabel } from "@/components/ui/field"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { ModelMark } from "@/components/icons/model-mark"
import { RuntimeMark } from "@/components/icons/runtime-mark"
import { ErrorAlert } from "@/components/error-alert"
import { SettingsPage } from "@/components/settings-page"

import { connectKeys, connectModelLabel, connectModelNames, toolNote } from "./connect-state"
import { useGatewayKeys, useGatewayModels } from "./use-models"

// The tools the page connects, the four the owner named (2026-11-19), each with the mark its CLI has elsewhere
// (runtime-mark.tsx) and a line on what it is, as 9router's CLI tools page lists a card per tool with its logo, name
// and description (src/app/(dashboard)/dashboard/cli-tools/CLIToolsPageClient.js, shared/constants/cliTools.js).
const tools: { id: GatewayTool; runtime: string; name: string; description: string }[] = [
  {
    id: "claude_code",
    runtime: "claude",
    name: "Claude Code",
    description: "Anthropic's coding agent, through the gateway's /v1/messages.",
  },
  {
    id: "codex",
    runtime: "codex",
    name: "Codex",
    description: "OpenAI's Codex CLI, through the gateway's /v1/responses.",
  },
  {
    id: "omp",
    runtime: "omp",
    name: "omp",
    description: "oh-my-pi, with every model of the key read from the gateway.",
  },
  {
    id: "opencode",
    runtime: "opencode",
    name: "OpenCode",
    description: "opencode, through the gateway's OpenAI-compatible chat.",
  },
]

// ConnectScreen opens from Gateway keys (issues #907 and #1235). Each tool has a card with a key and a model to pick,
// a file that points it at the gateway, its path, a copy button and a note on what the file turns on, as
// 9router's CLI tools cards show their "Manual Config" (CodexToolCard.js, ClaudeToolCard.js, OpenCodeToolCard.js
// getManualConfigs; shared/components/ManualConfigModal.js). Only owner keys whose value is stored are offered
// (issue #887), as 9router's ApiKeySelect offers its keys; a key opened from its row on Gateway keys is chosen even
// without one, and its file holds a placeholder. Writing the file onto the machine (9router's "Apply") is not done
// here: the page runs in a browser, away from the machine the tool runs on.
function ConnectToolCards({ keyId }: { keyId?: string }) {
  const keys = useGatewayKeys()
  const gatewayModels = useGatewayModels()
  const offered = connectKeys(keys.data?.data ?? [], keyId)
  const initialKey = offered.find((key) => key.id === keyId)?.id ?? null
  const displayNames = connectModelNames(gatewayModels.data ?? [])

  return (
    <div className="flex flex-col gap-4">
      {keys.isPending && (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Spinner />
          Loading…
        </p>
      )}
      <ErrorAlert error={keys.error} />
      {keys.data && offered.length === 0 && (
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <KeyRound />
            </EmptyMedia>
            <EmptyTitle>No key to connect with</EmptyTitle>
            <EmptyDescription>
              Create a gateway key first; a key made now keeps its value, so its file can hold it.
            </EmptyDescription>
          </EmptyHeader>
          <Link to="/settings/gateway-keys" className={buttonVariants({ variant: "outline" })}>
            Gateway keys
          </Link>
        </Empty>
      )}
      {offered.length > 0 &&
        tools.map((tool) => (
          <ToolCard
            key={tool.id}
            tool={tool}
            keys={offered}
            initialKey={initialKey}
            displayNames={displayNames}
          />
        ))}
    </div>
  )
}

export function ConnectToolDialog({ keyId }: { keyId?: string }) {
  const [open, setOpen] = useState(false)

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger render={<Button variant="outline" />}>
        <Code2 data-icon="inline-start" />
        Config snippets
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Config snippets</DialogTitle>
          <DialogDescription>
            Point Claude Code, Codex, omp or OpenCode at the gateway: pick a key and a model, then
            copy the file.
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>{open && <ConnectToolCards keyId={keyId} />}</DialogPanel>
      </DialogContent>
    </Dialog>
  )
}

export function ConnectScreen({ keyId }: { keyId?: string }) {
  return (
    <SettingsPage
      title="Connect a tool"
      description="Point Claude Code, Codex, omp or OpenCode at the gateway: pick a key and a model, then copy the file."
    >
      <ConnectToolCards keyId={keyId} />
    </SettingsPage>
  )
}

function ToolCard({
  tool,
  keys,
  initialKey,
  displayNames,
}: {
  tool: (typeof tools)[number]
  keys: GatewayKey[]
  initialKey: string | null
  displayNames: ReadonlyMap<string, string>
}) {
  const id = useId()
  const [keyId, setKeyId] = useState(initialKey)
  const [model, setModel] = useState<string | undefined>(undefined)
  const config = useQuery({
    ...getGatewayToolConfigOptions({
      path: { key_id: keyId ?? "", tool: tool.id },
      query: { base_url: window.location.origin, model },
    }),
    enabled: keyId !== null,
    placeholderData: keepPreviousData,
    // The file may hold the key: it is read again when the card is opened again, not kept.
    gcTime: 0,
  })
  const data = config.data
  // The file shown and copied is only ever the answer for the key, model and tool chosen now (review of PR #922):
  // while another key's or model's is being read, the earlier answer is kept for the pickers alone, and its file,
  // which may hold a key with more access, is neither shown nor copied.
  const current = data && !config.isPlaceholderData && data.tool === tool.id ? data : undefined
  const note = current ? toolNote(tool.id, current.model) : ""

  return (
    <section aria-label={tool.name}>
      <Card>
        <CardHeader>
          <div className="flex items-center gap-2">
            <span className="grid size-7 place-items-center rounded-md border bg-muted">
              <RuntimeMark runtime={tool.runtime} />
            </span>
            <CardTitle>{tool.name}</CardTitle>
          </div>
          <CardDescription>{tool.description}</CardDescription>
        </CardHeader>
        <CardContent>
          <div className="flex flex-col gap-4">
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor={`${id}-key`}>Key</FieldLabel>
                <Select
                  value={keyId}
                  onValueChange={(value) => {
                    if (!value) return
                    setKeyId(value)
                    setModel(undefined)
                  }}
                >
                  <SelectTrigger id={`${id}-key`} width="full">
                    <SelectValue>
                      {(value: string | null) =>
                        keys.find((k) => k.id === value)?.name ?? "Choose a key"
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    {keys.map((k) => (
                      <SelectItem key={k.id} value={k.id}>
                        {k.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-model`}>Model</FieldLabel>
                <Select
                  value={data?.model ?? ""}
                  disabled={!current || current.models.length === 0}
                  onValueChange={(value) => value && setModel(value)}
                >
                  <SelectTrigger id={`${id}-model`} width="full">
                    <SelectValue>
                      {(value: string) =>
                        value ? (
                          <span className="flex min-w-0 items-center gap-2">
                            <ModelMark name={value} className="size-3.5 shrink-0" />
                            <span className="truncate">
                              {connectModelLabel(value, displayNames)}
                            </span>
                          </span>
                        ) : (
                          "No model"
                        )
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    {(data?.models ?? []).map((m) => {
                      const label = connectModelLabel(m, displayNames)

                      return (
                        <SelectItem key={m} value={m}>
                          <ModelMark name={m} className="size-3.5 shrink-0 self-center" />
                          <span className="flex min-w-0 flex-col">
                            <span className="truncate">{label}</span>
                            {label !== m && (
                              <span className="truncate font-mono text-xs text-muted-foreground">
                                {m}
                              </span>
                            )}
                          </span>
                        </SelectItem>
                      )
                    })}
                  </SelectContent>
                </Select>
              </Field>
            </div>
            <ErrorAlert error={config.error} />
            {!current && config.isFetching && (
              <p className="flex items-center gap-2 text-sm text-muted-foreground">
                <Spinner />
                Writing the file…
              </p>
            )}
            {current && current.models.length === 0 && (
              <Alert>
                <TriangleAlert />
                <AlertDescription>
                  This key may use no model {tool.name} can call. Give it one on Gateway keys; the
                  file names {"<model>"} until then.
                </AlertDescription>
              </Alert>
            )}
            {current && !current.key_stored && (
              <Alert>
                <TriangleAlert />
                <AlertDescription>
                  This key&apos;s value is not stored, so the file holds {"<your gateway key>"}: put
                  the key in its place, or make a new key, whose value is kept.
                </AlertDescription>
              </Alert>
            )}
            {current?.files.map((file) => (
              <CodeBlock key={file.path} size="sm">
                <CodeBlockHeader>
                  <CodeBlockTitle>{file.path}</CodeBlockTitle>
                  <CodeBlockActions>
                    <CodeBlockCopyButton
                      value={file.content}
                      aria-label={`Copy ${file.path} for ${tool.name}`}
                    />
                  </CodeBlockActions>
                </CodeBlockHeader>
                <CodeBlockContent>{file.content}</CodeBlockContent>
              </CodeBlock>
            ))}
            {note && (
              <p className="text-sm [overflow-wrap:anywhere] text-muted-foreground">{note}</p>
            )}
          </div>
        </CardContent>
      </Card>
    </section>
  )
}
