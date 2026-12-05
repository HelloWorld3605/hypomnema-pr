import { render, screen } from "@testing-library/react"
import { describe, expect, it } from "vitest"

import { MuseCard } from "./muse-card"

describe("MuseCard link sanitization", () => {
  it("never renders non-http(s) hrefs for thread_url or source links", () => {
    render(
      <MuseCard
        output={JSON.stringify({
          outcome: "answered",
          answer: "Summary",
          thread_url: "javascript:alert(1)",
          links: [
            { url: "javascript:alert(2)", text: "Bad JS" },
            { url: "data:text/html,hi", text: "Bad Data" },
            { url: "file:///etc/passwd", text: "Bad File" },
            { url: "https://example.com/doc", text: "Good Doc" },
          ],
          account: "acc_1",
          account_label: "research",
          at: "2026-11-18T09:00:00Z",
        })}
      />,
    )

    expect(screen.queryByRole("link", { name: /Open in Muse/i })).toBeNull()
    expect(screen.queryByRole("link", { name: "Bad JS" })).toBeNull()
    expect(screen.queryByRole("link", { name: "Bad Data" })).toBeNull()
    expect(screen.queryByRole("link", { name: "Bad File" })).toBeNull()
    expect(screen.getByText("Used 1 source")).toBeInTheDocument()

    const safe = screen.getByRole("link", { name: "Good Doc" })
    expect(safe).toHaveAttribute("href", "https://example.com/doc")
  })

  it("omits unsafe thread links on asks_permission answers", () => {
    render(
      <MuseCard
        output={JSON.stringify({
          outcome: "asks_permission",
          note: "Approve in Muse.",
          thread_url: "data:text/html,<svg>",
          account: "acc_1",
          account_label: "research",
          at: "2026-11-18T09:00:00Z",
        })}
      />,
    )

    expect(screen.queryByRole("link", { name: /Open in Muse/i })).toBeNull()
    expect(screen.queryByRole("link", { name: /The thread/i })).toBeNull()
  })
})
