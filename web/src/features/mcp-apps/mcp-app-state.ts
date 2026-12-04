import { useQuery } from "@tanstack/react-query"

import { getMcpAppOptions } from "@/api/generated/@tanstack/react-query.gen"

// What an MCP app's page may take in the chat (issue #1772): its height as it asks, from LibreChat's bounds
// (MIT, client/src/utils/mcpApps.ts, MIN_APP_VIEW_HEIGHT and MAX_APP_VIEW_HEIGHT): the size comes from the page, so
// an unbounded one would lay a page of millions of pixels over the chat, and a few pixels would hide it.
const minAppHeight = 80
export const maxAppHeight = 4000

// The height a page has until it says its own; no reference names one (inference: room for a small chart).
export const firstAppHeight = 240

// appHeight is a height a page asked for, bounded; none when it is not a usable number (LibreChat's
// clampAppViewHeight).
export function appHeight(height?: number): number | undefined {
  if (typeof height !== "number" || !Number.isFinite(height) || height <= 0) return undefined

  return Math.min(Math.max(Math.round(height), minAppHeight), maxAppHeight)
}

// useMCPApp is an app of a chat with its frame's address. The address lasts an hour after its last use, so it is
// asked again after half that, as an artifact's frame is (artifact-state.ts); the frame already loaded keeps its
// page.
export function useMCPApp(chat: string, id: string) {
  return useQuery({
    ...getMcpAppOptions({ path: { chat_id: chat, mcp_app_id: id } }),
    staleTime: 30 * 60_000,
  })
}

// appSandbox is what an app's frame may do: run its scripts and forms, never be of this origin, open popups or move
// the top window; LibreChat's View frame is sandboxed so (client/public/mcp-sandbox.html), and the page's policy
// header names the same flags (clientapi appPolicy).
export const appSandbox = "allow-scripts allow-forms"
