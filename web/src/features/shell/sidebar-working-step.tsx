import { cn } from "@/lib/utils"

import { useChatLiveStep, useHeldText } from "./sidebar-working-step-state"

// Live step narration for a busy Bot row in the sidebar (issue #2187), after OpenMausBot's
// SidebarWorkingStep (Apache License 2.0, https://github.com/milind-soni/OpenMausBot;
// src/components/SidebarWorkingStep.tsx:7-39).
export function SidebarWorkingStep({
  chatId,
  working,
  phrase,
  fallback = "Working…",
  className,
}: {
  chatId?: string
  working: boolean
  phrase?: string
  fallback?: string
  className?: string
}) {
  const live = useChatLiveStep(working ? chatId : undefined)
  const raw = working ? (live ?? phrase ?? fallback) : undefined
  const shown = useHeldText(raw)
  if (!shown) return null

  return (
    <span dir="auto" data-sidebar-working-phrase="" className={cn("truncate", className)}>
      {shown}
    </span>
  )
}
