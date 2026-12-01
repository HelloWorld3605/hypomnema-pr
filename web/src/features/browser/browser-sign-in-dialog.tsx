import { Info } from "lucide-react"
import { useState, type ReactNode } from "react"

import { ErrorAlert } from "@/components/error-alert"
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
} from "@/components/ui/dialog"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

import { ownerTab } from "./browser-state"
import { BrowserView } from "./browser-view"
import { pasteHint, type OwnerControl } from "./sign-in-state"

// The device's platform, as linkedin-mcp-server's viewer reads it (login_app/viewer.html, MAC).
const platform =
  (navigator as { userAgentData?: { platform?: string } }).userAgentData?.platform ||
  navigator.platform

// BrowserSignInDialog is the one dialog that shows the owner's tab of the shared browser for a sign-in (issue #1536),
// a signed-in listening source's and a Muse account's, so that they cannot drift apart. Before the owner opens the
// site it is a dialog like the others, with its fields; then it takes almost the whole window, as OpenMausBot's
// maximized browser panel overlays it (ChromeRow.tsx, BrowserPanel.tsx at c175749a8) and T3 Code's preview panel
// maximizes (PreviewPanelShell.tsx): a one-line header, the browser, which alone scrolls, one line of what to do or
// how it stands, and the footer. The view gives the tab the box's own size and takes control once it connects
// (BrowserView's signIn); the line names the paste key while the owner has control, as linkedin-mcp-server's viewer
// shows its PASTE_HINT only while live (login_app/viewer.html at 0e12514). A take that was refused, or control that
// went back without the owner's hand back, is said, with Take control. Closing the dialog gives control back. The
// facts that are not steps stay behind "About this sign-in".
export function BrowserSignInDialog({
  open,
  onOpenChange,
  trigger,
  title,
  line,
  about,
  opened,
  fields,
  status,
  error,
  done,
  actions,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  // The button that opens the dialog.
  trigger: ReactNode
  title: string
  // What to do, in one short line.
  line: string
  // The facts that are not steps: where the cookies go, what to do first for another account.
  about: ReactNode
  // opened says the site is open in the owner's tab: the browser shows.
  opened: boolean
  // What is asked before the site opens.
  fields: ReactNode
  // How the sign-in stands, in place of the line: waiting, checking, signed in.
  status: ReactNode
  error: unknown
  done: boolean
  // The footer's buttons after Cancel.
  actions: ReactNode
}) {
  // Each take asked for: the first once the view connects, another for each Take control pressed here.
  const [take, setTake] = useState(1)
  const [control, setControl] = useState<OwnerControl["state"]>("connecting")
  const gone = control === "refused" || control === "lost"
  // However the dialog closed, by the owner or on its own once signed in, the next one starts connecting (issue #1558):
  // reset as the prop changes, during render (react.dev, "Adjusting some state when a prop changes").
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (!open) setControl("connecting")
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {trigger}
      <DialogContent size={opened ? "full" : "lg"}>
        <DialogHeader>
          <span className="flex min-w-0 items-center gap-1 pr-8">
            <span className="min-w-0 truncate">
              <DialogTitle>{title}</DialogTitle>
            </span>
            <About about={about} />
          </span>
          {!opened && <DialogDescription>{line}</DialogDescription>}
        </DialogHeader>
        {opened ? (
          <>
            <div className="-mx-4 flex min-h-0 flex-1 flex-col border-y">
              <BrowserView
                tab={ownerTab}
                label="Your tab"
                signIn={{ take, onControl: setControl }}
              />
            </div>
            <div className="flex min-h-8 shrink-0 flex-wrap items-center gap-x-3 gap-y-1.5 text-sm text-muted-foreground">
              {gone ? (
                <section
                  aria-label="Control of your tab"
                  className="flex flex-wrap items-center gap-x-3 gap-y-1.5 text-foreground"
                >
                  {control === "refused"
                    ? "Control could not be taken."
                    : "You no longer have control."}
                  <Button variant="outline" size="sm" onClick={() => setTake((n) => n + 1)}>
                    Take control
                  </Button>
                </section>
              ) : (
                <output className="flex min-w-0 items-center gap-2">{status ?? line}</output>
              )}
              {control === "you" && <span className="text-xs">{pasteHint(platform)}</span>}
            </div>
            <ErrorAlert error={error} />
          </>
        ) : (
          <DialogPanel>
            {fields}
            <ErrorAlert error={error} />
          </DialogPanel>
        )}
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>
            {done ? "Close" : "Cancel"}
          </DialogClose>
          {actions}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function About({ about }: { about: ReactNode }) {
  return (
    <Popover>
      <PopoverTrigger
        render={<Button variant="ghost" size="icon-xs" aria-label="About this sign-in" />}
      >
        <Info />
      </PopoverTrigger>
      <PopoverContent align="start">
        <p className="text-muted-foreground">{about}</p>
      </PopoverContent>
    </Popover>
  )
}
