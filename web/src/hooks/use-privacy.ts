import { useCallback, useSyncExternalStore } from "react"

import { getPrivacyMask, setPrivacyMask, subscribePrivacyMask } from "@/lib/privacy"

// usePrivacyMask subscribes to the global screen-share account masking toggle, synced across tabs via localStorage.
export function usePrivacyMask() {
  const masked = useSyncExternalStore(subscribePrivacyMask, getPrivacyMask, () => false)
  const toggle = useCallback(() => setPrivacyMask(!getPrivacyMask()), [])

  return { masked, setMasked: setPrivacyMask, toggle }
}
