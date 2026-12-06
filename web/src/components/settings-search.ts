import {
  AudioLines,
  BookOpen,
  Box,
  BrainCog,
  Cable,
  ChartColumn,
  FolderGit2,
  Globe,
  ImageIcon,
  KeyRound,
  KeySquare,
  Link2,
  MessagesSquare,
  Plug,
  Radar,
  Server,
  SquareTerminal,
  Telescope,
  UserRound,
  type LucideIcon,
} from "lucide-react"

// All navigable Settings routes, including sub-tabs folded under Models and Integrations and the Connect a tool page
// folded under Gateway keys.
export type SettingsRoute =
  | "/settings/general"
  | "/settings/models"
  | "/settings/web-search"
  | "/settings/images"
  | "/settings/audio"
  | "/settings/decisions"
  | "/settings/gateway-keys"
  | "/settings/connect"
  | "/settings/usage"
  | "/settings/integrations"
  | "/settings/muse"
  | "/settings/social-listening"
  | "/settings/channels"
  | "/settings/shared-links"
  | "/settings/vault"
  | "/settings/skills"
  | "/settings/repositories"
  | "/settings/agents"
  | "/settings/machines"

export type SettingsNavSection = {
  to: SettingsRoute
  label: string
  icon: LucideIcon
  // Additional route prefixes that highlight this sidebar section as active.
  activePaths?: readonly SettingsRoute[]
}

export type SettingsNavGroup = {
  name: string
  heading?: string
  sections: readonly SettingsNavSection[]
}

export type SettingsTabItem = {
  to: SettingsRoute
  label: string
  icon: LucideIcon
}

export type SettingsSearchEntry = {
  id: string
  to: SettingsRoute
  label: string
  // Parent section label when this entry is a sub-tab or sub-page (e.g. "Models", "Integrations", "Gateway keys").
  parent?: string
  group: string
  icon: LucideIcon
  keywords: readonly string[]
}

// Consolidated Settings navigation (issue #2208): 4 groups instead of 5, folding AI capability routes into Models
// (OpenMausBot PlacePages.tsx:120-150 & settings-index.ts:52-54,110-113; Rakazo ModelSettingsOverlay.tsx:41-45 &
// settings-nav.ts:44,75), folding Muse & Social listening into Integrations, and merging Agents + Workers into one
// Workers group with "Worker profiles" replacing the colliding "Agents" label.
export const SETTINGS_NAV_GROUPS: readonly SettingsNavGroup[] = [
  {
    name: "General",
    sections: [{ to: "/settings/general", label: "General", icon: UserRound }],
  },
  {
    name: "AI & Gateway",
    heading: "AI & Gateway",
    sections: [
      {
        to: "/settings/models",
        label: "Models",
        icon: Box,
        activePaths: [
          "/settings/models",
          "/settings/web-search",
          "/settings/images",
          "/settings/audio",
          "/settings/decisions",
        ],
      },
      {
        to: "/settings/gateway-keys",
        label: "Gateway keys",
        icon: KeySquare,
        activePaths: ["/settings/gateway-keys", "/settings/connect"],
      },
      { to: "/settings/usage", label: "Usage", icon: ChartColumn },
    ],
  },
  {
    name: "Connections",
    heading: "Connections",
    sections: [
      {
        to: "/settings/integrations",
        label: "Integrations",
        icon: Plug,
        activePaths: ["/settings/integrations", "/settings/muse", "/settings/social-listening"],
      },
      { to: "/settings/channels", label: "Channels", icon: MessagesSquare },
      { to: "/settings/shared-links", label: "Shared links", icon: Link2 },
      { to: "/settings/vault", label: "Vault", icon: KeyRound },
    ],
  },
  {
    name: "Workers",
    heading: "Workers",
    sections: [
      { to: "/settings/skills", label: "Skills", icon: BookOpen },
      { to: "/settings/repositories", label: "Repositories", icon: FolderGit2 },
      { to: "/settings/agents", label: "Worker profiles", icon: SquareTerminal },
      { to: "/settings/machines", label: "Machines", icon: Server },
    ],
  },
]

export const MODELS_TABS: readonly SettingsTabItem[] = [
  { to: "/settings/models", label: "Providers", icon: Box },
  { to: "/settings/web-search", label: "Web search", icon: Globe },
  { to: "/settings/images", label: "Images", icon: ImageIcon },
  { to: "/settings/audio", label: "Audio", icon: AudioLines },
  { to: "/settings/decisions", label: "Decisions", icon: BrainCog },
]

export const INTEGRATIONS_TABS: readonly SettingsTabItem[] = [
  { to: "/settings/integrations", label: "Services & hosts", icon: Plug },
  { to: "/settings/muse", label: "Muse", icon: Telescope },
  { to: "/settings/social-listening", label: "Social listening", icon: Radar },
]

// Searchable settings index modeled after t3code's settingsSearch.ts and OpenMausBot's settings-index.ts:
// indexes every top-level section, folded tab, and common synonym so typing "audio", "muse", "proxy", "vault",
// "theme", or "worker" jumps directly to the matching section or tab.
const SETTINGS_SEARCH_INDEX: readonly SettingsSearchEntry[] = [
  {
    id: "general",
    to: "/settings/general",
    label: "General",
    group: "General",
    icon: UserRound,
    keywords: [
      "about",
      "about you",
      "profile",
      "memory",
      "appearance",
      "theme",
      "dark mode",
      "light mode",
      "background",
      "notifications",
      "push",
      "alerts",
      "preferences",
    ],
  },
  {
    id: "models",
    to: "/settings/models",
    label: "Models",
    group: "AI & Gateway",
    icon: Box,
    keywords: [
      "providers",
      "subscriptions",
      "free providers",
      "api providers",
      "claude",
      "codex",
      "openai",
      "anthropic",
      "gemini",
      "antigravity",
      "openrouter",
      "llm",
      "egress",
      "proxy",
      "circuit breaker",
    ],
  },
  {
    id: "web-search",
    to: "/settings/web-search",
    label: "Web search",
    parent: "Models",
    group: "AI & Gateway",
    icon: Globe,
    keywords: ["search", "web", "exa", "firecrawl", "tavily", "parallel", "tinyfish", "you.com"],
  },
  {
    id: "images",
    to: "/settings/images",
    label: "Images",
    parent: "Models",
    group: "AI & Gateway",
    icon: ImageIcon,
    keywords: ["image", "generation", "picture", "draw", "edit image", "gpt image"],
  },
  {
    id: "audio",
    to: "/settings/audio",
    label: "Audio",
    parent: "Models",
    group: "AI & Gateway",
    icon: AudioLines,
    keywords: [
      "voice",
      "speech",
      "stt",
      "tts",
      "speech to text",
      "text to speech",
      "transcribe",
      "soniox",
      "elevenlabs",
    ],
  },
  {
    id: "decisions",
    to: "/settings/decisions",
    label: "Decisions",
    parent: "Models",
    group: "AI & Gateway",
    icon: BrainCog,
    keywords: ["decision", "routing", "classifier", "bounded", "jev", "decider"],
  },
  {
    id: "gateway-keys",
    to: "/settings/gateway-keys",
    label: "Gateway keys",
    group: "AI & Gateway",
    icon: KeySquare,
    keywords: ["api keys", "keys", "token", "endpoint", "base url", "external tools", "snippets"],
  },
  {
    id: "connect",
    to: "/settings/connect",
    label: "Connect a tool",
    parent: "Gateway keys",
    group: "AI & Gateway",
    icon: Cable,
    keywords: ["connect", "snippet", "claude code", "codex", "omp", "opencode", "cli", "config"],
  },
  {
    id: "usage",
    to: "/settings/usage",
    label: "Usage",
    group: "AI & Gateway",
    icon: ChartColumn,
    keywords: ["tokens", "cost", "spend", "requests", "latency", "logs", "billing", "limits"],
  },
  {
    id: "integrations",
    to: "/settings/integrations",
    label: "Integrations",
    group: "Connections",
    icon: Plug,
    keywords: [
      "services",
      "mcp",
      "mcp servers",
      "git hosts",
      "github",
      "gitlab",
      "google",
      "lark",
      "linear",
      "proxy",
      "oauth",
    ],
  },
  {
    id: "muse",
    to: "/settings/muse",
    label: "Muse",
    parent: "Integrations",
    group: "Connections",
    icon: Telescope,
    keywords: ["meta", "muse", "research", "accounts"],
  },
  {
    id: "social-listening",
    to: "/settings/social-listening",
    label: "Social listening",
    parent: "Integrations",
    group: "Connections",
    icon: Radar,
    keywords: ["listening", "social", "reddit", "youtube", "sources", "monitoring", "trends"],
  },
  {
    id: "channels",
    to: "/settings/channels",
    label: "Channels",
    group: "Connections",
    icon: MessagesSquare,
    keywords: ["telegram", "whatsapp", "messaging", "chat", "bot"],
  },
  {
    id: "shared-links",
    to: "/settings/shared-links",
    label: "Shared links",
    group: "Connections",
    icon: Link2,
    keywords: ["artifacts", "public", "share", "links", "view-only"],
  },
  {
    id: "vault",
    to: "/settings/vault",
    label: "Vault",
    group: "Connections",
    icon: KeyRound,
    keywords: ["secrets", "passwords", "tokens", "credentials", "keys", "env"],
  },
  {
    id: "skills",
    to: "/settings/skills",
    label: "Skills",
    group: "Workers",
    icon: BookOpen,
    keywords: ["prompts", "instructions", "playbooks", "built-in", "agents"],
  },
  {
    id: "repositories",
    to: "/settings/repositories",
    label: "Repositories",
    group: "Workers",
    icon: FolderGit2,
    keywords: ["repos", "git", "ssh", "ssh key", "clone", "projects"],
  },
  {
    id: "worker-profiles",
    to: "/settings/agents",
    label: "Worker profiles",
    group: "Workers",
    icon: SquareTerminal,
    keywords: [
      "worker",
      "workers",
      "profiles",
      "agents",
      "routing",
      "roles",
      "implementer",
      "reviewer",
      "cli",
    ],
  },
  {
    id: "machines",
    to: "/settings/machines",
    label: "Machines",
    group: "Workers",
    icon: Server,
    keywords: ["nodes", "worker", "workers", "hosts", "servers", "terminal", "runners", "devices"],
  },
]

function normalize(value: string): string {
  return value.trim().toLowerCase()
}

// isSectionActive returns true when the current pathname belongs to this sidebar section or one of its folded routes.
export function isSectionActive(section: SettingsNavSection, pathname: string): boolean {
  const paths = section.activePaths ?? [section.to]
  return paths.some((path) => pathname === path || pathname.startsWith(`${path}/`))
}

// searchSettings filters SETTINGS_SEARCH_INDEX by title, parent, group, and keywords.
// Multi-word queries require every token to match at least one searchable field.
export function searchSettings(query: string): SettingsSearchEntry[] {
  const normalized = normalize(query)
  if (!normalized) return []
  const tokens = normalized.split(/\s+/).filter(Boolean)

  const scored: { entry: SettingsSearchEntry; score: number }[] = []

  for (const entry of SETTINGS_SEARCH_INDEX) {
    const label = entry.label.toLowerCase()
    const parent = entry.parent?.toLowerCase() ?? ""
    const group = entry.group.toLowerCase()
    const haystack = [label, parent, group, ...entry.keywords.map((k) => k.toLowerCase())]

    const matched = tokens.every((token) => haystack.some((field) => field.includes(token)))
    if (!matched) continue

    let score = 3
    if (label === normalized) score = 0
    else if (label.startsWith(normalized)) score = 1
    else if (label.includes(normalized)) score = 2

    scored.push({ entry, score })
  }

  scored.sort((a, b) => a.score - b.score)
  return scored.map((item) => item.entry)
}
