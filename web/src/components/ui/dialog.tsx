"use client"

import * as React from "react"
import { Dialog as DialogPrimitive } from "@base-ui/react/dialog"
import { cn } from "cn"

import { Button } from "@/components/ui/button"
import { ScrollArea } from "@/components/ui/scroll-area"
import { XIcon } from "lucide-react"

function Dialog({ ...props }: DialogPrimitive.Root.Props) {
  return <DialogPrimitive.Root data-slot="dialog" {...props} />
}

function DialogTrigger({ ...props }: DialogPrimitive.Trigger.Props) {
  return <DialogPrimitive.Trigger data-slot="dialog-trigger" {...props} />
}

function DialogPortal({ ...props }: DialogPrimitive.Portal.Props) {
  return <DialogPrimitive.Portal data-slot="dialog-portal" {...props} />
}

function DialogClose({ ...props }: DialogPrimitive.Close.Props) {
  return <DialogPrimitive.Close data-slot="dialog-close" {...props} />
}

function DialogOverlay({ className, ...props }: DialogPrimitive.Backdrop.Props) {
  return (
    <DialogPrimitive.Backdrop
      data-slot="dialog-overlay"
      className={cn(
        "fixed inset-0 isolate z-50 bg-black/10 duration-100 supports-backdrop-filter:backdrop-blur-xs motion-reduce:animate-none data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0",
        className,
      )}
      {...props}
    />
  )
}

function DialogContent({
  className,
  children,
  showCloseButton = true,
  size = "default",
  ...props
}: DialogPrimitive.Popup.Props & {
  showCloseButton?: boolean
  // How wide the dialog is for what it holds (t3code, Orca: each dialog sets its own): sm for one field, lg for a
  // command or a table of choices; image for one picture shown large, as t3code's ExpandedImageDialog.tsx (92vw);
  // full for the shared browser shown for a sign-in (issue #1536): almost the whole window with a small margin on a
  // desktop and all of it on a phone, as OpenMausBot's maximized browser panel overlays the window
  // (BrowserPanel.tsx) and T3 Code's preview panel maximizes (PreviewPanelShell.tsx).
  size?: "sm" | "default" | "lg" | "image" | "full" | "screen"
}) {
  // The popup is bounded by the viewport, as t3code's is (max-h-full in its viewport): a dialog taller than the
  // screen keeps its header and footer and scrolls its DialogPanel.
  return (
    <DialogPortal>
      <DialogOverlay />
      <DialogPrimitive.Popup
        data-slot="dialog-content"
        data-size={size}
        className={cn(
          "fixed top-1/2 left-1/2 z-50 flex max-h-[calc(100dvh-2rem)] w-full max-w-[calc(100%-2rem)] -translate-x-1/2 -translate-y-1/2 flex-col gap-4 rounded-xl bg-popover p-4 text-sm text-popover-foreground ring-1 ring-foreground/10 duration-100 outline-none data-[size=full]:h-dvh data-[size=full]:max-h-dvh data-[size=full]:max-w-full data-[size=full]:rounded-none data-[size=image]:w-auto data-[size=image]:max-w-[92vw] data-[size=image]:p-2 data-[size=screen]:h-dvh data-[size=screen]:max-h-dvh data-[size=screen]:max-w-full data-[size=screen]:gap-0 data-[size=screen]:rounded-none data-[size=screen]:bg-background data-[size=screen]:p-0 data-[size=screen]:pt-[env(safe-area-inset-top)] data-[size=screen]:pb-[env(safe-area-inset-bottom)] data-[size=screen]:text-foreground data-[size=screen]:ring-0 motion-reduce:animate-none data-[size=default]:sm:max-w-lg data-[size=full]:sm:h-[calc(100dvh-2rem)] data-[size=full]:sm:max-h-[calc(100dvh-2rem)] data-[size=full]:sm:max-w-[calc(100%-2rem)] data-[size=full]:sm:rounded-xl data-[size=lg]:sm:max-w-xl data-[size=sm]:sm:max-w-md data-open:animate-in data-open:fade-in-0 data-open:zoom-in-95 data-closed:animate-out data-closed:fade-out-0 data-closed:zoom-out-95",
          className,
        )}
        {...props}
      >
        {children}
        {showCloseButton && (
          <DialogPrimitive.Close
            data-slot="dialog-close"
            render={<Button variant="ghost" className="absolute top-2 right-2" size="icon-sm" />}
          >
            <XIcon />
            <span className="sr-only">Close</span>
          </DialogPrimitive.Close>
        )}
      </DialogPrimitive.Popup>
    </DialogPortal>
  )
}

function DialogHeader({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="dialog-header"
      className={cn("flex shrink-0 flex-col gap-2", className)}
      {...props}
    />
  )
}

function DialogFooter({
  className,
  showCloseButton = false,
  children,
  ...props
}: React.ComponentProps<"div"> & {
  showCloseButton?: boolean
}) {
  return (
    <div
      data-slot="dialog-footer"
      className={cn(
        "-mx-4 -mb-4 flex shrink-0 flex-col-reverse gap-2 rounded-b-xl border-t bg-muted/50 p-4 sm:flex-row sm:justify-end",
        className,
      )}
      {...props}
    >
      {children}
      {showCloseButton && (
        <DialogPrimitive.Close render={<Button variant="outline" />}>Close</DialogPrimitive.Close>
      )}
    </div>
  )
}

// DialogPanel is the middle of a dialog, between its header and its footer, and the only part that scrolls when
// the dialog is taller than the screen. Adapted from t3code's DialogPanel (apps/web/src/components/ui/dialog.tsx,
// MIT, Copyright (c) 2026 T3 Tools Inc.): a ScrollArea around the body. Its edges reach the popup's, so the
// scrollbar sits at the popup's side and a field's focus ring is not cut; a form whose footer is outside the
// panel names it with the submit button's form attribute, as t3code's do.
function DialogPanel({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <ScrollArea className="-mx-4 -my-1 flex-1">
      <div
        data-slot="dialog-panel"
        className={cn("flex flex-col gap-4 px-4 py-1", className)}
        {...props}
      />
    </ScrollArea>
  )
}

function DialogTitle({ className, ...props }: DialogPrimitive.Title.Props) {
  return (
    <DialogPrimitive.Title
      data-slot="dialog-title"
      className={cn("font-heading text-base leading-none font-medium", className)}
      {...props}
    />
  )
}

function DialogDescription({ className, ...props }: DialogPrimitive.Description.Props) {
  return (
    <DialogPrimitive.Description
      data-slot="dialog-description"
      className={cn(
        "text-sm text-muted-foreground *:[a]:underline *:[a]:underline-offset-3 *:[a]:hover:text-foreground",
        className,
      )}
      {...props}
    />
  )
}

export {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogOverlay,
  DialogPanel,
  DialogPortal,
  DialogTitle,
  DialogTrigger,
}
