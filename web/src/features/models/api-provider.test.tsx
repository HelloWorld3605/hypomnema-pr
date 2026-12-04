import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

import type { Provider } from "@/api/generated/types.gen"

import {
  apiProviderFormOf,
  apiProviderSchema,
  apiProviderSourceOf,
  parseModels,
} from "./api-provider-state"
import { EditApiProviderDialog } from "./edit-api-provider"

afterEach(() => vi.restoreAllMocks())

const openrouter = (): Provider => ({
  name: "openrouter",
  kind: "openai_compatible",
  base_url: "https://router.example/api/v1",
  api_key_ref: "vault:openrouter-key",
  models: ["deepseek-v4"],
  hidden_models: [],
  source: "",
  updated_at: new Date().toISOString(),
})

describe("API provider form state", () => {
  it("reads fields and serializes strict YAML for ApplyProvider", () => {
    const provider = openrouter()
    const form = apiProviderFormOf(provider)
    expect(form).toEqual({
      base_url: "https://router.example/api/v1",
      api_key_ref: "vault:openrouter-key",
      models: "deepseek-v4",
    })

    expect(
      apiProviderSourceOf(provider, {
        base_url: " https://router.example/api/v2 ",
        api_key_ref: "vault:router-v2",
        models: "deepseek-v4\nqwen-3, deepseek-v4",
      }),
    ).toBe(
      'name: openrouter\nkind: openai_compatible\nbase_url: "https://router.example/api/v2"\napi_key_ref: "vault:router-v2"\nmodels: ["deepseek-v4", "qwen-3"]\n',
    )
  })

  it("rejects raw secrets in api_key_ref and invalid base URLs", () => {
    expect(parseModels("a, b\n a ")).toEqual(["a", "b"])

    expect(
      apiProviderSchema.safeParse({
        base_url: "ftp://bad.example",
        api_key_ref: "vault:ok",
        models: "m1",
      }).success,
    ).toBe(false)

    expect(
      apiProviderSchema.safeParse({
        base_url: "https://ok.example/v1",
        api_key_ref: "sk-live-secret",
        models: "m1",
      }).success,
    ).toBe(false)

    expect(
      apiProviderSchema.safeParse({
        base_url: "",
        api_key_ref: "vault:ok",
        models: "   ",
      }).success,
    ).toBe(false)
  })
})

describe("EditApiProviderDialog", () => {
  it("submits updated YAML via ApplyProvider", async () => {
    const sent: { url: string; method: string; body: unknown }[] = []
    const provider = openrouter()
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const request = input as Request
      sent.push({
        url: request.url,
        method: request.method,
        body: await request.clone().json(),
      })

      return new Response(JSON.stringify(provider), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    })

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={queryClient}>
        <EditApiProviderDialog provider={provider} />
      </QueryClientProvider>,
    )

    await user.click(screen.getByRole("button", { name: "Edit openrouter" }))
    const urlInput = screen.getByLabelText("Base URL")
    await user.clear(urlInput)
    await user.type(urlInput, "https://router.example/api/v2")
    const keyInput = screen.getByLabelText("Vault key reference")
    await user.clear(keyInput)
    await user.type(keyInput, "vault:router-new")
    await user.click(screen.getByRole("button", { name: "Save" }))

    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]).toEqual({
      url: expect.stringMatching(/\/api\/v1\/providers\/openrouter$/),
      method: "PUT",
      body: {
        source:
          'name: openrouter\nkind: openai_compatible\nbase_url: "https://router.example/api/v2"\napi_key_ref: "vault:router-new"\nmodels: ["deepseek-v4"]\n',
      },
    })
  })
})
