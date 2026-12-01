import { expect, test } from "vitest"

import type { InboxChatDefaults } from "@/api/generated/types.gen"

import { defaultsOf } from "./chats-read-state"

test("defaultsOf falls back to the plain defaults when the server sends no sources", () => {
  const old = { direct: true, group: false, bot: false } as unknown as InboxChatDefaults

  expect(defaultsOf(old, "telegram")).toBe(old)
})
