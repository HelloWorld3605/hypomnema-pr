import { Box, Waypoints } from "lucide-react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"

import {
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
} from "./brand-icons"
import { ModelMark, ProviderMark } from "./model-mark"
import { ClaudeMark, CodexMark, OpenCodeMark } from "./runtime-mark"

it.each([
  ["deepseek-v4-pro", DeepSeekIcon],
  ["glm-5.3", ZhipuIcon],
  ["zhipu/ChatGLM-6B", ZhipuIcon],
  ["kimi-k3", KimiIcon],
  ["minimax-m3", MiniMaxIcon],
  ["qwen3.8-max", QwenIcon],
  ["mimo-v2.6-pro", XiaomiMiMoIcon],
  ["LongCat-Flash", LongCatIcon],
  ["grok-4", XAIIcon],
  ["claude-sonnet-5-5", ClaudeMark],
  ["gemini-3-flash", GeminiIcon],
  ["gpt-6.1-sol", CodexMark],
  // Qoder's keys (issue #1750), bare as its provider lists them and as the gateway serves them.
  ["qmodel", QwenIcon],
  ["qfmodel", QwenIcon],
  ["qmodel_latest", QwenIcon],
  ["qoder/qmodel_38max", QwenIcon],
  ["kmodel", KimiIcon],
  ["kmodel_latest", KimiIcon],
  ["dmodel", DeepSeekIcon],
  ["qoder/dfmodel", DeepSeekIcon],
  ["gmodel", ZhipuIcon],
  ["gfmodel", ZhipuIcon],
  ["gm51model", ZhipuIcon],
  ["mmodel", MiniMaxIcon],
  ["smodel", QoderIcon],
  ["qoder/cmodel", QoderIcon],
  ["auto", QoderIcon],
  ["efficient", QoderIcon],
  ["qoder/performance", QoderIcon],
  ["ultimate", QoderIcon],
  // OpenCode Free's names and its decision models.
  ["nemotron-3-super-free", NvidiaIcon],
  ["opencode-free/nemotron-nano", NvidiaIcon],
  ["hy4-turbo", HunyuanIcon],
  ["big-pickle", OpenCodeMark],
  ["iceman", OpenCodeMark],
  ["flint", OpenCodeMark],
  ["opencode-free/seaglass", OpenCodeMark],
  ["jev-1", TypeSafeIcon],
  ["pplx-decider-1", PerplexityIcon],
  // OpenRouter's own router; a model it serves keeps its maker's mark.
  ["openrouter/auto", OpenRouterIcon],
  ["openrouter/anthropic/claude-sonnet-5-5", ClaudeMark],
] as const)("shows the maker's mark for %s", (name, Icon) => {
  expect(renderToStaticMarkup(<ModelMark name={name} className="size-4" />)).toBe(
    renderToStaticMarkup(<Icon className="size-4" />),
  )
})

it("keeps the generic model mark for an unknown maker", () => {
  expect(renderToStaticMarkup(<ModelMark name="unknown-model" />)).toBe(
    renderToStaticMarkup(<Box className="text-muted-foreground" aria-hidden />),
  )
})

it.each([
  ["opencode_go", OpenCodeMark],
  ["opencode_free", OpenCodeMark],
  ["openrouter", OpenRouterIcon],
  ["qoder", QoderIcon],
] as const)("shows the %s provider's own mark", (kind, Icon) => {
  expect(renderToStaticMarkup(<ProviderMark kind={kind} className="size-6" />)).toBe(
    renderToStaticMarkup(<Icon className="size-6" />),
  )
})

it("keeps the generic provider mark for a compatible endpoint", () => {
  expect(renderToStaticMarkup(<ProviderMark kind="openai_compatible" />)).toBe(
    renderToStaticMarkup(<Waypoints className="text-muted-foreground" aria-hidden />),
  )
})
