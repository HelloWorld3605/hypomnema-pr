import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"

import { AttachmentStrip } from "./attachment-strip"
import type { Attachment, Attachments } from "./attachments"

const readWorkspaceRaw = vi.hoisted(() => vi.fn<(options: unknown) => Promise<unknown>>())
vi.mock("@/api/generated/sdk.gen", async (actual) => ({
  ...(await actual<object>()),
  readWorkspaceRaw,
}))

function makeAttachments(items: Attachment[], overrides: Partial<Attachments> = {}): Attachments {
  return {
    chat: "cht_1",
    bot: undefined,
    draft: { remove: vi.fn<(id: string) => void>() } as unknown as Attachments["draft"],
    items,
    problem: null,
    attach: vi.fn<(files: File[]) => void>(),
    dismiss: vi.fn<() => void>(),
    ...overrides,
  }
}

describe("AttachmentStrip", () => {
  test("clicking an attached image opens the preview dialog while remove stays separate", async () => {
    const user = userEvent.setup()
    const attachments = makeAttachments([
      {
        id: "att_1",
        name: "image.png",
        path: "attachments/cht_1/image.png",
        size: 147456,
        type: "image/png",
        sent: 147456,
        state: "done",
        preview: "blob:http://localhost/preview-image",
      },
    ])

    render(<AttachmentStrip attachments={attachments} />)

    await user.click(screen.getByRole("button", { name: "Preview image.png" }))
    expect(screen.getByRole("dialog")).toBeInTheDocument()
    expect(screen.getByRole("img", { name: "image.png" })).toHaveAttribute(
      "src",
      "blob:http://localhost/preview-image",
    )

    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())

    await user.click(screen.getByRole("button", { name: "Remove image.png" }))
    expect(attachments.draft.remove).toHaveBeenCalledWith("att_1")
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  test("restored draft images load from the bot workspace and open the preview dialog", async () => {
    const user = userEvent.setup()
    const createObjectURL = vi
      .spyOn(URL, "createObjectURL")
      .mockReturnValue("blob:http://localhost/restored-image")
    const revokeObjectURL = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {})
    readWorkspaceRaw.mockResolvedValueOnce({
      data: new Blob([new Uint8Array([137, 80, 78, 71])], { type: "image/png" }),
    })

    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      const attachments = makeAttachments([
        {
          id: "att_restored",
          name: "draft-shot.png",
          path: "attachments/cht_1/draft-shot.png",
          size: 4096,
          type: "image/png",
          sent: 4096,
          state: "done",
        },
      ])

      render(
        <QueryClientProvider client={client}>
          <AttachmentStrip attachments={attachments} />
        </QueryClientProvider>,
      )

      const trigger = await screen.findByRole("button", { name: "Preview draft-shot.png" })
      await user.click(trigger)
      expect(screen.getByRole("dialog")).toBeInTheDocument()
      expect(screen.getByRole("img", { name: "draft-shot.png" })).toHaveAttribute(
        "src",
        "blob:http://localhost/restored-image",
      )
      expect(readWorkspaceRaw).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { chat_id: "cht_1", workspace_id: "bot" },
          query: { path: "attachments/cht_1/draft-shot.png" },
        }),
      )
    } finally {
      createObjectURL.mockRestore()
      revokeObjectURL.mockRestore()
    }
  })

  test("non-image files do not expose an image preview trigger", () => {
    const attachments = makeAttachments([
      {
        id: "att_txt",
        name: "notes.txt",
        path: "attachments/cht_1/notes.txt",
        size: 128,
        type: "text/plain",
        sent: 128,
        state: "done",
      },
    ])

    render(<AttachmentStrip attachments={attachments} />)

    expect(screen.queryByRole("button", { name: /Preview/ })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "Remove notes.txt" })).toBeInTheDocument()
  })
})
