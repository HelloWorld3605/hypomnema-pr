import { createFileRoute } from "@tanstack/react-router"

import { SettingsSidebar } from "@/components/settings-page"
import { CombosScreen } from "@/features/models/combos-screen"

export const Route = createFileRoute("/settings/combos")({
  component: () => (
    <>
      <SettingsSidebar />
      <CombosScreen />
    </>
  ),
})
