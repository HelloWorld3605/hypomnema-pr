import { createFileRoute } from "@tanstack/react-router"

import { SettingsSidebar } from "@/components/settings-page"
import { GeneralScreen } from "@/features/settings/general-screen"

export const Route = createFileRoute("/settings/general")({
  component: () => (
    <>
      <SettingsSidebar />
      <GeneralScreen />
    </>
  ),
})
