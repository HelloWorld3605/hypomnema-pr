import { TextQuote } from "lucide-react"
import { memo, useCallback, useEffect, useLayoutEffect, useRef } from "react"
import { createPortal } from "react-dom"

import { buttonVariants } from "@/components/ui/button"
import { cn } from "@/lib/utils"

import { isDetachedRange } from "./use-quote-selection"

// Floating Quote button anchored to a DOM Range inside a chat message, after rakazo's
// QuoteSelectionButton (apps/web/src/pages/shell/chat/quote-selection-button.tsx:11-81).

export const QuoteSelectionButton = memo(function QuoteSelectionButton({
  range,
  onQuote,
}: {
  range: Range
  onQuote: () => void
}) {
  const wrapperRef = useRef<HTMLDivElement>(null)
  const buttonRef = useRef<HTMLButtonElement>(null)

  const update = useCallback(() => {
    const wrapper = wrapperRef.current
    if (!wrapper) return
    if (isDetachedRange(range)) {
      wrapper.style.visibility = "hidden"

      return
    }
    const rect = range.getBoundingClientRect()
    const width = buttonRef.current?.offsetWidth ?? 0
    const height = buttonRef.current?.offsetHeight ?? 0
    const pad = 8
    const above = rect.top >= height + pad
    const rawTop = above ? rect.top - pad : rect.bottom + pad
    const maxTop = Math.max(pad, window.innerHeight - pad)
    const minLeft = width / 2 + pad
    const maxLeft = Math.max(minLeft, window.innerWidth - width / 2 - pad)

    wrapper.style.visibility = "visible"
    wrapper.style.top = `${Math.min(Math.max(rawTop, pad), maxTop)}px`
    wrapper.style.left = `${Math.min(Math.max(rect.left + rect.width / 2, minLeft), maxLeft)}px`
    wrapper.style.transform = above ? "translate(-50%, -100%)" : "translate(-50%, 0)"
  }, [range])

  useLayoutEffect(update, [update])

  useEffect(() => {
    window.addEventListener("resize", update)
    // Scroll doesn't bubble — listen on the capture phase to catch any scroller.
    window.addEventListener("scroll", update, { capture: true, passive: true })

    return () => {
      window.removeEventListener("resize", update)
      window.removeEventListener("scroll", update, { capture: true })
    }
  }, [update])

  return createPortal(
    <div
      ref={wrapperRef}
      data-quote-selection
      style={{ visibility: "hidden" }}
      className="fixed z-50"
    >
      <button
        ref={buttonRef}
        type="button"
        data-testid="quote-selection"
        onMouseDown={(event) => {
          // Keep the highlight alive until the click commits the quote.
          event.preventDefault()
          event.stopPropagation()
        }}
        onClick={onQuote}
        className={cn(
          buttonVariants({ variant: "outline", size: "sm" }),
          "bg-popover text-popover-foreground shadow-md hover:bg-accent motion-reduce:transition-none",
        )}
      >
        <TextQuote className="size-3.5" aria-hidden="true" />
        Quote
      </button>
    </div>,
    document.body,
  )
})
