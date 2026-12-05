import type { CallToolResult } from "@modelcontextprotocol/client"
import type { AppBridge } from "@modelcontextprotocol/ext-apps/app-bridge"
import { AppWindow } from "lucide-react"
import { useEffect, useRef, useState } from "react"

import { callMcpAppTool } from "@/api/generated/sdk.gen"
import type { McpApp, McpAppCard } from "@/api/generated/types.gen"
import { PanelErrorBoundary } from "@/components/panel-error-boundary"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { problemOf } from "@/lib/server-error"

import { connectApp, hostContext } from "./mcp-app-bridge"
import { appSandbox, firstAppHeight, useMCPApp } from "./mcp-app-state"

// MCPAppView is the app of an MCP server's tool a Bot called, in its chat (issue #1772, decision 19): the tool's
// title and server over its page, live in a sandboxed frame at the chat's width, as tall as the page asks within its
// bounds. It is read from what the control plane kept, so a reload or the chat opened again shows it as it was.
export function MCPAppView({ chat, card }: { chat: string; card: McpAppCard }) {
  return (
    <PanelErrorBoundary name={card.title} resetKey={card.id}>
      <MCPAppViewInner chat={chat} card={card} />
    </PanelErrorBoundary>
  )
}

function MCPAppViewInner({ chat, card }: { chat: string; card: McpAppCard }) {
  const app = useMCPApp(chat, card.id)
  const showBorder = app.data?.prefers_border !== false

  return (
    <div className="pb-4">
      <section
        aria-label={`App: ${card.title}`}
        className={
          showBorder
            ? "w-full min-w-0 overflow-hidden rounded-xl border bg-card shadow-xs"
            : "w-full min-w-0 overflow-hidden rounded-xl bg-card"
        }
      >
        <header className="flex min-w-0 items-center gap-2 border-b px-3 py-2">
          <AppWindow className="size-4 shrink-0 text-icon-muted" aria-hidden="true" />
          <span className="truncate text-sm font-medium text-foreground">{card.title}</span>
          <span className="truncate text-xs text-muted-foreground">
            {card.server} · {card.tool}
          </span>
        </header>
        {app.data ? (
          <AppFrame key={app.data.id} app={app.data} />
        ) : app.error ? (
          <p role="alert" className="p-3 text-sm text-muted-foreground">
            {problemOf(app.error).message}
          </p>
        ) : (
          <div className="flex p-3" style={{ height: firstAppHeight }}>
            <Skeleton style={{ flex: 1 }} />
          </div>
        )}
      </section>
    </div>
  )
}

// theme is the web client's theme as drawn, which the page is told to follow (apps.mdx "Theming").
function theme(): "light" | "dark" {
  return document.documentElement.classList.contains("dark") ? "dark" : "light"
}

// AppFrame is the page in its frame. Its address is the one first read: the bridge is connected, then the frame
// loads it, once; an address read again later does not reload the page.
function AppFrame({ app: read }: { app: McpApp }) {
  const [app] = useState(read)
  const frame = useRef<HTMLIFrameElement>(null)
  const [height, setHeight] = useState(firstAppHeight)
  const [failed, setFailed] = useState<string>()
  const [link, setLink] = useState<{ url: string; answer: (open: boolean) => void }>()

  useEffect(() => {
    const el = frame.current
    if (!el) return

    let closed = false
    let bridge: AppBridge | undefined
    const path = { chat_id: app.chat_id, mcp_app_id: app.id }

    // What the page is told when the theme or the chat's width changes, as LibreChat's useAppBridge observes them.
    const themes = new MutationObserver(
      () => void bridge?.sendHostContextChange({ theme: theme() }),
    )
    const widths = new ResizeObserver(() => {
      const { containerDimensions } = hostContext(theme(), el.getBoundingClientRect().width)
      void bridge?.sendHostContextChange({ containerDimensions })
    })

    connectApp(el, {
      input: app.tool_input,
      result: app.tool_result as CallToolResult,
      csp: {
        connectDomains: app.csp.connect_domains,
        resourceDomains: app.csp.resource_domains,
        frameDomains: app.csp.frame_domains,
        baseUriDomains: app.csp.base_uri_domains,
      },
      theme: theme(),
      callTool: async (name, args) => {
        const { data } = await callMcpAppTool({ path, body: { name, arguments: args } })

        return data.error !== undefined
          ? { content: [{ type: "text", text: data.error }], isError: true }
          : ((data.result ?? { content: [] }) as CallToolResult)
      },
      openLink: (url) => new Promise((answer) => setLink({ url, answer })),
      onHeight: (h) => {
        if (!closed) setHeight(h)
      },
    })
      .then((b) => {
        if (closed) return void b.close()

        bridge = b
        themes.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] })
        widths.observe(el)
        el.src = new URL(app.frame_url, window.location.origin).href
      })
      .catch((error: unknown) => {
        if (!closed) setFailed(error instanceof Error ? error.message : String(error))
      })

    return () => {
      closed = true
      themes.disconnect()
      widths.disconnect()
      void bridge?.close()
    }
  }, [app])

  if (failed) {
    return (
      <p role="alert" className="p-3 text-sm text-muted-foreground">
        The app could not start: {failed}
      </p>
    )
  }

  return (
    <>
      <iframe
        ref={frame}
        title={app.title}
        sandbox={appSandbox}
        referrerPolicy="no-referrer"
        style={{ height }}
        className="block w-full border-0"
      />
      <AlertDialog
        open={link !== undefined}
        onOpenChange={(open) => {
          if (!open) {
            link?.answer(false)
            setLink(undefined)
          }
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Open external link?</AlertDialogTitle>
            <AlertDialogDescription>
              The app {app.title} asks to open this page in a new tab:
            </AlertDialogDescription>
          </AlertDialogHeader>
          <p className="font-mono text-xs break-all text-foreground">{link?.url}</p>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                if (!link) return
                window.open(link.url, "_blank", "noopener,noreferrer")
                link.answer(true)
                setLink(undefined)
              }}
            >
              Open link
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
