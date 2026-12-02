import { Box, Waypoints } from "lucide-react"
import { createElement, type ComponentType } from "react"

import {
  AntigravityIcon,
  DeepSeekIcon,
  GeminiIcon,
  HunyuanIcon,
  KimiIcon,
  LongCatIcon,
  MiniMaxIcon,
  NvidiaIcon,
  OpenRouterIcon,
  PerplexityIcon,
  QoderIcon,
  QwenIcon,
  TypeSafeIcon,
  XAIIcon,
  XiaomiMiMoIcon,
  ZhipuIcon,
} from "@/components/icons/brand-icons"
import { ClaudeMark, CodexMark, OpenCodeMark } from "./runtime-mark"
import { cn } from "@/lib/utils"

// The marks a model picker shows (issue #205). A row leads with its model's logo in assistant-ui's selector
// (MIT License, https://github.com/assistant-ui/assistant-ui; packages/ui/src/components/react/assistant-ui/
// elements/model-selector.tsx, ModelIcon) and in AI Elements' (Apache License 2.0,
// https://github.com/vercel/ai-elements; packages/elements/src/model-selector.tsx, ModelSelectorLogo). AI
// Elements fetches its logos from models.dev; the control plane serves images from itself only, so these are the
// SVG components the project already keeps.

type Mark = ComponentType<{ className?: string }>

// makers are the marks of models' makers, each with the patterns of the names it makes, tried in order: the first
// that matches wins. It is lobe-icons' table (MIT, https://github.com/lobehub/lobe-icons,
// src/features/modelConfig.ts at 5034719, matched as ModelIcon does, a case-blind RegExp of each keyword), with its
// keywords for Nvidia, Hunyuan, Perplexity, TypeSafe and OpenRouter. Qoder serves its models under opaque keys
// (issue #1750; 9router-go internal/providers/qoder_aliases.go): qmodel* are Qwen, kmodel* Kimi, dmodel and dfmodel
// DeepSeek, gmodel, gfmodel and gm51model GLM, mmodel MiniMax; Sonus (smodel), Cantus (cmodel) and its tiers are
// Qoder's own. OpenCode Free's big-pickle, iceman, flint and seaglass name no maker, in its list or lobe-icons': they
// are OpenCode's.
const makers: [Mark, RegExp][] = [
  [ClaudeMark, /claude/i],
  [GeminiIcon, /gemini/i],
  [CodexMark, /gpt/i],
  [DeepSeekIcon, /deepseek|(^|\/)df?model/i],
  [ZhipuIcon, /glm|(^|\/)g[a-z0-9]*model/i],
  [KimiIcon, /kimi|(^|\/)kmodel/i],
  [MiniMaxIcon, /minimax|(^|\/)mmodel/i],
  [QwenIcon, /qwen|(^|\/)q[a-z0-9]*model/i],
  [XiaomiMiMoIcon, /mimo/i],
  [LongCatIcon, /longcat/i],
  [XAIIcon, /grok/i],
  [NvidiaIcon, /nemotron/i],
  [HunyuanIcon, /hunyuan|(^|\/)hy[34]/i],
  [PerplexityIcon, /pplx|sonar/i],
  [TypeSafeIcon, /(^|\/)jev($|-)|typesafe/i],
  [QoderIcon, /(^|\/)[sc]model|^(qoder\/)?(auto|efficient|performance|ultimate|lite)$/i],
  [OpenCodeMark, /(^|\/)(big-pickle|iceman|flint|seaglass)($|-)/i],
  [OpenRouterIcon, /^openrouter(\/|$)/i],
]

// makerOf is the mark of a model's maker, or undefined for one none of makers names.
function makerOf(name: string): Mark | undefined {
  return makers.find(([, pattern]) => pattern.test(name))?.[0]
}

// ModelMark is the mark of a model's maker. The server gives a model's name, provider and kind but no maker, so
// it is read from the name (inferred): AI Elements' example carries the maker in its data.
export function ModelMark({ name, className }: { name: string; className?: string }) {
  // The mark is one of makers, never made during render; createElement renders it as the table picks it.
  const maker = makerOf(name)
  if (maker) return createElement(maker, { className })

  return <Box className={cn("text-muted-foreground", className)} aria-hidden />
}

// providerMarks are the marks of what offers a model, by the provider's kind (api/openapi.yaml, Model.kind): a
// subscription has its product's mark, OpenRouter and Qoder theirs (issue #1750).
const providerMarks: Record<string, Mark> = {
  claude_subscription: ClaudeMark,
  anthropic: ClaudeMark,
  codex_subscription: CodexMark,
  antigravity_subscription: AntigravityIcon,
  opencode_go: OpenCodeMark,
  opencode_free: OpenCodeMark,
  openrouter: OpenRouterIcon,
  qoder: QoderIcon,
}

// ProviderMark is the mark of what offers a model, by its provider's kind; a gateway or a compatible endpoint has a
// plain one.
export function ProviderMark({ kind, className }: { kind: string; className?: string }) {
  const mark = providerMarks[kind]
  if (mark) return createElement(mark, { className })

  return <Waypoints className={cn("text-muted-foreground", className)} aria-hidden />
}
