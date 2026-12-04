import type { CallToolResult } from "@modelcontextprotocol/client"
import { afterEach, expect, test, vi } from "vitest"

import { connectApp, type AppHost } from "./mcp-app-bridge"

// The page's side is played by hand: a JSON-RPC message posted from the frame's window, the host's answers read
// from what it posts to that window.

type Sent = {
  id?: number
  method?: string
  params?: Record<string, unknown>
  result?: unknown
  error?: unknown
}

let frames: HTMLIFrameElement[] = []

afterEach(() => {
  for (const f of frames) f.remove()
  frames = []
})

function frame() {
  const f = document.createElement("iframe")
  document.body.append(f)
  frames.push(f)

  return f
}

const result: CallToolResult = { content: [{ type: "text", text: "chart done" }] }

async function host(overrides: Partial<AppHost> = {}) {
  const f = frame()
  const page = f.contentWindow as Window
  const sent: Sent[] = []
  vi.spyOn(page, "postMessage").mockImplementation((message: unknown) => {
    sent.push(message as Sent)
  })
  const h: AppHost = {
    input: { package: "left-pad" },
    result,
    csp: { connectDomains: ["https://api.example.test"] },
    theme: "light",
    callTool: vi.fn<AppHost["callTool"]>(async () => ({
      content: [{ type: "text", text: "refreshed" }],
    })),
    openLink: vi.fn<AppHost["openLink"]>(async () => true),
    onHeight: vi.fn<AppHost["onHeight"]>(),
    ...overrides,
  }
  const bridge = await connectApp(f, h)

  // post sends a message as if from source, the page's own window unless another is named.
  const post = (data: Record<string, unknown>, source: MessageEventSource = page) =>
    window.dispatchEvent(new MessageEvent("message", { data: { jsonrpc: "2.0", ...data }, source }))
  const answer = async (id: number) => {
    await vi.waitFor(() => expect(sent.find((m) => m.id === id)).toBeDefined())

    return sent.find((m) => m.id === id) as Sent
  }

  return { h, bridge, sent, post, answer }
}

const initialize = {
  method: "ui/initialize",
  params: {
    protocolVersion: "2026-01-26",
    appInfo: { name: "chart", version: "1" },
    appCapabilities: {},
  },
}

// Scenario (#1772): the page initialises; it is told what the host offers and where it is shown, then, once it says
// it is ready, the call's arguments and the tool's result, in that order (apps.mdx "Data Passing").
test("an app is told its host, then its tool's input and result", async () => {
  const { sent, post, answer } = await host()

  post({ id: 1, ...initialize })
  const init = (await answer(1)).result as {
    hostCapabilities: Record<string, unknown>
    hostContext: Record<string, unknown>
  }

  expect(init.hostCapabilities).toEqual({
    openLinks: {},
    serverTools: {},
    logging: {},
    sandbox: { csp: { connectDomains: ["https://api.example.test"] } },
  })
  expect(init.hostContext).toMatchObject({
    theme: "light",
    platform: "web",
    displayMode: "inline",
    availableDisplayModes: ["inline"],
    containerDimensions: { maxHeight: 4000 },
  })

  post({ method: "ui/notifications/initialized" })
  await vi.waitFor(() =>
    expect(sent.map((m) => m.method).filter(Boolean)).toEqual([
      "ui/notifications/tool-input",
      "ui/notifications/tool-result",
    ]),
  )
  expect(sent.find((m) => m.method === "ui/notifications/tool-input")?.params).toEqual({
    arguments: { package: "left-pad" },
  })
  expect(sent.find((m) => m.method === "ui/notifications/tool-result")?.params).toEqual(result)
})

// Scenario (#1772): a message from any window but the app's frame (another frame, the chat itself) is never heard.
test("a message from another frame is ignored", async () => {
  const { h, sent, post } = await host()
  const other = frame().contentWindow as Window

  post({ id: 1, ...initialize }, other)
  post({ method: "ui/notifications/size-changed", params: { width: 300, height: 500 } }, window)
  post({ id: 2, method: "tools/call", params: { name: "refresh", arguments: {} } }, other)
  await new Promise((r) => setTimeout(r, 20))

  expect(sent).toEqual([])
  expect(h.onHeight).not.toHaveBeenCalled()
  expect(h.callTool).not.toHaveBeenCalled()
})

// Scenario (#1772): the page's size changes; the frame takes its height, bounded to 80..4000 pixels.
test("a page's height is taken within its bounds", async () => {
  const { h, post } = await host()

  post({ method: "ui/notifications/size-changed", params: { width: 300, height: 512.4 } })
  post({ method: "ui/notifications/size-changed", params: { width: 300, height: 10 } })
  post({ method: "ui/notifications/size-changed", params: { width: 300, height: 99999 } })

  await vi.waitFor(() => expect(h.onHeight).toHaveBeenCalledTimes(3))
  expect(vi.mocked(h.onHeight).mock.calls).toEqual([[512], [80], [4000]])
})

// Scenario (#1772): the page asks to open a link: an http(s) one goes to the owner, and opens only if he agrees; any
// other scheme never reaches him.
test("a link opens only as http(s), once the owner agrees", async () => {
  const openLink = vi.fn<AppHost["openLink"]>(async (url) => url.includes("docs"))
  const { post, answer } = await host({ openLink })

  post({ id: 1, method: "ui/open-link", params: { url: "https://docs.example.test/left-pad" } })
  expect((await answer(1)).result).toEqual({})

  post({ id: 2, method: "ui/open-link", params: { url: "https://elsewhere.example.test/" } })
  expect((await answer(2)).result).toEqual({ isError: true })

  post({ id: 3, method: "ui/open-link", params: { url: "javascript:alert(document.cookie)" } })
  expect((await answer(3)).result).toEqual({ isError: true })

  expect(openLink.mock.calls).toEqual([
    ["https://docs.example.test/left-pad"],
    ["https://elsewhere.example.test/"],
  ])
})

// Scenario (#1772): the page calls a tool of its server; the host passes it to the control plane and gives back what
// it answered, a refusal included.
test("a page's tool call goes to the control plane", async () => {
  const callTool = vi.fn<AppHost["callTool"]>(async (name) =>
    name === "refresh"
      ? { content: [{ type: "text", text: "refreshed" }] }
      : { content: [{ type: "text", text: "Refused" }], isError: true },
  )
  const { post, answer } = await host({ callTool })

  post({ id: 1, method: "tools/call", params: { name: "refresh", arguments: { days: 7 } } })
  expect((await answer(1)).result).toMatchObject({ content: [{ type: "text", text: "refreshed" }] })

  post({ id: 2, method: "tools/call", params: { name: "deploy" } })
  expect((await answer(2)).result).toMatchObject({ isError: true })

  expect(callTool.mock.calls).toEqual([
    ["refresh", { days: 7 }],
    ["deploy", {}],
  ])
})

// Scenario (#1772): a request of a method this host does not offer is refused as not found.
test("an unknown request is refused", async () => {
  const { post, answer } = await host()

  post({ id: 1, method: "ui/message", params: { role: "user", content: [] } })
  post({ id: 2, method: "sampling/createMessage", params: {} })

  expect((await answer(1)).error).toMatchObject({ code: -32601 })
  expect((await answer(2)).error).toMatchObject({ code: -32601 })
})
