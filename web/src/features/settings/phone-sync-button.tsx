import { useMutation } from "@tanstack/react-query"
import { Smartphone } from "lucide-react"
import { useEffect } from "react"

import "@/api/client"
import { syncMessagingFromPhoneMutation } from "@/api/generated/@tanstack/react-query.gen"
import type { Integration, IntegrationConnection, PhoneSync } from "@/api/generated/types.gen"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"
import { errorText } from "@/lib/server-error"

import { useRefreshServices } from "./use-integrations"

// syncing are the stages of a sync that is under way.
const syncing = new Set<PhoneSync["stage"]>(["asking", "sending", "importing"])

// PhoneSyncButton asks the owner's phone for every chat's past, and follows the sync until it ends.
export function PhoneSyncButton({
  service,
  connection,
}: {
  service: Integration
  connection: IntegrationConnection
}) {
  const refresh = useRefreshServices()
  const stage = connection.session?.phone_sync?.stage
  const busy = stage !== undefined && syncing.has(stage)

  const sync = useMutation({
    ...syncMessagingFromPhoneMutation(),
    onSuccess: async () => {
      await refresh()
      said("Confirm the sync on your phone")
    },
  })

  // The sync goes on at the phone and on the server: its stage is read again until it ends.
  useEffect(() => {
    if (!busy) return
    const timer = window.setInterval(() => void refresh(), 3000)

    return () => window.clearInterval(timer)
  }, [busy, refresh])

  return (
    <>
      {sync.error && <span className="text-xs text-destructive">{errorText(sync.error)}</span>}
      <Button
        variant="ghost"
        size="sm"
        disabled={busy || sync.isPending}
        onClick={() => sync.mutate({ path: { integration: service.id, label: connection.label } })}
      >
        {busy || sync.isPending ? (
          <Spinner data-icon="inline-start" />
        ) : (
          <Smartphone data-icon="inline-start" />
        )}
        Sync from phone
      </Button>
    </>
  )
}
