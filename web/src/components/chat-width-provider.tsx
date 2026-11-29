import {
  createContext,
  useContext,
  useEffect,
  useLayoutEffect,
  useState,
  type ReactNode,
} from "react"

type ChatWidth = "comfortable" | "wide" | "full"

const storageKey = "chat-width"
const ChatWidthContext = createContext<
  { width: ChatWidth; setWidth: (width: ChatWidth) => void } | undefined
>(undefined)

function readWidth(): ChatWidth {
  const stored = localStorage.getItem(storageKey)
  return stored === "wide" || stored === "full" ? stored : "comfortable"
}

// Like the theme, the width applies to the whole page and follows local storage in other tabs.
export function ChatWidthProvider({ children }: { children: ReactNode }) {
  const [width, setWidthState] = useState(readWidth)

  useLayoutEffect(() => {
    document.documentElement.dataset.chatWidth = width
  }, [width])

  useEffect(() => {
    function onStorage(event: StorageEvent) {
      if (event.storageArea === localStorage && (event.key === storageKey || event.key === null)) {
        setWidthState(readWidth())
      }
    }

    window.addEventListener("storage", onStorage)
    return () => window.removeEventListener("storage", onStorage)
  }, [])

  function setWidth(nextWidth: ChatWidth) {
    localStorage.setItem(storageKey, nextWidth)
    setWidthState(nextWidth)
  }

  return (
    <ChatWidthContext.Provider value={{ width, setWidth }}>{children}</ChatWidthContext.Provider>
  )
}

// oxlint-disable-next-line react/only-export-components -- Keep the hook with its provider, as in theme-provider.tsx.
export function useChatWidth() {
  const context = useContext(ChatWidthContext)
  if (!context) throw new Error("useChatWidth must be used within a ChatWidthProvider")
  return context
}
