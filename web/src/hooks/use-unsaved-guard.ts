import { useBlocker } from "@tanstack/react-router"
import { useCallback, useEffect, useRef } from "react"

// Unsaved-changes guard using TanStack Router's useBlocker (withResolver + enableBeforeUnload),
// after t3code's history.block navigation guard (MIT, Copyright (c) 2026 T3 Tools Inc.,
// https://github.com/pingdotgg/t3code; apps/web/src/components/ReopenClosedViewShortcut.browser.test.tsx:331).
//
// bypass() lets a synchronous post-save navigate() proceed before React re-renders isDirty=false.

export type UnsavedGuard = {
  open: boolean
  proceed: () => void
  stay: () => void
  bypass: () => void
}

export function useUnsavedGuard(isDirty: boolean): UnsavedGuard {
  const bypassedRef = useRef(false)

  useEffect(() => {
    if (!isDirty) {
      bypassedRef.current = false
    }
  }, [isDirty])

  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => {
      if (!isDirty || bypassedRef.current) return false
      // Same-page hash or search updates keep the editor mounted and never discard unsaved edits.
      if (current.pathname === next.pathname) return false

      return true
    },
    enableBeforeUnload: () => isDirty && !bypassedRef.current,
    disabled: !isDirty,
    withResolver: true,
  })

  const bypass = useCallback(() => {
    bypassedRef.current = true
  }, [])

  const proceed = useCallback(() => {
    if (blocker.status === "blocked") {
      blocker.proceed()
    }
  }, [blocker])

  const stay = useCallback(() => {
    if (blocker.status === "blocked") {
      blocker.reset()
    }
  }, [blocker])

  return {
    open: blocker.status === "blocked",
    proceed,
    stay,
    bypass,
  }
}
