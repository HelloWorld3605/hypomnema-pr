import { createFileRoute } from "@tanstack/react-router"

import { SettingsSidebar } from "@/components/settings-page"
import { ModelsScreen } from "@/features/models/models-screen"

export const Route = createFileRoute("/settings/models/")({
  component: () => (
    <>
      <SettingsSidebar />
      <ModelsScreen />
    </>
  ),
})
