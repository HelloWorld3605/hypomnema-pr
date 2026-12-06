import { Archive, CircleAlert, Paperclip, X } from "lucide-react"
import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react"

import type { ChatAttachment } from "@/api/generated/types.gen"
import { Alert, AlertAction, AlertDescription } from "@/components/ui/alert"
import { Button, buttonVariants } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { cn } from "@/lib/utils"

import { AttachmentStrip } from "./attachment-strip"
import type { Attachments } from "./attachments"
import { ComposerSkillChip, ComposerTriggerMenu } from "./composer-mentions"
import { clearDraft, readDraft, saveDrafts, writeDraft } from "./drafts"
import { removeStashedPrompt, stashPrompt, takeStashedPrompt, usePromptStash } from "./prompt-stash"
import { PromptStashPopover } from "./prompt-stash-popover"
import { recall, type Walk } from "./recall"
import {
  serializeComposerMessage,
  useComposerTriggers,
  type ComposerMentionOption,
  type ComposerSkillOption,
} from "./use-composer-triggers"

function uploadedFiles(items: Attachments["items"]): ChatAttachment[] {
  return items
    .filter((item) => item.state === "done")
    .map((item) => ({
      name: item.name,
      path: item.path,
      size: item.size,
      ...(item.type && { type: item.type }),
    }))
}

// The message box, after t3code's composer (MIT, Copyright (c) 2026 T3 Tools Inc.,
// https://github.com/pingdotgg/t3code): chat/ComposerSurface.tsx for the raised card with its glass and outline,
// chat/ChatComposer.tsx for the body and footer, chat/ComposerPrimaryActions.tsx for the round Send and Stop.
// Enter sends and Shift+Enter breaks the line, never while an input method composes, so Vietnamese with Telex
// is not sent half typed. While pi works and the box is empty, Stop takes Send's place; a message sent then
// reaches pi as a follow-up. The box empties as the message leaves, which the chat shows at once; a send that fails
// puts the text back to be sent again and says why above the box (t3code's ChatView send path and
// ThreadErrorBanner.tsx).
//
// Files are attached (issue #343; on the New chat page too, issue #357) with the paperclip, by pasting them or by
// dropping them on the chat, as t3code's composer takes them (useComposerAttachmentIntake.ts): each is a chip above the box while it
// uploads, and Send waits for the uploads, then sends the text with the files (useComposerSend.ts). A file that is
// refused, or was not uploaded, is said above the box.
//
// controls sit in the footer left of Send, as t3code's footer holds its model and effort pickers (issue #369).
//
// What is written, with the files that are up, is kept as the chat's draft (issue #433, drafts.ts) and is there
// again when the owner comes back to the chat or reloads; it goes when it is sent. ↑ in the empty box brings back
// what this chat sent, newest first, and ↓ goes back to the empty box (recall.ts).
//
// An Inbox item's comments write with it too (issue #1143): placeholder and submit name what writing there does,
// "Hand to Hypo", and Send is then a button with those words.
export function Composer({
  onSend,
  onSendingChange,
  ready,
  onStop,
  working,
  disabled,
  botName,
  attachments,
  controls,
  draft,
  sent,
  put,
  skills,
  mentions,
  placeholder,
  submit,
}: {
  onSend: (text: string, files: ChatAttachment[]) => Promise<unknown>
  // The Inbox keeps the outgoing files in their folder until the send settles.
  onSendingChange?: (sending: boolean) => void
  // ready is what the message waits for before it leaves the box and the draft, such as a new chat's Bots (issue
  // #1055); a refusal leaves it there and says why.
  ready?: () => Promise<unknown>
  onStop: () => void
  working: boolean
  disabled?: boolean
  // botName is what the Bot the message goes to is called: its name, not its id (issue #466).
  botName: string
  // attachments are the files of the message; without them the composer takes none.
  attachments?: Attachments
  // controls are what the message is sent with: the chat's model and effort.
  controls?: ReactNode
  // draft is where the draft is kept, with the chat and Bot of a chat not made yet; without it none is.
  draft?: { key: string; chat?: string; bot?: string }
  // sent are the texts this chat sent, newest first, which ↑ brings back.
  sent?: readonly string[]
  // put is a text to put in the box, once for each at: a queued message taken back to edit (issue #497, Omnigent's
  // Edit). It goes after what is typed already.
  put?: { text: string; at: number }
  // skills are the `/` slash-picker options; without them `/` does not open a menu.
  skills?: readonly ComposerSkillOption[]
  // mentions are the `@` mention-picker options (Bots and Routines).
  mentions?: readonly ComposerMentionOption[]
  // placeholder is what the empty box says, in place of the chat's.
  placeholder?: string
  // submit is the words of the send button, in place of the round arrow.
  submit?: string
}) {
  const [text, setText] = useState(() => (draft ? readDraft(draft.key).text : ""))
  const [sending, setSending] = useState(false)
  // waiting: the message waits for ready, still in the box, which is not changed meanwhile.
  const [waiting, setWaiting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const picker = useRef<HTMLInputElement>(null)
  const box = useRef<HTMLTextAreaElement>(null)
  const actionFocused = useRef(false)
  const prevStop = useRef<boolean | null>(null)
  const walk = useRef<Walk>(null)
  // caret is where the caret goes once a message brought back is in the box.
  const caret = useRef<number | null>(null)
  const files = attachments?.items.length ?? 0
  const key = draft?.key
  const chat = draft?.chat
  const draftBot = draft?.bot
  const items = attachments?.items

  // The box's text as the draft keeps it.
  function type(next: string) {
    setText(next)
    if (key)
      writeDraft(key, { text: next, ...(chat && { chat }), ...(draftBot && { bot: draftBot }) })
  }

  const triggers = useComposerTriggers({
    text,
    skills,
    mentions,
    onTextChange: (next, nextCaret) => {
      walk.current = null
      caret.current = nextCaret
      type(next)
      box.current?.focus()
    },
  })

  // The files that are up are the draft's; those uploading or not uploaded are not kept. While a message is sent its
  // files are not: they go with it, and come back into the draft if it is not sent.
  useEffect(() => {
    if (!key || !items || sending) return
    writeDraft(key, {
      files: uploadedFiles(items),
      ...(chat && { chat }),
      ...(draftBot && { bot: draftBot }),
    })
  }, [key, items, chat, draftBot, sending])

  // The draft is saved as the composer goes, to another chat or page.
  useEffect(() => saveDrafts, [])

  const putAt = put?.at
  const putText = put?.text
  useEffect(() => {
    if (putAt === undefined || putText === undefined) return
    const typed = box.current?.value ?? ""
    const next = typed.trim() === "" ? putText : `${typed}\n\n${putText}`
    type(next)
    caret.current = next.length
    box.current?.focus()
    // type is the same function each render for what it does; the text is put once for each at.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [putAt])

  useLayoutEffect(() => {
    const at = caret.current
    if (at === null || !box.current) return
    caret.current = null
    box.current.setSelectionRange(at, at)
  })

  async function send() {
    const message = serializeComposerMessage(text, triggers.selectedSkill)
    if ((!message && files === 0) || sending) return

    // If Send held focus when activated, move focus back to the box before the button disables or swaps to Stop.
    if (actionFocused.current) {
      actionFocused.current = false
      box.current?.focus()
    }

    setSending(true)
    setError(null)
    if (ready) {
      setWaiting(true)
      try {
        await ready()
      } catch (err) {
        setError(`Not sent: ${errorText(err)}`)
        setSending(false)

        return
      } finally {
        setWaiting(false)
      }
    }
    attachments?.dismiss()
    walk.current = null
    triggers.reset()
    setText("")
    // The draft goes as the message is sent, not once the send has ended, which on the New chat page is after the
    // chat's page has opened: a page going meanwhile would keep the sent message's files as the next draft (issue
    // #1080). As t3code's useComposerSend clears the draft's content before it dispatches the message, and
    // assistant-ui's composer detaches its text and attachments at send. What is typed meanwhile is the next draft.
    if (key) clearDraft(key)

    onSendingChange?.(true)
    try {
      const files = attachments ? await attachments.draft.ready() : []
      await onSend(message, files)
      attachments?.draft.clear()
    } catch (err) {
      // A send whose answer was lost may have reached the server, and a page that goes (a reload) loses it so: it
      // goes back after a pause, which a page going away does not live through, so it is not kept as the draft
      // (issue #480).
      if (lost(err)) await new Promise((done) => setTimeout(done, lostPause))
      // What was typed meanwhile is kept; the failed text goes back only into an empty box.
      const typed = box.current?.value ?? ""
      if (typed === "") type(message)
      // pagehide can save the draft before the effect runs after the refusal.
      if (key && attachments)
        writeDraft(key, { files: uploadedFiles(attachments.draft.snapshot()) })
      setError(`Not sent: ${errorText(err)}`)
    } finally {
      onSendingChange?.(false)
      setSending(false)
    }
  }

  const hasContent = Boolean(text.trim()) || triggers.selectedSkill !== null || files > 0
  const stop = working && !hasContent
  const stashedEntries = usePromptStash()
  const canStash =
    (Boolean(text.trim()) || triggers.selectedSkill !== null) && !disabled && !sending && !waiting

  function handleStash() {
    if (!canStash) return
    const result = stashPrompt({
      text,
      skill: triggers.selectedSkill ?? undefined,
      chatKey: key,
      botName,
    })
    if (result.full) {
      setError("Prompt stash is full (100 drafts). Delete an older stashed draft first.")

      return
    }
    if (!result.written) {
      setError("Could not stash draft (browser storage may be full).")

      return
    }
    walk.current = null
    triggers.reset()
    setText("")
    if (key) clearDraft(key)
    setError(null)
    box.current?.focus()
  }

  function handleRestoreStash(id: string) {
    const { entry } = takeStashedPrompt(id)
    if (!entry) return
    const current = box.current?.value ?? text
    const next =
      current.trim() === ""
        ? entry.text
        : entry.text.trim() === ""
          ? current
          : `${current}\n\n${entry.text}`
    walk.current = null
    if (entry.skill) {
      triggers.selectSkill(entry.skill)
    }
    caret.current = next.length
    type(next)
    setError(null)
    box.current?.focus()
  }

  // When Stop swaps to Send (e.g. the agent finished while Stop held focus), never drop focus to document.body
  // or leave it stranded on a newly-disabled button (OpenMausBot PanelShell.tsx:59-63).
  useLayoutEffect(() => {
    const wasStop = prevStop.current
    prevStop.current = stop
    if (wasStop === null || wasStop === stop) return
    const active = document.activeElement
    const droppedOrDisabled =
      active === document.body ||
      active === null ||
      (active instanceof HTMLButtonElement && active.disabled)
    if (actionFocused.current && droppedOrDisabled) {
      actionFocused.current = false
      box.current?.focus()
    }
  }, [stop])
  // What is said above the box: a send that failed, else a file that was not taken.
  const problem = error ?? attachments?.problem ?? null

  return (
    <form
      className={cn(
        "relative isolate mx-auto w-full max-w-(--chat-content-max-width)",
        "[--composer-outline:rgb(0_0_0/8%)] [--composer-surface:var(--card)] dark:[--composer-outline:rgb(255_255_255/5%)] dark:[--composer-surface:var(--surface-raised)]",
        "before:pointer-events-none before:absolute before:inset-0 before:z-0 before:rounded-[26px] before:bg-(--composer-surface)/(--glass-opacity) before:backdrop-blur-(--glass-blur)",
      )}
      onSubmit={(event) => {
        event.preventDefault()
        void send()
      }}
    >
      {problem && (
        <div className="relative z-10 mb-2">
          <Alert variant="destructive">
            <CircleAlert />
            <AlertDescription>{problem}</AlertDescription>
            <AlertAction>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label="Dismiss"
                onClick={() => {
                  setError(null)
                  attachments?.dismiss()
                }}
              >
                <X />
              </Button>
            </AlertAction>
          </Alert>
        </div>
      )}
      <ComposerTriggerMenu
        listboxId={triggers.listboxId}
        openKind={triggers.openKind}
        slashOptions={triggers.slashOptions}
        mentionOptions={triggers.mentionOptions}
        activeIndex={triggers.activeIndex}
        onHighlight={triggers.setHighlightIndex}
        onPickSkill={triggers.pickSkill}
        onPickMention={triggers.pickMention}
      />
      <div className="relative z-10 w-full rounded-[26px] shadow-composer after:pointer-events-none after:absolute after:inset-0 after:rounded-[inherit] after:border after:border-(--composer-outline) after:transition-colors focus-within:after:border-input dark:shadow-none dark:after:inset-shadow-2xs dark:after:inset-shadow-[rgb(255_255_255/3%)]">
        {attachments && <AttachmentStrip attachments={attachments} />}
        {triggers.selectedSkill && (
          <ComposerSkillChip
            skill={triggers.selectedSkill}
            onRemove={() => {
              triggers.removeSkill()
              box.current?.focus()
            }}
          />
        )}
        <div className="relative px-4 pt-3.5 pb-2 sm:pt-4">
          <textarea
            aria-label="Message"
            aria-controls={triggers.openKind ? triggers.listboxId : undefined}
            aria-activedescendant={triggers.activeOptionId}
            placeholder={
              placeholder ??
              (working ? `Add to what ${botName} is doing` : `Ask ${botName} to build something`)
            }
            rows={1}
            value={text}
            disabled={disabled}
            readOnly={waiting}
            ref={box}
            onChange={(event) => {
              walk.current = null
              type(event.target.value)
              triggers.syncFromField(
                event.target.value,
                event.target.selectionStart,
                event.target.selectionEnd,
              )
            }}
            onSelect={(event) => {
              if (caret.current !== null) return
              triggers.syncFromField(
                event.currentTarget.value,
                event.currentTarget.selectionStart,
                event.currentTarget.selectionEnd,
              )
            }}
            onPaste={(event) => {
              // A pasted image, or files copied in the system's file manager, are attached; text pastes as text.
              const pasted = [...event.clipboardData.files]
              if (!attachments || pasted.length === 0) return
              event.preventDefault()
              attachments.attach(pasted)
            }}
            onKeyDown={(event) => {
              if (triggers.handleKeyDown(event)) return
              if (
                (event.key === "ArrowUp" || event.key === "ArrowDown") &&
                sent &&
                !event.altKey &&
                !event.ctrlKey &&
                !event.metaKey &&
                !event.shiftKey &&
                !event.nativeEvent.isComposing
              ) {
                const { selectionStart, selectionEnd } = event.currentTarget
                if (selectionStart !== selectionEnd) return
                const moved = recall(
                  walk.current,
                  event.key === "ArrowUp" ? "up" : "down",
                  text,
                  selectionStart,
                  sent,
                )
                if (!moved) return
                event.preventDefault()
                walk.current = moved.walk
                caret.current = moved.caret
                type(moved.text)
                // The same text again renders nothing, so the caret is put there now.
                if (moved.text === text) {
                  event.currentTarget.setSelectionRange(moved.caret, moved.caret)
                }

                return
              }
              if (event.key !== "Enter" || event.shiftKey || event.nativeEvent.isComposing) return
              event.preventDefault()
              void send()
            }}
            className="-m-1 block field-sizing-content max-h-52 min-h-[calc(2lh+0.5rem)] w-[calc(100%+0.5rem)] resize-none overflow-y-auto bg-transparent p-1 text-base leading-relaxed text-foreground placeholder:text-muted-foreground focus:outline-none sm:text-sm"
          />
        </div>
        <div className="flex min-w-0 items-center justify-end gap-2 px-3 pb-2.5">
          {(attachments || canStash || stashedEntries.length > 0) && (
            <div className="me-auto flex items-center gap-1">
              {attachments && (
                <>
                  <button
                    type="button"
                    aria-label="Attach files"
                    title="Attach files"
                    disabled={disabled}
                    className={cn(
                      buttonVariants({ variant: "ghost", size: "icon-sm" }),
                      "relative after:absolute after:-inset-2 after:content-['']",
                    )}
                    onClick={() => picker.current?.click()}
                  >
                    <Paperclip />
                  </button>
                  <input
                    ref={picker}
                    type="file"
                    multiple
                    hidden
                    aria-label="Files to attach"
                    onChange={(event) => {
                      const picked = [...(event.target.files ?? [])]
                      event.target.value = ""
                      attachments.attach(picked)
                    }}
                  />
                </>
              )}
              {canStash && (
                <button
                  type="button"
                  aria-label="Stash draft"
                  title="Stash draft"
                  className={cn(
                    buttonVariants({ variant: "ghost", size: "icon-sm" }),
                    "relative after:absolute after:-inset-2 after:content-['']",
                  )}
                  onClick={handleStash}
                >
                  <Archive />
                </button>
              )}
              {stashedEntries.length > 0 && (
                <PromptStashPopover
                  entries={stashedEntries}
                  disabled={disabled || sending || waiting}
                  onRestore={handleRestoreStash}
                  onDelete={(id) => {
                    removeStashedPrompt(id)
                  }}
                />
              )}
            </div>
          )}
          {controls && <div className="flex min-w-0 items-center gap-0.5">{controls}</div>}
          {stop ? (
            <button
              type="button"
              aria-label="Stop"
              onFocus={() => {
                actionFocused.current = true
              }}
              onBlur={(event) => {
                if (event.relatedTarget !== null) actionFocused.current = false
              }}
              onClick={() => {
                actionFocused.current = false
                onStop()
                box.current?.focus()
              }}
              className="relative flex size-8 shrink-0 cursor-pointer items-center justify-center rounded-full bg-destructive/90 text-white shadow-xs inset-shadow-control-highlight shadow-destructive/24 transition-colors duration-150 after:absolute after:-inset-1.5 after:content-[''] hover:bg-destructive active:shadow-none active:inset-shadow-control-pressed motion-reduce:transition-none"
            >
              <svg
                width="12"
                height="12"
                viewBox="0 0 12 12"
                fill="currentColor"
                aria-hidden="true"
              >
                <rect x="2" y="2" width="8" height="8" rx="1.5" />
              </svg>
            </button>
          ) : submit ? (
            <Button
              type="submit"
              size="sm"
              disabled={disabled || sending || !hasContent}
              onFocus={() => {
                actionFocused.current = true
              }}
              onBlur={(event) => {
                if (event.relatedTarget !== null) actionFocused.current = false
              }}
            >
              {sending && <Spinner data-icon="inline-start" />}
              {submit}
            </Button>
          ) : (
            <button
              type="submit"
              aria-label="Send"
              disabled={disabled || sending || !hasContent}
              onFocus={() => {
                actionFocused.current = true
              }}
              onBlur={(event) => {
                if (event.relatedTarget !== null) actionFocused.current = false
              }}
              className="relative isolate flex size-9 items-center justify-center rounded-full bg-message-action text-message-action-foreground shadow-xs transition duration-150 after:absolute after:-inset-1.5 after:content-[''] hover:scale-105 hover:bg-message-action-hover active:shadow-none active:inset-shadow-control-pressed enabled:cursor-pointer enabled:inset-shadow-control-highlight enabled:shadow-message-action/24 disabled:pointer-events-none disabled:bg-foreground/12 disabled:text-muted-foreground disabled:shadow-none disabled:hover:scale-100 motion-reduce:transition-none sm:size-8"
            >
              <svg
                width="14"
                height="14"
                viewBox="0 0 14 14"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.8"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
              >
                <path d="M7 11.5V2.5M7 2.5L3 6.5M7 2.5L11 6.5" />
              </svg>
            </button>
          )}
        </div>
      </div>
    </form>
  )
}

// A send's answer is lost when no answer came (a network error, or the page going), unlike one the server refused,
// whose words the client throws; it is given back after lostPause. After OpenMausBot, which does not give a lost send
// back at once but waits a second to see whether it arrived (src/state/optimistic-send.ts, sendReconciled, Apache
// License 2.0, Copyright 2026 Milind Soni and OpenMausBot contributors).
const lostPause = 1000
const lost = (err: unknown) => err instanceof Error && err.name !== "AbortError"

// errorText is the server's words for a refused send, or a plain line when it gave none (a network error).
function errorText(err: unknown) {
  if (err && typeof err === "object" && "message" in err && err.message) return String(err.message)

  return "the server could not be reached. Try again."
}
