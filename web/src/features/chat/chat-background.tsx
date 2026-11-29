import { useQuery } from "@tanstack/react-query"
import { useLayoutEffect, useRef, useState, useSyncExternalStore } from "react"

import { readChatBackgroundOpacity } from "./chat-background-contrast"
import { chatBackgroundOf, useChatBackgroundOptions } from "./chat-background-preference"

const accessibility =
  "(forced-colors: active), (prefers-contrast: more), (prefers-reduced-transparency: reduce)"

function subscribe(notify: () => void) {
  const media = window.matchMedia(accessibility)
  media.addEventListener("change", notify)

  return () => media.removeEventListener("change", notify)
}

function prefersPlainSurface() {
  return window.matchMedia(accessibility).matches
}

// The image covers the chat surface outside its scrolling transcript. Other panes keep their own surface.
export function ChatBackground() {
  const preference = useQuery(useChatBackgroundOptions())
  const choice = chatBackgroundOf(preference.isError ? undefined : preference.data?.id)
  const plain = useSyncExternalStore(subscribe, prefersPlainSurface)
  if (choice.id === "none" || plain) return null

  return <BackgroundImage key={choice.id} src={`/chat-backgrounds/${choice.id}.webp`} />
}

function BackgroundImage({ src }: { src: string }) {
  const ref = useRef<HTMLImageElement>(null)
  const [state, setState] = useState<"loading" | "loaded" | "failed">("loading")

  useLayoutEffect(() => {
    const image = ref.current
    const surface = image?.parentElement
    if (!image || !surface || state !== "loaded") return

    const update = () => {
      image.style.opacity = String(readChatBackgroundOpacity(surface))
    }
    update()
    // ThemeProvider puts the resolved mode on the document root, including changes to System mode.
    const observer = new MutationObserver(update)
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] })

    return () => observer.disconnect()
  }, [state])

  if (state === "failed") return null

  return (
    <img
      ref={ref}
      data-chat-background
      data-loaded={state === "loaded" || undefined}
      className="pointer-events-none invisible absolute inset-0 -z-10 size-full object-cover data-loaded:visible"
      src={src}
      alt=""
      aria-hidden="true"
      draggable={false}
      onLoad={() => setState("loaded")}
      onError={() => setState("failed")}
    />
  )
}
