import { afterEach, describe, expect, it, vi } from "vitest"

import {
  formatAccountLabel,
  getPrivacyMask,
  maskEmail,
  maskIdentifier,
  setPrivacyMask,
  subscribePrivacyMask,
} from "./privacy"

afterEach(() => {
  window.localStorage.clear()
})

describe("maskEmail", () => {
  it("masks local part and domain while preserving the TLD", () => {
    expect(maskEmail("alice@example.com")).toBe("al***@ex***.com")
    expect(maskEmail("luqman.hakim@gmail.com")).toBe("lu***@gm***.com")
  })

  it("handles short local parts and domains", () => {
    expect(maskEmail("ab@io.dev")).toBe("a***@i***.dev")
    expect(maskEmail("a@b.co")).toBe("a***@b***.co")
  })

  it("masks emails embedded inside other text", () => {
    expect(maskEmail("Work (alice@example.com)")).toBe("Work (al***@ex***.com)")
  })

  it("is idempotent when called on an already-masked email", () => {
    const once = maskEmail("alice@example.com")
    expect(maskEmail(once)).toBe(once)
  })

  it("returns empty string for null or undefined", () => {
    expect(maskEmail(null)).toBe("")
    expect(maskEmail(undefined)).toBe("")
  })
})

describe("maskIdentifier", () => {
  it("masks email identifiers via maskEmail", () => {
    expect(maskIdentifier("alice@example.com")).toBe("al***@ex***.com")
  })

  it("masks non-email identifiers and stays idempotent", () => {
    expect(maskIdentifier("work-pro")).toBe("wo***")
    expect(maskIdentifier("ab")).toBe("a***")
    expect(maskIdentifier("wo***")).toBe("wo***")
  })
})

describe("formatAccountLabel", () => {
  it("returns raw text when masking is off and masked text when on", () => {
    expect(formatAccountLabel("alice@example.com", false)).toBe("alice@example.com")
    expect(formatAccountLabel("alice@example.com", true)).toBe("al***@ex***.com")
    expect(formatAccountLabel(undefined, true)).toBe("")
  })
})

describe("privacy mask persistence", () => {
  it("persists to localStorage and notifies subscribers on updates and storage events", () => {
    const listener = vi.fn<() => void>()
    const unsubscribe = subscribePrivacyMask(listener)

    expect(getPrivacyMask()).toBe(false)

    setPrivacyMask(true)
    expect(getPrivacyMask()).toBe(true)
    expect(window.localStorage.getItem("hypomnema:mask-accounts")).toBe("true")
    expect(listener).toHaveBeenCalledTimes(1)

    window.localStorage.setItem("hypomnema:mask-accounts", "false")
    window.dispatchEvent(new StorageEvent("storage", { key: "hypomnema:mask-accounts" }))
    expect(getPrivacyMask()).toBe(false)
    expect(listener).toHaveBeenCalledTimes(2)

    unsubscribe()
  })
})
