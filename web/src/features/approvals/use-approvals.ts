import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"

import "@/api/client"
import {
  getInboxNeedsYouQueryKey,
  getTodoQueryKey,
  listApprovalsOptions,
  listApprovalsQueryKey,
  listTodosQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import { decideApproval } from "@/api/generated/sdk.gen"
import type { Approval, ApprovalDecision } from "@/api/generated/types.gen"
import { useLiveConnection } from "@/lib/live-connection"
import { callsOf } from "@/lib/query-keys"

// Approvals (issue #154): requests agents made to the owner's accounts that wait for his answer. Scoped chat/task
// views keep the 3 s poll; the always-mounted global sidebar list relaxes to 10 s while /events/stream is live
// (issue #2210).
const everyMs = 3000
const globalWhileLiveMs = 10_000

// usePending lists what waits for the owner: everywhere, in one chat, for one Task, or in one Routine's runs.
export function usePending(where: { chatId?: string; taskId?: string; routineId?: string } = {}) {
  const { live } = useLiveConnection()
  const scoped = Boolean(where.chatId || where.taskId || where.routineId)
  return useQuery({
    ...listApprovalsOptions({
      query: {
        status: "pending",
        chat_id: where.chatId,
        task_id: where.taskId,
        routine_id: where.routineId,
      },
    }),
    select: (page) => page.data,
    refetchInterval: !scoped && live ? globalWhileLiveMs : everyMs,
  })
}

// decidedReads matches what an answer changes: every list of Approvals, and the Inbox, whose count holds them and
// whose to-do in review moves with its Approval (issue #1093).
const decidedReads = callsOf(
  listApprovalsQueryKey(),
  getInboxNeedsYouQueryKey(),
  listTodosQueryKey(),
  getTodoQueryKey({ path: { todo_id: "" } }),
)

// useDecide answers one Approval; every list of them is read again.
export function useDecide(approval: Approval) {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (decision: ApprovalDecision["decision"]) =>
      (await decideApproval({ path: { approval_id: approval.id }, body: { decision } })).data,
    // Not awaited: the card that answered leaves once the list is read again, and its own onSuccess (the toast) must
    // run before that.
    onSettled: () => void queryClient.invalidateQueries({ predicate: decidedReads }),
  })
}

// sessionOf names what "for the session" means for an Approval: the chat or the Run that asked.
export function sessionOf(approval: Approval): string | null {
  if (approval.chat_id) return "this chat"
  if (approval.run_id) return "this Run"

  return null
}

// sessionScope says, on the answer itself, what approving for the session lets through (issue #1360): every later
// request of the action from that chat with the Bot or that Run, whoever it goes to and whatever it says, as the
// server grants it (CountSessionApprovals matches the action alone). A send as the owner on WhatsApp, Zalo or
// Telegram may then go to any of his contacts.
export function sessionScope(approval: Approval, session: string): string {
  const where = session === "this chat" ? "this chat with the Bot" : session

  return `Every later “${approval.action_name}” in ${where} runs without asking you, to any recipient, with any content.`
}

// readable turns a request's own field name (a JSON key such as "emailAddress" or "send_notification") into words
// ("Email address"), as the mail's fields already read (From, To, Subject). A label the server wrote for people,
// which starts with a capital, stays as it is; the raw name stays in the label's tooltip.
export function readable(label: string) {
  if (!/^[a-z]/.test(label)) return label

  const words = label
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/[-_.]+/g, " ")
    .trim()
    .toLowerCase()

  return words.charAt(0).toUpperCase() + words.slice(1)
}
