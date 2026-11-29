import { useLocation } from "@tanstack/react-router"
import { useEffect } from "react"

import { SettingsPage } from "@/components/settings-page"
import { AboutYouSection } from "@/features/memory/about-you-section"
import { useOwnerMemory } from "@/features/memory/use-memory"
import { NotificationsSection } from "@/features/notifications/notifications-section"

import { AppearanceSection } from "./appearance-section"

// GeneralScreen is the owner's own settings on one page (issue #1377, owner, 2026-11-29), as MemoryOS's General holds
// its profile and colour mode (web/src/features/identity/general-settings-page.tsx) and OpenMausBot's its
// notifications (src/components/settings/pages/AppPages.tsx, GeneralPage). Its sections, without tabs, come in
// OpenClaw's order of profile, appearance and notifications (ui/src/app-navigation.ts:256).
export function GeneralScreen() {
  // A link to a section, such as /settings/general#notifications from the chat's offer and the test push, opens it in
  // view. The router scrolls to it at once, but About you grows above it when its memory is read, at the top of the
  // page where no browser anchors the scroll, so it is scrolled to again then, as OpenClaw brings a panel back into
  // view once the report above it is read again (ui/src/pages/usage/session-detail-reveal.ts).
  const hash = useLocation({ select: (l) => l.hash })
  const aboutYouRead = !useOwnerMemory().isPending
  useEffect(() => {
    if (hash && aboutYouRead) document.getElementById(hash)?.scrollIntoView({ block: "start" })
  }, [hash, aboutYouRead])

  return (
    <SettingsPage title="General">
      <AboutYouSection />
      <AppearanceSection />
      <NotificationsSection />
    </SettingsPage>
  )
}
