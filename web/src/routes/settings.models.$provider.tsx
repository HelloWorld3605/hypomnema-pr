import { createFileRoute } from "@tanstack/react-router"

import { SettingsSidebar } from "@/components/settings-page"
import { ProviderScreen } from "@/features/models/provider-screen"

export const Route = createFileRoute("/settings/models/$provider")({
  component: ProviderRoute,
})

function ProviderRoute() {
  const { provider } = Route.useParams()

  return (
    <>
      <SettingsSidebar />
      <ProviderScreen key={provider} name={provider} />
    </>
  )
}
