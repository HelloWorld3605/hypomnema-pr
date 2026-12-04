import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

import type {
  GatewayKey,
  GatewayModel,
  GatewayTool,
  GatewayToolConfig,
} from "@/api/generated/types.gen"
import { SidebarProvider } from "@/components/ui/sidebar"

import { ConnectScreen } from "./connect-screen"

const key: GatewayKey = {
  id: "gwk_1",
  name: "omp-laptop",
  prefix: "hyp_gateway_v1_abcdef",
  masked_value: "hyp_ga•••wxyz",
  models: ["qoder/cmodel", "qoder/auto"],
  endpoints: [],
  search_order: [],
  created_at: "2026-12-01T00:00:00Z",
}

const served = (name: string, provider: string, display_name?: string): GatewayModel => ({
  name,
  display_name,
  targets: [{ provider, upstream_model: name.slice(provider.length + 1) }],
  hidden: false,
  updated_at: "2026-12-01T00:00:00Z",
  attributes: {
    context_window: { source: "unknown" },
    max_output: { source: "unknown" },
    reasoning: { source: "unknown" },
    input: { source: "unknown" },
    efforts: { source: "unknown" },
  },
})

const gatewayModels: GatewayModel[] = [
  served("qoder/cmodel", "qoder", "Cantus"),
  served("qoder/auto", "qoder"),
]

function toolConfig(tool: GatewayTool): GatewayToolConfig {
  return {
    tool,
    models: ["qoder/cmodel", "qoder/auto"],
    model: "qoder/cmodel",
    key_stored: true,
    files: [
      {
        path: "~/.omp/agent/config.yml",
        format: "yaml",
        content: "default: hypomnema/qoder/cmodel",
      },
    ],
  }
}

function renderConnect() {
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const path = new URL(request.url).pathname.replace("/api/v1", "")
    const json = (body: unknown) =>
      new Response(JSON.stringify(body), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })

    if (path === "/gateway/keys") return json({ data: [key], internal_count: 0 })
    if (path === "/gateway/models") return json({ data: gatewayModels })
    const match = /^\/gateway\/keys\/gwk_1\/connect\/(.+)$/.exec(path)
    if (match) return json(toolConfig(match[1] as GatewayTool))

    return json({ data: [] })
  })

  const router = createRouter({
    routeTree: createRootRoute({ component: () => <ConnectScreen keyId="gwk_1" /> }),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe("Connect a tool model picker (issue #1759)", () => {
  it("shows a model's display_name in the picker with its id as secondary text", async () => {
    const user = userEvent.setup()
    renderConnect()

    const ompCard = await screen.findByRole("region", { name: "omp" })
    const modelTrigger = await within(ompCard).findByRole("combobox", { name: "Model" })

    await vi.waitFor(() => {
      expect(modelTrigger).toHaveTextContent("Cantus")
    })
    expect(modelTrigger).not.toHaveTextContent("qoder/cmodel")

    await user.click(modelTrigger)

    const cantusOption = await screen.findByRole("option", { name: /Cantus/ })
    expect(cantusOption).toHaveTextContent("Cantus")
    expect(cantusOption).toHaveTextContent("qoder/cmodel")

    const autoOption = screen.getByRole("option", { name: "qoder/auto" })
    expect(within(autoOption).getAllByText("qoder/auto")).toHaveLength(1)
  })
})
