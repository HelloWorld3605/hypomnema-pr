import type { CallToolResult } from "@modelcontextprotocol/client"
import {
  AppBridge,
  PostMessageTransport,
  type McpUiHostContext,
  type McpUiResourceCsp,
} from "@modelcontextprotocol/ext-apps/app-bridge"

import { safeLink } from "@/features/work/work-state"

import { appHeight, maxAppHeight } from "./mcp-app-state"

// The host side of an MCP app's page (issue #1772, decision 19; MCP Apps, specification/2026-01-26/apps.mdx of
// modelcontextprotocol/ext-apps at 87bcdc8, "Communication Protocol"). It is the extension's own AppBridge over its
// PostMessageTransport (MIT, @modelcontextprotocol/ext-apps 2.1.0), as OpenClaw
// (ui/src/components/mcp-app-bridge.ts) and LibreChat (client/src/hooks/MCP/useAppBridge.ts) host theirs: JSON-RPC
// 2.0 over postMessage, answered only for messages whose source is the frame's own window, so another frame or tab
// is never heard; a request of a method this host did not declare is answered "method not found", and a
// notification it does not know is dropped.

// What the page is told it may ask of the host (apps.mdx "Host Capabilities"): to open a link, to call its server's
// tools, and to log; its declared origins, which its frame's policy allows (clientapi appPolicy), and no
// permission (camera, microphone, geolocation, clipboard).
export type AppHost = {
  // The call's arguments and the tool's result, sent once the page has initialised (apps.mdx "Data Passing").
  input: Record<string, unknown>
  result: CallToolResult
  csp: McpUiResourceCsp
  theme: "light" | "dark"
  // callTool runs a tool of the app's server through the control plane.
  callTool: (name: string, args: Record<string, unknown>) => Promise<CallToolResult>
  // openLink opens an http(s) link the owner agreed to; false when he did not.
  openLink: (url: string) => Promise<boolean>
  // onHeight is the page's height, bounded.
  onHeight: (height: number) => void
}

const hostInfo = { name: "Hypomnema", version: "1" }

// hostContext is what the page is told of where it is shown (apps.mdx "Host Context"): inline only, at the chat's
// width and up to the height a page may take, as LibreChat's useAppBridge tells it (theme, platform, locale,
// timeZone, displayMode, availableDisplayModes, containerDimensions); touch and hover as OpenClaw's
// mcp-app-frame.ts reads them.
export function hostContext(theme: AppHost["theme"], width: number): McpUiHostContext {
  const { locale, timeZone } = Intl.DateTimeFormat().resolvedOptions()
  const coarse = window.matchMedia?.("(pointer: coarse)").matches ?? false

  return {
    theme,
    platform: "web",
    locale,
    timeZone,
    displayMode: "inline",
    availableDisplayModes: ["inline"],
    containerDimensions: { width: Math.round(width), maxHeight: maxAppHeight },
    deviceCapabilities: { touch: coarse || navigator.maxTouchPoints > 0, hover: !coarse },
  }
}

// connectApp answers the page in frame. Its handlers are set before it connects, as the reference host does
// (examples/basic-host/src/implementation.ts), so that no early request is missed; the frame's document is loaded
// once it is connected.
export async function connectApp(frame: HTMLIFrameElement, host: AppHost): Promise<AppBridge> {
  const target = frame.contentWindow
  if (!target) throw new Error("The app's frame has no window.")

  const bridge = new AppBridge(
    null,
    hostInfo,
    { openLinks: {}, serverTools: {}, logging: {}, sandbox: { csp: host.csp } },
    { hostContext: hostContext(host.theme, frame.getBoundingClientRect().width) },
  )

  bridge.oninitialized = () => {
    void bridge
      .sendToolInput({ arguments: host.input })
      .then(() => bridge.sendToolResult(host.result))
  }

  bridge.onsizechange = ({ height }) => {
    const h = appHeight(height)
    if (h !== undefined) host.onHeight(h)
  }

  // A link the page asks to open goes as a link in a reply does: http or https only, opened in a new tab once the
  // owner agreed, with no referrer (apps.mdx ui/open-link; LibreChat's onopenlink, window.open with noopener and
  // noreferrer); one refused is an error, as LibreChat answers it.
  bridge.onopenlink = async ({ url }) => {
    const link = safeLink(url)

    return link && (await host.openLink(link)) ? {} : { isError: true }
  }

  bridge.oncalltool = async ({ name, arguments: args }) => host.callTool(name, args ?? {})

  // Only inline is offered, so a page asking for another mode stays inline (apps.mdx "Display Modes").
  bridge.onrequestdisplaymode = async () => ({ mode: "inline" })

  bridge.onloggingmessage = () => undefined

  await bridge.connect(new PostMessageTransport(target, target))

  return bridge
}
