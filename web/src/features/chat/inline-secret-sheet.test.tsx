import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"

import { Button } from "@/components/ui/button"

import { InlineSecretSheet } from "./inline-secret-sheet"

afterEach(() => {
  vi.restoreAllMocks()
  localStorage.clear()
  sessionStorage.clear()
})

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  })

function renderSheet(ui: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

describe("InlineSecretSheet", () => {
  test("prefills secret name, masks value as password, saves to vault without browser storage", async () => {
    const requests: { method: string; path: string; body: unknown }[] = []
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const req = input as Request
      const path = new URL(req.url).pathname.replace("/api/v1", "")
      const body = req.method === "PUT" ? await req.clone().json() : null
      requests.push({ method: req.method, path, body })
      if (req.method === "PUT" && path === "/secrets/openai-api-key") {
        return json({ name: "openai-api-key", kind: "generic", version: 1 })
      }
      return json({ data: [] })
    })

    const onSaved = vi.fn<(name: string) => void>()
    const user = userEvent.setup()

    renderSheet(
      <InlineSecretSheet
        defaultName="openai-api-key"
        onSaved={onSaved}
        trigger={<Button type="button">Add secret</Button>}
      />,
    )

    await user.click(screen.getByRole("button", { name: "Add secret" }))

    const nameInput = screen.getByLabelText("Secret name") as HTMLInputElement
    const valueInput = screen.getByLabelText("Secret value") as HTMLInputElement

    expect(nameInput.value).toBe("openai-api-key")
    expect(valueInput.type).toBe("password")

    await user.type(valueInput, "sk-live-secret-123")
    await user.click(screen.getByRole("button", { name: "Save to Vault" }))

    await waitFor(() => {
      expect(onSaved).toHaveBeenCalledWith("openai-api-key")
    })

    expect(requests).toContainEqual({
      method: "PUT",
      path: "/secrets/openai-api-key",
      body: { value: "sk-live-secret-123" },
    })
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  test("validates secret name format and shows server errors without closing", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () =>
      json({ code: "forbidden", message: "Vault is sealed." }, 403),
    )

    const user = userEvent.setup()

    renderSheet(<InlineSecretSheet trigger={<Button type="button">Add secret</Button>} />)

    await user.click(screen.getByRole("button", { name: "Add secret" }))
    await user.type(screen.getByLabelText("Secret name"), "INVALID NAME")
    await user.type(screen.getByLabelText("Secret value"), "top-secret")
    await user.click(screen.getByRole("button", { name: "Save to Vault" }))

    expect(
      await screen.findByText("Lower-case letters, digits and dashes, 63 at most."),
    ).toBeInTheDocument()

    await user.clear(screen.getByLabelText("Secret name"))
    await user.type(screen.getByLabelText("Secret name"), "stripe-key")
    await user.click(screen.getByRole("button", { name: "Save to Vault" }))

    expect(await screen.findByText("Vault is sealed.")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "Save to Vault" })).toBeInTheDocument()
  })
})
