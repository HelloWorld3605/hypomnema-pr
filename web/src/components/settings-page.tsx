import { Link, useNavigate } from "@tanstack/react-router"
import { HypomnemaIcon } from "@/components/icons/brand-icons"
import {
  ArrowLeft,
  AudioLines,
  BookOpen,
  BrainCog,
  ChevronLeft,
  ChevronRight,
  Box,
  ChartColumn,
  FolderGit2,
  Globe,
  ImageIcon,
  Telescope,
  KeyRound,
  KeySquare,
  Link2,
  MessagesSquare,
  Plug,
  Radar,
  Route,
  Server,
  SquareTerminal,
  UserRound,
  type LucideIcon,
} from "lucide-react"
import type { ReactNode } from "react"

import { PageHeader, PageHeading } from "@/components/page-header"
import { appPage } from "@/lib/back-from-settings"
import { cn } from "@/lib/utils"

// Settings is what the owner sets up once, kept apart from the places of daily work. The references whose sidebar
// lists sessions put setup behind one entry at its foot and, inside, sections under headings one level deep, a
// route a section (docs/research/2026-11-10-menus-and-settings.md): the headings are t3code's
// (components/settings/settingsSearch.ts SETTINGS_NAV_GROUPS), and the sidebar's body gives way to the sections
// with a way back as Omnigent's does (web/src/shell/settingsNav.tsx). A section appears here once it has a page.
type Section = {
  to:
    | "/settings/general"
    | "/settings/models"
    | "/settings/combos"
    | "/settings/web-search"
    | "/settings/images"
    | "/settings/muse"
    | "/settings/social-listening"
    | "/settings/audio"
    | "/settings/decisions"
    | "/settings/gateway-keys"
    | "/settings/usage"
    | "/settings/repositories"
    | "/settings/integrations"
    | "/settings/channels"
    | "/settings/shared-links"
    | "/settings/vault"
    | "/settings/skills"
    | "/settings/agents"
    | "/settings/machines"
  label: string
  icon: LucideIcon
}

// What every meeting is set up with, the dictionary and the notes model, was the group "Meetings" from issue #762 until
// issue #1121 moved it behind a gear on the Meetings page (owner, 2026-11-23). The group "Gateway" holds the model gateway's models and keys (issue #199), as LiteLLM's sidebar heading "AI
// Gateway" and Coder's "AI Gateway keys": called "Models" until the owner renamed it, so that no item reads like its
// group (issue #293, 2026-11-13), and its web search (issue #354), images (issue #431) and audio (issue #694), as
// OmniRoute and 9router keep their search and media providers beside their models; not "Agents", a group of its own (2026-11-12). "Connections" holds
// what reaches outside, as OpenClaw's group of that name holds its Channels and t3code's its Secrets, and the
// view-only links to artifacts (issue #765), as LibreChat, Open WebUI and Metabase keep theirs in settings. The group "Agents" holds what is given to the agents' CLIs:
// their skills (issue #21; prototype the owner accepted, 2026-11-12) and the repositories agents work in, as
// t3code's Settings lists its Projects (apps/web/src/components/settings/settingsSearch.ts) and Orca's its
// repositories (src/renderer/src/components/settings/navigation/SettingsSidebar.tsx), in this group by the owner's
// choice (issue #647, 2026-11-16). "Workers", last, holds what the workers are and run on: the agents (worker Profiles)
// and the machines (Nodes), out of the app's sidebar since issue #857 (owner, 2026-11-18), as OpenClaw's Settings
// holds its agents, devices and cloud workers (ui/src/app-navigation.ts SETTINGS_NAVIGATION_GROUPS), ordered by
// attention with the system's plumbing last, and Coder's deployment settings hold its infrastructure
// (site/src/modules/management/DeploymentSidebarView.tsx). Their pages keep their own heads.
// A group without a heading is shown without one; its name stays for a screen reader on the phone's list.
const groups: { name: string; heading?: string; sections: Section[] }[] = [
  // General, the owner's own settings on one page (issue #1377, owner, 2026-11-29), comes first with no heading, as
  // OpenClaw's first entry (ui/src/app-navigation.ts:255, labelKey: null), and is named as MemoryOS's and t3code's
  // (apps/web/src/components/settings/settingsSearch.ts:102) with MemoryOS's icon (app-shell.tsx). It replaced the group
  // "Preferences", which held About you (issue #1296) and Notifications (issue #1047).
  {
    name: "General",
    sections: [{ to: "/settings/general", label: "General", icon: UserRound }],
  },
  {
    name: "Gateway",
    heading: "Gateway",
    sections: [
      { to: "/settings/models", label: "Models", icon: Box },
      { to: "/settings/combos", label: "Combos", icon: Route },
      { to: "/settings/web-search", label: "Web search", icon: Globe },
      { to: "/settings/images", label: "Images", icon: ImageIcon },
      { to: "/settings/muse", label: "Muse", icon: Telescope },
      // Social listening (issue #1290) after Web search and Muse, with no group of its own: a group of one entry adds
      // nothing (docs/research/2026-11-27-social-listening.md, §5b "Menu").
      { to: "/settings/social-listening", label: "Social listening", icon: Radar },
      { to: "/settings/audio", label: "Audio", icon: AudioLines },
      // The decision models of /v1/systemone (issue #1751) beside the other media kinds, as 9Router lists System One
      // after speech in its media kinds (src/shared/constants/providers.js:84, icon "psychology").
      { to: "/settings/decisions", label: "Decisions", icon: BrainCog },
      { to: "/settings/gateway-keys", label: "Gateway keys", icon: KeySquare },
      { to: "/settings/usage", label: "Usage", icon: ChartColumn },
    ],
  },
  {
    name: "Agents",
    heading: "Agents",
    sections: [
      { to: "/settings/skills", label: "Skills", icon: BookOpen },
      { to: "/settings/repositories", label: "Repositories", icon: FolderGit2 },
    ],
  },
  {
    name: "Connections",
    heading: "Connections",
    sections: [
      { to: "/settings/integrations", label: "Integrations", icon: Plug },
      { to: "/settings/channels", label: "Channels", icon: MessagesSquare },
      { to: "/settings/shared-links", label: "Shared links", icon: Link2 },
      { to: "/settings/vault", label: "Vault", icon: KeyRound },
    ],
  },
  {
    name: "Workers",
    heading: "Workers",
    sections: [
      { to: "/settings/agents", label: "Agents", icon: SquareTerminal },
      { to: "/settings/machines", label: "Machines", icon: Server },
    ],
  },
]

const rowClass =
  "flex h-8 items-center gap-2 rounded-lg px-2.5 text-sm font-medium text-muted-foreground/80 hover:bg-sidebar-row-hover hover:text-foreground [&.active]:bg-sidebar-row-active [&.active]:text-foreground"

// SettingsSidebar stands where the app's sidebar stands while the owner is in Settings. "Back to app" returns to the
// page the owner came from (lib/back-from-settings.ts, issue #747), else home.
export function SettingsSidebar() {
  const navigate = useNavigate()
  const back = appPage()

  return (
    <aside className="hidden h-full w-64 shrink-0 flex-col border-r bg-sidebar text-sidebar-foreground md:flex">
      <div className="flex h-(--workspace-topbar-height) shrink-0 items-center gap-2 px-3.5">
        <HypomnemaIcon className="size-6 shrink-0" />
        <span className="text-sm font-semibold tracking-tight">Settings</span>
      </div>
      <nav
        aria-label="Settings"
        className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-2"
      >
        <a
          href={back}
          className={rowClass}
          onClick={(e) => {
            // A plain click stays in the app; a click asking for a new tab or window gets one.
            if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
            e.preventDefault()
            void navigate({ href: back })
          }}
        >
          <ArrowLeft className="size-4" />
          Back to app
        </a>
        {groups.map((group) => (
          <div key={group.name} className="flex flex-col gap-px">
            {group.heading && (
              <p className="px-2.5 pb-1 text-xs font-medium text-muted-foreground">
                {group.heading}
              </p>
            )}
            {group.sections.map((section) => (
              <Link key={section.to} to={section.to} className={rowClass}>
                <section.icon className="size-4" />
                {section.label}
              </Link>
            ))}
          </div>
        ))}
      </nav>
    </aside>
  )
}

// SettingsList is /settings on a phone, where the sidebar hides: the sections under the sidebar's headings, a row a
// section with a chevron, each opening its page, as OpenMausBot's narrow settings (Apache License 2.0,
// https://github.com/milind-soni/OpenMausBot; src/components/settings/SettingsNav.tsx, the narrow rows) and
// OpenHands' SettingsMobileHub (MIT, Copyright (c) 2025 OpenHands contributors, https://github.com/OpenHands/OpenHands;
// frontend/src/routes/settings-index.tsx). A desktop opens a section instead (issue #604).
export function SettingsList() {
  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <PageHeader />
      <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-8">
        <nav aria-label="Settings" className="mx-auto flex w-full max-w-3xl flex-col gap-4 pt-2">
          <h1 className="px-2 text-2xl leading-tight font-semibold text-foreground">Settings</h1>
          {groups.map((group) => (
            <section key={group.name} aria-label={group.name} className="flex flex-col gap-0.5">
              {group.heading && (
                <h2 className="px-2 pb-1 text-xs font-medium text-muted-foreground">
                  {group.heading}
                </h2>
              )}
              {group.sections.map((section) => (
                <Link
                  key={section.to}
                  to={section.to}
                  className="flex h-11 items-center gap-3 rounded-lg px-2 text-sm text-foreground hover:bg-sidebar-row-hover"
                >
                  <section.icon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                  <span className="min-w-0 flex-1 truncate">{section.label}</span>
                  <ChevronRight className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                </Link>
              ))}
            </section>
          ))}
        </nav>
      </div>
    </main>
  )
}

// SettingsPage is one section's page, headed by the list pages' PageHeading. On a phone, where the sidebar hides,
// the header leads back to the list of sections, "‹ Settings", as OpenMausBot's narrow settings page
// (src/components/settings/SettingsWindow.tsx, data-settings-back).
export function SettingsPage({
  title,
  description,
  actions,
  wide,
  children,
}: {
  title: string
  // description is said under the title; a page that leads with something else says it itself.
  description?: string
  actions?: ReactNode
  // wide gives the page the room a table needs.
  wide?: boolean
  children: ReactNode
}) {
  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <PageHeader back={<SettingsBack />} />
      <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-8 sm:px-5">
        <div
          className={cn(
            "mx-auto flex w-full min-w-0 flex-col gap-5 pt-2",
            wide ? "max-w-5xl" : "max-w-3xl",
          )}
        >
          <PageHeading title={title} description={description}>
            {actions}
          </PageHeading>
          {children}
        </div>
      </div>
    </main>
  )
}

// SettingsBack is a phone's way back from a section to the list of sections, "‹ Settings", for a page with a head of its
// own, such as Agents and Machines (issue #857), as SettingsPage's.
export function SettingsBack() {
  return (
    <Link
      to="/settings"
      className="flex h-8 items-center gap-0.5 rounded-lg pe-2 text-sm font-medium text-muted-foreground hover:bg-accent hover:text-foreground"
    >
      <ChevronLeft className="size-4" aria-hidden />
      Settings
    </Link>
  )
}

// SettingsSection is a group of a page under a heading with its icon and an optional note, as the Models page
// has its subscriptions, gateway models and API providers.
export function SettingsSection({
  id,
  icon: Icon,
  title,
  note,
  actions,
  children,
}: {
  id: string
  icon: LucideIcon
  title: string
  note?: string
  actions?: ReactNode
  children: ReactNode
}) {
  return (
    <section aria-labelledby={id} className="flex flex-col gap-3">
      <div className="flex items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 id={id} className="flex items-center gap-2 text-sm font-semibold text-foreground">
            <Icon className="size-4 text-muted-foreground" aria-hidden />
            {title}
          </h2>
          {note && <p className="text-xs text-muted-foreground">{note}</p>}
        </div>
        {actions && <div className="shrink-0">{actions}</div>}
      </div>
      {children}
    </section>
  )
}
