# Web client and Orca plugin

`web/` is a Vite + React + TypeScript SPA using TanStack Router (file routes under `web/src/routes`), TanStack Query,
TanStack Form + zod, TanStack Table, Tailwind CSS, and shadcn/ui on Base UI.

## Embedding and serving (`web/embed.go` + `internal/controlplane/webui`)

- **Embedded in `cmd/hypomnema`.** `make build` builds `web/dist` first and embeds it into the control plane binary
  (a build with only `dist/.gitkeep` serves no UI). In dev, `pnpm dev` proxies `/api`, `/livez`, and `/readyz` to
  `HYPOMNEMA_API_URL`.
- **Caching and security headers.** `webui` serves `assets/*` with immutable long-term caching, `sw.js` with
  `Cache-Control: no-cache`, and SPA fallback `index.html` with a same-origin CSP. View-only share links (`/s/*`) also
  set `X-Robots-Tag: noindex, nofollow` and `no-store`.
- **Server paths never fall back to `index.html`.** Missing assets and server prefixes (`/api`, `/node`, `/livez`,
  `/readyz`) return 404.
- **Selective gzip compression.** HTML/CSS/JS/JSON/SVG responses are gzipped via chi's compressor; SSE streams and
  binary/file downloads are never compressed.

## API contract and data fetching

- **Contract-first generation.** `api/openapi.yaml` generates both Go server/CLI types (`make openapi-generate`) and
  TypeScript client/query helpers (`web/src/api/generated/*.gen.ts` via `make web-api-generate`). Never edit generated
  files by hand; on merge conflicts, resolve `api/openapi.yaml` and regenerate both (`make openapi-check`,
  `make web-api-check`).
- **Generated query options and keys only.** Feature hooks (`use-*.ts`) spread generated `*Options()` / `*Mutation()`
  and invalidate with generated `*QueryKey()` or `everyCall` (`web/src/lib`). Never hand-write query keys.
- **SSE synchronization.** Live views subscribe to `/api/v1/events/stream` with `Last-Event-ID` resumption and
  invalidate affected queries rather than polling.
- **CLI parity.** The web client exposes no control-plane capability that `hypomnema` CLI cannot also perform.

## Layering, primitives, and lint gates

- **Feature-first layout (`web/src/features/<area>`).** Route files stay thin. `web/src/components` holds stateless
  shared UI only; a component moves there only when at least two features outside its owner import it.
- **Enforced import boundaries.** `web/.oxlintrc.json` forbids import cycles (`import/no-cycle`) and forbids
  `components`, `lib`, and `hooks` from importing `features` or `routes` (`no-restricted-imports`). No barrel files;
  file names are kebab-case.
- **Dead-code gate.** `knip` (`web/knip.jsonc`, run by `make web-check`) fails on unused files, exports, or
  dependencies. Do not export symbols used only in their own file.
- **Primitives and tokens.** Build from `web/src/components/ui` (shadcn) and semantic tokens in `web/src/index.css` —
  never raw Tailwind palette colors or `dark:` overrides, and never restyle primitives from callers
  (`@shadcn/lint`: `no-raw-colors`, `no-restyle`, `no-unknown-classes`, `require-static-classes`). Use `Select`, never
  `NativeSelect` (linted).
- **Bot-scoped New chat.** General New chat is removed from the sidebar and the pane `+` menu (#2156, owner 2026-12-05);
  a new chat starts only from a Bot (Bot row when it has no chat, Bot row menu "New chat", or Bot page "New chat",
  opening `/?bot=<id>`). Opening `/` without `?bot=` resumes the last place or opens the main Bot's main chat (or
  `/?bot=<main>` when it has none).
- **Unified inline grant cards.** `GrantRequestCard` (`web/src/features/approvals/connection-request-card.tsx`) renders
  inline Bot capability requests for Connections (including personal messaging accounts `telegram`/`whatsapp`/`zalo`
  with a safety note), Skills, and Repositories, sharing `handoffApprovalFocus` with `ApprovalCard`.

## Orca plugin (`orca/`)

- `orca/` is a standalone client of the control plane's SSE stream (`GET /events/stream`) and question API, using a
  dedicated owner token stored in Orca's secrets.
- **Parity trap.** Because Orca loads only a plugin's own files, the Work page's "waiting on you" predicate is mirrored
  in `orca/src/waiting.ts`. `web/src/features/work/orca-waiting.test.ts` enforces that the two implementations stay
  identical.

## Verification

- **Before pushing web changes:** run `pnpm --dir web exec vitest related --run <files>`, `pnpm --dir web typecheck`,
  and `pnpm --dir web lint`.
- **Full checks (`make web-check`, `make web-e2e`).** `web-check` runs oxlint, knip, oxfmt, `tsc -b`, and vitest.
  `web-e2e` runs Playwright at desktop and phone viewports against a mocked preview and against a real embedded control
  plane (`web/tests/server.spec.ts` + `web/tests/server`). UI PRs require desktop and phone screenshots from those
  scenarios in Verification.
