import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Link,
  Outlet,
  RouterProvider,
  useNavigate,
} from "@tanstack/react-router"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useState } from "react"
import { describe, expect, test } from "vitest"

import { UnsavedChangesDialog } from "@/components/unsaved-changes-dialog"
import { useUnsavedGuard } from "@/hooks/use-unsaved-guard"

function EditorPage() {
  const [value, setValue] = useState("")
  const [saved, setSaved] = useState("")
  const navigate = useNavigate()
  const isDirty = value !== saved
  const guard = useUnsavedGuard(isDirty)

  return (
    <div>
      <h1>Editor</h1>
      <textarea
        aria-label="Draft"
        value={value}
        onChange={(event) => setValue(event.target.value)}
      />
      <button
        type="button"
        onClick={() => {
          guard.bypass()
          setSaved(value)
          void navigate({ to: "/bots" })
        }}
      >
        Save and leave
      </button>
      <Link to="/routines" hash="section">
        Jump to section
      </Link>
      <Link to="/bots">Go to other</Link>
      <UnsavedChangesDialog guard={guard} />
    </div>
  )
}

function renderRoutedEditor() {
  const rootRoute = createRootRoute({
    component: () => <Outlet />,
  })
  const editorRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/routines",
    component: EditorPage,
  })
  const otherRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/bots",
    component: () => <h1>Other page</h1>,
  })
  const history = createMemoryHistory({ initialEntries: ["/routines"] })
  const router = createRouter({
    routeTree: rootRoute.addChildren([editorRoute, otherRoute]),
    history,
  })

  render(<RouterProvider router={router} />)

  return { router, history }
}

describe("useUnsavedGuard", () => {
  test("allows navigation when form is clean", async () => {
    const user = userEvent.setup()
    renderRoutedEditor()

    expect(await screen.findByRole("heading", { name: "Editor" })).toBeInTheDocument()
    await user.click(screen.getByRole("link", { name: "Go to other" }))

    expect(await screen.findByRole("heading", { name: "Other page" })).toBeInTheDocument()
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument()
  })

  test("blocks navigation when dirty, and lets user Stay or Leave without saving", async () => {
    const user = userEvent.setup()
    renderRoutedEditor()

    const box = await screen.findByRole("textbox", { name: "Draft" })
    await user.type(box, "Unsaved instructions")
    await user.click(screen.getByRole("link", { name: "Go to other" }))

    expect(await screen.findByRole("alertdialog")).toBeInTheDocument()
    expect(screen.getByText("Leave with unsaved changes?")).toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "Stay" }))
    await waitFor(() => {
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument()
    })
    expect(screen.getByRole("heading", { name: "Editor" })).toBeInTheDocument()

    await user.click(screen.getByRole("link", { name: "Go to other" }))
    expect(await screen.findByRole("alertdialog")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "Leave without saving" }))

    expect(await screen.findByRole("heading", { name: "Other page" })).toBeInTheDocument()
  })

  test("allows same-page hash navigation when dirty without discarding edits", async () => {
    const user = userEvent.setup()
    const { history } = renderRoutedEditor()

    const box = await screen.findByRole("textbox", { name: "Draft" })
    await user.type(box, "Unsaved instructions")
    await user.click(screen.getByRole("link", { name: "Jump to section" }))

    await waitFor(() => {
      expect(history.location.hash).toBe("#section")
    })
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument()
    expect(box).toHaveValue("Unsaved instructions")
  })

  test("allows synchronous post-save navigation after bypass()", async () => {
    const user = userEvent.setup()
    renderRoutedEditor()

    const box = await screen.findByRole("textbox", { name: "Draft" })
    await user.type(box, "Ready to save")
    await user.click(screen.getByRole("button", { name: "Save and leave" }))

    expect(await screen.findByRole("heading", { name: "Other page" })).toBeInTheDocument()
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument()
  })
})
