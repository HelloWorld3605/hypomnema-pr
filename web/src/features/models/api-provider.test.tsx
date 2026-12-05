import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

import type { Provider } from "@/api/generated/types.gen"

import {
  DEFAULT_BASE_URLS,
  apiProviderFormOf,
  apiProviderSchema,
  apiProviderSourceOf,
  parseModels,
  providerWithAddedModelsSource,
  switchProtocolBaseUrl,
  validateCustomHeaderRows,
} from "./api-provider-state"
import { DiscoverModelsDialog } from "./discover-models-dialog"
import { AddProviderDialog, EditApiProviderDialog } from "./edit-api-provider"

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

  it("switches protocol default base URL only when untouched", () => {
    expect(
      switchProtocolBaseUrl(
        DEFAULT_BASE_URLS.openai_compatible,
        "openai_compatible",
        "anthropic_compatible",
      ),
    ).toBe(DEFAULT_BASE_URLS.anthropic_compatible)

    expect(
      switchProtocolBaseUrl(
        "https://my-proxy.example/v1",
        "openai_compatible",
        "anthropic_compatible",
      ),
    ).toBe("https://my-proxy.example/v1")
  })

  it("validates custom headers against blocklist, control chars, and duplicates", () => {
    expect(validateCustomHeaderRows([{ key: "X-Org", value: "acme" }])).toBeNull()
    expect(validateCustomHeaderRows([{ key: "Authorization", value: "Bearer x" }])).toMatch(
      /gateway-owned/i,
    )
    expect(validateCustomHeaderRows([{ key: "X-Bad", value: "a\nb" }])).toMatch(/CR, LF, or NUL/i)
    expect(
      validateCustomHeaderRows([
        { key: "X-Dup", value: "1" },
        { key: "x-dup", value: "2" },
      ]),
    ).toMatch(/Duplicate/i)
  })

  it("merges discovered models while preserving api_type and custom_headers", () => {
    const provider: Provider = {
      ...openrouter(),
      api_type: "responses",
      custom_headers: { "X-Team": "core" },
    }
    const yaml = providerWithAddedModelsSource(provider, ["deepseek-v4", "gpt-5"])
    expect(yaml).toContain('api_type: "responses"')
    expect(yaml).toContain('"X-Team": "core"')
    expect(yaml).toContain('models: ["deepseek-v4", "gpt-5"]')
  })
})

describe("EditApiProviderDialog", () => {
  it("submits updated YAML via ApplyProvider", async () => {
    const sent: { url: string; method: string; body: unknown }[] = []
    const provider = openrouter()
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const request = input as Request
      if (request.url.endsWith("/api/v1/secrets")) {
        return new Response(JSON.stringify({ data: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      }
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

describe("AddProviderDialog", () => {
  it("switches protocol preserving custom name and tests connection", async () => {
    const calls: { url: string; method: string; body?: unknown }[] = []
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const request = input as Request
      if (request.url.endsWith("/api/v1/secrets")) {
        return new Response(JSON.stringify({ data: [{ name: "anth-key" }] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      }
      const body = request.method === "GET" ? undefined : await request.clone().json()
      calls.push({ url: request.url, method: request.method, body })

      if (request.url.endsWith("/api/v1/providers/validate")) {
        return new Response(JSON.stringify({ valid: true, method: "models", models_count: 4 }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      }

      return new Response(JSON.stringify(openrouter()), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    })

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={queryClient}>
        <AddProviderDialog />
      </QueryClientProvider>,
    )

    await user.click(screen.getByRole("button", { name: "Add provider" }))
    await user.type(screen.getByLabelText("Name"), "my-claude")

    const baseUrlInput = screen.getByLabelText("Base URL")
    expect(baseUrlInput).toHaveValue(DEFAULT_BASE_URLS.openai_compatible)

    await user.click(screen.getByText("Anthropic-compatible"))
    expect(baseUrlInput).toHaveValue(DEFAULT_BASE_URLS.anthropic_compatible)
    expect(screen.getByLabelText("Name")).toHaveValue("my-claude")

    await user.click(screen.getByRole("button", { name: "Test connection" }))
    await waitFor(() => expect(screen.getByText("Connected")).toBeInTheDocument())
    expect(calls[0]?.url).toMatch(/\/api\/v1\/providers\/validate$/)
  })
})

describe("DiscoverModelsDialog", () => {
  it("fetches upstream models, filters, and adds selected models", async () => {
    const provider = openrouter()
    const saved: unknown[] = []

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const request = input as Request
      if (request.url.endsWith("/discover-models")) {
        return new Response(JSON.stringify({ models: ["deepseek-v4", "gpt-5", "qwen-3"] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      }
      saved.push(await request.clone().json())
      return new Response(JSON.stringify(provider), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    })

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={queryClient}>
        <DiscoverModelsDialog provider={provider} />
      </QueryClientProvider>,
    )

    await user.click(screen.getByRole("button", { name: "Discover models" }))
    await waitFor(() => expect(screen.getByText("gpt-5")).toBeInTheDocument())

    // Default filter is Available, so deepseek-v4 (already added) is hidden.
    expect(screen.queryByText("deepseek-v4")).not.toBeInTheDocument()

    await user.click(screen.getByRole("checkbox", { name: "gpt-5" }))
    await user.click(screen.getByRole("button", { name: "Add 1 selected" }))

    await waitFor(() => expect(saved).toHaveLength(1))
    expect(saved[0]).toEqual({
      source: expect.stringContaining('models: ["deepseek-v4", "gpt-5"]'),
    })
  })
})
