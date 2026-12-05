import { Plug } from "lucide-react"

import { about } from "./service-meta"

export function ServiceMark({ id }: { id: string }) {
  const Mark = about[id]?.Mark ?? Plug

  return <Mark className="size-4 shrink-0" />
}
