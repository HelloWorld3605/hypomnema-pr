import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen } from "@testing-library/react"
import { beforeEach, expect, test, vi } from "vitest"

import type { McpApp } from "@/api/generated/types.gen"

import { MCPAppView } from "./mcp-app-card"

const app: McpApp = {
  id: "app_1",
  chat_id: "c1",
  server: "docs",
  tool: "chart",
  title: "Downloads chart",
  resource_uri: "ui://docs/chart",
  frame_url: "/api/v1/mcp-app-frames/frame-token-1",
  csp: { connect_domains: [], resource_domains: [], frame_domains: [], base_uri_domains: [] },
  tool_input: { package: "left-pad" },
  tool_result: { content: [{ type: "text", text: "chart done" }] },
  created_at: "2026-12-04T10:00:00Z",
}

beforeEach(() => {
  // The card follows the chat's width, which jsdom does not lay out.
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  )
})

// Scenario (#1772): the chat shows an app the Bot's tool declared. Its page loads, from its frame's own address, in
// a frame sandboxed to scripts and forms: never of the web client's origin, so it reaches none of its cookies,
// storage or API, and sends no referrer.
test("an app's page loads in a sandboxed frame from its own address", async () => {
  const fetch = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(
      async () =>
        new Response(JSON.stringify(app), { headers: { "Content-Type": "application/json" } }),
    )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MCPAppView
        chat="c1"
        card={{ id: "app_1", server: "docs", tool: "chart", title: "Downloads chart" }}
      />
    </QueryClientProvider>,
  )

  expect(screen.getByRole("region", { name: "App: Downloads chart" })).toHaveTextContent(
    "docs · chart",
  )

  const frame = await screen.findByTitle("Downloads chart")
  await vi.waitFor(() => expect(frame).toHaveAttribute("src"))

  expect(frame).toHaveAttribute("sandbox", "allow-scripts allow-forms")
  expect(frame.getAttribute("sandbox")).not.toContain("allow-same-origin")
  expect(frame).toHaveAttribute("referrerpolicy", "no-referrer")
  expect(frame.getAttribute("src")).toBe(
    `${window.location.origin}/api/v1/mcp-app-frames/frame-token-1`,
  )
  expect(frame).toHaveStyle({ height: "240px" })

  const asked = new Request(fetch.mock.calls[0]?.[0] as RequestInfo)
  expect(new URL(asked.url).pathname).toBe("/api/v1/chats/c1/mcp-apps/app_1")
})

// Scenario (issue #1994): prefers_border false omits the card's border; true or omitted keeps it.
test("prefers_border false omits the card border", async () => {
  vi.spyOn(globalThis, "fetch").mockImplementation(
    async () =>
      new Response(JSON.stringify({ ...app, prefers_border: false }), {
        headers: { "Content-Type": "application/json" },
      }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MCPAppView
        chat="c1"
        card={{ id: "app_1", server: "docs", tool: "chart", title: "Downloads chart" }}
      />
    </QueryClientProvider>,
  )

  await screen.findByTitle("Downloads chart")
  const region = screen.getByRole("region", { name: "App: Downloads chart" })
  expect(region.className.split(" ")).not.toContain("border")
})
