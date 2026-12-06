import { useForm } from "@tanstack/react-form"
import { useMutation, useQuery } from "@tanstack/react-query"
import {
  Bot,
  ChevronRight,
  Info,
  Link,
  MessagesSquare,
  Plus,
  RefreshCw,
  ShieldCheck,
  Smartphone,
  Trash2,
  Users,
} from "lucide-react"
import { useId, useRef, useState, type ReactElement } from "react"
import { z } from "zod"

import "@/api/client"
import {
  addWhatsAppChannelPerson,
  beginWhatsAppChannelLink,
  completeWhatsAppChannelLink,
  deleteWhatsAppChannel,
  putWhatsAppChannel,
  removeWhatsAppChannelPerson,
} from "@/api/generated/sdk.gen"
import {
  getWhatsAppChannelLinkOptions,
  setWhatsAppChannelGroupMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import type {
  WhatsAppChannel,
  WhatsAppChannelGroup,
  WhatsAppChannelLink,
  WhatsAppChannelMode,
  WhatsAppChannelPerson,
} from "@/api/generated/types.gen"
import { AvatarName } from "@/components/agent-avatar"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { WhatsAppIcon } from "@/components/icons/brand-icons"
import { QrCode } from "@/components/qr-code"
import { TextField } from "@/components/text-field"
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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { useBotName, useMainBot } from "@/features/bots/use-bots"
import { said } from "@/lib/said"

import { botChoices, channelState, groupAsked, groupName, nameProblem } from "./channels-state"
import { useRefreshChannels, useWhatsAppChannels } from "./use-channels"

// The WhatsApp Channels (issue #2153): each a WhatsApp number of the bot's own, linked as a device of the bot's
// phone by a QR code, as the owner links his own number under Integrations (link-device-dialog.tsx), and never
// his own: that one is the WhatsApp Integration. A card is laid out as a Lark Channel's (channels-screen.tsx), and
// a group row carries, beside "Answers here", the owner's "Always answer", OpenClaw's per-group activation
// (docs/channels/groups.md:671-676): off, the bot answers there only a mention of it or a reply to it. The section
// does what `hypomnema channels whatsapp ...` does.

// waModeNames are who may talk through a WhatsApp Channel: WhatsApp has no organization, so "everyone" is anyone
// who writes to the number.
const waModeNames: Record<WhatsAppChannelMode, string> = {
  owner: "Only you",
  allowlist: "You and the people you add",
  everyone: "Everyone who writes to the number",
}

function BotAvatarName({ id }: { id: string }) {
  return <AvatarName name={useBotName(id)} />
}

export function WhatsAppChannels({ bots, taken }: { bots: string[]; taken: string[] }) {
  const channels = useWhatsAppChannels()
  const list = channels.data ?? []
  const names = [...taken, ...list.map((channel) => channel.name)]

  return (
    <section aria-labelledby="whatsapp-channels" className="flex flex-col gap-3">
      <div className="flex items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="whatsapp-channels" className="text-sm font-semibold text-foreground">
            WhatsApp
          </h2>
          <p className="text-xs text-muted-foreground">
            Each number of the bot&apos;s own is a door to one Bot. Your own number stays under
            Integrations.
          </p>
        </div>
        {list.length > 0 && (
          <LinkDialog
            bots={bots}
            taken={names}
            trigger={
              <Button variant="outline" size="sm">
                <Plus data-icon="inline-start" />
                Link a number
              </Button>
            }
          />
        )}
      </div>
      <ErrorAlert error={channels.error} />
      {channels.isPending ? (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Spinner />
          Loading…
        </p>
      ) : list.length === 0 ? (
        !channels.error && <NoNumberCard bots={bots} taken={names} />
      ) : (
        list.map((channel) => (
          <WhatsAppChannelCard key={channel.name} channel={channel} bots={bots} taken={names} />
        ))
      )}
    </section>
  )
}

function NoNumberCard({ bots, taken }: { bots: string[]; taken: string[] }) {
  return (
    <Card size="sm" data-testid="whatsapp-channel-empty">
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-3">
            <WhatsAppIcon className="size-6 shrink-0" />
            <span className="flex flex-col gap-0.5">
              <span>WhatsApp</span>
              <CardDescription>
                A message to the bot&apos;s number is a message to a Bot
              </CardDescription>
            </span>
          </span>
        </CardTitle>
        <CardAction>
          <Badge variant="warning">Not linked</Badge>
        </CardAction>
      </CardHeader>
      <CardContent>
        <div className="flex flex-col gap-3 border-t pt-3 text-xs text-muted-foreground">
          <p>
            A channel is a WhatsApp number of the bot&apos;s own, on a phone of its own, linked to
            Hypomnema as one of its devices. Give it a name, your own number, so that your messages
            are known, and the Bot it talks to, then scan the code with the bot&apos;s phone.
          </p>
          <span>
            <LinkDialog
              bots={bots}
              taken={taken}
              trigger={
                <Button variant="outline" size="sm">
                  <Plus data-icon="inline-start" />
                  Link a number
                </Button>
              }
            />
          </span>
        </div>
      </CardContent>
    </Card>
  )
}

function WhatsAppChannelCard({
  channel,
  bots,
  taken,
}: {
  channel: WhatsAppChannel
  bots: string[]
  taken: string[]
}) {
  const refresh = useRefreshChannels()
  const now = channelState(channel)
  const id = `whatsapp-${channel.name}`

  const change = useMutation({
    mutationFn: (body: {
      mode?: WhatsAppChannelMode
      enabled?: boolean
      bot?: string
      web_link?: boolean
    }) => putWhatsAppChannel({ path: { channel: channel.name }, body }),
    onSuccess: refresh,
  })

  return (
    <Card size="sm" data-testid="whatsapp-channel-card" aria-label={`Channel ${channel.name}`}>
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-3">
            <WhatsAppIcon className="size-6 shrink-0" />
            <span className="flex min-w-0 flex-col gap-0.5">
              <span className="truncate">WhatsApp · {channel.name}</span>
              <CardDescription>
                <span className="font-mono">{channel.number}</span>
              </CardDescription>
            </span>
          </span>
        </CardTitle>
        <CardAction wrap>
          <span className="flex flex-wrap items-center gap-1.5 sm:justify-end">
            <LinkDialog
              channel={channel}
              bots={bots}
              taken={taken}
              trigger={
                <Button variant="ghost" size="icon-sm" aria-label="Link again" title="Link again">
                  <RefreshCw />
                </Button>
              }
            />
            <ConfirmDialog
              trigger={
                <Button variant="ghost" size="icon-sm" aria-label="Remove" title="Remove">
                  <Trash2 />
                </Button>
              }
              title={`Remove the channel ${channel.name}?`}
              consequence="Hypomnema forgets the channel, the people you added to it and its group chats, and logs its number out: the bot's phone no longer lists Hypomnema among its linked devices. The chats stay."
              action="Remove"
              done={`The channel ${channel.name} is removed`}
              run={() => deleteWhatsAppChannel({ path: { channel: channel.name } })}
              onDone={refresh}
            />
            <span className="flex items-center gap-2 px-1 text-xs text-muted-foreground">
              <label htmlFor={`${id}-on`}>On</label>
              <Switch
                id={`${id}-on`}
                size="sm"
                checked={channel.enabled}
                disabled={change.isPending}
                onCheckedChange={(enabled) =>
                  change.mutate(
                    { enabled },
                    {
                      onSuccess: () =>
                        said(enabled ? `${channel.name} is on` : `${channel.name} is off`),
                    },
                  )
                }
              />
            </span>
            <Badge variant={now.good ? "success" : "warning"}>{now.label}</Badge>
          </span>
        </CardAction>
      </CardHeader>
      <CardContent>
        <div className="flex flex-col gap-3 border-t pt-3">
          <ErrorAlert error={change.error} />
          {channel.enabled && !channel.connected && (
            <output className="text-xs text-muted-foreground">
              {channel.last_error
                ? `It could not connect: ${channel.last_error}`
                : "It connects a moment after being switched on."}
            </output>
          )}
          {channel.connected_number && (
            <output className="text-xs text-muted-foreground">
              Still connected as {channel.connected_number}: the number linked again is used once
              the control plane starts again.
            </output>
          )}
          <div className="flex flex-wrap items-center gap-x-6 gap-y-2 text-xs text-muted-foreground">
            <span className="flex flex-wrap items-center gap-2">
              <label htmlFor={`${id}-bot`} title="Bot">
                <Bot className="size-4" aria-hidden />
                <span className="sr-only">Bot</span>
              </label>
              <Select
                value={channel.bot}
                disabled={change.isPending}
                onValueChange={(bot) => {
                  if (!bot) return

                  change.mutate(
                    { bot },
                    { onSuccess: () => said(`${channel.name} talks to another Bot`) },
                  )
                }}
              >
                <SelectTrigger id={`${id}-bot`} size="sm">
                  <SelectValue>{(value: string) => <BotAvatarName id={value} />}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {botChoices(bots, channel.bot).map((bot) => (
                    <SelectItem key={bot} value={bot}>
                      <BotAvatarName id={bot} />
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </span>
            <span className="flex flex-wrap items-center gap-2">
              <label
                htmlFor={`${id}-mode`}
                title="Who may talk to it. In a group you switch on, it applies to each member who asks the bot."
              >
                <ShieldCheck className="size-4" aria-hidden />
                <span className="sr-only">Who may talk to it</span>
              </label>
              <Select
                value={channel.mode}
                disabled={change.isPending}
                onValueChange={(mode) => mode && change.mutate({ mode })}
                items={waModeNames}
              >
                <SelectTrigger id={`${id}-mode`} size="sm">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(Object.keys(waModeNames) as WhatsAppChannelMode[]).map((mode) => (
                    <SelectItem key={mode} value={mode}>
                      {waModeNames[mode]}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </span>
            <span className="flex items-center gap-2">
              <label
                htmlFor={`${id}-web-link`}
                className="flex items-center gap-1.5"
                title="End a reply in a direct chat with a link to the chat here. A reply in a group never has one."
              >
                <Link className="size-4" aria-hidden />
                Link to Hypomnema
              </label>
              <Switch
                id={`${id}-web-link`}
                size="sm"
                checked={channel.web_link}
                disabled={change.isPending}
                onCheckedChange={(link) => change.mutate({ web_link: link })}
              />
            </span>
          </div>
          <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Info className="size-3.5 shrink-0" aria-hidden />
            Your messages are known by {channel.owner}. Approvals come to your direct chat.
          </p>
          <GroupChats channel={channel} />
          <People channel={channel} />
        </div>
      </CardContent>
    </Card>
  )
}

// GroupChats are the WhatsApp groups the Channel's number is in. A group is off until the owner switches it on
// (OpenClaw's groupPolicy allowlist, docs/channels/whatsapp.md:302); on, the bot answers a mention of it or a reply
// to it, and keeps the rest as context, unless the owner sets it to answer every message.
function GroupChats({ channel }: { channel: WhatsAppChannel }) {
  return (
    <section aria-label="Group chats" className="flex flex-col gap-2">
      <p className="flex items-center gap-1.5 text-xs font-medium text-foreground">
        <MessagesSquare className="size-3.5" aria-hidden />
        Group chats
      </p>
      {channel.groups.length === 0 ? (
        <output className="text-xs text-muted-foreground">
          No group chats yet. Add the bot&apos;s number to a group: it shows here, off until you
          switch it on.
        </output>
      ) : (
        <ItemGroup>
          {channel.groups.map((group) => (
            <GroupRow key={group.chat_id} channel={channel.name} group={group} />
          ))}
        </ItemGroup>
      )}
    </section>
  )
}

function GroupRow({ channel, group }: { channel: string; group: WhatsAppChannelGroup }) {
  const refresh = useRefreshChannels()
  const shown = groupName(group)
  const id = `wagroup-${channel}-${group.chat_id}`

  const change = useMutation({
    ...setWhatsAppChannelGroupMutation(),
    onSuccess: async (_, { body: { enabled, always } }) => {
      await refresh()
      if (enabled !== undefined) {
        said(enabled ? `The bot answers in ${shown}` : `The bot no longer answers in ${shown}`)
      } else {
        said(
          always
            ? `The bot answers every message in ${shown}`
            : `The bot answers in ${shown} when it is mentioned or replied to`,
        )
      }
    },
  })

  return (
    <Item variant="muted" size="sm" aria-label={`Group ${shown}`}>
      {/* The switches go under the group's name, which a phone has no room beside. */}
      <ItemContent>
        <ItemTitle>{shown}</ItemTitle>
        <ItemDescription>
          {group.enabled
            ? `${group.always ? "Every message" : "A mention or a reply"} · ${groupAsked(group)}`
            : groupAsked(group)}
        </ItemDescription>
        <span className="flex flex-wrap items-center gap-x-5 gap-y-2 pt-1 text-xs text-muted-foreground">
          <span className="flex items-center gap-2">
            <label htmlFor={`${id}-on`}>Answers here</label>
            <Switch
              id={`${id}-on`}
              size="sm"
              checked={group.enabled}
              disabled={change.isPending}
              onCheckedChange={(enabled) =>
                change.mutate({ path: { channel, group: group.chat_id }, body: { enabled } })
              }
            />
          </span>
          <span className="flex items-center gap-2">
            <label
              htmlFor={`${id}-always`}
              title="Answer every message in the group, not only a mention of the bot or a reply to it."
            >
              Always answer
            </label>
            <Switch
              id={`${id}-always`}
              size="sm"
              checked={group.always}
              disabled={change.isPending || !group.enabled}
              onCheckedChange={(always) =>
                change.mutate({ path: { channel, group: group.chat_id }, body: { always } })
              }
            />
          </span>
        </span>
        {change.error && <ErrorAlert error={change.error} />}
      </ItemContent>
    </Item>
  )
}

function People({ channel }: { channel: WhatsAppChannel }) {
  const botName = useBotName(channel.bot)
  const refresh = useRefreshChannels()
  const count = channel.people.length

  return (
    <Sheet>
      <div className="flex min-w-0">
        <SheetTrigger
          render={
            <Button variant="ghost" size="sm" aria-label={`People you added to ${channel.name}`} />
          }
        >
          <Users data-icon="inline-start" />
          <span className="font-medium">People</span>
          <span className="min-w-0 truncate font-normal text-muted-foreground">
            {count === 0 ? "none" : `${count}`}
            {channel.mode !== "allowlist" && " · not used now"}
          </span>
          <ChevronRight data-icon="inline-end" />
        </SheetTrigger>
      </div>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{channel.name} · People you added</SheetTitle>
          <SheetDescription>
            They may talk to {botName} through this number while you choose “{waModeNames.allowlist}
            ”: in a direct message, and in a group chat you switch on.
          </SheetDescription>
        </SheetHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-4 pb-6">
          <span>
            <AddPersonDialog
              channel={channel.name}
              trigger={
                <Button variant="outline" size="sm">
                  <Plus data-icon="inline-start" />
                  Add person
                </Button>
              }
            />
          </span>
          {count === 0 ? (
            <p className="text-xs text-muted-foreground">Nobody yet.</p>
          ) : (
            <ItemGroup>
              {channel.people.map((person) => (
                <PersonRow
                  key={person.number}
                  channel={channel.name}
                  person={person}
                  onDone={refresh}
                />
              ))}
            </ItemGroup>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}

function PersonRow({
  channel,
  person,
  onDone,
}: {
  channel: string
  person: WhatsAppChannelPerson
  onDone: () => Promise<unknown>
}) {
  const shown = person.name || person.number

  return (
    <Item variant="muted" size="sm" aria-label={`Person ${shown}`}>
      <ItemContent>
        <ItemTitle>{shown}</ItemTitle>
        <ItemDescription>{person.number}</ItemDescription>
      </ItemContent>
      <ItemActions>
        <ConfirmDialog
          trigger={
            <Button variant="ghost" size="sm" aria-label={`Remove ${shown}`}>
              Remove
            </Button>
          }
          title={`Remove ${shown}?`}
          consequence="They can no longer give work through this number while only the people you add may talk to it. Their chat stays."
          action="Remove"
          done={`${shown} is removed`}
          run={() => removeWhatsAppChannelPerson({ path: { channel, person: person.number } })}
          onDone={onDone}
        />
      </ItemActions>
    </Item>
  )
}

// A number as people write it: an optional +, then digits with spaces, dashes, dots or brackets; the server reads
// it (channels/whatsapp, PersonOf).
const numberPattern = /^\+?[\d\s\-.()]{5,30}$/

const personSchema = z.object({
  who: z
    .string()
    .trim()
    .refine((typed) => numberPattern.test(typed), "Their WhatsApp number, with its country code."),
})

function AddPersonDialog({ channel, trigger }: { channel: string; trigger: ReactElement }) {
  const formId = useId()
  const refresh = useRefreshChannels()
  const [open, setOpen] = useState(false)

  const add = useMutation({
    mutationFn: (who: string) =>
      addWhatsAppChannelPerson({ path: { channel }, body: { who: who.trim() } }),
  })

  const form = useForm({
    defaultValues: { who: "" },
    validators: { onSubmit: personSchema },
    onSubmit: async ({ value }) => {
      try {
        await add.mutateAsync(value.who)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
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
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>Add a person</DialogTitle>
          <DialogDescription>
            Their WhatsApp number, with its country code. A person is added to each channel apart.
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              void form.handleSubmit()
            }}
          >
            <FieldGroup>
              <form.Field name="who">
                {(field) => (
                  <TextField field={field} label="WhatsApp number" placeholder="+1 555 010 0000" />
                )}
              </form.Field>
            </FieldGroup>
            <ErrorAlert error={add.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="submit"
            form={formId}
            focusableWhenDisabled={add.isPending}
            disabled={add.isPending}
          >
            {add.isPending && <Spinner data-icon="inline-start" />}
            Add
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const linkSchema = z.object({ name: z.string(), owner: z.string().trim(), bot: z.string() })

// LinkDialog links a Channel's number, as LinkDeviceDialog links the owner's own: for a new Channel its name, the
// owner's number and the Bot it talks to; then the QR code, read again every two seconds while the dialog waits
// for the bot's phone to scan it. Linking a Channel again replaces its device once the phone scanned the code.
function LinkDialog({
  channel,
  bots,
  taken,
  trigger,
}: {
  channel?: WhatsAppChannel
  bots: string[]
  taken: string[]
  trigger: ReactElement
}) {
  const formId = useId()
  const main = useMainBot()
  const refresh = useRefreshChannels()
  const [open, setOpen] = useState(false)
  const [started, setStarted] = useState<{ channel: string; link: WhatsAppChannelLink } | null>(
    null,
  )
  // Each linking the owner starts; closing the dialog moves it on, so a late end of a closed one is dropped.
  const attempt = useRef(0)

  const begin = useMutation({
    mutationFn: async (value: z.infer<typeof linkSchema>) => {
      const name = channel?.name ?? value.name.trim()
      const link = (
        await beginWhatsAppChannelLink({
          path: { channel: name },
          body: channel ? {} : { owner: value.owner, bot: value.bot },
        })
      ).data

      return { channel: name, link }
    },
  })

  const complete = useMutation({
    mutationFn: (to: { channel: string; link: string }) =>
      completeWhatsAppChannelLink({ path: to }),
  })

  const current = useQuery({
    ...getWhatsAppChannelLinkOptions({
      path: { channel: started?.channel ?? "", link: started?.link.id ?? "" },
    }),
    enabled: started !== null && complete.isPending,
    refetchInterval: 2000,
  })

  const form = useForm({
    defaultValues: { name: channel || taken.length > 0 ? "" : "support", owner: "", bot: main },
    validators: {
      onSubmit: linkSchema.superRefine((value, ctx) => {
        if (channel) return

        const wrong = nameProblem(value.name, taken)
        if (wrong) ctx.addIssue({ code: "custom", path: ["name"], message: wrong })

        if (!numberPattern.test(value.owner)) {
          ctx.addIssue({
            code: "custom",
            path: ["owner"],
            message: "Your own WhatsApp number, with its country code.",
          })
        }
      }),
    },
    onSubmit: async ({ value }) => {
      const mine = ++attempt.current
      let begun: { channel: string; link: WhatsAppChannelLink }
      try {
        begun = await begin.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }
      if (attempt.current !== mine) return

      setStarted(begun)

      try {
        await complete.mutateAsync({ channel: begun.channel, link: begun.link.id })
      } catch {
        return // The dialog shows why, and the owner starts again.
      }

      await refresh()
      if (attempt.current !== mine) return
      change(false)
      said(`${begun.channel} is linked`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      attempt.current++
      setStarted(null)
      form.reset()
      begin.reset()
      complete.reset()
    }
  }

  function again() {
    attempt.current++
    setStarted(null)
    begin.reset()
    complete.reset()
  }

  const code = (current.data ?? started?.link)?.qr_code
  const waiting = started !== null && complete.isPending

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {channel ? `Link ${channel.name} again` : "Link a WhatsApp number"}
          </DialogTitle>
          <DialogDescription>
            {started
              ? "On the bot's phone, open WhatsApp › Settings › Linked devices › Link a device, and scan this code."
              : channel
                ? "Scan a new code with the bot's phone. The device linked now replaces the one before, which is logged out."
                : "A number of the bot's own, never yours: the bot answers from it as itself. Its phone links Hypomnema as one of its devices. A new channel is off and takes messages from you only; its groups are off until you switch each on. WhatsApp forbids clients it did not make, so a number can be banned."}
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              void form.handleSubmit()
            }}
          >
            {!started && !channel && (
              <FieldGroup>
                <form.Field name="name">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Name"
                      placeholder="support"
                      description="Lowercase letters, digits and dashes. It cannot be changed later."
                    />
                  )}
                </form.Field>
                <form.Field name="owner">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Your own WhatsApp number"
                      placeholder="+1 555 010 0000"
                      description="With its country code. Your messages to the bot are known by it."
                    />
                  )}
                </form.Field>
                <form.Field name="bot">
                  {(field) => (
                    <Field>
                      <FieldLabel htmlFor={field.name}>Bot</FieldLabel>
                      <Select
                        name={field.name}
                        value={field.state.value}
                        onValueChange={(bot) => bot && field.handleChange(bot)}
                      >
                        <SelectTrigger id={field.name} width="full">
                          <SelectValue>
                            {(value: string) => <BotAvatarName id={value} />}
                          </SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          {botChoices(bots, main).map((bot) => (
                            <SelectItem key={bot} value={bot}>
                              <BotAvatarName id={bot} />
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <FieldDescription>
                        The Bot a message through this number talks to.
                      </FieldDescription>
                    </Field>
                  )}
                </form.Field>
              </FieldGroup>
            )}
            {waiting && code && (
              <div className="flex flex-col items-center gap-3">
                <QrCode text={code} label="QR code to link the bot's WhatsApp number" />
                <output className="flex items-center gap-2 text-sm text-muted-foreground">
                  <Spinner />
                  Waiting for the bot&apos;s phone to scan it
                </output>
              </div>
            )}
            <ErrorAlert error={begin.error ?? complete.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          {started && complete.isError ? (
            <Button onClick={again}>Start again</Button>
          ) : (
            !started && (
              <Button
                type="submit"
                form={formId}
                focusableWhenDisabled={begin.isPending}
                disabled={begin.isPending}
              >
                {begin.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <Smartphone data-icon="inline-start" />
                )}
                Show the code
              </Button>
            )
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
