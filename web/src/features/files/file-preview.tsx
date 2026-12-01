import { Streamdown } from "streamdown"
import "streamdown/styles.css"

import { InlineSvg } from "@/features/preview/image-view"
import { codePlugin } from "@/lib/code-plugin"

import { useObjectURL } from "@/hooks/use-object-url"
import { imageType, inFolder, useImage, useSvgText } from "./files-state"

const plugins = { code: codePlugin }
const controls = { table: true, code: { copy: true, download: false } } as const

// FilePreview shows a Markdown file of a chat's folder as it reads (issue #297), with the renderer of the chat
// (markdown.tsx, Streamdown, which keeps HTML to a safe set). An image the file names by a path of the folder is
// read through the file API and shown from a blob: URL, as Orca's useLocalImageSrc.ts does, an SVG from its text
// in the locked frame instead; one at an http(s) or data: address is left to the browser.
export default function FilePreview({
  chat,
  workspace,
  path,
  text,
}: {
  chat: string
  workspace: string
  path: string
  text: string
}) {
  const components = {
    img: ({ src, alt }: { src?: unknown; alt?: unknown }) => (
      <FolderImage
        chat={chat}
        workspace={workspace}
        from={path}
        src={typeof src === "string" ? src : ""}
        alt={typeof alt === "string" ? alt : ""}
      />
    ),
  }

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <Streamdown
        className="chat-markdown mx-auto w-full max-w-3xl min-w-0 px-6 py-5 text-sm leading-relaxed [overflow-wrap:anywhere] text-foreground/90"
        plugins={plugins}
        controls={controls}
        components={components}
      >
        {text}
      </Streamdown>
    </div>
  )
}

function FolderImage({
  chat,
  workspace,
  from,
  src,
  alt,
}: {
  chat: string
  workspace: string
  from: string
  src: string
  alt: string
}) {
  const local = inFolder(from, src)
  const image = useImage(chat, workspace, local ?? "", local !== null)
  // An SVG is never given a blob: address (issue #422, row 4): it is drawn from its text in the locked frame.
  const svg = local !== null && imageType(local) === "image/svg+xml"
  const markup = useSvgText(chat, workspace, local ?? "", image.data, svg)
  const url = useObjectURL(svg ? undefined : image.data)

  if (local === null) return <img src={src} alt={alt} className="max-w-full" />
  if (svg && markup.data !== undefined) return <InlineSvg markup={markup.data} alt={alt} />
  if (!url) return <span className="text-xs text-muted-foreground">[{alt || local}]</span>

  return <img src={url} alt={alt} className="max-w-full" />
}
