import { useForm } from "@tanstack/react-form"
import { Link } from "@tanstack/react-router"
import { useMutation } from "@tanstack/react-query"
import { ArrowRight, ChevronRight, ExternalLink, Plus, Search } from "lucide-react"
import { useId, useRef, useState, type ReactElement, type ReactNode } from "react"
import { z } from "zod"

import "@/api/client"
import {
  deleteGitHost,
  deleteGitHostConnection,
  putGitHost,
  putGitHostConnection,
} from "@/api/generated/sdk.gen"
import type { GitHost, GitHostKind, Integration, Repo } from "@/api/generated/types.gen"
import { GitHubIcon, GitLabIcon } from "@/components/icons/brand-icons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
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
import { FieldGroup } from "@/components/ui/field"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Item, ItemActions, ItemContent, ItemGroup, ItemTitle } from "@/components/ui/item"
import { Spinner } from "@/components/ui/spinner"

import { ConnectService, IntegrationMark, ServiceCard } from "./service-cards"
import { McpServerCard } from "./mcp-server-card"
import { McpServerDialog } from "./mcp-server-dialog"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { SettingsPage, SettingsTabs } from "@/components/settings-page"
import { INTEGRATIONS_TABS } from "@/components/settings-search"
import { said } from "@/lib/said"
import {
  hostName,
  hostOf,
  kindName,
  tokenHelp,
  useHosts,
  useRefreshHosts,
  useRepos,
  useServices,
} from "./use-integrations"

export function IntegrationsScreen() {
  const hosts = useHosts()
  const services = useServices(true)
  const mcp = services.data?.find((service) => service.kind === "mcp")
  const providers = services.data?.filter((service) => service.kind !== "mcp") ?? []
  const repos = useRepos()

  return (
    <SettingsPage
      title="Integrations"
      description="The services Hypomnema works with, and the access it has to each."
      tabs={
        <SettingsTabs
          items={INTEGRATIONS_TABS}
          active="/settings/integrations"
          label="Integrations sections"
        />
      }
      actions={
        <IntegrationCatalog
          services={providers}
          mcp={mcp}
          hosts={hosts.data ?? []}
          loading={services.isPending || hosts.isPending}
          error={services.error ?? hosts.error}
        />
      }
    >
      <section aria-labelledby="services" className="flex flex-col gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="services" className="text-sm font-semibold text-foreground">
            Services
          </h2>
          <p className="text-xs text-muted-foreground">
            Accounts you sign in, for agents to work with on your behalf.
          </p>
        </div>
        <ErrorAlert error={services.error} />
        {providers.map((service) => (
          <ServiceCard key={service.id} service={service} />
        ))}
      </section>
      {mcp && (
        <section aria-labelledby="mcp-servers" className="flex flex-col gap-3">
          <h2 id="mcp-servers" className="text-sm font-semibold text-foreground">
            MCP servers
          </h2>
          {mcp.connections.length === 0 && (
            <p className="text-sm text-muted-foreground">No MCP servers added.</p>
          )}
          {mcp.connections.map((connection) => (
            <McpServerCard key={connection.label} service={mcp} connection={connection} />
          ))}
        </section>
      )}
      <section aria-labelledby="git-hosts" className="flex flex-col gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="git-hosts" className="text-sm font-semibold text-foreground">
            Git hosts
          </h2>
          <p className="text-xs text-muted-foreground">
            Where workers clone repositories, push their branches and open pull requests.
          </p>
        </div>
        {hosts.isPending && (
          <p className="flex items-center gap-2 text-sm text-muted-foreground">
            <Spinner />
            Loading…
          </p>
        )}
        <ErrorAlert error={hosts.error} />
        {hosts.data &&
          products.map((product) => (
            <HostCard
              key={product.kind}
              product={product}
              hosts={hosts.data.filter((host) => host.kind === product.kind)}
              repos={repos.data}
            />
          ))}
      </section>
    </SettingsPage>
  )
}

// The products a git host runs, in the order their cards are shown: the card's name, what a company's own server
// of it is called, the public host, and what the card holds.
const products: { kind: GitHostKind; name: string; server: string; public: string }[] = [
  { kind: "github", name: "GitHub", server: "GitHub Enterprise", public: "github.com" },
  { kind: "gitlab", name: "GitLab", server: "GitLab", public: "gitlab.com" },
]

type Product = (typeof products)[number]

function IntegrationCatalog({
  services,
  mcp,
  hosts,
  loading,
  error,
}: {
  services: Integration[]
  mcp?: Integration
  hosts: GitHost[]
  loading: boolean
  error: unknown
}) {
  const [search, setSearch] = useState("")
  const searchRef = useRef<HTMLInputElement>(null)
  const matches = (text: string) => text.toLowerCase().includes(search.trim().toLowerCase())
  const matchingServices = services.filter((service) =>
    matches(`${service.name} ${service.id} ${service.services.join(" ")}`),
  )
  const matchingHosts = products.filter((product) =>
    matches(`${product.name} ${product.server} ${product.public}`),
  )
  const showMcp = mcp && matches("MCP server custom remote tools")
  const empty = !showMcp && matchingServices.length === 0 && matchingHosts.length === 0

  return (
    <Dialog
      onOpenChange={(open) => {
        if (!open) setSearch("")
      }}
    >
      <DialogTrigger
        render={
          <Button>
            <Plus data-icon="inline-start" />
            Add integration
          </Button>
        }
      />
      <DialogContent size="lg" initialFocus={searchRef}>
        <DialogHeader>
          <DialogTitle>Add integration</DialogTitle>
          <DialogDescription>Connect an account, an MCP server or a Git host.</DialogDescription>
        </DialogHeader>
        <InputGroup>
          <InputGroupAddon>
            <Search aria-hidden />
          </InputGroupAddon>
          <InputGroupInput
            ref={searchRef}
            type="search"
            aria-label="Search integrations"
            placeholder="Search integrations"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
          />
        </InputGroup>
        <DialogPanel>
          <ErrorAlert error={error} />
          {loading && (
            <output className="flex items-center gap-2 text-muted-foreground">
              <Spinner />
              Loading integrations…
            </output>
          )}
          {matchingServices.length > 0 && (
            <CatalogGroup title="Services">
              {matchingServices.map((service) => (
                <ConnectService
                  key={service.id}
                  service={service}
                  trigger={
                    <CatalogEntry
                      title={service.name}
                      id={service.id}
                      count={service.connections.length}
                      unit="account"
                    />
                  }
                />
              ))}
            </CatalogGroup>
          )}
          {showMcp && (
            <CatalogGroup title="MCP servers">
              <McpServerDialog
                service={mcp}
                trigger={
                  <CatalogEntry
                    title="MCP server"
                    id={mcp.id}
                    count={mcp.connections.length}
                    unit="server"
                  />
                }
              />
            </CatalogGroup>
          )}
          {!loading && !error && matchingHosts.length > 0 && (
            <CatalogGroup title="Git hosts">
              {matchingHosts.map((product) => (
                <AddHost
                  key={product.kind}
                  product={product}
                  trigger={
                    <CatalogEntry
                      title={product.name}
                      id={product.kind}
                      kind={product.kind}
                      count={hosts.filter((host) => host.kind === product.kind).length}
                      unit="host"
                    />
                  }
                />
              ))}
            </CatalogGroup>
          )}
          {!loading && !error && empty && (
            <output className="py-3 text-muted-foreground">No integrations found</output>
          )}
        </DialogPanel>
      </DialogContent>
    </Dialog>
  )
}

function CatalogGroup({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-1">
      <h3 className="px-2.5 text-xs font-medium text-muted-foreground">{title}</h3>
      {children}
    </section>
  )
}

function CatalogEntry({
  title,
  id,
  kind,
  count,
  unit,
  ...button
}: {
  title: string
  id: string
  kind?: GitHostKind
  count: number
  unit: string
} & Omit<React.ComponentProps<"button">, "title">) {
  return (
    <button
      type="button"
      className="flex w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-sm hover:bg-muted focus-visible:outline-2 focus-visible:outline-ring"
      {...button}
    >
      <IntegrationMark id={id} kind={kind} className="size-5 shrink-0" />
      <span className="flex-1 font-medium">{title}</span>
      {count > 0 && (
        <span className="text-xs text-muted-foreground">
          {count} {unit}
          {count === 1 ? "" : "s"}
        </span>
      )}
      <ChevronRight className="size-4 text-muted-foreground" aria-hidden />
    </button>
  )
}

function HelpLink({ href }: { href: string }) {
  return (
    <a
      href={href}
      target="_blank"
      rel="noreferrer"
      className="inline-flex items-center gap-1 text-xs text-link hover:underline"
    >
      <ExternalLink className="size-3" aria-hidden />
      How to create a token
    </a>
  )
}

const lowerFirst = (text: string) => text.charAt(0).toLowerCase() + text.slice(1)

// HostCard is one product, GitHub or GitLab, with its hosts as rows: the public one and the company's own servers
// that run it. A card a product is Orca's (src/renderer/src/components/integrations/source-control/
// cli-source-control-integration-cards.tsx), a row a configured instance Coder's
// (site/src/pages/UserSettingsPage/ExternalAuthPage/ExternalAuthPageView.tsx). The arrangement is Orca's
// IntegrationCardShell and IntegrationCardDetails (MIT, Copyright (c) 2026 Lovecast Inc.,
// https://github.com/stablyai/orca; src/renderer/src/components/integrations/presentation/integration-card-shell.tsx),
// on the standard Card; a row looks as an account of a Services card does (service-cards.tsx, AccountItem). What a
// token is for and how to make one is said once, at the foot, while a row has none (issue #379): every host of a
// product needs the same token (tokenHelp).
function HostCard({
  product,
  hosts,
  repos,
}: {
  product: Product
  hosts: GitHost[]
  repos?: Repo[]
}) {
  const Icon = product.kind === "github" ? GitHubIcon : GitLabIcon
  const missing = hosts.find((host) => !host.has_token)
  const help = missing && tokenHelp(missing)

  return (
    <Card size="sm" data-testid="integration-card">
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-3">
            <Icon className="size-6 shrink-0" />
            <span className="flex flex-col gap-0.5">
              <span>{product.name}</span>
              <CardDescription>
                {`${product.public} and ${product.server} servers · Pull requests`}
              </CardDescription>
            </span>
          </span>
        </CardTitle>
        <CardAction wrap>
          <AddHost product={product} />
        </CardAction>
      </CardHeader>
      {hosts.length > 0 && (
        <CardContent>
          <ItemGroup>
            {hosts.map((host) => (
              <HostRow
                key={host.host}
                host={host}
                repos={repos?.filter((repo) => repo.host === host.host).length ?? 0}
              />
            ))}
          </ItemGroup>
        </CardContent>
      )}
      {help && (
        <CardContent>
          <div className="flex flex-col gap-2 border-t pt-3 text-xs text-muted-foreground">
            <p>
              Without a token, workers use the login of the machine they run on, where it has one.
            </p>
            <p>To connect: {lowerFirst(help.needs)}</p>
            <HelpLink href={help.docs} />
          </div>
        </CardContent>
      )}
    </Card>
  )
}

// HostRow is one host of a product: its address, how many registered repositories are on it, leading to them on the
// Repositories page (issue #647), whether Hypomnema has its token, and what the owner can do.
function HostRow({ host, repos }: { host: GitHost; repos: number }) {
  const refresh = useRefreshHosts()

  return (
    <Item variant="muted" size="sm" aria-label={`${kindName(host)} host ${host.host}`}>
      <ItemContent>
        <ItemTitle>
          {host.host}
          {!host.known && <span className="font-normal text-muted-foreground">server</span>}
          {repos > 0 && (
            <Link
              to="/settings/repositories"
              search={{ host: host.host }}
              className="inline-flex items-center gap-1 text-xs font-normal text-link hover:underline"
            >
              {repos} {repos === 1 ? "repository" : "repositories"}
              <ArrowRight className="size-3" aria-hidden />
            </Link>
          )}
        </ItemTitle>
      </ItemContent>
      <ItemActions>
        <SetToken host={host} />
        {host.has_token && (
          <ConfirmDialog
            trigger={
              <Button variant="ghost" size="sm">
                Remove token
              </Button>
            }
            title={`Remove the token of ${hostName(host)}?`}
            consequence="Workers will use the login of the machine they run on, where it has one. Work already running keeps the token it started with."
            action="Remove token"
            run={() =>
              deleteGitHostConnection({ path: { host: host.host, label: defaultConnection } })
            }
            onDone={refresh}
            done={`The token of ${hostName(host)} was removed`}
          />
        )}
        {!host.known && (
          <ConfirmDialog
            trigger={
              <Button variant="ghost" size="sm" aria-label={`Remove ${host.host}`}>
                Remove
              </Button>
            }
            title={`Remove ${host.host}?`}
            consequence="Its token is removed with it. A host that an open Run or a registered repository is on cannot be removed."
            action="Remove host"
            run={() => deleteGitHost({ path: { host: host.host } })}
            onDone={refresh}
            done={`${host.host} was removed`}
          />
        )}
        <Badge variant={host.has_token ? "success" : "warning"}>
          {host.has_token ? "Connected" : "No token"}
        </Badge>
      </ItemActions>
    </Item>
  )
}

// FormDialog is a dialog that holds one form: its title, what it is for, the fields, what the server refused, and
// the two buttons.
function FormDialog({
  open,
  onOpenChange,
  trigger,
  title,
  about,
  error,
  pending,
  action,
  onSubmit,
  children,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  trigger: ReactNode
  title: string
  about: string
  error: unknown
  pending: boolean
  action: string
  onSubmit: () => void
  children: ReactNode
}) {
  const formId = useId()
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {trigger}
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{about}</DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              onSubmit()
            }}
          >
            {children}
            <ErrorAlert error={error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button type="submit" form={formId} disabled={pending}>
            {pending && <Spinner data-icon="inline-start" />}
            {action}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const tokenSchema = z.object({
  token: z
    .string()
    .trim()
    .min(1, "Paste the token.")
    .regex(/^\S+$/, "A token is one line without spaces."),
})

// defaultConnection is the label of a host's token set here: its Connection "default", as
// `integrations connect <host>` makes it without --label.
const defaultConnection = "default"

// SetToken is the dialog that takes a host's token, as Orca's credential dialogs take one
// (bitbucket-credentials-dialog.tsx): a password field, what the token needs, and where to make one. The token is
// sent once and never shown again; it lives in this dialog only until it is sent.
function SetToken({ host }: { host: GitHost }) {
  const refresh = useRefreshHosts()
  const [open, setOpen] = useState(false)
  const help = tokenHelp(host)

  const save = useMutation({
    mutationFn: (token: string) =>
      putGitHostConnection({
        path: { host: host.host, label: defaultConnection },
        body: { token: token.trim() },
      }),
  })

  const form = useForm({
    defaultValues: { token: "" },
    validators: { onSubmit: tokenSchema },
    onSubmit: async ({ value }) => {
      try {
        await save.mutateAsync(value.token)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
      said(`The token of ${hostName(host)} was saved`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      form.reset()
      save.reset()
    }
  }

  return (
    <FormDialog
      open={open}
      onOpenChange={change}
      trigger={
        <DialogTrigger render={<Button variant="outline" size="sm" />}>
          {host.has_token ? "Replace token" : "Add token"}
        </DialogTrigger>
      }
      title={`${host.has_token ? "Replace the token of" : "Add a token for"} ${hostName(host)}`}
      about={`${help.needs} It is kept encrypted on the server; you can read it again in the Vault.`}
      error={save.error}
      pending={save.isPending}
      action="Save token"
      onSubmit={() => void form.handleSubmit()}
    >
      <FieldGroup>
        <form.Field name="token">
          {(field) => <TextField field={field} label="Access token" secret />}
        </form.Field>
      </FieldGroup>
      <HelpLink href={help.docs} />
    </FormDialog>
  )
}

const hostSchema = z.object({
  address: z
    .string()
    .refine(
      (typed) => hostOf(typed).includes("."),
      "Give the server's name, or any URL copied from it.",
    ),
  token: z.string().regex(/^\S*$/, "A token is one line without spaces."),
})

// AddHost declares a company's git server in the card of the product it runs, as each Services card carries its
// own add action: its address, and its token if the owner has it at hand. What it runs is the card's.
function AddHost({ product, trigger }: { product: Product; trigger?: ReactElement }) {
  const refresh = useRefreshHosts()
  const [open, setOpen] = useState(false)

  const add = useMutation({
    mutationFn: async (value: z.infer<typeof hostSchema>) => {
      const host = hostOf(value.address)

      await putGitHost({ path: { host }, body: { kind: product.kind } })
      if (value.token.trim() !== "") {
        await putGitHostConnection({
          path: { host, label: defaultConnection },
          body: { token: value.token.trim() },
        })
      }
    },
    // The host may have been declared even when its token was refused.
    onSettled: () => refresh(),
  })

  const form = useForm({
    defaultValues: { address: "", token: "" },
    validators: { onSubmit: hostSchema },
    onSubmit: async ({ value }) => {
      try {
        await add.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      change(false)
      said(`${hostOf(value.address)} was added`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      form.reset()
      add.reset()
    }
  }

  return (
    <FormDialog
      open={open}
      onOpenChange={change}
      trigger={
        <DialogTrigger
          render={
            trigger ?? (
              <Button variant="outline" size="sm">
                <Plus data-icon="inline-start" />
                Add server
              </Button>
            )
          }
        />
      }
      title={`Add a ${product.server} server`}
      about={`A company's own ${product.server} server. ${product.public} is already here.`}
      error={add.error}
      pending={add.isPending}
      action="Add"
      onSubmit={() => void form.handleSubmit()}
    >
      <FieldGroup>
        <form.Field name="address">
          {(field) => (
            <TextField
              field={field}
              label="Address"
              placeholder={`${product.kind}.company.example`}
              description="Its name, or any URL copied from it."
            />
          )}
        </form.Field>
        <form.Field name="token">
          {(field) => (
            <TextField
              field={field}
              label="Access token"
              secret
              placeholder="Optional; it can be added later"
            />
          )}
        </form.Field>
      </FieldGroup>
    </FormDialog>
  )
}
