import { useId, useRef, useState, type FormEvent, type ReactElement } from "react"
import { Plus, X } from "lucide-react"

import { putIntegrationConnection } from "@/api/generated/sdk.gen"
import type {
  Integration,
  IntegrationConnection,
  McpServerStatus,
  NewAccountConnectionWritable,
} from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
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
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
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

import { useRefreshConnectionActions, useRefreshServices } from "./use-integrations"
import { UseInChatsField } from "./use-in-chats-field"

const authChoices: Record<McpServerStatus["auth"], string> = {
  none: "No authentication",
  headers: "HTTP headers",
  oauth: "OAuth",
}

export function McpServerDialog({
  service,
  connection,
  trigger,
}: {
  service: Integration
  connection?: IntegrationConnection
  trigger: ReactElement
}) {
  const [open, setOpen] = useState(false)
  const [saving, setSaving] = useState(false)

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!saving) setOpen(next)
      }}
    >
      <DialogTrigger render={trigger} />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{connection ? `Edit ${connection.label}` : "Add MCP server"}</DialogTitle>
          <DialogDescription>
            {connection
              ? "Update the endpoint, authentication or tool access."
              : "Connect a remote server over HTTPS."}
          </DialogDescription>
        </DialogHeader>
        {open && (
          <McpServerForm
            service={service}
            connection={connection}
            saving={saving}
            setSaving={setSaving}
            onSaved={() => setOpen(false)}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

function toolNames(typed: string) {
  return typed
    .split(",")
    .map((name) => name.trim())
    .filter(Boolean)
}

function McpServerForm({
  service,
  connection,
  saving,
  setSaving,
  onSaved,
}: {
  service: Integration
  connection?: IntegrationConnection
  saving: boolean
  setSaving: (saving: boolean) => void
  onSaved: () => void
}) {
  const formId = useId()
  const refresh = useRefreshServices()
  const refreshActions = useRefreshConnectionActions()
  const status = connection?.mcp
  const currentAddress = connection?.address ?? ""
  const addressHasQuery = currentAddress.includes("?")
  const [auth, setAuth] = useState(status?.auth ?? "none")
  const [include] = useState(() => status?.tools_include?.join(", ") ?? "")
  const [exclude] = useState(() => status?.tools_exclude?.join(", ") ?? "")
  const [chats, setChats] = useState(false)
  const [events, setEvents] = useState(status?.events?.on ?? false)
  const [error, setError] = useState<unknown>()

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (saving) return
    setError(undefined)

    const data = new FormData(event.currentTarget)
    const label = connection?.label ?? String(data.get("name")).trim()
    const address = String(data.get("url")).trim() || currentAddress
    if (!connection && service.connections.some((entry) => entry.label === label)) {
      setError(new Error("An MCP server already uses this name. Open its card to edit it."))
      return
    }

    const body: NewAccountConnectionWritable = { address, auth }
    if (connection) {
      const nextInclude = String(data.get("include"))
      const nextExclude = String(data.get("exclude"))
      if (nextInclude !== include) body.tools_include = toolNames(nextInclude)
      if (nextExclude !== exclude) body.tools_exclude = toolNames(nextExclude)
    } else {
      body.chats = chats
    }
    if (events !== (status?.events?.on ?? false)) body.events = events

    if (auth !== "none") {
      const names = data.getAll("header-name").map((value) => String(value).trim())
      const values = data.getAll("header-value").map((value) => String(value))
      const entries = names
        .map((name, index) => [name, values[index] ?? ""] as const)
        .filter(([name, value]) => name || value)
      if (entries.some(([name, value]) => !name || !value.trim())) {
        setError(new Error("Enter both a name and a value for each header."))
        return
      }
      if (new Set(entries.map(([name]) => name.toLowerCase())).size !== entries.length) {
        setError(new Error("Enter each header name once."))
        return
      }
      const clear = data.has("clear-headers")
      if (clear && entries.length > 0) {
        setError(new Error("Clear the saved headers or enter their replacements."))
        return
      }
      // Keep the existing headers only when the endpoint and its auth stay the same.
      const keep = currentAddress === address && auth === status?.auth && !clear
      if (entries.length > 0) body.headers = Object.fromEntries(entries)
      else if (auth === "headers" && (!keep || !status?.headers.length)) {
        setError(new Error("Enter the headers for this endpoint."))
        return
      } else if (!keep && connection) body.headers = {}
    }

    setSaving(true)
    try {
      await putIntegrationConnection({ path: { integration: service.id, label }, body })
      await Promise.all([refresh(), refreshActions(service.id, label)])
      onSaved()
      said(connection ? `${label} was updated` : `${label} was added`)
    } catch (cause) {
      setError(cause)
    } finally {
      setSaving(false)
    }
  }

  return (
    <>
      <DialogPanel>
        <form
          id={formId}
          onSubmit={(event) => void submit(event)}
          onChange={() => {
            if (error) setError(undefined)
          }}
          autoComplete="off"
        >
          <FieldGroup>
            {!connection && (
              <Field>
                <FieldLabel htmlFor={`${formId}-name`}>Name</FieldLabel>
                <Input
                  id={`${formId}-name`}
                  name="name"
                  placeholder="docs"
                  required
                  pattern="[a-z0-9][a-z0-9\-]{0,30}"
                  aria-describedby={`${formId}-name-help`}
                />
                <FieldDescription id={`${formId}-name-help`}>
                  Use lowercase letters, digits and dashes.
                </FieldDescription>
              </Field>
            )}
            <Field>
              <FieldLabel htmlFor={`${formId}-url`}>URL</FieldLabel>
              <Input
                id={`${formId}-url`}
                name="url"
                type="url"
                defaultValue={addressHasQuery ? "" : currentAddress}
                placeholder="https://tools.example/mcp"
                required={!addressHasQuery}
                aria-describedby={addressHasQuery ? `${formId}-url-help` : undefined}
              />
              {addressHasQuery && (
                <FieldDescription id={`${formId}-url-help`}>
                  Leave blank to keep the stored URL.
                </FieldDescription>
              )}
            </Field>
            <Field>
              <FieldLabel htmlFor={`${formId}-auth`}>Authentication</FieldLabel>
              <Select
                value={auth}
                items={authChoices}
                onValueChange={(value) => {
                  if (value) {
                    setAuth(value)
                    setError(undefined)
                  }
                }}
              >
                <SelectTrigger id={`${formId}-auth`}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {Object.entries(authChoices).map(([value, title]) => (
                    <SelectItem key={value} value={value}>
                      {title}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {auth === "oauth" && (
                <FieldDescription>Save the server, then sign in from its card.</FieldDescription>
              )}
            </Field>
            {auth === "headers" && <HeaderFields saved={Boolean(status?.headers.length)} />}
            {auth === "oauth" && (
              <details className="flex flex-col gap-3">
                <summary className="cursor-pointer text-sm font-medium">
                  Additional HTTP headers
                </summary>
                <div className="pt-3">
                  <HeaderFields
                    saved={Boolean(status?.headers.length)}
                    clearable={status?.auth === "oauth"}
                  />
                </div>
              </details>
            )}
            {connection ? (
              <ToolFilterFields id={formId} include={include} exclude={exclude} />
            ) : (
              <UseInChatsField id={`${formId}-chats`} on={chats} onChange={setChats} />
            )}
            <Field orientation="horizontal">
              <FieldContent>
                <FieldLabel htmlFor={`${formId}-events`}>Wake Bots on events</FieldLabel>
                <FieldDescription>
                  Each event the server sends wakes the Bots given it, in their main chats, at most
                  20 times an hour.
                </FieldDescription>
              </FieldContent>
              <Switch id={`${formId}-events`} checked={events} onCheckedChange={setEvents} />
            </Field>
            <ErrorAlert error={error} />
          </FieldGroup>
        </form>
      </DialogPanel>
      <DialogFooter>
        <DialogClose render={<Button variant="outline" disabled={saving} />}>Cancel</DialogClose>
        <Button type="submit" form={formId} disabled={saving}>
          {saving && <Spinner data-icon="inline-start" />}
          {connection ? "Save changes" : "Add server"}
        </Button>
      </DialogFooter>
    </>
  )
}

function HeaderFields({ saved, clearable }: { saved: boolean; clearable?: boolean }) {
  const id = useId()
  const next = useRef(1)
  const [rows, setRows] = useState([0])

  return (
    <div className="flex flex-col gap-2">
      {saved && (
        <p className="text-xs text-muted-foreground">
          Leave blank to keep the saved headers at the same URL and authentication. Enter all
          headers to replace them.
        </p>
      )}
      {rows.map((row) => (
        <div key={row} className="flex items-end gap-2">
          <Field>
            <FieldLabel htmlFor={`${id}-name-${row}`}>Header name</FieldLabel>
            <Input id={`${id}-name-${row}`} name="header-name" placeholder="Authorization" />
          </Field>
          <Field>
            <FieldLabel htmlFor={`${id}-value-${row}`}>Header value</FieldLabel>
            <Input
              id={`${id}-value-${row}`}
              name="header-value"
              type="password"
              autoComplete="new-password"
            />
          </Field>
          {rows.length > 1 && (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label="Remove header"
              onClick={() => setRows(rows.filter((entry) => entry !== row))}
            >
              <X />
            </Button>
          )}
        </div>
      ))}
      <div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={rows.length >= 32}
          onClick={() => {
            const row = next.current++
            setRows([...rows, row])
          }}
        >
          <Plus data-icon="inline-start" />
          Add header
        </Button>
      </div>
      {saved && clearable && (
        <Field orientation="horizontal">
          <Checkbox id={`${id}-clear-headers`} name="clear-headers" />
          <FieldLabel htmlFor={`${id}-clear-headers`}>Clear saved headers</FieldLabel>
        </Field>
      )}
    </div>
  )
}

function ToolFilterFields({
  id,
  include,
  exclude,
}: {
  id: string
  include: string
  exclude: string
}) {
  return (
    <>
      <Field>
        <FieldLabel htmlFor={`${id}-include`}>Include tools</FieldLabel>
        <Input
          id={`${id}-include`}
          name="include"
          defaultValue={include}
          aria-describedby={`${id}-include-help`}
        />
        <FieldDescription id={`${id}-include-help`}>
          Tool names separated by commas. Leave blank to include all.
        </FieldDescription>
      </Field>
      <Field>
        <FieldLabel htmlFor={`${id}-exclude`}>Exclude tools</FieldLabel>
        <Input
          id={`${id}-exclude`}
          name="exclude"
          defaultValue={exclude}
          aria-describedby={`${id}-exclude-help`}
        />
        <FieldDescription id={`${id}-exclude-help`}>
          Tool names separated by commas. Exclusions take precedence.
        </FieldDescription>
      </Field>
    </>
  )
}
