// What a sign-in dialog works out about its view of the owner's tab (issue #1536): who controls it, as the owner sees
// it, and the line that names the paste key.

// OwnerControl is how control of the owner's tab stands in a sign-in's view: connecting, only watching, a take on its
// way, his, a take that was not given, or control that went back without his hand back; had says the owner held the
// tab last, across a reconnect.
export type OwnerControl = {
  state: "connecting" | "watching" | "taking" | "you" | "refused" | "lost"
  had: boolean
}

// ControlEvent is what the view saw: the control plane said who controls ("you", "agent"), the WebSocket closed, a
// take was sent or could not be, or the owner handed control back.
export type ControlEvent = "you" | "agent" | "disconnected" | "take" | "unsent" | "handBack"

// nextControl is how control stands after an event. A take answered by the agent's control was refused, and control
// that goes back to the agent while the owner held it, a reconnect between, was lost; both stay said until he has
// control again. Learned from OpenMausBot's BrowserPanel.tsx, which tracks its take's status and a hold that went
// back (onControl, takeStatus); the words are this dialog's.
export function nextControl(now: OwnerControl, event: ControlEvent): OwnerControl {
  switch (event) {
    case "you":
      return { state: "you", had: true }
    case "agent":
      if (now.state === "taking") return { state: "refused", had: false }
      if (now.had) return { state: "lost", had: false }
      if (now.state === "refused" || now.state === "lost") return now

      return { state: "watching", had: false }
    case "disconnected":
      // A take still unanswered stays asked: the reconnect's answer is its answer (issue #1558).
      if (now.state === "taking") return now

      return { ...now, state: "connecting" }
    case "take":
      return { ...now, state: "taking" }
    case "unsent":
      return { ...now, state: "refused" }
    case "handBack":
      return { ...now, had: false }
  }
}

// pasteHint names the paste key of the owner's device, as linkedin-mcp-server's viewer does while the page is live
// (login_app/viewer.html, PASTE_HINT and MAC).
export function pasteHint(platform: string) {
  return `${/mac|iphone|ipad/i.test(platform) ? "⌘V" : "Ctrl+V"} pastes`
}
