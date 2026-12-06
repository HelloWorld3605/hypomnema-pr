// handoffApprovalFocus hands focus to the next pending approval/grant card or the composer before a card unmounts,
// so keyboard focus never drops to document.body (OpenMausBot PanelShell.tsx:59-63).
export function handoffApprovalFocus(leaving: HTMLElement) {
  const cards = Array.from(document.querySelectorAll<HTMLElement>("[data-approval-card]"))
  const idx = cards.indexOf(leaving)
  const sibling = (idx >= 0 ? (cards[idx + 1] ?? cards[idx - 1]) : undefined) ?? null
  const nextButton = sibling?.querySelector<HTMLButtonElement>("button:not(:disabled)")
  if (nextButton) {
    nextButton.focus()

    return
  }
  const composer = document.querySelector<HTMLTextAreaElement>(
    'textarea[aria-label="Message"]:not(:disabled)',
  )
  composer?.focus()
}
