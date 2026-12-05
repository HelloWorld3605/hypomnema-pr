import {
  keepPreviousData,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { useState } from "react"

import "@/api/client"
import {
  getAccountLimitsOptions,
  getAccountLimitsQueryKey,
  getAudioOptions,
  getAudioQueryKey,
  getDecisionsOptions,
  getDecisionsQueryKey,
  getGatewayEgressOptions,
  getGatewayEgressQueryKey,
  getGatewayUsageOptions,
  getImagesOptions,
  getImagesQueryKey,
  getWebSearchOptions,
  getWebSearchQueryKey,
  listAudioModelsOptions,
  listAudioModelsQueryKey,
  listAudioVoicesOptions,
  listAudioVoicesQueryKey,
  listAccountsOptions,
  listAccountsQueryKey,
  listGatewayBreakersOptions,
  listGatewayBreakersQueryKey,
  listGatewayKeysOptions,
  listGatewayKeysQueryKey,
  listGatewayModelsOptions,
  listGatewayModelsQueryKey,
  listGatewayRequestsOptions,
  listModelsQueryKey,
  listProvidersOptions,
  listProvidersQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import {
  applyGatewayModel,
  applyProvider,
  bindAccountEgress,
  deleteGatewayModel,
  deleteProvider,
  discoverProviderModels,
  getAccountLimits,
  hideProviderModel,
  resetGatewayBreakers,
  setGatewayEgressNode,
  setGatewayAntigravityMode,
  setGatewayEgressProvider,
  showProviderModel,
  testAccountEgress,
  validateProvider,
} from "@/api/generated/sdk.gen"
import type {
  Account,
  AccountLimits,
  ApplyGatewayModelRequest,
  Audio,
  Decisions,
  Images,
  ValidateProviderRequest,
  WebSearch,
} from "@/api/generated/types.gen"
import { callsOf, everyCall } from "@/lib/query-keys"

import type { RequestLogsFilter } from "./request-logs-state"
import type { Period, RequestPeriod } from "./usage-state"

// An account rests and comes back on its own, so the list is read again now and then while the page is open.
export function useAccounts() {
  return useQuery({
    ...listAccountsOptions(),
    select: (page) => page.data,
    refetchInterval: 30_000,
  })
}

export function useProviders() {
  return useQuery({ ...listProvidersOptions(), select: (page) => page.data })
}

// The models the gateway serves, with their attributes (issue #367). A dialog that lists them reads them only
// while it is open.
export function useGatewayModels({ enabled = true }: { enabled?: boolean } = {}) {
  return useQuery({ ...listGatewayModelsOptions(), select: (page) => page.data, enabled })
}

// useHideModel hides one of a provider's models from the pickers or shows it again (issue #1401), as 9router's
// provider page disables and enables a model ([id]/page.js:231-250), then reads again every list that marks it: the
// providers, the pickers' models and the gateway's.
export function useHideModel(provider: string) {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: ({ model, hidden }: { model: string; hidden: boolean }) =>
      (hidden ? hideProviderModel : showProviderModel)({ path: { name: provider, model } }),
    onSettled: () =>
      queryClient.invalidateQueries({
        predicate: callsOf(
          listProvidersQueryKey(),
          listModelsQueryKey(),
          listGatewayModelsQueryKey(),
        ),
      }),
  })
}

// useApplyProvider stores an API provider's updated YAML (issue #1885) and refreshes the provider and model lists.
export function useApplyProvider(provider: string) {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (source: string) =>
      (await applyProvider({ path: { name: provider }, body: { source }, throwOnError: true }))
        .data,
    onSuccess: () =>
      queryClient.invalidateQueries({
        predicate: callsOf(
          listProvidersQueryKey(),
          listModelsQueryKey(),
          listGatewayModelsQueryKey(),
        ),
      }),
  })
}

// useSaveProvider creates or updates an API provider by name and refreshes the provider and model lists.
export function useSaveProvider() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async ({ name, source }: { name: string; source: string }) =>
      (await applyProvider({ path: { name }, body: { source }, throwOnError: true })).data,
    onSuccess: () =>
      queryClient.invalidateQueries({
        predicate: callsOf(
          listProvidersQueryKey(),
          listModelsQueryKey(),
          listGatewayModelsQueryKey(),
        ),
      }),
  })
}

// useDeleteProvider removes a provider and refreshes the provider and model lists.
export function useDeleteProvider() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (name: string) => {
      await deleteProvider({ path: { name }, throwOnError: true })
    },
    onSuccess: () =>
      queryClient.invalidateQueries({
        predicate: callsOf(
          listProvidersQueryKey(),
          listModelsQueryKey(),
          listGatewayModelsQueryKey(),
        ),
      }),
  })
}

// useValidateProvider probes connectivity and credentials for a compatible provider.
export function useValidateProvider() {
  return useMutation({
    mutationFn: async (body: ValidateProviderRequest) =>
      (await validateProvider({ body, throwOnError: true })).data,
  })
}

// useDiscoverProviderModels fetches upstream /models for a saved compatible provider.
export function useDiscoverProviderModels(provider: string) {
  return useMutation({
    mutationFn: async () =>
      (await discoverProviderModels({ path: { name: provider }, throwOnError: true })).data,
  })
}

// useRefreshGatewayModels reads the gateway's models again after one changes: every cached read of their list.
export function useRefreshGatewayModels() {
  const queryClient = useQueryClient()

  return () => queryClient.invalidateQueries({ queryKey: everyCall(listGatewayModelsQueryKey()) })
}

// useApplyGatewayModel creates or replaces a gateway-table model (alias / combo) and refreshes the gateway model list.
export function useApplyGatewayModel() {
  const refresh = useRefreshGatewayModels()

  return useMutation({
    mutationFn: async ({ model, body }: { model: string; body: ApplyGatewayModelRequest }) =>
      (await applyGatewayModel({ path: { model }, body, throwOnError: true })).data,
    onSuccess: refresh,
  })
}

// useDeleteGatewayModel removes a gateway-table model and refreshes the gateway model list.
export function useDeleteGatewayModel() {
  const refresh = useRefreshGatewayModels()

  return useMutation({
    mutationFn: async (model: string) => {
      await deleteGatewayModel({ path: { model }, throwOnError: true })
    },
    onSuccess: refresh,
  })
}

export function useRefreshAccounts() {
  const queryClient = useQueryClient()

  return () => queryClient.invalidateQueries({ queryKey: everyCall(listAccountsQueryKey()) })
}

// An account's limits. The server keeps a reading for a minute, so the page asks again each minute while open.
export function useAccountLimits(accountId: string, enabled: boolean) {
  return useQuery({
    ...getAccountLimitsOptions({ path: { account_id: accountId } }),
    enabled,
    refetchInterval: 60_000,
  })
}

// useAllAccountLimits reads the limits of every signed-in subscription account for the cross-provider overview,
// sharing the exact generated query keys with ProviderScreen.
export function useAllAccountLimits(accounts: Account[]) {
  return useQueries({
    queries: accounts.map((account) => ({
      ...getAccountLimitsOptions({ path: { account_id: account.id } }),
      enabled: account.sign_in === "active",
      refetchInterval: 60_000,
    })),
  })
}

export function useResetAccountLimits() {
  const queryClient = useQueryClient()

  return (accountId: string) => {
    void queryClient.cancelQueries({ queryKey: freshLimitsKey(accountId), exact: true })
    void queryClient.resetQueries({
      queryKey: getAccountLimitsQueryKey({ path: { account_id: accountId } }),
      exact: true,
    })
  }
}

// useRereadLimits asks the server for an account's limits again, keeping the bars shown meanwhile: the server's
// reading of the last minute, such as the one it made to put the account back in use (issue #1438).
export function useRereadLimits() {
  const queryClient = useQueryClient()

  return (accountId: string) =>
    queryClient.invalidateQueries({
      queryKey: getAccountLimitsQueryKey({ path: { account_id: accountId } }),
      exact: true,
    })
}

function freshLimitsKey(accountId: string) {
  return getAccountLimitsQueryKey({ path: { account_id: accountId }, query: { fresh: true } })
}

// useShowLimits shows limits the server answered with, such as after a reset, as an account's limits: the body
// of their read, which the limits themselves are.
export function useShowLimits(accountId: string) {
  const queryClient = useQueryClient()

  return (limits: AccountLimits) =>
    queryClient.setQueryData(getAccountLimitsQueryKey({ path: { account_id: accountId } }), limits)
}

// useRefreshLimits asks the vendor for an account's limits now and shows what it answers.
export function useRefreshLimits(accountId: string) {
  const queryClient = useQueryClient()
  const show = useShowLimits(accountId)

  return useMutation({
    mutationFn: () =>
      queryClient.fetchQuery({
        queryKey: freshLimitsKey(accountId),
        staleTime: 0,
        queryFn: async ({ signal }) => {
          const { data } = await getAccountLimits({
            path: { account_id: accountId },
            query: { fresh: true },
            signal,
            throwOnError: true,
          })
          if (!signal.aborted) show(data)
          return data
        },
      }),
  })
}

// The gateway's keys for tools outside, with the count of the keys made for workers and Bots.
export function useGatewayKeys() {
  return useQuery(listGatewayKeysOptions())
}

// useRefreshGatewayKeys reads the keys again after a change, invalidating every cached read of the list.
export function useRefreshGatewayKeys() {
  const queryClient = useQueryClient()

  return () => queryClient.invalidateQueries({ queryKey: everyCall(listGatewayKeysQueryKey()) })
}

// The image providers in their order. A rest ends on its own, so they are read again now and then while the page
// is open.
export function useImages() {
  return useQuery({ ...getImagesOptions(), refetchInterval: 30_000 })
}

// useShowImages shows the providers the server answered a change with: the body of their read.
export function useShowImages() {
  const queryClient = useQueryClient()

  return (images: Images) => queryClient.setQueryData(getImagesQueryKey(), images)
}

// The decision models in their order (issue #1751). A rest ends on its own, so they are read again now and then
// while the page is open, as the image providers are.
export function useDecisions() {
  return useQuery({ ...getDecisionsOptions(), refetchInterval: 30_000 })
}

// useShowDecisions shows the models the server answered a change with: the body of their read, cancelling any
// in-flight GET so a stale poll cannot overwrite the saved order.
export function useShowDecisions() {
  const queryClient = useQueryClient()

  return async (decisions: Decisions) => {
    await queryClient.cancelQueries({ queryKey: getDecisionsQueryKey(), exact: true })
    queryClient.setQueryData(getDecisionsQueryKey(), decisions)
  }
}

// The audio providers and each kind's order. A key's rest ends on its own, so they are read again now and then while
// the page is open.
export function useAudio() {
  return useQuery({ ...getAudioOptions(), refetchInterval: 30_000 })
}

// useAudioModels and useAudioVoices are the providers' own lists for the model and voice pickers (issue #1283);
// the server keeps each a day, so they are read when the page opens.
export function useAudioModels() {
  return useQuery({ ...listAudioModelsOptions(), staleTime: 60_000 })
}

export function useAudioVoices() {
  return useQuery({ ...listAudioVoicesOptions(), staleTime: 60_000 })
}

// useShowAudio shows the providers the server answered a change with: the body of their read.
export function useShowAudio() {
  const queryClient = useQueryClient()

  return (audio: Audio) => {
    queryClient.setQueryData(getAudioQueryKey(), audio)
    // A key added or removed, or a provider switched, changes what can be listed.
    void queryClient.invalidateQueries({ queryKey: listAudioModelsQueryKey() })
    void queryClient.invalidateQueries({ queryKey: listAudioVoicesQueryKey() })
  }
}

// The web search chain. A rest ends on its own, so the chain is read again now and then while the page is open.
export function useWebSearch() {
  return useQuery({ ...getWebSearchOptions(), refetchInterval: 30_000 })
}

// useShowWebSearch shows the chain the server answered a change with: the body of its read.
export function useShowWebSearch() {
  const queryClient = useQueryClient()

  return (web: WebSearch) => queryClient.setQueryData(getWebSearchQueryKey(), web)
}

// What the gateway served in a period, counted by the viewer's own day: the offset is part of the generated key,
// so it is taken once, when the page opens. The last period's answer stays shown while the next one is read.
export function useGatewayUsage(period: Period) {
  const [utcOffset] = useState(() => -new Date().getTimezoneOffset())

  return useQuery({
    ...getGatewayUsageOptions({ query: { period, utc_offset_minutes: utcOffset } }),
    placeholderData: keepPreviousData,
  })
}

// A page of the requests the gateway served in a period, narrowed by optional multi-facet filters.
// Live auto-refresh polls every 5s only when active (opted-in, visible tab, page 1).
export function useGatewayRequests(
  period: RequestPeriod,
  filter: RequestLogsFilter,
  offset: number,
  limit: number,
  autoRefreshActive: boolean,
) {
  const search = filter.search.trim()

  return useQuery({
    ...listGatewayRequestsOptions({
      query: {
        period,
        status: filter.status === "all" ? undefined : filter.status,
        provider: filter.provider || undefined,
        model: filter.model || undefined,
        key_id: filter.keyId || undefined,
        account_id: filter.accountId || undefined,
        search: search || undefined,
        offset,
        limit,
      },
    }),
    placeholderData: keepPreviousData,
    refetchInterval: autoRefreshActive ? 5_000 : false,
    refetchIntervalInBackground: false,
  })
}

// The node egress pool's switches and nodes (issue #1825). Off until the owner turns a provider on.
export function useGatewayEgress() {
  return useQuery({ ...getGatewayEgressOptions(), refetchInterval: 30_000 })
}

// useSetProviderEgress turns one provider's pool on or off.
export function useSetProviderEgress() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: ({ provider, enabled }: { provider: string; enabled: boolean }) =>
      setGatewayEgressProvider({ path: { provider }, body: { enabled } }),
    onSuccess: (answer) => queryClient.setQueryData(getGatewayEgressQueryKey(), answer.data),
  })
}

// useSetAntigravityMode serves an Antigravity provider by agy on the nodes or by the direct call (issue #1867).
export function useSetAntigravityMode() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: ({ provider, mode }: { provider: string; mode: "agy" | "direct" }) =>
      setGatewayAntigravityMode({ path: { provider }, body: { mode } }),
    onSuccess: (answer) => queryClient.setQueryData(getGatewayEgressQueryKey(), answer.data),
  })
}

// useSetNodeEgress leaves a node in or out of the pool.
export function useSetNodeEgress() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: ({ nodeId, enabled }: { nodeId: string; enabled: boolean }) =>
      setGatewayEgressNode({ path: { node_id: nodeId }, body: { enabled } }),
    onSuccess: (answer) => queryClient.setQueryData(getGatewayEgressQueryKey(), answer.data),
  })
}

// useBindAccountEgress fixes an account to a node, or returns it to automatic assignment.
export function useBindAccountEgress() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: ({ accountId, nodeId }: { accountId: string; nodeId: string }) =>
      bindAccountEgress({ path: { account_id: accountId }, body: { node_id: nodeId } }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: listAccountsQueryKey() })
      await queryClient.invalidateQueries({ queryKey: getGatewayEgressQueryKey() })
    },
  })
}

// useTestAccountEgress asks through the account's node for the address a provider would see.
export function useTestAccountEgress() {
  return useMutation({
    mutationFn: (accountId: string) => testAccountEgress({ path: { account_id: accountId } }),
  })
}

// Active per-model circuit breakers in the model gateway; polled so tripped/recovered pairs stay live.
export function useGatewayBreakers() {
  return useQuery({
    ...listGatewayBreakersOptions(),
    select: (page) => page.data,
    refetchInterval: 10_000,
  })
}

// useResetGatewayBreakers resets one (provider, model) breaker or all of them when omitted.
export function useResetGatewayBreakers() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (body: { provider?: string; model?: string }) =>
      (await resetGatewayBreakers({ body, throwOnError: true })).data,
    onSuccess: (answer) => {
      queryClient.setQueryData(listGatewayBreakersQueryKey(), { data: answer.data })
    },
  })
}
