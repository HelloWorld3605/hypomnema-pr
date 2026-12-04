import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import type { AgentClis, MachineProvider, Node } from "@/api/generated/types.gen"

import { node, used } from "./fixtures"
import { MachinesScreen } from "./machines-screen"
import { SidebarProvider } from "@/components/ui/sidebar"

beforeEach(() => {
  window.localStorage.clear()
  // The router scrolls to the top when it opens a page; jsdom has no scrolling.
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

// The server: the nodes, the machine providers, and one answer per changing request ("POST /nodes",
// "DELETE /nodes/n1"); it keeps the changing requests it got.
function nodesServer(
  nodes: Node[],
  answers: Record<string, () => Response | Promise<Response>> = {},
  providers: MachineProvider[] = [],
  // fleet is the agent CLIs the owner reads (issue #919); without it the token may not read them.
  fleet?: AgentClis,
) {
  const requests: { call: string; body: unknown }[] = []

  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request = input as Request
    const call = `${request.method} ${new URL(request.url).pathname.replace("/api/v1", "")}`
    if (call === "GET /nodes") return json({ data: nodes })
    if (call === "GET /machine-providers") return json({ data: providers })
    if (call === "GET /agent-clis") {
      return fleet ? json(fleet) : json({ code: "forbidden", message: "only the owner" }, 403)
    }

    requests.push({
      call,
      body: await request
        .clone()
        .json()
        .catch(() => undefined),
    })

    return answers[call]?.() ?? json({ code: "not_found", message: "not found" }, 404)
  })

  return requests
}

async function open() {
  const router = createRouter({
    routeTree: createRootRoute({ component: MachinesScreen }),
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
  await screen.findByRole("heading", { name: "Machines" })
}

const machine = (name: string) => screen.findByRole("article", { name })

// Scenario: three machines, one taking work, one drained by the owner, one that lost its connection. Each says
// its state, and the View menu's Status group counts them.
test("a machine says whether it is online, drained or offline", async () => {
  nodesServer([
    node("builder"),
    node("resting", { status: "drained" }),
    node("gone", {
      connected: false,
      last_seen_at: new Date(Date.now() - 3 * 3_600_000).toISOString(),
    }),
  ])
  await open()

  expect(await machine("builder")).toHaveTextContent("Online")
  expect(await machine("resting")).toHaveTextContent("Drained")
  expect(await machine("gone")).toHaveTextContent(/Offline · seen 3h ago/)

  await userEvent.click(screen.getByRole("button", { name: "View" }))
  const statuses = await screen.findAllByRole("menuitemradio")
  expect(statuses.map((item) => item.textContent)).toEqual([
    "All machines",
    "Online (1)",
    "Drained (1)",
    "Offline (1)",
  ])
})

// Scenario: the owner shows only the offline machines from the View menu, in the grid and in the table; the choice
// is kept, and a choice that hides every machine says so.
test("the View menu's status filters the machines and is remembered", async () => {
  const user = userEvent.setup()
  nodesServer([node("builder"), node("gone", { connected: false })])
  await open()
  await machine("builder")

  await user.click(screen.getByRole("button", { name: "View" }))
  await user.click(await screen.findByRole("menuitemradio", { name: "Offline (1)" }))
  // The grid has no columns to choose.
  expect(screen.queryByRole("menuitemcheckbox")).toBeNull()
  expect(screen.getByRole("menuitemradio", { name: "Offline (1)" })).toBeChecked()
  await user.keyboard("{Escape}")

  expect(screen.getAllByTestId("machine")).toHaveLength(1)
  expect(await machine("gone")).toBeVisible()
  expect(window.localStorage.getItem("hypomnema.machines.status")).toBe("offline")

  await user.click(screen.getByRole("button", { name: "table" }))
  expect(screen.getAllByTestId("machine")).toHaveLength(1)
  expect(screen.getAllByTestId("machine")[0]).toHaveTextContent("gone")

  await user.click(screen.getByRole("button", { name: "View" }))
  await user.click(await screen.findByRole("menuitemradio", { name: "Drained (0)" }))
  expect(screen.getByText("No drained machines.")).toBeInTheDocument()
})

// Scenario: memory and disk are shares of the machine's totals; a meter warns from 65 % and is critical from
// 90 %, and a machine that is not connected shows its last measurement without a colour.
test("meters show use against the totals and change at 65 % and 90 %", async () => {
  const user = userEvent.setup()
  nodesServer([
    node("calm", { stats: used(4, 64.9) }),
    node("busy", { stats: used(10.4, 90) }),
    node("gone", { connected: false, stats: used(15, 95) }),
  ])
  await open()

  const calm = within(await machine("calm"))
  expect(calm.getByRole("meter", { name: "Memory" })).toHaveTextContent("25.0%")
  expect(calm.getByRole("meter", { name: "Memory" })).toHaveAttribute("data-tone", "good")
  expect(calm.getByRole("meter", { name: "Memory" })).toHaveAttribute(
    "title",
    "4.0 GiB of 16.0 GiB",
  )
  expect(calm.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "good")

  const busy = within(await machine("busy"))
  expect(busy.getByRole("meter", { name: "Memory" })).toHaveAttribute("data-tone", "warn")
  expect(busy.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "crit")

  const gone = within(await machine("gone"))
  expect(gone.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "off")

  // A card says how much is used of how much beside the bar (issue #563); the table keeps it in the title.
  expect(calm.getByText("4 / 16 GiB")).toBeVisible()
  expect(calm.getByText("64.9 / 100 GiB")).toBeVisible()

  await user.click(screen.getByRole("button", { name: "table" }))
  expect(await screen.findByRole("columnheader", { name: "Memory" })).toBeVisible()
  expect(screen.queryByText("4 / 16 GiB")).toBeNull()
})

// Scenario: a node that was added but never connected has sent no measurement and no description of itself.
test("a machine that has reported nothing has no disk measurement", async () => {
  nodesServer([
    node("new", {
      connected: false,
      stats: undefined,
      system: undefined,
      runtimes: [],
      last_seen_at: undefined,
      active: 0,
    }),
  ])
  await open()

  const card = await machine("new")
  expect(within(card).queryByRole("meter")).not.toBeInTheDocument()
  expect(within(card).getAllByText("—")).toHaveLength(5)
  expect(within(card).getByText("Not measured")).toBeVisible()
  expect(card).toHaveTextContent("Offline · never seen")
  expect(card).toHaveTextContent("0 of 4")
})

// Scenario: the owner switches to the table; the same machines show as rows, and the choice is kept for the
// next visit.
test("the layout switches between cards and a table and is remembered", async () => {
  const user = userEvent.setup()
  nodesServer([node("builder")])
  await open()

  await machine("builder")
  expect(screen.queryByRole("table")).not.toBeInTheDocument()

  await user.click(screen.getByRole("button", { name: "table" }))

  const row = within(screen.getByRole("table")).getByRole("row", { name: /builder/ })
  expect(row).toHaveTextContent("1 of 4")
  // Each runtime is named beside its mark.
  expect(within(row).getAllByTitle("Claude Code").length).toBeGreaterThan(0)
  expect(within(row).getAllByTitle("Codex").length).toBeGreaterThan(0)
  expect(row).toHaveTextContent("claudecodex")
  expect(screen.queryByRole("article")).not.toBeInTheDocument()
  expect(window.localStorage.getItem("hypomnema.machines.layout")).toBe("table")
})

// Scenario: the table is too wide for a laptop with every column, so it starts without the load average, the
// agent's version and the source (issue #242). The owner shows the agent's version from the View menu, as in
// Beszel, and the choice is kept for the next visit.
test("the table hides its low-value columns until the owner shows them", async () => {
  const user = userEvent.setup()
  nodesServer([node("builder")])
  await open()
  await machine("builder")

  await user.click(screen.getByRole("button", { name: "table" }))
  expect(await screen.findByRole("columnheader", { name: "CPU" })).toBeVisible()
  for (const hidden of ["Load Avg", "Agent", "Source"]) {
    expect(screen.queryByRole("columnheader", { name: hidden })).toBeNull()
  }
  const row = () => within(screen.getByRole("table")).getByRole("row", { name: /builder/ })
  expect(row()).not.toHaveTextContent("0.4.0")

  await user.click(screen.getByRole("button", { name: "View" }))
  const items = await screen.findAllByRole("menuitemcheckbox")
  // The machine's name cannot be hidden: a row would not say which machine it is.
  expect(items.map((item) => item.textContent)).not.toContain("Machine")
  expect(screen.getByRole("menuitemcheckbox", { name: "CPU" })).toBeChecked()
  expect(screen.getByRole("menuitemcheckbox", { name: "Agent" })).not.toBeChecked()

  await user.click(screen.getByRole("menuitemcheckbox", { name: "Agent" }))
  expect(row()).toHaveTextContent("0.4.0 · linux/amd64")
  await user.click(screen.getByRole("menuitemcheckbox", { name: "CPU" }))
  expect(screen.queryByRole("columnheader", { name: "CPU" })).toBeNull()

  expect(JSON.parse(window.localStorage.getItem("hypomnema.machines.columns")!)).toEqual({
    load: false,
    agent: true,
    source: false,
    requested: false,
    cpu: false,
  })
})

// Scenario: the owner chose the columns on an earlier visit; the table opens with them.
test("the table opens with the columns the owner chose", async () => {
  window.localStorage.setItem("hypomnema.machines.layout", "table")
  window.localStorage.setItem(
    "hypomnema.machines.columns",
    JSON.stringify({ source: true, cpu: false }),
  )
  nodesServer([node("builder")])
  await open()

  expect(await screen.findByRole("columnheader", { name: "Source" })).toBeVisible()
  expect(screen.queryByRole("columnheader", { name: "CPU" })).toBeNull()
  expect(screen.queryByRole("columnheader", { name: "Agent" })).toBeNull()
})

// Scenario: the owner adds a machine. The token the server gives is shown with the install line, and is gone
// once the dialog closes; it is kept nowhere in the browser.
test("adding a machine shows its token once", async () => {
  const user = userEvent.setup()
  const requests = nodesServer([node("builder")], {
    "POST /nodes": () => json({ node: node("fresh"), token: "hnt_secret" }, 201),
  })
  await open()

  await user.click(screen.getByRole("button", { name: "Add machine" }))
  const dialog = await screen.findByRole("dialog")
  await user.type(within(dialog).getByLabelText("Name"), "fresh")
  await user.type(within(dialog).getByLabelText(/Max Dispatches/), "2")
  await user.click(within(dialog).getByRole("button", { name: "Add" }))

  expect(await within(dialog).findByLabelText("Token")).toHaveTextContent("hnt_secret")
  expect(within(dialog).getByLabelText("Install line")).toHaveTextContent(
    "curl -fsSL http://localhost:3000/install/node.sh | sh",
  )
  expect(dialog).toHaveTextContent("not shown again")
  expect(requests).toEqual([{ call: "POST /nodes", body: { name: "fresh", max_dispatches: 2 } }])

  await user.click(within(dialog).getByRole("button", { name: "Done" }))

  expect(screen.queryByText("hnt_secret")).not.toBeInTheDocument()
  expect(JSON.stringify({ ...window.localStorage })).not.toContain("hnt_secret")
  expect(JSON.stringify({ ...window.sessionStorage })).not.toContain("hnt_secret")

  await user.click(screen.getByRole("button", { name: "Add machine" }))
  expect(await screen.findByRole("dialog")).not.toHaveTextContent("hnt_secret")
})

// Scenario: the owner drains a machine from its menu.
test("a machine is drained from its menu", async () => {
  const user = userEvent.setup()
  const requests = nodesServer([node("builder")], {
    "POST /nodes/builder/drain": () => json(node("builder", { status: "drained" })),
  })
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for builder" }))
  await user.click(await screen.findByRole("menuitem", { name: "Drain" }))

  await vi.waitFor(() => expect(requests.map((r) => r.call)).toEqual(["POST /nodes/builder/drain"]))
})

// Scenario: the owner removes a machine that still runs a Dispatch. Nothing is sent before the confirmation;
// the server refuses, and its reason is shown.
test("a refused removal shows the server's message", async () => {
  const user = userEvent.setup()
  const requests = nodesServer([node("builder")], {
    "DELETE /nodes/builder": () =>
      json({ code: "conflict", message: "the node still runs 1 Dispatch" }, 409),
  })
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for builder" }))
  await user.click(await screen.findByRole("menuitem", { name: "Remove" }))

  const confirm = await screen.findByRole("alertdialog")
  expect(confirm).toHaveTextContent("Remove builder?")
  expect(requests).toEqual([])

  await user.click(within(confirm).getByRole("button", { name: "Remove" }))

  expect(await within(confirm).findByRole("alert")).toHaveTextContent(
    "the node still runs 1 Dispatch",
  )
})

// Scenario: the owner confirms a removal with the keyboard while the server is slow. The button keeps focus and
// shows that it waits, and pressing it again sends nothing (issue #582, Base UI Button "Loading states").
test("a removal that waits keeps focus on its button and is sent once", async () => {
  const user = userEvent.setup()
  let answer: (response: Response) => void = () => {}
  const requests = nodesServer([node("builder")], {
    "DELETE /nodes/builder": () => new Promise<Response>((resolve) => (answer = resolve)),
  })
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for builder" }))
  await user.click(await screen.findByRole("menuitem", { name: "Remove" }))
  const confirm = await screen.findByRole("alertdialog")
  const remove = within(confirm).getByRole("button", { name: "Remove" })
  remove.focus()
  await user.keyboard("{Enter}")

  await vi.waitFor(() => expect(remove).toHaveAttribute("aria-disabled", "true"))
  expect(remove).toHaveFocus()
  expect(within(remove).getByRole("status")).toBeInTheDocument()
  await user.keyboard("{Enter}")
  expect(requests.map((r) => r.call)).toEqual(["DELETE /nodes/builder"])

  answer(new Response(null, { status: 204 }))
})

// Scenario: no machine yet.
test("without machines the page offers to add one", async () => {
  nodesServer([])
  await open()

  expect(await screen.findByText(/No machines yet/)).toBeInTheDocument()
  expect(screen.getAllByRole("button", { name: "Add machine" }).length).toBeGreaterThan(0)
})

const aws = (machines: number): MachineProvider => ({
  id: "mpr_1",
  name: "aws",
  kind: "aws",
  region: "ap-southeast-1",
  size: "t3.medium",
  max_machines: 2,
  machines,
})

const atAws = (state: NonNullable<Node["machine"]>["state"], error?: string): Partial<Node> => ({
  connected: false,
  system: undefined,
  stats: undefined,
  last_seen_at: undefined,
  runtimes: [],
  machine: { provider_id: "mpr_1", region: "ap-southeast-1", size: "t3.medium", state, error },
})

// Scenario: machines created at a provider that are not ready yet. One still being created is not called
// offline; one the provider refused says why; one whose removal failed stays listed with the reason. The header
// counts them apart from the machines that are simply online or offline.
test("a provider's machine says where it is until it is ready", async () => {
  nodesServer([
    node("fresh", atAws("provisioning")),
    node("refused", atAws("provision_failed", "VcpuLimitExceeded")),
    node("stuck", atAws("delete_failed", "RequestLimitExceeded")),
    node("ready", { machine: { ...atAws("ready").machine! } }),
  ])
  await open()

  const fresh = await machine("fresh")
  expect(fresh).toHaveTextContent("Creating")
  expect(fresh).not.toHaveTextContent("Offline")
  expect(fresh).toHaveTextContent("comes online about five minutes after it was asked for")
  expect(fresh).toHaveTextContent("t3.medium in ap-southeast-1 · asked for")
  expect(within(fresh).queryByText("CPU:")).not.toBeInTheDocument()

  expect(await machine("refused")).toHaveTextContent("Not created")
  expect(await machine("refused")).toHaveTextContent("VcpuLimitExceeded")
  expect(await machine("stuck")).toHaveTextContent("Not removed")
  expect(await machine("stuck")).toHaveTextContent("RequestLimitExceeded")
  expect(await machine("stuck")).toHaveTextContent("may still run and cost money")
  expect(await machine("ready")).toHaveTextContent("Online")
})

// Scenario: the server has a machine provider. The owner picks it in the dialog, sees what a machine there will
// be, and creates one: the request names the provider, and the dialog says the machine is being created and
// shows no token, because the machine gets its own.
test("a new machine is created at a provider", async () => {
  const user = userEvent.setup()
  const requests = nodesServer(
    [node("builder")],
    { "POST /nodes": () => json({ node: node("build-1", atAws("provisioning")) }, 201) },
    [aws(1)],
  )
  await open()

  await user.click(screen.getByRole("button", { name: "Add machine" }))
  const dialog = await screen.findByRole("dialog")
  const choice = await within(dialog).findByRole("radio", { name: "A new machine at aws" })
  expect(choice).toHaveAccessibleDescription("t3.medium in ap-southeast-1 · 1 of 2 machines")
  expect(dialog).not.toHaveTextContent("bills for the machine")
  expect(within(dialog).getByRole("radio", { name: "A machine of your own" })).toBeChecked()

  await user.click(choice)
  await user.type(within(dialog).getByLabelText("Name"), "build-1")
  expect(dialog).toHaveTextContent(
    "The provider bills for the machine from now until you remove it.",
  )
  await user.click(within(dialog).getByRole("button", { name: "Create" }))

  expect(await within(dialog).findByText("build-1 is being created")).toBeVisible()
  expect(within(dialog).queryByLabelText("Token")).not.toBeInTheDocument()
  expect(requests).toEqual([{ call: "POST /nodes", body: { name: "build-1", provider: "aws" } }])
})

// Scenario: the provider refuses the machine, or already has as many as it may. A refusal is shown in the
// provider's words with what to do next; at the limit nothing can be asked for.
test("a refused machine says why, and a provider at its limit creates none", async () => {
  const user = userEvent.setup()
  nodesServer(
    [node("builder")],
    {
      "POST /nodes": () =>
        json({ node: node("build-1", atAws("provision_failed", "VcpuLimitExceeded")) }, 201),
    },
    [aws(1), { ...aws(2), id: "mpr_2", name: "aws-full" }],
  )
  await open()

  await user.click(screen.getByRole("button", { name: "Add machine" }))
  const dialog = await screen.findByRole("dialog")
  await user.type(within(dialog).getByLabelText("Name"), "build-1")

  await user.click(await within(dialog).findByRole("radio", { name: "A new machine at aws-full" }))
  expect(dialog).toHaveTextContent("aws-full is at its limit of 2 machines")
  expect(within(dialog).getByRole("button", { name: "Create" })).toBeDisabled()

  await user.click(within(dialog).getByRole("radio", { name: "A new machine at aws" }))
  await user.click(within(dialog).getByRole("button", { name: "Create" }))

  expect(await within(dialog).findByRole("alert")).toHaveTextContent("VcpuLimitExceeded")
  expect(dialog).toHaveTextContent("build-1 was not created")
})

// Scenario: removing a provider's machine destroys it, and the confirmation says so.
test("removing a provider's machine warns that it is destroyed", async () => {
  const user = userEvent.setup()
  nodesServer([node("build-1", { machine: { ...atAws("ready").machine! } })])
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for build-1" }))
  await user.click(await screen.findByRole("menuitem", { name: "Remove" }))

  expect(await screen.findByRole("alertdialog")).toHaveTextContent(
    "Its machine is destroyed at the provider",
  )
})

// Scenario: the owner wants a bigger machine in another region than the provider's defaults. The dialog shows
// the defaults as what an empty field means, and the request carries what was typed and nothing for a field left
// empty.
test("a machine at a provider takes a size and a region", async () => {
  const user = userEvent.setup()
  const requests = nodesServer(
    [node("builder")],
    { "POST /nodes": () => json({ node: node("big", atAws("provisioning")) }, 201) },
    [aws(0)],
  )
  await open()

  await user.click(screen.getByRole("button", { name: "Add machine" }))
  const dialog = await screen.findByRole("dialog")
  expect(within(dialog).queryByLabelText("Size")).not.toBeInTheDocument()

  await user.click(await within(dialog).findByRole("radio", { name: "A new machine at aws" }))
  expect(within(dialog).getByLabelText("Size")).toHaveAttribute("placeholder", "t3.medium")
  expect(within(dialog).getByLabelText("Region")).toHaveAttribute("placeholder", "ap-southeast-1")

  await user.type(within(dialog).getByLabelText("Name"), "big")
  await user.type(within(dialog).getByLabelText("Size"), "t3.large")
  await user.click(within(dialog).getByRole("button", { name: "Create" }))

  await within(dialog).findByText("big is being created")
  expect(requests).toEqual([
    { call: "POST /nodes", body: { name: "big", provider: "aws", size: "t3.large" } },
  ])
})

// Scenario: a machine the provider refused is removed from its own card, behind the same confirmation as the
// menu's; a machine still being created offers no such button.
test("a machine that was not created is removed from its card", async () => {
  const user = userEvent.setup()
  const requests = nodesServer(
    [
      node("refused", atAws("provision_failed", "VcpuLimitExceeded")),
      node("fresh", atAws("provisioning")),
    ],
    { "DELETE /nodes/refused": () => new Response(null, { status: 204 }) },
  )
  await open()

  expect(within(await machine("fresh")).queryByRole("button", { name: "Remove" })).toBeNull()

  await user.click(within(await machine("refused")).getByRole("button", { name: "Remove" }))
  const confirm = await screen.findByRole("alertdialog")
  expect(confirm).toHaveTextContent("Remove refused?")
  expect(requests).toEqual([])

  await user.click(within(confirm).getByRole("button", { name: "Remove" }))
  await vi.waitFor(() =>
    expect(requests).toEqual([{ call: "DELETE /nodes/refused", body: undefined }]),
  )
})

const on = (m: Partial<NonNullable<Node["machine"]>> = {}): Partial<Node> => ({
  machine: {
    provider_id: "mpr_1",
    region: "ap-southeast-1",
    size: "t3.medium",
    state: "ready",
    ...m,
  },
})

// Scenario: the owner turns a provider's machine off to stop paying for it. A machine that is on offers "Stop
// machine" in its menu; a machine of the owner's own does not, since nothing here can turn it off. A refusal,
// here because it still runs a Dispatch, is shown.
test("a provider's machine is stopped from its menu", async () => {
  const user = userEvent.setup()
  const requests = nodesServer([node("build-1", on()), node("mine")], {
    "POST /nodes/build-1/stop": () =>
      json({ code: "conflict", message: "node build-1 still runs 1 Dispatches" }, 409),
  })
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for mine" }))
  expect(await screen.findByRole("menuitem", { name: "Drain" })).toBeVisible()
  expect(screen.queryByRole("menuitem", { name: "Stop machine" })).toBeNull()
  await user.keyboard("{Escape}")

  await user.click(screen.getByRole("button", { name: "Actions for build-1" }))
  await user.click(await screen.findByRole("menuitem", { name: "Stop machine" }))

  expect(await within(await machine("build-1")).findByRole("alert")).toHaveTextContent(
    "still runs 1 Dispatches",
  )
  expect(requests).toEqual([{ call: "POST /nodes/build-1/stop", body: undefined }])
})

// Scenario: a stopped machine. Its card says it is off, that its disk is still billed and that nothing on it is
// lost, instead of calling it offline, and starts it with one button; its menu offers Start in place of Resume.
test("a stopped machine says what it costs and is started from its card", async () => {
  const user = userEvent.setup()
  const requests = nodesServer(
    [
      node("build-1", {
        ...on({ power: "stopped" }),
        status: "drained",
        connected: false,
        stats: undefined,
      }),
    ],
    {
      "POST /nodes/build-1/start": () =>
        json(node("build-1", { ...on({ power: "starting" }), connected: false })),
    },
  )
  await open()

  const card = await machine("build-1")
  expect(card).toHaveTextContent("Stopped")
  expect(card).not.toHaveTextContent("Offline")
  expect(card).toHaveTextContent("bills for its disk, not for the machine")

  await user.click(screen.getByRole("button", { name: "Actions for build-1" }))
  expect(await screen.findByRole("menuitem", { name: "Start machine" })).toBeVisible()
  expect(screen.queryByRole("menuitem", { name: "Resume" })).toBeNull()
  expect(screen.queryByRole("menuitem", { name: "Stop machine" })).toBeNull()
  await user.keyboard("{Escape}")

  await user.click(within(card).getByRole("button", { name: "Start" }))
  await vi.waitFor(() =>
    expect(requests).toEqual([{ call: "POST /nodes/build-1/start", body: undefined }]),
  )
})

// Scenario: the owner opens a terminal from a machine's menu. A connected machine whose node opens terminals has
// a link to its terminal page, in a new tab; a machine that is offline, or whose node has no terminal, has the
// item switched off with the reason, so it is not a link that would only fail.
test("a machine's menu opens its terminal when it can", async () => {
  const user = userEvent.setup()
  nodesServer([
    node("ready", { terminal: true }),
    node("old"),
    node("away", { terminal: true, connected: false }),
  ])
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for ready" }))
  const item = await screen.findByRole("menuitem", { name: "Terminal" })
  expect(item).toHaveAttribute("href", "/machines/ready/terminal")
  expect(item).toHaveAttribute("target", "_blank")
  await user.keyboard("{Escape}")

  await user.click(screen.getByRole("button", { name: "Actions for old" }))
  const off = await screen.findByRole("menuitem", { name: /Terminal/ })
  expect(off).toHaveAttribute("aria-disabled", "true")
  expect(off).toHaveTextContent("Its node does not offer a terminal")
  expect(off).not.toHaveAttribute("href")
  await user.keyboard("{Escape}")

  await user.click(screen.getByRole("button", { name: "Actions for away" }))
  expect(await screen.findByRole("menuitem", { name: /Terminal/ })).toHaveTextContent(
    "The machine is not connected.",
  )
})

// Scenario: the owner renames a machine from its menu. The dialog starts from the current name and cannot send it
// unchanged; a name another machine has is refused in the server's words and the dialog stays; a free name is sent
// and the dialog closes.
test("a machine is renamed from its menu", async () => {
  const user = userEvent.setup()
  let answer = () => json({ code: "conflict", message: 'another node is named "builder"' }, 409)
  const requests = nodesServer([node("kdlstc-dev")], { "PATCH /nodes/kdlstc-dev": () => answer() })
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for kdlstc-dev" }))
  await user.click(await screen.findByRole("menuitem", { name: "Rename" }))

  const dialog = await screen.findByRole("dialog")
  const input = within(dialog).getByLabelText(/Name/)
  expect(input).toHaveValue("kdlstc-dev")
  expect(within(dialog).getByRole("button", { name: "Rename" })).toBeDisabled()

  await user.clear(input)
  await user.type(input, "builder")
  await user.click(within(dialog).getByRole("button", { name: "Rename" }))
  expect(await within(dialog).findByRole("alert")).toHaveTextContent(
    'another node is named "builder"',
  )

  answer = () => json(node("kdlstc-dev", { name: "stc-dev" }))
  await user.clear(input)
  await user.type(input, "stc-dev")
  await user.click(within(dialog).getByRole("button", { name: "Rename" }))

  await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(requests).toEqual([
    { call: "PATCH /nodes/kdlstc-dev", body: { name: "builder" } },
    { call: "PATCH /nodes/kdlstc-dev", body: { name: "stc-dev" } },
  ])
})

// Scenario: the owner changes a machine's optional cap from its menu (issues #660, #731). The dialog starts from the
// machine's number and cannot send it unchanged; a new number is sent and the dialog closes; emptied, it sends 0,
// no cap.
test("a machine's cap is changed from its menu", async () => {
  const user = userEvent.setup()
  const requests = nodesServer([node("stc-hy-app")], {
    "PATCH /nodes/stc-hy-app": () => json(node("stc-hy-app", { max_dispatches: 6 })),
  })
  await open()

  await user.click(await screen.findByRole("button", { name: "Actions for stc-hy-app" }))
  await user.click(await screen.findByRole("menuitem", { name: "Change cap" }))

  const dialog = await screen.findByRole("dialog")
  const input = within(dialog).getByLabelText(/Max Dispatches/)
  expect(input).toHaveValue(node("stc-hy-app").max_dispatches)
  expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled()

  await user.clear(input)
  await user.type(input, "6")
  await user.click(within(dialog).getByRole("button", { name: "Save" }))

  await vi.waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(requests).toEqual([{ call: "PATCH /nodes/stc-hy-app", body: { max_dispatches: 6 } }])

  await user.click(await screen.findByRole("button", { name: "Actions for stc-hy-app" }))
  await user.click(await screen.findByRole("menuitem", { name: "Change cap" }))
  await user.clear(within(await screen.findByRole("dialog")).getByLabelText(/Max Dispatches/))
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Save" }))

  await vi.waitFor(() => expect(requests).toHaveLength(2))
  expect(requests[1]).toEqual({ call: "PATCH /nodes/stc-hy-app", body: { max_dispatches: 0 } })
})

const GiB = 2 ** 30
const gpu = (index: number, usage: number, usedGiB: number, celsius: number) => ({
  index,
  name: "NVIDIA RTX 4090",
  usage_percent: usage,
  memory_used_bytes: usedGiB * GiB,
  memory_total_bytes: 24 * GiB,
  temperature_celsius: celsius,
  power_watts: 312,
})

// Scenario: one machine serves models on two GPUs and another has none. The GPU machine's card shows each GPU's
// use, memory and temperature with the same meters as the CPU; the other machine's card has no GPU rows at all.
// The table has the GPU columns because one machine has a GPU, with a dash for the machine that has none.
test("a machine with GPUs shows each one, and a machine without has no GPU rows", async () => {
  const user = userEvent.setup()
  nodesServer([
    node("serving", {
      stats: { ...used(4, 50)!, gpus: [gpu(0, 87, 22.2, 74), gpu(1, 3, 0.6, 41)] },
    }),
    node("plain"),
  ])
  await open()

  const serving = await machine("serving")
  expect(within(serving).getByRole("meter", { name: "GPU 0" })).toHaveAttribute(
    "aria-valuenow",
    "87",
  )
  expect(within(serving).getByRole("meter", { name: "GPU 0" })).toHaveAttribute("data-tone", "warn")
  expect(within(serving).getByRole("meter", { name: "GPU 0" })).toHaveAttribute(
    "title",
    "NVIDIA RTX 4090 · 312 W",
  )
  expect(within(serving).getByRole("meter", { name: "GPU 0 memory" })).toHaveAttribute(
    "data-tone",
    "crit",
  )
  expect(within(serving).getByRole("meter", { name: "GPU 0 memory" })).toHaveAttribute(
    "title",
    "22.2 GiB of 24.0 GiB",
  )
  expect(within(serving).getByRole("meter", { name: "GPU 1" })).toHaveAttribute("data-tone", "good")
  expect(serving).toHaveTextContent("74 °C")
  expect(within(serving).getByText("22.2 / 24 GiB")).toBeVisible()

  const plain = await machine("plain")
  expect(plain).not.toHaveTextContent("GPU")
  expect(within(plain).queryByRole("meter", { name: /GPU/ })).toBeNull()

  await user.click(screen.getByRole("button", { name: "table" }))
  expect(await screen.findByRole("columnheader", { name: "GPU" })).toBeVisible()
  expect(screen.getByRole("columnheader", { name: "GPU Mem" })).toBeVisible()
})

// Scenario: no machine has a GPU. The table has no GPU columns, so nothing is spent on a column of dashes.
test("the table has no GPU columns when no machine has a GPU", async () => {
  const user = userEvent.setup()
  nodesServer([node("plain"), node("other")])
  await open()

  await user.click(await screen.findByRole("button", { name: "table" }))
  await screen.findByRole("columnheader", { name: "CPU" })
  expect(screen.queryByRole("columnheader", { name: "GPU" })).toBeNull()
})

// Scenario: one node runs its workers under a memory ceiling, one cannot and says why, and one of an earlier release
// says nothing (issue #1313). Only the one that cannot says its memory is not limited, with its reason.
test("a machine whose workers' memory is not limited says why", async () => {
  nodesServer([
    node("limited", { memory_limit: { on: true } }),
    node("open", {
      memory_limit: {
        on: false,
        reason: "the systemd user manager does not delegate the memory controller",
      },
    }),
    node("older"),
  ])
  await open()

  expect(await machine("open")).toHaveTextContent(
    "Memory not limited: the systemd user manager does not delegate the memory controller",
  )
  expect(await machine("limited")).not.toHaveTextContent("Memory not limited")
  expect(await machine("older")).not.toHaveTextContent("Memory not limited")
})

// Scenario: one node runs its workers with their temp directory as /tmp, one cannot and says why, and one of an
// earlier release says nothing (issue #895). Only the one that cannot says so, with its reason.
test("a machine whose workers' temp isolation is off says why", async () => {
  nodesServer([
    node("boxed", { temp_isolation: { on: true } }),
    node("open", {
      temp_isolation: { on: false, reason: "no bubblewrap can make the namespace" },
    }),
    node("older"),
  ])
  await open()

  expect(await machine("open")).toHaveTextContent(
    "Temp isolation off: no bubblewrap can make the namespace",
  )
  expect(await machine("boxed")).not.toHaveTextContent("Temp isolation")
  expect(await machine("older")).not.toHaveTextContent("Temp isolation")
})

// The fleet's agent CLIs as the server answers them while off (issue #919): omp and opencode at this release's pins,
// no Claude Code or Codex named, the latest releases found.
const offFleet = (): AgentClis => ({
  on: false,
  clis: [
    { name: "claude", retry: 0, latest: "2.1.332", downloads: [], passed: [] },
    { name: "codex", retry: 0, latest: "0.172.0", downloads: [], passed: ["0.172.0"] },
    {
      name: "omp",
      retry: 0,
      latest: "19.3.0",
      target: "18.18.6",
      // Nothing is downloaded while off: the machines have the pin.
      downloads: [],
      passed: [],
    },
    {
      name: "opencode",
      retry: 0,
      latest: "2.4.3",
      lookup_error: "https://registry.npmjs.org/@opencode/cli/latest answered 503",
      target: "2.2.7",
      downloads: [],
      passed: [],
    },
    {
      name: "pi",
      retry: 0,
      latest: "1.9.0",
      target: "1.8.0",
      downloads: [],
      passed: [],
    },
  ],
})

// Scenario: the owner reads the agent CLIs while their updates are off: each machine keeps its own Claude Code and
// Codex, omp and opencode stay at the pins, a failed lookup says why. Turning them on asks first, naming the
// versions every machine will install; only the yes sends it (issue #919).
test("turning the agent CLIs' updates on asks first", async () => {
  const user = userEvent.setup()
  const requests = nodesServer(
    [node("builder")],
    {
      "PUT /agent-clis": () => json({ ...offFleet(), on: true }),
    },
    [],
    offFleet(),
  )
  await open()

  const section = await screen.findByRole("region", { name: "Agent CLIs" })
  expect(within(section).getByText(/Off: machines keep what this release pins/)).toBeVisible()
  expect(within(section).getByRole("listitem", { name: "Claude Code" })).toHaveTextContent(
    "Each machine's own",
  )
  expect(within(section).getByRole("listitem", { name: "omp" })).toHaveTextContent("18.18.6")
  expect(within(section).getByRole("listitem", { name: "omp" })).not.toHaveTextContent("MB")
  expect(within(section).getByRole("listitem", { name: "opencode" })).toHaveTextContent(
    "Last lookup failed: https://registry.npmjs.org/@opencode/cli/latest answered 503",
  )
  const piCard = within(section).getByRole("listitem", { name: "pi" })
  expect(piCard).toHaveTextContent("Control plane uses")
  expect(piCard).toHaveTextContent("1.8.0")

  await user.click(within(section).getByRole("switch", { name: "Update automatically" }))
  const dialog = await screen.findByRole("alertdialog")
  expect(dialog).toHaveTextContent("Update the agent CLIs on every machine?")
  expect(dialog).toHaveTextContent("Claude Code2.1.332")
  expect(requests).toEqual([])

  await user.click(within(dialog).getByRole("button", { name: "Keep them as they are" }))
  expect(requests).toEqual([])

  await user.click(within(section).getByRole("switch", { name: "Update automatically" }))
  await user.click(
    within(await screen.findByRole("alertdialog")).getByRole("button", {
      name: "Update every machine",
    }),
  )
  await vi.waitFor(() =>
    expect(requests).toEqual([{ call: "PUT /agent-clis", body: { on: true } }]),
  )
  expect(await within(section).findByRole("switch", { name: "Update automatically" })).toBeChecked()
})

// Scenario: a machine was told Codex 0.172.0 and keeps 0.170.0 because its disk is low; its card says so with its
// tries and next try. A machine without a failed update has no such row. Another token sees no agent CLI section.
test("a machine's failed agent CLI update says why", async () => {
  nodesServer([
    node("builder", {
      tools: [
        { name: "gws", version: "0.22.5" },
        { name: "omp", version: "18.18.6" },
        {
          name: "codex",
          version: "0.170.0",
          wanted: "0.172.0",
          error: "waiting for disk",
          tries: 1,
        },
      ],
    }),
    node("calm", { tools: [{ name: "codex", version: "0.172.0" }] }),
  ])
  await open()

  expect(await machine("builder")).toHaveTextContent(
    "Codex 0.172.0 not used: waiting for disk · 1 try · no more until you press Try again",
  )
  expect(await machine("calm")).not.toHaveTextContent("Updates")
  expect(screen.queryByRole("region", { name: "Agent CLIs" })).toBeNull()
})

// Scenario (issue #1813): when coordinator files are out of date or a pi update failed on the control plane host,
// the pi card shows the installed version and error, and the drift banner shows the out-of-date files and fix command.
test("the Machines page shows pi status, out-of-date coordinator files and the fix command", async () => {
  const fleet: AgentClis = {
    ...offFleet(),
    on: true,
    coordinator: {
      pi_installed: "1.5.2",
      pi_wanted: "1.8.0",
      pi_error: "npm ci failed",
      pi_tries: 2,
      out_of_date_files: ["/usr/local/bin/hypomnema-pi"],
      fix_command:
        "sudo /usr/local/bin/hypomnema update coordinator --user dat --home /home/dat/hypomnema-cp",
    },
  }
  nodesServer([node("builder")], {}, [], fleet)
  await open()

  const section = await screen.findByRole("region", { name: "Agent CLIs" })
  const piCard = within(section).getByRole("listitem", { name: "pi" })
  expect(piCard).toHaveTextContent("Installed")
  expect(piCard).toHaveTextContent("1.5.2")
  expect(piCard).toHaveTextContent("pi 1.8.0 not used: npm ci failed · 2 tries")
  expect(section).toHaveTextContent("Out of date: /usr/local/bin/hypomnema-pi")
  expect(section).toHaveTextContent(
    "sudo /usr/local/bin/hypomnema update coordinator --user dat --home /home/dat/hypomnema-cp",
  )
})

// Scenario (issue #1813): when an initial pi install fails before any version is installed, the pi card still
// displays the error alert instead of hiding it behind pi_installed.
test("the Machines page shows a pi install error even when no version is installed yet", async () => {
  const fleet: AgentClis = {
    ...offFleet(),
    on: true,
    coordinator: {
      pi_wanted: "1.8.0",
      pi_error: "npm ci EACCES",
      pi_tries: 1,
      out_of_date_files: [],
    },
  }
  nodesServer([node("builder")], {}, [], fleet)
  await open()

  const section = await screen.findByRole("region", { name: "Agent CLIs" })
  const piCard = within(section).getByRole("listitem", { name: "pi" })
  expect(piCard).toHaveTextContent("Not installed")
  expect(piCard).toHaveTextContent("pi 1.8.0 not used: npm ci EACCES · 1 tries")
})
