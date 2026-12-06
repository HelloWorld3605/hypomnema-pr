import { act, fireEvent, render, screen } from "@testing-library/react"
import { useRef } from "react"
import { afterEach, expect, test, vi } from "vitest"

import { QuoteSelectionButton } from "./quote-selection-button"
import { formatQuotedSelection } from "./use-composer-triggers"
import { useQuoteSelection } from "./use-quote-selection"

function Harness({
  onQuote,
  enabled = true,
}: {
  onQuote: (quoted: string) => void
  enabled?: boolean
}) {
  const ref = useRef<HTMLDivElement>(null)
  const quote = useQuoteSelection(ref, enabled)

  return (
    <div ref={ref}>
      <div data-quote-message data-testid="msg-1">
        <p>First reply paragraph with details.</p>
      </div>
      <div data-quote-message data-testid="msg-2">
        <p>Second reply paragraph.</p>
      </div>
      <div data-testid="chrome">Copy timestamp</div>
      {quote.selection && (
        <QuoteSelectionButton
          range={quote.selection.range}
          onQuote={() => {
            const text = formatQuotedSelection(quote.selection!.text)
            quote.clear()
            onQuote(text)
          }}
        />
      )}
    </div>
  )
}

function selectText(startNode: Node, startOffset: number, endNode: Node, endOffset: number) {
  const range = document.createRange()
  range.setStart(startNode, startOffset)
  range.setEnd(endNode, endOffset)
  const sel = window.getSelection()!
  sel.removeAllRanges()
  sel.addRange(range)
  act(() => {
    document.dispatchEvent(new Event("selectionchange"))
  })
}

const origGetBoundingClientRect = Range.prototype.getBoundingClientRect

afterEach(() => {
  window.getSelection()?.removeAllRanges()
  Range.prototype.getBoundingClientRect = origGetBoundingClientRect
})

test("shows floating Quote button for highlighted message text and inserts blockquote on click", () => {
  Range.prototype.getBoundingClientRect = () =>
    ({
      top: 120,
      bottom: 140,
      left: 80,
      right: 200,
      width: 120,
      height: 20,
      x: 80,
      y: 120,
      toJSON: () => ({}),
    }) as DOMRect

  const onQuote = vi.fn<(quoted: string) => void>()
  render(<Harness onQuote={onQuote} />)

  const textNode = screen.getByTestId("msg-1").querySelector("p")!.firstChild!
  selectText(textNode, 0, textNode, 11)

  const button = screen.getByTestId("quote-selection")
  expect(button).toHaveTextContent("Quote")

  // MouseDown prevents default so the browser highlight stays alive until click.
  const down = fireEvent.mouseDown(button)
  expect(down).toBe(false)

  fireEvent.click(button)
  expect(onQuote).toHaveBeenCalledWith("> First reply")
  expect(screen.queryByTestId("quote-selection")).not.toBeInTheDocument()
})

test("does not show Quote button for chrome or cross-message selections", () => {
  const onQuote = vi.fn<(quoted: string) => void>()
  render(<Harness onQuote={onQuote} />)

  const chromeNode = screen.getByTestId("chrome").firstChild!
  selectText(chromeNode, 0, chromeNode, 4)
  expect(screen.queryByTestId("quote-selection")).not.toBeInTheDocument()

  const first = screen.getByTestId("msg-1").querySelector("p")!.firstChild!
  const second = screen.getByTestId("msg-2").querySelector("p")!.firstChild!
  selectText(first, 0, second, 6)
  expect(screen.queryByTestId("quote-selection")).not.toBeInTheDocument()
})
