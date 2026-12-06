import { useQueryClient } from "@tanstack/react-query"
import { useCallback, useEffect, useReducer, useRef, useState } from "react"

import "@/api/client"
import { getChatQueryKey, listChatsQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import { listChatMessages, streamChat } from "@/api/generated/sdk.gen"
import type {
  Chat,
  ChatContextUsage,
  ChatDelta,
  ChatMessage,
  ChatState,
  ChatToolActivity,
  QueuedChatMessageList,
} from "@/api/generated/types.gen"
import { checkSession } from "@/features/auth/session"
import { formatLiveToolPhrase, noteChatLiveStep } from "@/features/shell/sidebar-working-step-state"
import { type ConnectionState, useCalmConnectionState } from "@/lib/calm-connection"
import { everyCall } from "@/lib/query-keys"
import {
  createReconnectBackoff,
  isAuthFailure,
  isBrowserOnline,
  waitForReconnect,
} from "@/lib/reconnect-backoff"

import { chatReducer, emptyChat, type ChatAction } from "./chat-state"

// page is how many messages one read of older history brings (OpenMausBot's MESSAGE_PAGE_SIZE, Orca's history pages).
const page = 200
// first is how many the chat opens on (issue #1129): its newest, which fill the screen, so a long chat on a slow link
// shows in under a second (200 of a Bot's chat, mostly tool results, are 41 to 60 KB gzipped, 50 about 16 KB); the
// older ones come a page at a time as the reader scrolls up.
const first = 50
// relistAfter gathers the lines that come close together into one new read of the lists of chats.
const relistAfter = 1000
// newest is a seq above every message, to read a chat from its end.
const newest = Number.MAX_SAFE_INTEGER

// useChatStream follows a chat from GET /chats/{id}/stream: its kept messages, then pi's live frames. Uses bounded
// exponential backoff with jitter and navigator.onLine awareness (issue #2210; OpenClaw) and hides brief reconnect
// drops behind a calm grace window (Orca's calm-connection-state.ts) while surfacing sustained outages, offline
// state, and auth failures cleanly. Remount (key) to switch chats.
//
// A chat is read from its end (issue #502), as OpenMausBot's message-history.ts and use-transcript.ts read theirs:
// the newest page first, then the stream from the newest seq it read; loadEarlier brings the page before the
// oldest message read.
export function useChatStream(chatId: string) {
  const [view, dispatch] = useReducer(chatReducer, emptyChat)
  const [loadingEarlier, setLoadingEarlier] = useState(false)
  const [conn, setConn] = useState<{ state: ConnectionState; lastConnectedAt: number | null }>({
    state: "connecting",
    lastConnectedAt: null,
  })
  const before = useRef<number | undefined>(undefined)
  const queryClient = useQueryClient()

  const presented = useCalmConnectionState(conn.state, conn.lastConnectedAt)
  const calmReconnecting =
    presented === "reconnecting" || presented === "offline" || presented === "auth-failed"

  useEffect(() => {
    dispatch({ type: "connection", reconnecting: calmReconnecting })
  }, [calmReconnecting])

  useEffect(() => {
    const controller = new AbortController()
    const backoff = createReconnectBackoff()
    let after = 0
    // read says the newest page was read, after which only the stream is opened again.
    let read = false

    const setConnection = (next: ConnectionState) => {
      if (controller.signal.aborted) return
      setConn((prev) => {
        if (prev.state === next) return prev
        const lastConnectedAt = next === "connected" ? Date.now() : prev.lastConnectedAt
        return { state: next, lastConnectedAt }
      })
    }

    const onOffline = () => setConnection("offline")
    const onOnline = () => {
      backoff.reset()
      setConnection("reconnecting")
    }
    window.addEventListener("offline", onOffline)
    window.addEventListener("online", onOnline)

    if (!isBrowserOnline()) setConnection("offline")

    // A line of the owner or the Bot changes the chat's last line, which the sidebar's row of its Bot shows (issue
    // #471): the lists of chats are read again, once for lines that come close together.
    let relist: ReturnType<typeof setTimeout> | undefined
    const lined = () => {
      if (relist) return
      relist = setTimeout(() => {
        relist = undefined
        void queryClient.invalidateQueries({ queryKey: everyCall(listChatsQueryKey()) })
      }, relistAfter)
    }

    const frame = (event: string | undefined, data: unknown): ChatAction | null => {
      switch (event) {
        case "message":
          return { type: "message", message: data as ChatMessage }
        case "reset":
          return { type: "reset" }
        case "delta":
          return { type: "delta", delta: data as ChatDelta }
        case "tool":
          return { type: "tool", activity: data as ChatToolActivity }
        case "state":
          return { type: "state", working: (data as ChatState).working }
        case "queue":
          return { type: "queue", items: (data as QueuedChatMessageList).items }
        default:
          return null
      }
    }

    async function follow() {
      while (!controller.signal.aborted) {
        let authFailed = false

        try {
          if (!read) {
            const { data } = await listChatMessages({
              path: { chat_id: chatId },
              query: { before: newest, limit: first },
              signal: controller.signal,
            })
            after = data.next_after
            before.current = data.next_before
            read = true
            dispatch({ type: "history", messages: data.data, earlier: data.has_more })
          }

          const { stream } = await streamChat({
            path: { chat_id: chatId },
            query: { after },
            signal: controller.signal,
            sseMaxRetryAttempts: 1,
            onSseError: (err) => {
              if (controller.signal.aborted) return
              if (isAuthFailure(err)) {
                authFailed = true
                setConnection("auth-failed")
                void checkSession()
              } else {
                setConnection(isBrowserOnline() ? "reconnecting" : "offline")
              }
            },
            onSseEvent: (e) => {
              backoff.reset()
              setConnection("connected")
              if (e.event === "usage") {
                const usage = e.data as unknown as ChatContextUsage
                queryClient.setQueryData<Chat>(
                  getChatQueryKey({ path: { chat_id: chatId } }),
                  (c) => (c ? { ...c, context_usage: usage } : c),
                )
                return
              }
              const action = frame(e.event, e.data)
              if (!action) return
              if (action.type === "message") {
                after = Math.max(after, action.message.seq)
                if (action.message.role === "owner" || action.message.role === "coordinator")
                  lined()
              } else if (action.type === "tool") {
                noteChatLiveStep(
                  chatId,
                  action.activity.phase === "start"
                    ? formatLiveToolPhrase(action.activity.name ?? "tool", action.activity.args)
                    : undefined,
                )
              } else if (action.type === "delta") {
                noteChatLiveStep(
                  chatId,
                  action.delta.kind === "thinking" ? "Thinking…" : "Replying…",
                )
              } else if (action.type === "state" && !action.working) {
                noteChatLiveStep(chatId, undefined)
              }
              dispatch(action)
            },
          })

          for await (const _ of stream) {
            // Frames are handled in onSseEvent, where their names are known.
          }
        } catch (err) {
          if (!controller.signal.aborted && isAuthFailure(err)) {
            authFailed = true
            setConnection("auth-failed")
            void checkSession()
          }
        }

        if (controller.signal.aborted || authFailed) break

        setConnection(isBrowserOnline() ? "reconnecting" : "offline")
        const proceed = await waitForReconnect(backoff.nextDelayMs(), controller.signal)
        if (!proceed) break
      }
    }

    void follow()

    return () => {
      window.removeEventListener("offline", onOffline)
      window.removeEventListener("online", onOnline)
      controller.abort()
      clearTimeout(relist)
      noteChatLiveStep(chatId, undefined)
    }
  }, [chatId, queryClient])

  const loadEarlier = useCallback(async () => {
    if (before.current === undefined || loadingEarlier) return
    setLoadingEarlier(true)

    try {
      const { data } = await listChatMessages({
        path: { chat_id: chatId },
        query: { before: before.current, limit: page },
      })
      before.current = data.next_before ?? before.current
      dispatch({ type: "history", messages: data.data, earlier: data.has_more })
    } catch {
      // The button stays, to try again.
    } finally {
      setLoadingEarlier(false)
    }
  }, [chatId, loadingEarlier])

  return { view, loadEarlier, loadingEarlier }
}
