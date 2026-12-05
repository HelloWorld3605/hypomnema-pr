import { useMutation } from "@tanstack/react-query"
import { Plug, Plus, RefreshCw, UserRound, Waypoints } from "lucide-react"
import type { ComponentType, ReactElement, SVGProps } from "react"
import { Link } from "@tanstack/react-router"

import "@/api/client"
import { deleteIntegrationConnection } from "@/api/generated/sdk.gen"
import { patchIntegrationConnectionMutation } from "@/api/generated/@tanstack/react-query.gen"
import type { GitHostKind, Integration, IntegrationConnection } from "@/api/generated/types.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  AwsIcon,
  GitHubIcon,
  GitLabIcon,
  GoogleIcon,
  LarkIcon,
  SupersetIcon,
  TelegramIcon,
  WhatsAppIcon,
  ZaloIcon,
} from "@/components/icons/brand-icons"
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
  DialogContent,
  DialogHeader,
  DialogPanel,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import { Switch } from "@/components/ui/switch"
import { said } from "@/lib/said"

import { AgentActions } from "./agent-actions"
import { ConnectAccountDialog } from "./connect-account-dialog"
import { ConnectAppDialog } from "./connect-app-dialog"
import { ConnectRoleDialog, RoleName } from "./connect-role-dialog"
import { LinkDeviceDialog } from "./link-device-dialog"
import { PhoneSyncButton } from "./phone-sync-button"
import { ProxyDialog } from "./proxy-dialog"
import { ServiceMark } from "./service-mark"
import { forgetHow, phoneSyncs, phoneSyncSays, serviceName, sessionSays } from "./service-meta"
import { SignInDialog } from "./service-sign-in-dialog"
import { useRefreshServices } from "./use-integrations"
import { UserSignInDialog } from "./user-sign-in-dialog"

// The services that sign in with an account (issue #103, step 4): Google is the first. A card a service, as the
// git hosts have theirs, with the accounts the owner signed in under it. A service of kind app (Lark, issue #135)
// has the same card: its client is an app of the service, and it is connected with no sign-in. A service of kind
// account (Superset, issue #203) has it too: an account is the service's address, a user name and a password.

const marks: Record<string, ComponentType<SVGProps<SVGSVGElement>>> = {
  google: GoogleIcon,
  lark: LarkIcon,
  superset: SupersetIcon,
  aws: AwsIcon,
  whatsapp: WhatsAppIcon,
  zalo: ZaloIcon,
  telegram: TelegramIcon,
}

// A git host's mark by its kind, as the Integrations page's host card picks it (integrations-screen.tsx).
const gitMarks: Record<GitHostKind, ComponentType<SVGProps<SVGSVGElement>>> = {
  github: GitHubIcon,
  gitlab: GitLabIcon,
}

// IntegrationMark is an Integration's logo, or a plain plug for one that has none here. The Bot page shows it beside
// each Connection a Bot may use. A Connection of a git host names the host, so its mark comes from the host's kind
// (issue #824).
export function IntegrationMark({
  id,
  kind,
  className,
}: {
  id: string
  kind?: GitHostKind
  className?: string
}) {
  const Mark = (kind && gitMarks[kind]) ?? marks[id] ?? Plug

  return <Mark className={className} aria-hidden />
}

// What a service of kind account is for, under its name.
const accountHolds: Record<string, string> = {
  superset: "Dashboards and charts, read as data",
}

function serviceReady(service: Integration) {
  if (service.kind === "device") return !service.unready
  return service.kind !== "oauth" || Boolean(service.client_id)
}

export function ConnectService({
  service,
  trigger,
}: {
  service: Integration
  trigger: ReactElement
}) {
  switch (service.kind) {
    case "app":
      return <ConnectAppDialog service={service} trigger={trigger} />
    case "account":
      return <ConnectAccountDialog service={service} trigger={trigger} />
    case "role":
      return <ConnectRoleDialog service={service} trigger={trigger} />
    case "device":
      if (serviceReady(service)) return <LinkDeviceDialog service={service} trigger={trigger} />
      if (service.id === "telegram") {
        return <LinkDeviceDialog service={service} setup="setup" trigger={trigger} />
      }
      break
    case "oauth":
      if (serviceReady(service)) return <SignInDialog service={service} trigger={trigger} />
      break
  }

  return (
    <Dialog>
      <DialogTrigger render={trigger} />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Set up {service.name}</DialogTitle>
        </DialogHeader>
        <DialogPanel>
          <ServiceSetup service={service} />
        </DialogPanel>
      </DialogContent>
    </Dialog>
  )
}

function ServiceSetup({ service }: { service: Integration }) {
  if (service.id === "telegram") {
    return <p>Set up your Telegram API credentials to link your account.</p>
  }
  if (service.unready) {
    return (
      <p>
        {`${service.name}: ${service.unready}. `}
        <Link to="/settings/vault" className="text-foreground underline underline-offset-4">
          Open the Vault
        </Link>
      </p>
    )
  }
  return (
    <>
      <p>
        {`${service.name} signs in with an OAuth client you create once. Give its file to Hypomnema from a terminal:`}
      </p>
      <code className="font-mono break-all text-foreground">
        hypomnema integrations client set {service.id} --client-file &lt;file&gt;
      </code>
    </>
  )
}

// Grant is one thing an account may do, as it is stored: "gmail" may read and write, "gmail:read" may only read.
// It shows as the service's mark and name, and says when it is read only.
function Grant({ grant }: { grant: string }) {
  const [service = "", mode] = grant.split(":")

  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <ServiceMark id={service} />
      {serviceName(service)}
      {mode === "read" && " · read only"}
    </span>
  )
}

export function ServiceCard({ service }: { service: Integration }) {
  const Mark = marks[service.id] ?? Plug
  const accounts = service.connections.length
  const needsSignIn = service.connections.some((c) => c.sign_in_required)
  const app = service.kind === "app"
  // An account at an address of its own needs no client, nor does an app, each account of which is an app of its
  // own (issue #311): both are connected with what the owner types.
  const account = service.kind === "account"
  // A role of an AWS account is connected from a terminal with the key that assumes it (issue #331).
  const role = service.kind === "role"
  // The owner's own messaging account, linked as a device of his by a QR code his phone scans (issue #615).
  const device = service.kind === "device"
  // A device whose service needs more than the owner's phone (Telegram's api_id and api_hash in the vault, issue
  // #1184) is not set up until the server says nothing is missing.
  const telegram = device && service.id === "telegram"
  const ready = serviceReady(service)
  // The owner may sign in to an app service as himself through one of its apps (issue #468): a user Connection.
  const apps = service.connections.filter((c) => !c.app)
  const add = (
    <Button variant="outline" size="sm">
      <Plus data-icon="inline-start" />
      {app ? "Add app" : role ? "Add role" : device ? "Link phone" : "Add account"}
    </Button>
  )

  return (
    <Card size="sm" data-testid="integration-card">
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-3">
            <Mark className="size-6 shrink-0" />
            <span className="flex flex-col gap-0.5">
              <span>{service.name}</span>
              <CardDescription>
                {app
                  ? "Each account works as one of your apps, or as you through one"
                  : role
                    ? "Roles of your AWS accounts, each with the rights its work needs"
                    : device
                      ? "Your own account, linked as a device of your phone"
                      : account
                        ? (accountHolds[service.id] ?? "An account at its own address")
                        : service.services.map(serviceName).join(" · ")}
              </CardDescription>
            </span>
          </span>
        </CardTitle>
        <CardAction wrap>
          <span className="flex flex-wrap items-center gap-1.5 sm:justify-end">
            {ready && <ConnectService service={service} trigger={add} />}
            {app && apps.length > 0 && (
              <UserSignInDialog
                service={service}
                trigger={
                  <Button variant="outline" size="sm">
                    <UserRound data-icon="inline-start" />
                    Sign in as me
                  </Button>
                }
              />
            )}
            {telegram && (
              <LinkDeviceDialog
                service={service}
                setup={ready ? "replace" : "setup"}
                trigger={
                  <Button variant={ready ? "ghost" : "outline"} size="sm">
                    {ready ? "Replace credentials" : "Set up"}
                  </Button>
                }
              />
            )}
            <Badge variant={accounts > 0 && !needsSignIn ? "success" : "warning"}>
              {!ready
                ? "Not set up"
                : accounts === 0
                  ? app || role
                    ? "Not connected"
                    : device
                      ? "Not linked"
                      : "No account"
                  : needsSignIn
                    ? device
                      ? "Needs a link"
                      : "Needs sign-in"
                    : device
                      ? "Linked"
                      : "Connected"}
            </Badge>
          </span>
        </CardAction>
      </CardHeader>
      {!ready && (
        <CardContent>
          <div className="flex flex-col gap-2 border-t pt-3 text-xs text-muted-foreground">
            <ServiceSetup service={service} />
          </div>
        </CardContent>
      )}
      {accounts > 0 && (
        <CardContent>
          <ItemGroup>
            {service.connections.map((connection) => (
              <AccountRow key={connection.label} service={service} connection={connection} />
            ))}
          </ItemGroup>
        </CardContent>
      )}
    </Card>
  )
}

function AccountRow({
  service,
  connection,
}: {
  service: Integration
  connection: IntegrationConnection
}) {
  return (
    <div className="flex flex-col gap-1">
      <AccountItem service={service} connection={connection} />
      <AgentActions service={service} connection={connection} />
    </div>
  )
}

// AccountItem is the account itself: who it is, what it was granted, and what the owner can do with it.
function AccountItem({
  service,
  connection,
}: {
  service: Integration
  connection: IntegrationConnection
}) {
  const refresh = useRefreshServices()
  // The owner's own sign-in through one of the service's apps (issue #468), beside the apps themselves.
  const user = Boolean(connection.app)
  const app = service.kind === "app" && !user
  const account = service.kind === "account"
  const role = service.kind === "role"
  const device = service.kind === "device"

  return (
    <Item variant="muted" size="sm" aria-label={`${service.name} account ${connection.label}`}>
      <ItemContent>
        <ItemTitle>
          {connection.label}
          <span className="font-normal text-muted-foreground">{connection.account}</span>
          {connection.sign_in_required && (
            <Badge variant="warning">{device ? "Needs a link" : "Needs sign-in"}</Badge>
          )}
        </ItemTitle>
        <ItemDescription>
          <span className="flex flex-wrap gap-x-3 gap-y-1">
            {connection.services.map((grant) => (
              <Grant key={grant} grant={grant} />
            ))}
            {app && connection.app_id && <span className="font-mono">{connection.app_id}</span>}
            {user && (
              <>
                <span className="inline-flex items-center gap-1.5">
                  <UserRound className="size-4 shrink-0" aria-hidden />
                  {`You, through ${connection.app}`}
                </span>
                <span>Only a Bot given it, when you ask it yourself</span>
              </>
            )}
            {role && (
              <>
                <RoleName arn={connection.role_arn ?? ""} />
                <span>{`Key ${connection.key ?? ""}`}</span>
                <span>
                  {connection.sign_in_required
                    ? "AWS refused this key the last time"
                    : "The last assume worked"}
                </span>
              </>
            )}
            {connection.proxy && (
              <span className="inline-flex items-center gap-1.5 break-all">
                <Waypoints className="size-4 shrink-0" aria-hidden />
                {`Through ${connection.proxy}`}
              </span>
            )}
            {connection.dial_address && (
              <span className="break-all">{`Dialed at ${connection.dial_address} (temporary)`}</span>
            )}
            {device && connection.session && (
              <span>{sessionSays(connection.session, service.name)}</span>
            )}
            {device && connection.session?.phone_sync && (
              <span>{phoneSyncSays(connection.session.phone_sync)}</span>
            )}
            {account && (
              <>
                <span className="break-all">{connection.address}</span>
                {connection.version && <span>{`${service.name} ${connection.version}`}</span>}
                <span>
                  {connection.sign_in_required
                    ? `${service.name} refused the last sign-in`
                    : "The last sign-in worked"}
                </span>
              </>
            )}
          </span>
        </ItemDescription>
      </ItemContent>
      <ItemActions>
        <div className="flex flex-wrap items-center gap-2">
          <ChatsSwitch service={service} connection={connection} />
          {device && phoneSyncs.has(service.id) && connection.session?.state === "connected" && (
            <PhoneSyncButton service={service} connection={connection} />
          )}
          {app && (
            <ConnectAppDialog
              service={service}
              connection={connection}
              trigger={
                <Button variant="ghost" size="sm">
                  <RefreshCw data-icon="inline-start" />
                  Change app
                </Button>
              }
            />
          )}
          {account && (
            <ConnectAccountDialog
              service={service}
              connection={connection}
              trigger={
                <Button variant="ghost" size="sm">
                  <RefreshCw data-icon="inline-start" />
                  Connect again
                </Button>
              }
            />
          )}
          {!device && <ProxyDialog service={service} connection={connection} />}
          {role && (
            <ConnectRoleDialog
              service={service}
              connection={connection}
              trigger={
                <Button variant="ghost" size="sm">
                  <RefreshCw data-icon="inline-start" />
                  Connect again
                </Button>
              }
            />
          )}
          {/* A device whose service lacks what a link needs (Telegram's api_id) is not linked again until it has it. */}
          {device && !service.unready && (
            <LinkDeviceDialog
              service={service}
              connection={connection}
              trigger={
                <Button variant="ghost" size="sm">
                  <RefreshCw data-icon="inline-start" />
                  Link again
                </Button>
              }
            />
          )}
          {user && (
            <UserSignInDialog
              service={service}
              connection={connection}
              trigger={
                <Button variant="ghost" size="sm">
                  <RefreshCw data-icon="inline-start" />
                  Sign in again
                </Button>
              }
            />
          )}
          {!app && !account && !role && !device && !user && (
            <SignInDialog
              service={service}
              connection={connection}
              trigger={
                <Button variant="ghost" size="sm">
                  <RefreshCw data-icon="inline-start" />
                  Sign in again
                </Button>
              }
            />
          )}
          <ConfirmDialog
            trigger={
              <Button variant="ghost" size="sm" aria-label={`Disconnect ${connection.label}`}>
                Disconnect
              </Button>
            }
            title={`Disconnect ${connection.label} (${connection.account})?`}
            consequence={
              user
                ? `${service.name} is asked to end your sign-in, and its tokens are removed from the vault; no Bot acts as you any more. If ${service.name} cannot be reached, remove the app's access in your own account.`
                : device
                  ? (forgetHow[service.id] ??
                    `The device is logged out of your ${service.name}, so your phone's linked devices drop it, and Hypomnema forgets its session. Your account itself is not touched.`)
                  : role
                    ? `Hypomnema forgets this role; agents given it lose it. Its key is removed from the vault when no other role uses it. The role itself stays in your AWS account.`
                    : account
                      ? `Hypomnema forgets this account's address and removes its password from the vault. The account itself stays at ${service.name}.`
                      : app
                        ? `Hypomnema stops working as this app and removes its secret from the vault. The app itself stays in ${service.name}'s developer console.`
                        : `${service.name} is asked to end Hypomnema's access to this account, and its tokens are removed from the vault. If ${service.name} cannot be reached, remove the access in the account's own security settings.`
            }
            action="Disconnect"
            run={() =>
              deleteIntegrationConnection({
                path: { integration: service.id, label: connection.label },
              })
            }
            onDone={refresh}
            done={`${connection.label} was disconnected`}
          />
        </div>
      </ItemActions>
    </Item>
  )
}

// ChatsSwitch is the owner's say on whether the coordinator may use an account, first chosen while connecting it
// (UseInChatsField, issue #1412). On, pi may use it in any chat and give it to the Runs it creates (issue #103).
export function ChatsSwitch({
  service,
  connection,
}: {
  service: Integration
  connection: IntegrationConnection
}) {
  const refresh = useRefreshServices()
  const id = `chats-${service.id}-${connection.label}`

  const change = useMutation({
    ...patchIntegrationConnectionMutation(),
    onSuccess: async (_, { body: { chats } }) => {
      await refresh()
      said(
        chats
          ? `pi may use ${connection.label} in chats`
          : `pi may no longer use ${connection.label}`,
      )
    },
  })

  return (
    <span className="flex items-center gap-2 text-xs text-muted-foreground">
      <label htmlFor={id} className="whitespace-nowrap">
        Use in chats
      </label>
      <Switch
        id={id}
        size="sm"
        checked={connection.chats}
        disabled={change.isPending}
        onCheckedChange={(chats) =>
          change.mutate({
            path: { integration: service.id, label: connection.label },
            body: { chats },
          })
        }
      />
    </span>
  )
}
