import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, test, vi } from "vitest"

import { SidebarProvider } from "@/components/ui/sidebar"

import { SettingsList, SettingsSidebar, SettingsTabs } from "./settings-page"
import { MODELS_TABS } from "./settings-search"

beforeEach(() => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

function renderWithRouter(ui: () => React.ReactNode, initialPath = "/settings/general") {
  const root = createRootRoute({ component: () => <Outlet /> })
  const paths = [
    "/settings",
    "/settings/general",
    "/settings/models",
    "/settings/web-search",
    "/settings/images",
    "/settings/audio",
    "/settings/decisions",
    "/settings/gateway-keys",
    "/settings/connect",
    "/settings/usage",
    "/settings/integrations",
    "/settings/muse",
    "/settings/social-listening",
    "/settings/channels",
    "/settings/shared-links",
    "/settings/vault",
    "/settings/skills",
    "/settings/repositories",
    "/settings/agents",
    "/settings/machines",
  ] as const

  const children = paths.map((path) =>
    createRoute({
      getParentRoute: () => root,
      path,
      component: () => (
        <div data-testid="route-path" data-path={path}>
          {ui()}
        </div>
      ),
    }),
  )

  const router = createRouter({
    routeTree: root.addChildren(children),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  })

  return {
    router,
    ...render(
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>,
    ),
  }
}

test("SettingsSidebar highlights Models when viewing a folded Models tab route", async () => {
  renderWithRouter(() => <SettingsSidebar />, "/settings/audio")

  const modelsLink = await screen.findByRole("link", { name: "Models" })
  expect(modelsLink).toHaveAttribute("data-active", "")
  expect(screen.getByRole("link", { name: "Worker profiles" })).toBeTruthy()
  expect(screen.queryByRole("link", { name: "Audio" })).toBeNull()
})

test("SettingsSidebar search filters folded tabs and jumps on Enter", async () => {
  const user = userEvent.setup()
  const { router } = renderWithRouter(() => <SettingsSidebar />, "/settings/general")

  const input = await screen.findByRole("searchbox", { name: "Search settings" })
  await user.type(input, "muse")

  const museResult = await screen.findByRole("link", { name: /Muse/ })
  expect(museResult.getAttribute("href")).toBe("/settings/muse")

  await user.keyboard("{Enter}")
  await waitFor(() => {
    expect(router.state.location.pathname).toBe("/settings/muse")
  })
  expect((input as HTMLInputElement).value).toBe("")
})

test("SettingsSidebar search shows empty status and clears on Escape", async () => {
  const user = userEvent.setup()
  renderWithRouter(() => <SettingsSidebar />, "/settings/general")

  const input = await screen.findByRole("searchbox", { name: "Search settings" })
  await user.type(input, "zzzz-no-match")

  expect(await screen.findByRole("status")).toHaveTextContent("No matching settings.")

  await user.keyboard("{Escape}")
  expect((input as HTMLInputElement).value).toBe("")
  expect(screen.getByRole("link", { name: "Vault" })).toBeTruthy()
})

test("SettingsList renders 4 consolidated groups and filters via search on mobile", async () => {
  const user = userEvent.setup()
  renderWithRouter(() => <SettingsList />, "/settings")

  const nav = await screen.findByRole("navigation", { name: "Settings" })
  expect(nav.querySelectorAll("section")).toHaveLength(4)
  expect(screen.getByRole("link", { name: "Worker profiles" })).toBeTruthy()

  const input = screen.getByRole("searchbox", { name: "Search settings" })
  await user.type(input, "audio")
  const audioLink = await screen.findByRole("link", { name: /Audio/ })
  expect(audioLink.getAttribute("href")).toBe("/settings/audio")
})

test("SettingsTabs renders all tabs and marks the active route with aria-current", async () => {
  renderWithRouter(
    () => <SettingsTabs items={MODELS_TABS} active="/settings/images" label="Models sections" />,
    "/settings/images",
  )

  const nav = await screen.findByRole("navigation", { name: "Models sections" })
  expect(nav.querySelectorAll("a")).toHaveLength(5)
  expect(screen.getByRole("link", { name: "Images" })).toHaveAttribute("aria-current", "page")
  expect(screen.getByRole("link", { name: "Providers" })).not.toHaveAttribute("aria-current")
})
