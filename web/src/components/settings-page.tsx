import { Link, useNavigate, useRouterState } from "@tanstack/react-router"
import { HypomnemaIcon } from "@/components/icons/brand-icons"
import { ArrowLeft, ChevronLeft, ChevronRight, Search, X, type LucideIcon } from "lucide-react"
import { useState, type ReactNode } from "react"

import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { PageHeader, PageHeading } from "@/components/page-header"
import {
  SETTINGS_NAV_GROUPS,
  isSectionActive,
  searchSettings,
  type SettingsRoute,
  type SettingsSearchEntry,
  type SettingsTabItem,
} from "@/components/settings-search"
import { appPage } from "@/lib/back-from-settings"
import { cn } from "@/lib/utils"

const rowClass =
  "flex h-8 items-center gap-2 rounded-lg px-2.5 text-sm font-medium text-muted-foreground/80 hover:bg-sidebar-row-hover hover:text-foreground [&.active]:bg-sidebar-row-active [&.active]:text-foreground data-active:bg-sidebar-row-active data-active:text-foreground"

function SettingsSearchInput({
  value,
  onChange,
  onSubmitFirst,
}: {
  value: string
  onChange: (value: string) => void
  onSubmitFirst?: () => void
}) {
  return (
    <InputGroup>
      <InputGroupAddon>
        <Search className="size-3.5" aria-hidden />
      </InputGroupAddon>
      <InputGroupInput
        type="search"
        autoComplete="off"
        aria-label="Search settings"
        placeholder="Search settings…"
        value={value}
        onChange={(event) => onChange(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Enter" && onSubmitFirst) {
            event.preventDefault()
            onSubmitFirst()
          } else if (event.key === "Escape" && value) {
            event.preventDefault()
            onChange("")
          }
        }}
      />
      {value && (
        <InputGroupAddon align="inline-end">
          <button
            type="button"
            aria-label="Clear settings search"
            onClick={() => onChange("")}
            className="inline-flex size-5 items-center justify-center rounded text-muted-foreground hover:text-foreground"
          >
            <X className="size-3.5" aria-hidden />
          </button>
        </InputGroupAddon>
      )}
    </InputGroup>
  )
}

function SearchResults({
  results,
  mobile,
  onPick,
}: {
  results: readonly SettingsSearchEntry[]
  mobile?: boolean
  onPick: () => void
}) {
  if (results.length === 0) {
    return (
      <output className="block px-2.5 py-4 text-xs text-muted-foreground">
        No matching settings.
      </output>
    )
  }

  return (
    <section className="flex flex-col gap-0.5" aria-label="Search results">
      {results.map((entry) => (
        <Link
          key={entry.id}
          to={entry.to}
          onClick={onPick}
          className={
            mobile
              ? "flex h-11 items-center gap-3 rounded-lg px-2 text-sm text-foreground hover:bg-sidebar-row-hover"
              : cn(rowClass, "h-auto py-1.5")
          }
        >
          <entry.icon
            className={cn("size-4 shrink-0", mobile && "text-muted-foreground")}
            aria-hidden
          />
          <span className="flex min-w-0 flex-1 flex-col">
            <span className="truncate">{entry.label}</span>
            <span className="truncate text-xs font-normal text-muted-foreground">
              {entry.parent ? `${entry.group} · ${entry.parent}` : entry.group}
            </span>
          </span>
          {mobile && <ChevronRight className="size-4 shrink-0 text-muted-foreground" aria-hidden />}
        </Link>
      ))}
    </section>
  )
}

// SettingsSidebar stands where the app's sidebar stands while the owner is in Settings. "Back to app" returns to the
// page the owner came from (lib/back-from-settings.ts, issue #747), else home.
export function SettingsSidebar() {
  const navigate = useNavigate()
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const back = appPage()
  const [query, setQuery] = useState("")
  const searching = query.trim().length > 0
  const results = searching ? searchSettings(query) : []

  function goFirst() {
    const first = results[0]
    if (!first) return
    setQuery("")
    void navigate({ to: first.to })
  }

  return (
    <aside className="hidden h-full w-64 shrink-0 flex-col border-r bg-sidebar text-sidebar-foreground md:flex">
      <div className="flex h-(--workspace-topbar-height) shrink-0 items-center gap-2 px-3.5">
        <HypomnemaIcon className="size-6 shrink-0" />
        <span className="text-sm font-semibold tracking-tight">Settings</span>
      </div>
      <div className="px-2 pb-2">
        <SettingsSearchInput value={query} onChange={setQuery} onSubmitFirst={goFirst} />
      </div>
      <nav
        aria-label="Settings"
        className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-2 pb-3"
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
        {searching ? (
          <SearchResults results={results} onPick={() => setQuery("")} />
        ) : (
          SETTINGS_NAV_GROUPS.map((group) => (
            <div key={group.name} className="flex flex-col gap-px">
              {group.heading && (
                <p className="px-2.5 pb-1 text-xs font-medium text-muted-foreground">
                  {group.heading}
                </p>
              )}
              {group.sections.map((section) => {
                const active = isSectionActive(section, pathname)
                return (
                  <Link
                    key={section.to}
                    to={section.to}
                    data-active={active ? "" : undefined}
                    className={rowClass}
                  >
                    <section.icon className="size-4" />
                    {section.label}
                  </Link>
                )
              })}
            </div>
          ))
        )}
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
  const navigate = useNavigate()
  const [query, setQuery] = useState("")
  const searching = query.trim().length > 0
  const results = searching ? searchSettings(query) : []

  function goFirst() {
    const first = results[0]
    if (!first) return
    setQuery("")
    void navigate({ to: first.to })
  }

  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <PageHeader />
      <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-8">
        <nav aria-label="Settings" className="mx-auto flex w-full max-w-3xl flex-col gap-4 pt-2">
          <h1 className="px-2 text-2xl leading-tight font-semibold text-foreground">Settings</h1>
          <div className="px-1">
            <SettingsSearchInput value={query} onChange={setQuery} onSubmitFirst={goFirst} />
          </div>
          {searching ? (
            <SearchResults results={results} mobile onPick={() => setQuery("")} />
          ) : (
            SETTINGS_NAV_GROUPS.map((group) => (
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
            ))
          )}
        </nav>
      </div>
    </main>
  )
}

// SettingsTabs is a horizontal route-backed tab bar shared by consolidated Settings pages (Models and Integrations,
// issue #2208) so folded sub-pages stay one click away while preserving every direct /settings/* URL.
export function SettingsTabs({
  items,
  active,
  label,
}: {
  items: readonly SettingsTabItem[]
  active: SettingsRoute
  label: string
}) {
  return (
    <nav
      aria-label={label}
      className="-mx-1 flex items-center gap-1 overflow-x-auto border-b border-border px-1 pb-2"
    >
      {items.map((item) => {
        const current = item.to === active
        return (
          <Link
            key={item.to}
            to={item.to}
            aria-current={current ? "page" : undefined}
            className={cn(
              "inline-flex h-8 shrink-0 items-center gap-1.5 rounded-md px-2.5 text-sm font-medium whitespace-nowrap transition-colors",
              current
                ? "bg-secondary text-foreground shadow-xs"
                : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
            )}
          >
            <item.icon className="size-3.5 shrink-0" aria-hidden />
            {item.label}
          </Link>
        )
      })}
    </nav>
  )
}

// SettingsPage is one section's page, headed by the list pages' PageHeading. On a phone, where the sidebar hides,
// the header leads back to the list of sections, "‹ Settings", as OpenMausBot's narrow settings page
// (src/components/settings/SettingsWindow.tsx, data-settings-back).
export function SettingsPage({
  title,
  description,
  actions,
  tabs,
  wide,
  children,
}: {
  title: string
  // description is said under the title; a page that leads with something else says it itself.
  description?: string
  actions?: ReactNode
  // tabs renders a horizontal sub-navigation strip under the heading for consolidated sections.
  tabs?: ReactNode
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
          {tabs}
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
