import { Link } from "@tanstack/react-router"
import { Brain, History, NotebookText, Plug, Settings2 } from "lucide-react"
import { useState } from "react"

import type { AllowList, Bot } from "@/api/generated/types.gen"
import { Button, buttonVariants } from "@/components/ui/button"
import { AgentAvatar } from "@/components/agent-avatar"
import { effortLabel } from "@/features/agents/profiles-state"
import { IntegrationMark } from "@/features/settings/service-cards"
import { opensTo } from "@/features/shell/bot-rows"
import { useChats } from "@/features/shell/chats"
import { useHostKinds, useServices } from "@/features/settings/use-integrations"
import { PageHeader, PageHeading } from "@/components/page-header"
import { ModelMark } from "@/components/icons/model-mark"
import { since } from "@/lib/time"
import { cn } from "@/lib/utils"

import { memoryLine, modelLine } from "./bots-state"
import { useModels } from "@/features/agents/use-profiles"
import { useBots } from "./use-bots"

type Layout = "grid" | "table"

const layoutKey = "hypomnema.bots.layout"

function readLayout(): Layout {
  try {
    return window.localStorage.getItem(layoutKey) === "table" ? "table" : "grid"
  } catch {
    return "grid"
  }
}

// BotsScreen lists the Bots (issue #169), as cards or a table with the Machines page's switch. The list, its
// loading, error and empty states and the card are the Agents page's (features/agents/agents-screen.tsx), which
// took them from the Machines page (machines-screen.tsx, after Beszel's SystemCard).
export function BotsScreen() {
  const bots = useBots()
  const services = useServices()
  const [layout, setLayout] = useState<Layout>(readLayout)
  const list = bots.data ?? []
  // Each Integration's name, for the Connections a card says a Bot works with.
  const connectionNames = Object.fromEntries((services.data ?? []).map((s) => [s.id, s.name]))

  function choose(next: Layout) {
    setLayout(next)

    try {
      window.localStorage.setItem(layoutKey, next)
    } catch {
      // Kept until the page closes.
    }
  }

  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <PageHeader />

      <div className="min-h-0 flex-1 overflow-y-auto px-3 pt-1 pb-8 sm:px-5">
        <PageHeading
          title="Bots"
          description="A Bot talks with you in chats, gives work to workers, and keeps a memory across its chats."
          className="mb-5"
        >
          <fieldset className="m-0 inline-flex gap-0.5 rounded-lg border border-solid bg-muted p-0.5">
            <legend className="sr-only">Layout</legend>
            {(["grid", "table"] as const).map((l) => (
              <button
                key={l}
                type="button"
                aria-pressed={layout === l}
                onClick={() => choose(l)}
                className="rounded-md px-2.5 py-1 text-xs text-muted-foreground capitalize aria-pressed:bg-foreground/9 aria-pressed:text-foreground"
              >
                {l}
              </button>
            ))}
          </fieldset>
          <Link to="/bots/new" className={buttonVariants()}>
            New bot
          </Link>
        </PageHeading>
        {bots.error ? (
          <div className="flex flex-col items-center gap-3 py-10 text-sm text-muted-foreground">
            <p>Couldn&apos;t load this list.</p>
            <Button variant="outline" size="sm" onClick={() => void bots.refetch()}>
              Retry
            </Button>
          </div>
        ) : bots.isPending ? (
          <div
            className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3"
            aria-label="Loading"
          >
            {[0, 1, 2].map((i) => (
              <div key={i} className="h-48 animate-pulse rounded-xl bg-muted" />
            ))}
          </div>
        ) : list.length === 0 ? (
          <div className="mx-auto flex max-w-sm flex-col items-center gap-4 py-16 text-center">
            <p className="text-sm text-muted-foreground">
              No Bots yet. A Bot has a name, a model, instructions you write and a memory it keeps.
            </p>
            <Link to="/bots/new" className={buttonVariants()}>
              New bot
            </Link>
          </div>
        ) : layout === "table" ? (
          <BotsTable bots={list} />
        ) : (
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">
            {list.map((bot) => (
              <BotCard key={bot.id} bot={bot} names={connectionNames} />
            ))}
          </div>
        )}
      </div>
    </main>
  )
}

// BotCard is the Agents page's card: a header with the face and the name, then the instructions and one row a fact,
// each with its icon and its name. The name is a link that covers the card and opens the Bot's main chat (issue
// #471); Settings beside it opens the Bot's page. names are the Integrations' names by their id.
function BotCard({ bot, names }: { bot: Bot; names: Record<string, string> }) {
  const models = useModels().data
  const rows = [
    {
      name: "Model",
      // The model's maker, as the Agents cards show it (memory of a model: its logo and full name).
      icon: <ModelMark name={bot.model ?? ""} className="size-4" />,
      value: (
        <>
          <span
            className={cn("shrink-0 text-xs", modelLine(bot, models) === bot.model && "font-mono")}
          >
            {modelLine(bot, models)}
          </span>
          {bot.provider && (
            <span className="ms-1.5 truncate text-xs text-muted-foreground">({bot.provider})</span>
          )}
        </>
      ),
    },
    {
      name: "Effort",
      icon: <Brain className="size-4 text-muted-foreground" aria-hidden />,
      value: bot.effort ? effortLabel(bot.effort) : "Default",
    },
    {
      name: "Memory",
      icon: <NotebookText className="size-4 text-muted-foreground" aria-hidden />,
      value: memoryLine(bot),
    },
    {
      // What the Bot may use (owner, 2026-11-13): OpenMausBot's template cards say "Works with" and the apps'
      // icons (src/components/ReadyBotGallery.tsx L68-70); here each Connection with its mark and its name.
      name: "Works with",
      icon: <Plug className="size-4 text-muted-foreground" aria-hidden />,
      value: <WorksWith list={bot.connections} names={names} />,
    },
    {
      name: "Changed",
      icon: <History className="size-4 text-muted-foreground" aria-hidden />,
      value: since(bot.updated_at),
    },
  ]

  return (
    <article
      data-testid="bot"
      aria-label={bot.name}
      className="relative flex w-full flex-col overflow-hidden rounded-xl border bg-card text-card-foreground hover:border-foreground/25"
    >
      <header className="flex items-center gap-2 border-b border-border/60 bg-muted/30 px-4 py-2">
        <h2 className="flex min-w-0 flex-1 items-center gap-2.5 text-sm font-semibold">
          <AgentAvatar name={bot.name} className="size-8 shrink-0" />
          <BotLink
            bot={bot}
            className="truncate outline-none after:absolute after:inset-0 after:rounded-xl focus-visible:after:ring-2 focus-visible:after:ring-ring"
          />
        </h2>
        <SettingsLink bot={bot} />
      </header>
      <p className="line-clamp-3 px-5 pt-3.5 text-sm text-foreground/85">
        {bot.instructions || "No instructions."}
      </p>
      <dl
        className="grid gap-2.5 px-5 pt-3.5 pb-4 text-sm"
        style={{ gridTemplateColumns: "24px minmax(64px, max-content) minmax(0, 1fr)" }}
      >
        {rows.map((row) => (
          <div key={row.name} className="col-span-3 grid grid-cols-subgrid items-center">
            <span className="flex items-center">{row.icon}</span>
            <dt className="pe-3 text-muted-foreground">{row.name}:</dt>
            <dd className="flex min-w-0 items-baseline">{row.value}</dd>
          </div>
        ))}
      </dl>
    </article>
  )
}

// BotLink is a Bot's name as a link to the chat it opens to, as every link to a Bot is: its main chat (issue #471),
// or with none its latest chat (issue #923, shell/bot-rows.ts opensTo), or a new chat with it when it has no chat;
// its settings are the Settings link beside it.
function BotLink({ bot, className }: { bot: Bot; className?: string }) {
  const chats = useChats().data ?? []
  const home = opensTo(
    bot.main_chat,
    chats.filter((c) => c.bot === bot.id),
  )

  return home ? (
    <Link to="/chats/$chatId" params={{ chatId: home }} className={className}>
      {bot.name}
    </Link>
  ) : (
    <Link to="/" search={{ bot: bot.id }} className={className}>
      {bot.name}
    </Link>
  )
}

// SettingsLink opens a Bot's page: its model, instructions, memory, access, Routines and other chats.
function SettingsLink({ bot }: { bot: Bot }) {
  return (
    <Link
      to="/bots/$id"
      params={{ id: bot.id }}
      aria-label={`Settings of ${bot.name}`}
      className={cn(
        buttonVariants({ variant: "ghost", size: "icon-sm" }),
        "relative z-10 shrink-0",
      )}
    >
      <Settings2 aria-hidden />
    </Link>
  )
}

// WorksWith is the Connections a Bot may use: everything the owner switched on for chats when it has no list,
// else each one on its list as its Integration's mark, name and label.
function WorksWith({ list, names }: { list: AllowList; names: Record<string, string> }) {
  const kinds = useHostKinds()

  if (!list.limited) return <span>Everything you switched on</span>

  if (list.names.length === 0) return <span className="text-muted-foreground">No account</span>

  return (
    <ul className="flex min-w-0 flex-wrap gap-x-3 gap-y-1">
      {list.names.map((name) => {
        const [integration = "", label = ""] = name.split(":")

        return (
          <li key={name} className="inline-flex min-w-0 items-center gap-1.5">
            <IntegrationMark
              id={integration}
              kind={kinds[integration]}
              className="size-3.5 shrink-0"
            />
            <span className="truncate">
              {names[integration] ?? integration} · {label}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

function BotsTable({ bots }: { bots: Bot[] }) {
  const models = useModels().data

  return (
    <div className="relative max-w-full overflow-auto rounded-lg border">
      <table className="w-full text-sm">
        <thead className="border-b text-muted-foreground">
          <tr>
            {["Name", "Model", "Effort", "Memory", "Changed"].map((name) => (
              <th
                key={name}
                scope="col"
                className="h-10 px-3 text-start text-xs font-medium whitespace-nowrap"
              >
                {name}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {bots.map((bot) => (
            <tr key={bot.id} data-testid="bot" className="border-b last:border-b-0">
              <td className="max-w-80 px-3 py-2.5">
                <span className="flex min-w-0 items-center gap-2.5">
                  <AgentAvatar name={bot.name} className="size-8 shrink-0" />
                  <span className="min-w-0 flex-1">
                    <BotLink bot={bot} className="font-medium hover:underline" />
                    <span className="block truncate text-xs text-muted-foreground">
                      {bot.instructions || "No instructions."}
                    </span>
                  </span>
                  <SettingsLink bot={bot} />
                </span>
              </td>
              <td className="px-3 py-2.5 whitespace-nowrap">
                <span className="inline-flex items-center gap-1.5">
                  <ModelMark name={bot.model ?? ""} className="size-3.5 shrink-0" />
                  <span
                    className={cn("text-xs", modelLine(bot, models) === bot.model && "font-mono")}
                  >
                    {modelLine(bot, models)}
                  </span>
                </span>
                {bot.provider && (
                  <span className="ms-1.5 text-xs text-muted-foreground">({bot.provider})</span>
                )}
              </td>
              <td className="px-3 py-2.5 whitespace-nowrap">
                {bot.effort ? effortLabel(bot.effort) : "Default"}
              </td>
              <td className="px-3 py-2.5 whitespace-nowrap">{memoryLine(bot)}</td>
              <td className="px-3 py-2.5 whitespace-nowrap text-muted-foreground">
                {since(bot.updated_at)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
