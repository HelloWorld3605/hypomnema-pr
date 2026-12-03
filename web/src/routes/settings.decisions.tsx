import { createFileRoute } from "@tanstack/react-router"

import { DecisionsScreen } from "@/features/models/decisions-screen"
import { SettingsSidebar } from "@/components/settings-page"

export const Route = createFileRoute("/settings/decisions")({
  component: () => (
    <>
      <SettingsSidebar />
      <DecisionsScreen />
    </>
  ),
})
