import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"

import "@/api/client"
import {
  getAgentClisOptions,
  getAgentClisQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import { chooseAgentCli, retryAgentCli, setAgentCliUpdates } from "@/api/generated/sdk.gen"
import type { AgentCli, AgentClis } from "@/api/generated/types.gen"

// useAgentClis reads the fleet's agent CLIs (GET /agent-clis), which only the owner may: another token's page
// leaves the section out, and does not ask again while its read is refused.
export function useAgentClis() {
  return useQuery({
    ...getAgentClisOptions(),
    retry: false,
    refetchInterval: (query) => (query.state.error ? false : 60_000),
  })
}

// useAgentCliChange sends one change and keeps the fleet the server answers with.
function useAgentCliChange<T>(send: (input: T) => Promise<{ data?: AgentClis }>) {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (input: T) => (await send(input)).data,
    onSuccess: (fleet) => {
      if (fleet) queryClient.setQueryData(getAgentClisQueryKey(), fleet)
    },
  })
}

export const useAgentCliSwitch = () =>
  useAgentCliChange((on: boolean) => setAgentCliUpdates({ body: { on } }))

export const useAgentCliChoice = () =>
  useAgentCliChange(({ name, version }: { name: AgentCli["name"]; version: string }) =>
    chooseAgentCli({ path: { name }, body: { version } }),
  )

export const useAgentCliRetry = () =>
  useAgentCliChange((name: AgentCli["name"]) => retryAgentCli({ path: { name } }))
