import { QueryClientContext } from "@tanstack/react-query"
import { X } from "lucide-react"
import { useContext, useState } from "react"

import {
  Attachment,
  AttachmentAction,
  AttachmentActions,
  AttachmentContent,
  AttachmentDescription,
  AttachmentGroup,
  AttachmentMedia,
  AttachmentTitle,
  AttachmentTrigger,
} from "@/components/ui/attachment"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { imageType, useImage } from "@/features/files/files-state"
import { KindIcon } from "@/features/preview/kind-icon"
import { useObjectURL } from "@/hooks/use-object-url"

import {
  botFolder,
  formatSize,
  type Attachment as DraftAttachment,
  type Attachments,
} from "./attachments"

// The files of the message being written, as chips above the box: t3code's ComposerAttachmentStrip.tsx (MIT,
// Copyright (c) 2026 T3 Tools Inc., https://github.com/pingdotgg/t3code) for the name with its size, or its upload's
// progress, and a remove button a chip; an image shows its thumbnail, as t3code's ComposerImageThumbnail.tsx, Omnigent's
// ComposerAttachments.tsx (Apache-2.0) and AI Elements' attachments.tsx (Apache-2.0) do, and opens large in a dialog
// when pressed.

export function AttachmentStrip({ attachments }: { attachments: Attachments }) {
  const queryClient = useContext(QueryClientContext)
  if (attachments.items.length === 0) return null

  return (
    <div className="px-3 pt-3">
      <AttachmentGroup aria-label="Files to send">
        {attachments.items.map((item) => {
          const isImage =
            item.type.startsWith("image/") ||
            imageType(item.name) !== undefined ||
            imageType(item.path) !== undefined
          const needsRemotePreview =
            Boolean(queryClient) &&
            !item.preview &&
            isImage &&
            item.state === "done" &&
            Boolean(item.path) &&
            Boolean(attachments.chat) &&
            !attachments.bot

          return (
            <div key={item.id} className="max-w-56 flex-none snap-start">
              {needsRemotePreview ? (
                <RemoteAttachmentChip
                  chat={attachments.chat}
                  item={item}
                  onRemove={() => attachments.draft.remove(item.id)}
                />
              ) : (
                <AttachmentChip
                  item={item}
                  src={item.preview}
                  onRemove={() => attachments.draft.remove(item.id)}
                />
              )}
            </div>
          )
        })}
      </AttachmentGroup>
    </div>
  )
}

function RemoteAttachmentChip({
  chat,
  item,
  onRemove,
}: {
  chat: string
  item: DraftAttachment
  onRemove: () => void
}) {
  const image = useImage(chat, botFolder, item.path)
  const src = useObjectURL(image.data)

  return <AttachmentChip item={item} src={src ?? undefined} onRemove={onRemove} />
}

function AttachmentChip({
  item,
  src,
  onRemove,
}: {
  item: DraftAttachment
  src?: string
  onRemove: () => void
}) {
  const [open, setOpen] = useState(false)
  const percent = Math.floor((100 * item.sent) / Math.max(1, item.size))

  return (
    <>
      <Attachment
        size="sm"
        state={
          item.state === "uploading" ? "uploading" : item.state === "failed" ? "error" : "done"
        }
        title={item.problem ?? item.name}
      >
        <AttachmentMedia variant={src ? "image" : "icon"}>
          {src ? (
            <img src={src} alt="" />
          ) : item.state === "uploading" ? (
            <Spinner />
          ) : (
            <KindIcon name={item.name} />
          )}
        </AttachmentMedia>
        <AttachmentContent>
          <AttachmentTitle>{item.name}</AttachmentTitle>
          <AttachmentDescription>
            {item.state === "uploading"
              ? `Uploading ${percent}%`
              : item.state === "failed"
                ? "Not uploaded"
                : formatSize(item.size)}
          </AttachmentDescription>
        </AttachmentContent>
        {src && (
          <AttachmentTrigger aria-label={`Preview ${item.name}`} onClick={() => setOpen(true)} />
        )}
        <AttachmentActions>
          <AttachmentAction aria-label={`Remove ${item.name}`} onClick={onRemove}>
            <X />
          </AttachmentAction>
        </AttachmentActions>
      </Attachment>
      {src && (
        <Dialog open={open} onOpenChange={setOpen}>
          <DialogContent size="image">
            <DialogHeader>
              <DialogTitle>{item.name}</DialogTitle>
              <DialogDescription>{formatSize(item.size)}</DialogDescription>
            </DialogHeader>
            <img
              src={src}
              alt={item.name}
              className="block max-h-[calc(100dvh-8rem)] max-w-[calc(92vw-1rem)] rounded-lg object-contain"
            />
          </DialogContent>
        </Dialog>
      )}
    </>
  )
}
