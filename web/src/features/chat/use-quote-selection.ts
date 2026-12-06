import { useCallback, useEffect, useState, type RefObject } from "react"

// Selection-to-message resolution for QuoteSelectionButton, after rakazo's quote-selection.ts
// (apps/web/src/lib/chat/quote-selection.ts:11-62).

export function isDetachedRange(range: Range): boolean {
  return range.collapsed || !document.contains(range.commonAncestorContainer)
}

// The last text node a range actually covers, so a triple-click whose endContainer lands at offset 0
// of the next block still resolves to the selected message (rakazo quote-selection.ts:36-57).
function lastSelectedText(range: Range): Node {
  const { endContainer, endOffset, commonAncestorContainer } = range
  if (endContainer.nodeType === Node.TEXT_NODE && endOffset > 0) return endContainer
  const walker = document.createTreeWalker(commonAncestorContainer, NodeFilter.SHOW_TEXT)
  const after = endContainer.nodeType === Node.TEXT_NODE ? null : endContainer.childNodes[endOffset]
  if (after) {
    walker.currentNode = after
  } else if (endContainer.nodeType === Node.TEXT_NODE) {
    walker.currentNode = endContainer
  } else {
    let last: Node = endContainer
    while (last.lastChild) last = last.lastChild
    if (last.nodeType === Node.TEXT_NODE && last.textContent?.trim()) return last
    walker.currentNode = last
  }
  for (let node = walker.previousNode(); node; node = walker.previousNode()) {
    if (!range.intersectsNode(node)) break
    if (node.textContent?.trim()) return node
  }

  return endContainer
}

function closestQuoteMessage(node: Node | null): HTMLElement | null {
  if (!node) return null
  const el = node instanceof HTMLElement ? node : node.parentElement

  return el?.closest<HTMLElement>("[data-quote-message]") ?? null
}

export function useQuoteSelection(
  containerRef: RefObject<HTMLElement | null>,
  enabled: boolean,
): {
  selection: { range: Range; text: string } | null
  clear: () => void
} {
  const [selection, setSelection] = useState<{ range: Range; text: string } | null>(null)

  const clear = useCallback(() => {
    setSelection(null)
    window.getSelection()?.removeAllRanges()
  }, [])

  useEffect(() => {
    if (!enabled) return

    const sync = () => {
      const container = containerRef.current
      const sel = window.getSelection()
      if (!container || !sel || sel.isCollapsed || sel.rangeCount === 0) {
        setSelection(null)

        return
      }
      const range = sel.getRangeAt(0)
      const text = sel.toString().trim()
      if (!text || isDetachedRange(range)) {
        setSelection(null)

        return
      }
      const startRegion = closestQuoteMessage(range.startContainer)
      const endRegion = closestQuoteMessage(lastSelectedText(range))
      if (!startRegion || startRegion !== endRegion || !container.contains(startRegion)) {
        setSelection(null)

        return
      }
      setSelection({ range: range.cloneRange(), text })
    }

    document.addEventListener("selectionchange", sync)

    return () => {
      document.removeEventListener("selectionchange", sync)
    }
  }, [containerRef, enabled])

  return { selection: enabled ? selection : null, clear }
}
