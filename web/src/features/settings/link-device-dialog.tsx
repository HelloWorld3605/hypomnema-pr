import { useForm } from "@tanstack/react-form"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { KeyRound, Smartphone } from "lucide-react"
import QRCode from "qrcode"
import { useId, useRef, useState, type ReactElement } from "react"
import { z } from "zod"

import "@/api/client"
import {
  answerIntegrationSignIn,
  beginIntegrationSignIn,
  completeIntegrationSignIn,
  putIntegrationClient,
} from "@/api/generated/sdk.gen"
import {
  getIntegrationSignInOptions,
  getIntegrationSignInQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import type {
  Integration,
  IntegrationConnection,
  SignIn,
  SignInAsk,
} from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { Button } from "@/components/ui/button"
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
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { keptChats, labelSchema } from "./service-meta"
import { TelegramSetup } from "./telegram-setup"
import { UseInChatsField } from "./use-in-chats-field"
import { useRefreshServices } from "./use-integrations"

const linkSchema = z.object({ label: labelSchema })

// How a linking starts: by a QR code the phone scans, or by the account's phone number and the code sent to it,
// for a service that also links so (Telegram, issue #1184), as mautrix-telegram offers both logins.
type LinkFlow = "qr" | "phone"

// LinkDeviceDialog links the owner's own messaging account (WhatsApp) as a device of his phone (issue #615): he
// names it, then scans the QR code in WhatsApp › Linked devices › Link a device, as MemoryOS's runbook has it
// (docs/runbooks/whatsapp-bot.md, "Linking"). The code changes about every 20 seconds, so the dialog reads the
// current one meanwhile, as MemoryOS's bot page refreshes its code, and waits for the scan as UserSignInDialog
// waits for its code. Linking an account again replaces its device. A linking may ask the owner to type something
// instead (Telegram, issue #1184): his account's two-step password after the scan, or, when he links by phone
// number, the number and the code Telegram sent; each is answered in the dialog, as mautrix-telegram's login asks
// one field a step (pkg/connector/loginphone.go).
export function LinkDeviceDialog({
  service,
  connection,
  trigger,
  setup,
}: {
  service: Integration
  connection?: IntegrationConnection
  trigger: ReactElement
  setup?: "setup" | "replace"
}) {
  const formId = useId()
  const answerId = useId()
  const refresh = useRefreshServices()
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [setupMode, setSetupMode] = useState<typeof setup>()
  const [started, setStarted] = useState<SignIn | null>(null)
  // How the owner chose to link, set by the button he pressed before the form is sent.
  const flow = useRef<LinkFlow>("qr")
  const [typed, setTyped] = useState("")
  // The answer being sent: read once by the answer's request and cleared, so that what the owner typed (his code, his
  // password) is never a mutation's variables, which TanStack Query keeps in its cache (review of #1333).
  const sending = useRef("")
  // Each linking the owner starts; closing the dialog moves it on, so a late answer of a closed one is dropped.
  const attempt = useRef(0)
  // The owner's choice of "Use in chats" (issue #1412), sent with the linking's start and kept with it until the
  // phone scanned the code; undefined until he moves the switch, and then nothing is sent.
  const [chats, setChats] = useState<boolean>()

  const begin = useMutation({
    mutationFn: async (value: z.infer<typeof linkSchema> & { flow: LinkFlow }) =>
      (
        await beginIntegrationSignIn({
          path: { integration: service.id },
          body: {
            label: value.label,
            ...(value.flow === "phone" && { flow: "phone" as const }),
            ...(chats !== undefined && { chats }),
          },
        })
      ).data,
  })

  const complete = useMutation({
    mutationFn: (id: string) =>
      completeIntegrationSignIn({ path: { integration: service.id, sign_in_id: id }, body: {} }),
  })

  const currentPath = { integration: service.id, sign_in_id: started?.id ?? "" }
  const current = useQuery({
    ...getIntegrationSignInOptions({ path: currentPath }),
    enabled: started !== null && complete.isPending,
    refetchInterval: 2000,
  })

  const answer = useMutation({
    mutationFn: async () => {
      const value = sending.current
      sending.current = ""

      return (
        await answerIntegrationSignIn({
          path: { integration: service.id, sign_in_id: started?.id ?? "" },
          body: { value },
        })
      ).data
    },
    // Nothing of an answer outlives the dialog.
    gcTime: 0,
    onSuccess: (next) => {
      // The step after the answer is the current one until the next read.
      queryClient.setQueryData(getIntegrationSignInQueryKey({ path: currentPath }), next)
      setTyped("")
    },
  })

  const form = useForm({
    defaultValues: { label: connection?.label ?? "main" },
    validators: { onSubmit: linkSchema },
    onSubmit: ({ value }) => link(value.label, flow.current),
  })

  // link starts a linking of the label the chosen way and waits for its end; a linking started after it (the owner
  // switched from the QR code to his phone number) drops its end.
  async function link(label: string, how: LinkFlow) {
    const mine = ++attempt.current
    let signIn: SignIn
    try {
      signIn = await begin.mutateAsync({ label, flow: how })
    } catch {
      return // The dialog stays open and shows what the server refused.
    }
    if (attempt.current !== mine) return

    setStarted(signIn)

    try {
      await complete.mutateAsync(signIn.id)
    } catch {
      return // The dialog shows why, and the owner starts again.
    }

    await refresh()
    if (attempt.current !== mine) return
    change(false)
    said(`${service.name} ${label} is linked`)
  }

  // byPhoneInstead leaves the QR code shown for a linking by phone number, in the same dialog.
  function byPhoneInstead() {
    setStarted(null)
    setTyped("")
    complete.reset()
    answer.reset()
    flow.current = "phone"
    void link(form.state.values.label, "phone")
  }

  async function saveCredentials(id: string, hash: string) {
    const mine = attempt.current
    await putIntegrationClient({
      path: { integration: service.id },
      body: { client_id: id.trim(), client_secret: hash.trim() },
    })

    void refresh()
    if (attempt.current !== mine) return

    setSetupMode(undefined)
    // If more than one account is kept, use the link form to let the owner pick the label.
    if (service.connections.length <= 1) {
      const label = service.connections[0]?.label ?? "main"
      form.setFieldValue("label", label)
      void link(label, "qr")
    }
  }

  function change(next: boolean) {
    setOpen(next)
    setSetupMode(next ? setup : undefined)
    if (!next) {
      attempt.current++
      setChats(undefined)
      setStarted(null)
      flow.current = "qr"
      setTyped("")
      form.reset()
      begin.reset()
      complete.reset()
      answer.reset()
    }
  }

  function again() {
    attempt.current++
    setStarted(null)
    setTyped("")
    begin.reset()
    complete.reset()
    answer.reset()
  }

  const step = current.data ?? started
  const code = step?.qr_code
  // Zalo gives its QR code as a picture, with nothing to draw it from (issue #657).
  const image = step?.qr_image
  const ask = step?.ask
  const waiting = started !== null && complete.isPending
  const byPhone = phoneLinks.has(service.id)

  // A label it already has keeps its own; a new one starts on, as the owner's own account (issue #1412).
  const chatsField = (label: string) => (
    <UseInChatsField
      id={`${formId}-chats`}
      own
      on={chats ?? keptChats(service, label) ?? true}
      onChange={setChats}
    />
  )

  let content: ReactElement
  if (setupMode) {
    // Saving the credentials links the only label at once, so its switch is asked here.
    content = (
      <TelegramSetup
        replacing={setupMode === "replace"}
        save={saveCredentials}
        chats={
          service.connections.length <= 1
            ? chatsField(service.connections[0]?.label ?? "main")
            : undefined
        }
      />
    )
  } else {
    content = (
      <>
        <DialogHeader>
          <DialogTitle>
            {connection ? `Link ${connection.label} again` : `Link your ${service.name}`}
          </DialogTitle>
          <DialogDescription>
            {started && waiting && ask
              ? askHow(ask, service.name)
              : started
                ? (scanHow[service.id] ??
                  `On your phone, open ${service.name} › Linked devices › Link a device, and scan this code.`)
                : (introHow[service.id] ??
                  `Your phone links Hypomnema as one of its devices, as ${service.name} Web is. The main Bot can then read and write in your chats as you. ${service.name} forbids clients it did not make, so a number can be banned; Hypomnema never sends in bulk.`)}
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
            {!started && (
              <FieldGroup>
                {!connection && (
                  <form.Field name="label">
                    {(field) => (
                      <TextField
                        field={field}
                        label="Name"
                        placeholder="main"
                        description="What you call this account here, such as main."
                      />
                    )}
                  </form.Field>
                )}
                <form.Subscribe selector={(state) => state.values.label}>
                  {(label) => chatsField(label)}
                </form.Subscribe>
              </FieldGroup>
            )}
            {started && waiting && !ask && (code || image) && (
              <div className="flex flex-col items-center gap-3">
                {code ? (
                  <QrCode text={code} label={`QR code to link ${service.name}`} />
                ) : (
                  <img
                    src={image}
                    alt={`QR code to link ${service.name}`}
                    className="size-56 rounded-md bg-white p-2"
                  />
                )}
                <output className="flex items-center gap-2 text-sm text-muted-foreground">
                  <Spinner />
                  Waiting for your phone to scan it
                </output>
              </div>
            )}
            <ErrorAlert error={begin.error ?? complete.error} />
          </form>
          {started && waiting && ask && (
            <form
              id={answerId}
              autoComplete="off"
              noValidate
              className="flex flex-col gap-4"
              onSubmit={(event) => {
                event.preventDefault()
                if (typed.trim() === "") return
                sending.current = typed
                setTyped("")
                answer.mutate()
              }}
            >
              <Field data-invalid={ask.again || undefined}>
                <FieldLabel htmlFor={`${answerId}-value`}>{askLabels[ask.field]}</FieldLabel>
                <Input
                  id={`${answerId}-value`}
                  type={
                    ask.field === "password" ? "password" : ask.field === "phone" ? "tel" : "text"
                  }
                  inputMode={ask.field === "code" ? "numeric" : undefined}
                  autoComplete={ask.field === "code" ? "one-time-code" : "off"}
                  placeholder={ask.field === "phone" ? "+999 66 1 2345" : undefined}
                  value={typed}
                  aria-invalid={ask.again || undefined}
                  onChange={(event) => setTyped(event.target.value)}
                />
                {askSays(ask) && <FieldDescription>{askSays(ask)}</FieldDescription>}
              </Field>
              <ErrorAlert error={answer.error} />
            </form>
          )}
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          {started && complete.isError ? (
            <Button onClick={again}>Start again</Button>
          ) : started && waiting && !ask && byPhone ? (
            <Button variant="outline" onClick={byPhoneInstead}>
              Use phone number
            </Button>
          ) : started && waiting && ask ? (
            <Button
              type="submit"
              form={answerId}
              focusableWhenDisabled={answer.isPending}
              disabled={answer.isPending || typed.trim() === ""}
            >
              {answer.isPending ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <KeyRound data-icon="inline-start" />
              )}
              Continue
            </Button>
          ) : (
            !started && (
              <>
                {byPhone && (
                  <Button
                    type="submit"
                    form={formId}
                    variant="outline"
                    focusableWhenDisabled={begin.isPending}
                    disabled={begin.isPending}
                    onClick={() => (flow.current = "phone")}
                  >
                    Use phone number
                  </Button>
                )}
                <Button
                  type="submit"
                  form={formId}
                  focusableWhenDisabled={begin.isPending}
                  disabled={begin.isPending}
                  onClick={() => (flow.current = "qr")}
                >
                  {begin.isPending ? (
                    <Spinner data-icon="inline-start" />
                  ) : (
                    <Smartphone data-icon="inline-start" />
                  )}
                  Show the code
                </Button>
              </>
            )
          )}
        </DialogFooter>
      </>
    )
  }

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent>{content}</DialogContent>
    </Dialog>
  )
}

// askLabels name the field a linking asks for.
const askLabels: Record<SignInAsk["field"], string> = {
  phone: "Phone number",
  code: "Code",
  password: "Two-step password",
}

// askHow says what a linking asks for and why, above its field.
function askHow(ask: SignInAsk, name: string): string {
  switch (ask.field) {
    case "phone":
      return `Type the phone number of your ${name} account, with its country code. ${name} sends a code to your app.`
    case "code":
      return `Type the code ${name} sent you.`
    case "password":
      return `Your ${name} account has a two-step password. Type it to finish linking; Hypomnema does not keep it.`
  }
}

// askSays is the line under the field: that the last answer was refused, and the service's hint.
function askSays(ask: SignInAsk): string {
  const refused =
    ask.field === "code"
      ? "That code was wrong; type it again."
      : ask.field === "password"
        ? "That password was wrong; type it again."
        : "That number was refused; check it and type it again."
  const hint =
    ask.hint && (ask.field === "password" ? `Your hint: ${ask.hint}` : `Sent to ${ask.hint}.`)

  return [ask.again && refused, hint].filter(Boolean).join(" ")
}

// phoneLinks are the services that also link by phone number and code, when the QR code cannot be scanned:
// Telegram's (issue #1184), as mautrix-telegram offers its phone login beside its QR login.
const phoneLinks = new Set(["telegram"])

// introHow says what linking gives, for a service whose words differ from WhatsApp's: Zalo keeps only the chats from
// the link on, as its servers give no past (issues #669, #680).
const introHow: Record<string, string> = {
  telegram:
    "Hypomnema logs in to your Telegram as one more device, as Telegram Desktop does, and keeps every chat from then on; it never marks your chats as read. The main Bot can then read and write in them as you, each message it sends after your approval. Telegram watches clients it did not make, so an account can be limited; Hypomnema never sends in bulk.",
  zalo: "Your phone logs Hypomnema in, as Zalo Web is, and every chat is kept from then on. The main Bot can then read and write in them as you, each message it sends after your approval. Zalo forbids clients it did not make, so an account can be locked; Hypomnema never sends in bulk.",
}

// scanHow says where each service's app scans a link code, when it is not WhatsApp's Linked devices.
const scanHow: Record<string, string> = {
  telegram:
    "On your phone, open Telegram › Settings › Devices › Link Desktop Device, and scan this code.",
  zalo: "On your phone, open Zalo, tap the QR scanner at the top, scan this code, then confirm the login.",
}

// QrCode draws a QR code with qrcode's own encoder (MIT; OpenClaw's web login draws its WhatsApp code with the same
// package), one square a dark module.
function QrCode({ text, label }: { text: string; label: string }) {
  const { modules } = QRCode.create(text, { errorCorrectionLevel: "M" })
  const quiet = 2
  const size = modules.size + quiet * 2
  let path = ""
  for (let y = 0; y < modules.size; y++) {
    for (let x = 0; x < modules.size; x++) {
      if (modules.get(x, y)) path += `M${x + quiet} ${y + quiet}h1v1h-1z`
    }
  }

  // Black on white whatever the theme, as a phone's camera reads it.
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges"><rect width="100%" height="100%" fill="white"/><path d="${path}" fill="black"/></svg>`

  return (
    <img
      src={`data:image/svg+xml,${encodeURIComponent(svg)}`}
      alt={label}
      className="size-64 rounded-md"
    />
  )
}
