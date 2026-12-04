import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"

import "@/api/client"
import {
  getInboxTriageSettingsOptions,
  getInboxTriageSettingsQueryKey,
  setInboxTriageSettingsMutation,
} from "@/api/generated/@tanstack/react-query.gen"

// useTriageSettings reads the owner's filter rules and caps for the secretary triage Go pre-check (issue #1814).
export function useTriageSettings() {
  return useQuery(getInboxTriageSettingsOptions())
}

// useSaveTriageSettings saves updated filter rules and refreshes the cached settings.
export function useSaveTriageSettings() {
  const queryClient = useQueryClient()
  return useMutation({
    ...setInboxTriageSettingsMutation(),
    onSuccess: (data) => {
      if (data) {
        queryClient.setQueryData(getInboxTriageSettingsQueryKey(), data)
      }
      void queryClient.invalidateQueries({ queryKey: getInboxTriageSettingsQueryKey() })
    },
  })
}
