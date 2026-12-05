// The web client's service worker (issue #1047). It shows Web Push notifications and opens their page on a click;
// it handles no fetch and caches nothing, so the app loads as it would without it. Hand-written, as the owner's
// Second Bite's sw.js and OpenClaw's ui/public/sw.js are, and served at the root so its scope is the whole app.

/* global self, clients */

// Take control promptly on worker updates (Coder serviceWorker.ts:18,22; OpenClaw ui/public/sw.js:395,401).
self.addEventListener("install", () => {
  self.skipWaiting()
})

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim())
})

// sameOriginTarget resolves raw against this origin and falls back to "/" for invalid or cross-origin URLs.
function sameOriginTarget(raw) {
  try {
    const url = new URL(raw || "/", self.location.origin)
    if (url.origin === self.location.origin) return url
  } catch {
    // An address that does not parse falls back to the app root.
  }

  return new URL("/", self.location.origin)
}

// A push is a Declarative Web Push message ({web_push: 8030, notification: {title, body, navigate, tag}}), which
// Safari shows by itself; this shows it in the browsers that hand it here, as Coder's serviceWorker.ts does. Safari
// shows the declarative notification when this handler shows none (WebKit's "Meet Declarative Web Push"), so the
// chat in view is not hidden there; the design keeps the declarative form so a push shows even when the worker does
// not run (issue #1047).
self.addEventListener("push", (event) => {
  if (!event.data) return

  let notification
  try {
    notification = event.data.json().notification
  } catch {
    return
  }
  if (!notification || !notification.title) return

  const target = sameOriginTarget(notification.navigate)

  event.waitUntil(
    clients.matchAll({ type: "window", includeUncontrolled: true }).then(async (windows) => {
      // A push for the chat the owner is reading is not shown (Coder, serviceWorker.ts:25-79); any other page's is,
      // the test push that opens Settings included. Ask active windows via where() so SPA navigation is reflected.
      let looking = false
      if (target.pathname.startsWith("/chats/")) {
        const active = windows.filter((w) => w.visibilityState === "visible" && w.focused)
        const urls = await Promise.all(active.map((w) => where(w)))
        looking = urls.some((url) => url.pathname === target.pathname)
      }
      if (looking) return undefined

      return self.registration.showNotification(notification.title, {
        body: notification.body || "",
        tag: notification.tag,
        icon: "/icon-192x192.png",
        badge: "/favicon-32x32.png",
        // The hash opens a part of the page in view, as the test push opens General at Notifications (#1377).
        data: { url: target.pathname + target.search + target.hash },
        navigate: target.href,
      })
    }),
  )
})

// A click focuses a window already on the page, else takes an open window of the app there, else opens one, as all
// four references do (Coder's serviceWorker.ts:141-158, OpenClaw's sw.js:654-725). A window on the page is brought
// forward as it is, as Coder's is, so a chat keeps what is open in it (?task=) and what is typed there. A push for a
// part of a page, as the test push for General's #notifications (issue #1377), asks that window to show the part
// itself, so it is not loaded again and an edit in it stays; a window that does not answer is taken to the address,
// as OpenClaw takes the tab it reuses.
//
// Which page a window is on is asked of the window: a window that went to its page inside the app may still give
// its first address as WindowClient.url in Chromium ("Client.url can lag SPA history", OpenClaw's sw.js:698), which
// took another tab to a chat open in this one, and loaded General again on the second click (issue #1393). A window
// that does not answer is taken at its WindowClient.url.
self.addEventListener("notificationclick", (event) => {
  event.notification.close()

  const target = sameOriginTarget(event.notification.data?.url)

  event.waitUntil(
    clients
      .matchAll({ type: "window", includeUncontrolled: true })
      .then((windows) => Promise.all(windows.map((w) => where(w).then((url) => ({ w, url })))))
      .then((windows) => {
        const same = windows.find(({ url }) => url.pathname === target.pathname)?.w
        if (same && !target.hash) return same.focus()
        if (same) {
          const focused = same.focus().catch(() => same)

          return show(same, target).then((shown) =>
            shown
              ? focused
              : same
                  .navigate(target.href)
                  .then((w) => (w ?? same).focus())
                  .catch(() => clients.openWindow(target.href)),
          )
        }

        const open = windows.find(({ url }) => url.origin === target.origin)?.w
        if (open) {
          return open
            .navigate(target.href)
            .then((w) => (w ?? open).focus())
            .catch(() => clients.openWindow(target.href))
        }

        return clients.openWindow(target.href)
      }),
  )
})

// where is the address of the page a window is on, which the page tells (web/src/features/notifications/push.ts),
// else its WindowClient.url.
function where(client) {
  return ask(client, { type: "where" }).then((answer) => {
    try {
      if (typeof answer === "string") return new URL(answer, self.location.origin)
    } catch {
      // An address that does not parse is not taken.
    }

    return new URL(client.url)
  })
}

// show asks a window to show the part of its page a push is for, and says whether it answered.
function show(client, target) {
  return ask(client, { type: "show", url: target.pathname + target.search + target.hash }).then(
    (answer) => answer !== undefined,
  )
}

// ask sends a window a message and gives its answer: the page answers at once through the port it is given
// (web/src/features/notifications/push.ts), as OpenClaw's worker and its pages answer each other through theirs
// (sw.js:52, ui/src/main.runtime.ts:85-92). A page that has not answered within a second is taken as one that
// cannot, and gives undefined.
function ask(client, message) {
  return new Promise((resolve) => {
    const { port1, port2 } = new MessageChannel()
    const late = setTimeout(() => resolve(undefined), 1000)
    port1.onmessage = (event) => {
      clearTimeout(late)
      resolve(event.data)
    }
    try {
      client.postMessage(message, [port2])
    } catch {
      clearTimeout(late)
      resolve(undefined)
    }
  })
}

// The push service changed the subscription's keys (after an iOS reinstall, for one): the new one is kept, so pushes
// are encrypted to the keys the browser holds, as Coder's pushsubscriptionchange handler does.
self.addEventListener("pushsubscriptionchange", (event) => {
  event.waitUntil(
    (async () => {
      const old = event.oldSubscription
      const key =
        event.newSubscription?.options.applicationServerKey ?? old?.options.applicationServerKey
      if (!old || !key) return

      const subscription =
        event.newSubscription ??
        (await self.registration.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: key,
        }))
      const json = subscription.toJSON()
      if (!json.endpoint || !json.keys) return

      // The control plane renews the existing device in place, provided the old endpoint is still registered.
      await fetch("/api/v1/push/subscriptions", {
        method: "PUT",
        credentials: "include",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          endpoint: json.endpoint,
          keys: { p256dh: json.keys.p256dh, auth: json.keys.auth },
          previous_endpoint: old.endpoint,
        }),
      })
    })(),
  )
})
