import { Link, useParams, useRouterState } from "@tanstack/react-router"
import { type MouseEvent, useState } from "react"
import {
  BotMessageSquare,
  ChevronDown,
  ChevronRight,
  Clapperboard,
  Inbox,
  LayoutGrid,
  LogOut,
  Mic,
  Plus,
  Repeat2,
  Settings,
  UsersRound,
} from "lucide-react"

import "@/api/client"
import { HypomnemaIcon, HypomnemaWordmark } from "@/components/icons/brand-icons"
import { Sidebar, SidebarTrigger, useSidebar } from "@/components/ui/sidebar"
import { Spinner } from "@/components/ui/spinner"
import { signOut } from "@/features/auth/session"
import { useInboxCount } from "@/features/inbox/use-inbox"
import { useLiveUpdates, useWork } from "@/features/work/use-work"
import { needsYou } from "@/features/work/work-state"
import { heldLine, useBrowser } from "@/features/browser/browser-state"
import { useDevice } from "@/features/device/device-state"
import { gridPanes } from "@/features/workbench/grid-layout"
import { paneChats } from "@/features/workbench/pane"
import { useSoloChat } from "@/features/workbench/solo-chat"
import { useBench, useGridOffered } from "@/features/workbench/use-grid"
import { useCalmConnectionState } from "@/lib/calm-connection"
import { useLiveConnection } from "@/lib/live-connection"
import { cn } from "@/lib/utils"

import { BotList } from "./bot-list"
import { useChats } from "./chats"

// The app's frame: a full-height teammate-first sidebar with a compact "+" New chat button in the header (Rakazo
// sidebar-header.tsx:127-142), a prominent Inbox row at the very top with its Needs you count and a working dot
// while any Bot works (OpenMausBot SidebarInboxRow.tsx:40-51, Sidebar.tsx:1320), the Bots immediately below
// (bot-list.tsx), and secondary operational places (Team, Routines, Meetings, Studio, Bots) tucked into a
// collapsible More group above Settings and Sign out (Paperclip CoordinatorSidebar.tsx:40-51,218-231; Rakazo
// sidebar-footer.tsx:130-260). On a phone the sidebar hides and the header's ≡ opens the same content as a drawer
// from the left (AppDrawer, issue #604).

// LiveUpdates keeps every page current from the event stream, from the Tasks' cursor, and renders
// a calm global connection banner only when genuinely offline, auth-failed, or disconnected past
// the grace window (issue #2210; From: Orca calm-connection-state.ts).
export function LiveUpdates() {
  const { after } = useWork()
  useLiveUpdates(after)

  return <ConnectionBanner />
}

function ConnectionBanner() {
  const { state, lastConnectedAt } = useLiveConnection()
  const presented = useCalmConnectionState(state, lastConnectedAt)

  const label =
    presented === "offline"
      ? "Offline — waiting for network"
      : presented === "auth-failed"
        ? "Session expired — sign in again"
        : presented === "reconnecting" && lastConnectedAt !== null
          ? "Live updates reconnecting…"
          : null

  if (label === null) return null

  return (
    <div className="pointer-events-none fixed inset-x-0 top-2 z-50 flex justify-center px-3">
      <output className="inline-flex items-center gap-2 rounded-full border border-border bg-background/95 px-3 py-1 text-xs font-medium text-muted-foreground shadow-sm backdrop-blur-sm">
        {presented === "reconnecting" && <Spinner aria-hidden="true" />}
        {label}
      </output>
    </div>
  )
}

const placeClass =
  "flex h-8 items-center gap-2 rounded-lg px-2.5 text-sm font-medium text-muted-foreground/80 hover:bg-sidebar-row-hover hover:text-foreground"

const morePrefixes = ["/team", "/routines", "/meetings", "/studio", "/bots"] as const

// NeedsYouCount is a place's count of what waits on the owner.
function NeedsYouCount({ count }: { count: number | undefined }) {
  if (!count) return null

  return (
    <span
      className="ms-auto inline-flex h-5 min-w-5 items-center justify-center rounded-full bg-needs-you/18 px-1.5 text-2xs font-semibold text-needs-you"
      aria-label={`${count} need you`}
    >
      {count}
    </span>
  )
}

function Places() {
  // The Inbox's count is the server's (GET /inbox/needs-you, issue #1093): its to-dos, Approvals and questions.
  const inbox = useInboxCount()
  const chats = useChats()
  const anyWorking = Boolean(chats.data?.some((c) => c.working))

  return (
    <nav aria-label="Places" className="flex flex-col gap-px">
      <Link
        to="/inbox"
        className="group/inbox flex min-h-11 items-center gap-2.5 rounded-lg px-2 py-1.5 text-sm font-semibold text-foreground outline-none hover:bg-sidebar-row-hover focus-visible:ring-2 focus-visible:ring-ring [&.active]:bg-sidebar-row-active"
      >
        <span className="relative grid size-8 shrink-0 place-items-center rounded-full bg-sidebar-row-hover text-muted-foreground group-[.active]/inbox:bg-foreground/12 group-[.active]/inbox:text-foreground">
          <Inbox className="size-4" aria-hidden />
          {anyWorking && (
            <span
              data-testid="inbox-working-dot"
              aria-hidden
              className="absolute -right-0.5 -bottom-0.5 size-2.5 rounded-full border-2 border-sidebar bg-running"
            />
          )}
        </span>
        <span className="min-w-0 flex-1 truncate">Inbox</span>
        <NeedsYouCount count={inbox.data} />
      </Link>
    </nav>
  )
}

function MorePlaces() {
  const { cards } = useWork()
  const waiting = needsYou(cards)
  const pathname = useRouterState({ select: (s) => s.location.pathname })
  const inMore = morePrefixes.some((p) => pathname === p || pathname.startsWith(`${p}/`))
  const [userOpen, setUserOpen] = useState<boolean | null>(null)
  const open = userOpen ?? inMore

  return (
    <div className="flex flex-col gap-px">
      <button
        type="button"
        aria-expanded={open}
        aria-controls="sidebar-more-links"
        onClick={() => setUserOpen(!open)}
        className={cn(placeClass, "w-full")}
      >
        {open ? (
          <ChevronDown className="size-4 shrink-0" aria-hidden />
        ) : (
          <ChevronRight className="size-4 shrink-0" aria-hidden />
        )}
        <span>More</span>
        {!open && <NeedsYouCount count={waiting} />}
      </button>
      {open && (
        <nav id="sidebar-more-links" aria-label="More" className="flex flex-col gap-px ps-2">
          <Link
            to="/team"
            className={cn(
              placeClass,
              "[&.active]:bg-sidebar-row-active [&.active]:text-foreground",
            )}
          >
            <UsersRound className="size-4" />
            Team
            <NeedsYouCount count={waiting} />
          </Link>
          <Link
            to="/routines"
            className={cn(
              placeClass,
              "[&.active]:bg-sidebar-row-active [&.active]:text-foreground",
            )}
          >
            <Repeat2 className="size-4" />
            Routines
          </Link>
          <Link
            to="/meetings"
            className={cn(
              placeClass,
              "[&.active]:bg-sidebar-row-active [&.active]:text-foreground",
            )}
          >
            <Mic className="size-4" />
            Meetings
          </Link>
          <Link
            to="/studio"
            className={cn(
              placeClass,
              "[&.active]:bg-sidebar-row-active [&.active]:text-foreground",
            )}
          >
            <Clapperboard className="size-4" />
            Studio
          </Link>
          <Link
            to="/bots"
            className={cn(
              placeClass,
              "[&.active]:bg-sidebar-row-active [&.active]:text-foreground",
            )}
          >
            <BotMessageSquare className="size-4" />
            Bots
          </Link>
        </nav>
      )}
    </div>
  )
}

// On a computer the sidebar hides and shows from a button at its top left or Ctrl+B / Cmd+B, as t3code's
// SidebarTrigger and its offcanvas Sidebar (apps/web/src/components/AppSidebarLayout.tsx:394,473) and Orca's PanelLeft
// (src/renderer/src/app-shell/TitlebarLeftControls.tsx:88-91); hidden, a strip keeps the button to bring it back, so
// no page's header has to make room for it (issue #941). SidebarProvider remembers the choice in its cookie.
export function AppSidebar({ currentChat }: { currentChat?: string }) {
  const { open } = useSidebar()
  if (!open) {
    return (
      <aside
        aria-label="Sidebar, hidden"
        className="hidden h-full w-11 shrink-0 flex-col items-center border-r bg-sidebar text-sidebar-foreground md:flex"
      >
        <div className="flex h-(--workspace-topbar-height) shrink-0 items-center">
          <SidebarTrigger aria-label="Show sidebar" title="Show sidebar (Ctrl+B)" />
        </div>
      </aside>
    )
  }

  return (
    <aside className="hidden h-full w-64 shrink-0 flex-col border-r bg-sidebar text-sidebar-foreground md:flex">
      <SidebarContents currentChat={currentChat} toggle />
    </aside>
  )
}

// AppDrawer is the app's sidebar on a phone: the same content in shadcn's Sidebar, which on a phone is a Sheet from
// the left that the header's ≡ opens, as t3code's (MIT, Copyright (c) 2026 T3 Tools Inc.,
// https://github.com/pingdotgg/t3code; components/ui/sidebar.tsx Sidebar's isMobile branch). It is drawn once for
// every page, by the root, so that Settings, which has a sidebar of its own, opens the app's too. A pick that leads
// somewhere closes it, as t3code's sidebar closes after a thread or a place is picked (components/Sidebar.tsx,
// sidebar/SidebarChrome.tsx closeMobileSidebar); the scrim, a swipe and Escape close it as the Sheet does.
export function AppDrawer() {
  const { isMobile, setOpenMobile } = useSidebar()
  const { chatId } = useParams({ strict: false })
  // The chat in front of the chat page's pane is the one being viewed (issue #923), as beside the page on a desktop.
  const viewed = useSoloChat(chatId)
  if (!isMobile) return null

  // Every place and chat in the sidebar is a link; a button in it (a Bot's toggle, a menu) leaves the drawer open.
  const closeOnLink = (event: MouseEvent) => {
    if (event.target instanceof Element && event.target.closest("a[href]")) setOpenMobile(false)
  }

  return (
    <Sidebar>
      {/* oxlint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-static-element-interactions -- the links inside take the keyboard; Enter on one is a click that bubbles here */}
      <div className="flex min-h-0 flex-1 flex-col" onClick={closeOnLink}>
        <SidebarContents currentChat={viewed} />
      </div>
    </Sidebar>
  )
}

// toggle adds the button that hides the sidebar, on a computer; a phone's drawer closes as a Sheet does.
function SidebarContents({ currentChat, toggle }: { currentChat?: string; toggle?: boolean }) {
  return (
    <>
      <div className="flex h-(--workspace-topbar-height) shrink-0 items-center justify-between px-3.5">
        <Link to="/" aria-label="Hypomnema" className="flex items-center gap-2">
          <HypomnemaIcon className="size-6 shrink-0" />
          <HypomnemaWordmark className="h-[17.5px] w-auto" />
        </Link>
        <div className="-mr-1.5 flex items-center gap-0.5">
          <Link
            to="/"
            activeOptions={{ exact: true }}
            aria-label="New chat"
            title="New chat"
            className="inline-flex size-7 items-center justify-center rounded-md text-muted-foreground outline-none hover:bg-sidebar-row-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
          >
            <Plus className="size-4" aria-hidden />
          </Link>
          {toggle && <SidebarTrigger aria-label="Hide sidebar" title="Hide sidebar (Ctrl+B)" />}
        </div>
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-2 px-2">
        <Places />
        <BrowserHeld />
        <PhoneHeld />
        <GridLink />
        <BotList current={currentChat} />
      </div>
      <div className="flex flex-col gap-px p-2">
        <MorePlaces />
        <div className="my-1 border-t border-sidebar-border/60" />
        <SettingsLink />
        <SignOut />
      </div>
    </>
  )
}

// SettingsLink is the one way to everything the owner sets up, at the sidebar's foot.
function SettingsLink() {
  return (
    <Link to="/settings" className={placeClass}>
      <Settings className="size-4" />
      Settings
    </Link>
  )
}

function SignOut() {
  return (
    <button type="button" onClick={() => void signOut()} className={cn(placeClass, "w-full")}>
      <LogOut className="size-4" />
      Sign out
    </button>
  )
}

// BrowserHeld says which tabs of the shared browser the owner holds, wherever the owner is: only their agents'
// browser tools are paused meanwhile, and a tab where control was taken may not be on screen (issue #235; the owner
// saw it in the prototype, 2026-11-12; one tab a hold since issue #1113).
function BrowserHeld() {
  const browser = useBrowser()
  const line = heldLine(browser.data?.tabs, browser.data?.held ?? false)
  if (line === null) return null

  return (
    <output className="mx-0.5 rounded-md border border-primary/50 bg-primary/10 px-2.5 py-2 text-xs text-foreground">
      {line}
    </output>
  )
}

// PhoneHeld says that the owner holds the phone, as BrowserHeld says it of the browser (issue #417, step 3).
function PhoneHeld() {
  const device = useDevice()
  if (!device.data?.held) return null

  return (
    <output className="mx-0.5 rounded-md border border-primary/50 bg-primary/10 px-2.5 py-2 text-xs text-foreground">
      You hold the phone. Every agent's phone tools are paused until you hand it back.
    </output>
  )
}

// GridLink leads to the grid of chats while this browser keeps one (issue #235; Omnigent's GridSidebar).
function GridLink() {
  const bench = useBench()
  const offered = useGridOffered()
  if (!offered || bench === null) return null

  const chats = gridPanes(bench.layout).flatMap((id) => paneChats(bench.panes[id])).length

  return (
    <Link
      to="/grid"
      className={cn(placeClass, "[&.active]:bg-sidebar-row-active [&.active]:text-foreground")}
    >
      <LayoutGrid className="size-4" />
      Grid
      <span className="ml-auto text-xs text-secondary-label tabular-nums">
        {chats} {chats === 1 ? "chat" : "chats"}
      </span>
    </Link>
  )
}
