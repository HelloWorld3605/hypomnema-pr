# A wiki that agents keep and share, how it is used in real work, and the four places we already have

Date: 2026-11-30. Question from the owner (issue #1471): when a memory is not enough, for one project's knowledge,
and for knowledge that Bots and workers reuse, do we need a wiki, and how do the references build and use one? This
follows [2026-11-16-memory-as-a-directory.md](2026-11-16-memory-as-a-directory.md) and sits beside
[2026-11-30-keeping-memory-up-to-date.md](2026-11-30-keeping-memory-up-to-date.md) (#1468). It is research, not an
approved design. **No reviewer from another vendor has re-opened these sources yet**; every number below is to be
rechecked by one.

## Correction to the 2026-11-16 note

[2026-11-16-memory-as-a-directory.md](2026-11-16-memory-as-a-directory.md), under "Sources", calls OpenClaw's
`memory-wiki` "the one reference with a wiki". That is wrong. On 2026-11-30 these also have one: Hermes's
`optional-skills/research/llm-wiki/` (and a `code-wiki` skill and catalog plugins, below), Paperclip's
`packages/plugins/plugin-llm-wiki/`, RAGFlow's wiki compiler (`internal/ingestion/component/knowledge_compiler/wiki/`)
and Claudia's `plugins/claudia/skills/wiki/`; Onyx documents a separate product, "Agent Wiki". The 2026-11-16 note
stays as written, as dated notes do (AGENTS.md); this section is the correction.

## How this was read

Three research passes (A: the sources and how they build a wiki; B: real use; C: counts and our four places) were
merged here, and the gaps they admitted were closed where reading could close them (marked "closed in the merge").
The clones were shallow and sparse, under the worker's temporary directory, not `.tmp/`; their heads differ from the
commits #1471 names, so both are given.

| Reference | Commits read | Read | Not read |
|---|---|---|---|
| Karpathy's LLM Wiki ([gist](https://gist.github.com/karpathy/442a6bf555914893e9891c11519de94f)) | as of 2026-11-30 | in full (A, B, C) | its ~1,000 comments, except through third parties |
| Hermes `llm-wiki` (MIT) | `e93b3da9` (A, 507 lines), `64a0dbbc` (B, C, 518 lines) | `SKILL.md` in full; PRs #13700, #47825; issues #5655, #160821, #69271, #48214 | `references/typed-graph.md` |
| OpenClaw `memory-wiki` (MIT) | `e0cdb71c` (A), `2c318b5fb` (B), `6df4a5251` (C) | README, both skills, `src/{prompt-section,lint,claim-health,apply,vault,ingest,tool,query-scoring,query-shared-memory,log,mutation-coordinator}.ts` (some only in part), part of `docs/plugins/memory-wiki.md`; PRs and issues #186963, #186883, #155908, #204875, #118370, #168937, #207882, #207840, #103349 | `compile.ts`, `compiled-cache.ts`, `okf.ts`; the PR behind the first design (not found; the full history fetch timed out) |
| Paperclip `plugin-llm-wiki` (MIT) | `b7319eb5` (A), `629281b1` (B), `e55b475f` (C and the merge) | README, maintainer `AGENTS.md`, `templates/AGENTS.md`, skills `wiki-query`, `wiki-ingest`, `paperclip-distill`, `manifest.ts`, parts of `core.ts`, migrations; **the security plan `doc/plans/2026-05-06-llm-wiki-paperclip-asset-security-gate.md` (closed in the merge)**; PRs and issues #5592, #7338, #22708, #1858, #5640, #22303, #16755 | `ui/app.tsx`, the rest of `core.ts` and `worker.ts`, its other skills |
| RAGFlow wiki (Apache-2.0) | `45dcb7fe5` (A), `897e29e` (B), `a1f71b8` (the merge) | `knowledge_compiler/wiki/{wiki.go,prompt.go,wiki_budget.go}` heads, `internal/agent/tool/wiki_query.go`; **`internal/service/wikisearch/` (closed in the merge)**; issues #22134, #22444 | `wiki_topic_plan.go`, `page.go`, `summary.go`, the version-difference file, tests |
| Claudia (PolyForm Noncommercial 1.0.0: learned from, nothing copied) | `eb63ceceb` (`kbanc85/claudia`) | `skills/wiki/SKILL.md` (187 lines) and both `references/` files, through the GitHub API (A; reread in the merge, since B could not find the repository) | its `fix-duplicates` skill and memory daemon |
| Onyx `documentation/agent-wiki/` | `0794d92051` | the docs pages (A, B, C) | the product's code (separate repository `onyx-dot-app/agent-wiki`, licence `NOASSERTION`, not opened) |

**Onyx's `documentation/agent-wiki/` is not developer documentation.** It is the user documentation of a separate
product, "Agent Wiki", "a shared collaboration space for humans and agents", which its pages say is still being
built; `using/wiki.mdx` and `using/editor.mdx` are stubs.

**More examples, closed in part in the merge.** A content search of other reference repositories with
`gh search code wiki --repo <r>` found nothing wiki-shaped in OpenHands, Coder, Omnara or Orca; t3code has only a
vendored GitHub wiki client. Hermes `64a0dbbc` has three more: `optional-skills/software-development/code-wiki/`
("generate wiki docs + Mermaid diagrams for any codebase", reference documentation of a repository, not upkept
knowledge), and catalog entries `plugin-catalog/hermes-memory-wiki.yaml` (an official dashboard tab of "subject pages
and daily logs derived from local session history, plus a read-only Persistent Memory (MEMORY.md / USER.md) audit
panel") and `plugin-catalog/nyx-wiki-recall.yaml` (a community plugin that has a model choose wiki "glimpses" per
message and inject them before the answer). Only the catalog entries were read, not those plugins' code.

**Still open:**
- Products with no readable code on their real pages, with pictures in `.tmp/`: not done. The node's Chromium does not
  start (`libatk-1.0.so.0` is missing and takes sudo), and Onyx Agent Wiki and Notion wikis need an account. Notion
  was read from its help page (`notion.com/help/wikis-and-verified-pages`) only.
- The pull requests behind most first designs; OpenClaw's compile code; RAGFlow's compile pipeline past the heads.
- Not fully met: "read the five and Karpathy's gist in full" (RAGFlow heads only; OpenClaw and Paperclip in part).
- Reports from third parties (section "Does it help") are second-hand, one person each, and are leads, not proof.

## How they build it

| Point | OpenClaw | Hermes | Paperclip | RAGFlow | Claudia | Onyx (docs) |
|---|---|---|---|---|---|---|
| Where pages live | a vault directory `entities/ concepts/ syntheses/ sources/ reports/` with `index.md`, `WIKI.md`, `inbox.md`; state in SQLite, log `.openclaw-wiki/log.jsonl` (`vault.ts:34,128-137`) | `WIKI_PATH` with `raw/ entities/ concepts/ comparisons/ queries/`, `SCHEMA.md`, `index.md`, `log.md` (`SKILL.md:55-72`) | a folder `raw/`, `wiki/{sources,projects/<slug>,entities,concepts,synthesis}`; metadata and revisions in its database namespace (`migrations/001`) | pages compiled per dataset (MAP, REDUCE, PLAN, REFINE) into the search store (`wiki.go:1-8`) | `~/.claudia/vault/Wiki/<entity>.md`; raw memories in SQLite (`SKILL.md:41-42`) | a git-backed Markdown tree; permissions in a database |
| Who writes | any agent through `wiki_apply` (two ops: `create_synthesis`, `update_metadata`, `apply.ts:42-56`) and the compile step; human blocks outside managed markers are kept (`vault.ts:49-53`) | the agent; `raw/` never changes (`SKILL.md:71,89`) | a managed Wiki Maintainer agent, through tools; `wiki_propose_patch` returns a change without writing | the pipeline, not a free agent | the agent, after a meeting, a filed document, several sources, or when asked (`SKILL.md:33-44`) | people, agents over MCP acting as the user whose key they hold, and an updater agent; each write a git commit |
| Sources and citations | `sourceIds` required for a synthesis (`apply.ts:114`); claims carry evidence, confidence, status | `sources:` frontmatter; `^[raw/x.md]` markers on pages from 3+ sources; `sha256` of each raw file for drift (`SKILL.md:110-130`) | `sources:` frontmatter, `(see [[…]])`, issue ids as evidence | each claim keeps a `source_chunk_id` (`prompt.go`) | `[mem:NNN]` after each load-bearing claim, `source_memories:` (`SKILL.md:99-101`) | answers "with sources"; how was not read |
| Duplicates | "favor updating existing pages"; lint `duplicate-id` | read index and search before creating; a page only for 2+ sources (`SKILL.md:94-96,180`) | read index and recent log first | a model call decides UPDATE or CREATE, "Prefer CREATE when the overlap is weak, ambiguous, or just generally related" (`prompt.go:163-190`) | a `fix-duplicates` skill (not read) | Auto Organize proposes merges (`auto_organize.mdx`) |
| Contradictions | `contradictions`, `questions`, status `contested/superseded`, lint `claim-conflict` (`claim-health.ts:10`) | `contradictions:`, `contested:`; note both with dates, never overwrite silently (`SKILL.md:140-145,277`) | a "contradicted by" callout | not seen | a "Contradictions to resolve" section at the top; on the user's answer the old claim is struck through (`citations-and-contradictions.md`, `SKILL.md:111-121`) | not described |
| Stale pages | aging at 30 days, stale at 90 (`claim-health.ts:7-9`) | a page 90+ days older than a newer source (`SKILL.md:341`) | nightly lint routine, paused by default | incremental recompilation | stale when `last_updated` is over 7 days older than the newest memory; no page for an entity dormant 60 days (`SKILL.md:48,140-142`) | update policies per path; auto-edits capped at 100 per page per 24 h (`onyx_integration.mdx:59`) |
| Lint | `wiki_lint`, 17 codes, 6 errors and 11 warnings (`lint.ts:29-54`) | a manual 13-step checklist (`SKILL.md:318-367`) | a skill and a paused nightly routine | not seen | none; writes are explicit, an automatic refresh queue "is not in this skill" (`SKILL.md:185`) | Auto Organize sweeps, proposals only |
| Index | `index.md`, generated `## Related` blocks, dashboards | `index.md`; split a section at 50 entries, add a topic map at 200 (`SKILL.md:222-224`) | `wiki/index.md` by a routine | the search store | none seen | the tree and search |
| Search | scored text search (`query-scoring.ts`); no embedding, vector or BM25 in `src/` | `search_files`; PR #13700: embeddings left out because "`search_files` + index orientation covers our scale"; PR #47825 (open) adds optional embeddings "for wikis under 500 files" | SQL `LIKE` on path or title (`core.ts:4071-4075`); #22303: nothing found for a sentence | **text match only: `QueryPages` builds one `MatchTextExpr` over `content_with_weight^2`, `title_tks^5`, `content_ltks`, top 12 (`wikisearch/engine_service.go:70-102`)**; its comment says "hybrid", and the hybrid search is the fallback over raw chunks when the wiki has nothing (`wikisearch.go:42-45`, `registry.go:11-13`). Closed in the merge | by memory id | keyword `search_wiki`; `ask_nl_question` |
| History and undo | append-only log; human blocks kept; no page undo seen | append-only `log.md`, rotated at 500; `_archive/`; #160821: a second rotation in a year overwrites the first | revision rows; optional `expectedHash` refuses a stale write (`core.ts:1759-1762`, `manifest.ts:363`) | not seen | struck-through claims and a history section | a git commit per write; Trash for 30 days; read any past commit (`trash.mdx`, `mcp.mdx:179-180`) |
| Permissions | `vault.scope` `global` (default) or `agent`; README: "a same-process knowledge boundary, not an operating-system security boundary"; #168937 (open): customer agents' artifacts reached an internal shared wiki | `WIKI_PATH` only; #5655 (open): "all project wikis mix together" | spaces `shared/personal/team` (`003_spaces.sql`); Paperclip text only into the default space until host permissions are enforced (`core.ts:869-874`) | tenant and bound datasets, plus a check (`wiki_query.go:36-40,84-87`) | one user | per-path grants, additive, no deny; agents see what their user sees |
| Text from messages and web pages | local files only; URL ingest never worked and its setting was removed (#207882) | `web_extract` into `raw/`; no rule treating it as untrusted | **fail-closed: body text only from issue titles, descriptions, comments and documents; attachments and work products metadata-only; never fetch asset content or a work-product URL, never store signed links; reason: they "can carry prompt-injection or parser-risk payloads" and SSRF; any widening needs a security sign-off (`doc/plans/2026-05-06-llm-wiki-paperclip-asset-security-gate.md:8-17,77-86,99-117`). Closed in the merge** | not seen | sensitive entities get no page (`SKILL.md:50,171`) | an agent can do only what its user can |
| In the prompt | nothing by default: `includeCompiledDigestPrompt` false (`config.ts:165`); if on, 4 pages, 2 claims each, 2,800 characters (`prompt-section.ts:16`) | on trigger the skill tells the agent to read `SCHEMA.md`, `index.md` and the last 20-30 log lines (`SKILL.md:79-95`) | the maintainer reads `AGENTS.md`, index and recent log per operation | retrieved pages, top 12 | the page when asked about the entity | retrieved by tools |
| Cost | compile is code, no model calls (inference: `compile.ts` was not read); a warm compile of 1,000 sources 1.1-1.7 s (#186963) | 5-15 pages per source (`SKILL.md:300`); asks before touching 10+ | routines paused; backfill records an estimated cost | token budgets per stage (`wiki_budget.go`); #22444: REFINE overflowed the context, fixed by a budget check (`2b5e61c0c`) | not stated | a cheaper model can be set for ingestion (`onyx_integration.mdx:74-76`) |

**What most do, and the reason found:** Markdown files in folders (Hermes, Paperclip, OpenClaw, Karpathy, Claudia;
Hermes: "no database, no special tooling required"); raw sources never changed (the same, for provenance); an index
and an append-only log read first (Hermes, Paperclip, Karpathy: it "avoids the need for embedding-based RAG");
a schema file the agent reads (Hermes `SCHEMA.md`, Paperclip `AGENTS.md`, Karpathy); text search, no embeddings
(all five with code read, RAGFlow included); a separate store per agent or space where projects must not mix
(OpenClaw, Paperclip, Onyx, RAGFlow), most admitted to be weak or partial by their own text (RAGFlow claims no leaks across tenants and datasets).

## Reasons found in pull requests and issues

| Item | What it says | Reason |
|---|---|---|
| OpenClaw #186963 (PR, open) | compile reread the vault after each stage; on a 1,000-source synthetic vault, 3,030 → 1,014 page reads, warm 1,725 → 1,110 ms, cold +12.5% | cost grows with the number of pages |
| OpenClaw #186883 (PR, open) | `status` and `doctor` timed out on 12,000 synthetic pages; status now reads the last published snapshot | diagnostics must not scan everything |
| OpenClaw #155908 (issue, open) | a lifecycle timeout on 2026.9.5; on 2026.11.4 with 1,085 pages, 0 errors and 973 warnings; not reproduced, cause unknown | the warning list at ~1,000 pages is itself noise |
| OpenClaw #204875 (issue, open) | in 901 pages, links by shared source gave 147 noisy "Related" sections | automatic cross-links are false links |
| OpenClaw #118370 (issue, open) | two import modes made two pages and one ownership row, orphaning hand notes | generated and human text in one file is fragile |
| OpenClaw #168937 (issue, open) | customer agents' artifacts in the internal wiki | projects apart, a real case |
| OpenClaw #207882 (PR) | removed four settings that did nothing, among them `allowUrlIngest` | a setting that looks like a guard and is not |
| OpenClaw first design | no PR found; the earliest found is #103349 "isolate vaults per agent" (2026-07-10) | **no reason found** |
| Hermes #13700 (PR, closed) | added provenance, `sha256` drift, `confidence`/`contested`; left out embeddings, "covers our scale" | scale, with no number |
| Hermes #5655 (issue, open) | one global wiki mixes separate legal projects | projects apart, a user's need |
| Hermes #160821 (issue, open) | log rotation overwrites an archive; an example puts a password on the command line | a skill is a prompt, not tested code |
| Paperclip #7338 (issue, open) | the maintainer is made in a sandbox that cannot reach the wiki, and writes wait for an approval nobody gives | an unattended maintainer stalls silently |
| Paperclip #22708 (issue, closed 2026-11-24) | wiki tools never reached the maintainer's runs | the same |
| Paperclip #22303 (issue, open) | search needs the whole query as a substring; tools hide `status: superseded`, so agents act on old pages | status must show in search results |
| Paperclip #5640 (issue, open) | asks for tree retrieval, an entity graph and hybrid search | a wish, not a measurement |
| Paperclip #16755 | a read-only git-backed space; "the repository stays the one source of truth" | do not copy what has a home |
| Paperclip security plan (2026-05-06) | fail-closed ingestion, above | prompt injection, SSRF, token leaks |
| RAGFlow #22444, #22134 (issues) | context overflow; cost | budgets per stage (titles and bodies not fully read) |

**No report was found of someone who stopped using an agent-kept team wiki and said why.** The search was not
exhaustive; "not found" is not "none".

## How it is used in real work

**Who takes part.** A person chooses sources, asks and approves (Karpathy, Hermes, Paperclip, Onyx, Claudia). Only
Paperclip has a dedicated maintainer agent. Agents in a user's session write in Hermes, OpenClaw, Claudia and Onyx.
No reference has our split of a Bot that lives on, a worker that does one Task and ends, and a Profile that is only a
definition; inference: a Bot compares with an OpenClaw or Paperclip agent, a worker with nothing, and no reference
gives a definition (our Profile) a store. Who answers for a wrong page: only Onyx (page owners) and Notion (a page
owner notified when its verification expires) say.

| Who | Proposes | Writes | Approves | Reads | Corrects or deletes |
|---|---|---|---|---|---|
| Karpathy | the LLM, as the person directs | the LLM only | the person, by reading | both | the LLM, on the person's word |
| Hermes | the agent | the agent | the person while ingesting; none in cron; asks before 10+ pages | the agent, every session | the agent; `_archive/`; contradictions "for user review" |
| Paperclip | a routine, an event, a person | the maintainer | a person if one is present; "if the operation came from a routine (no live user), proceed" (`skills/wiki-ingest/SKILL.md`) | any agent with the tools | the maintainer; lint "asks which to act on" |
| OpenClaw | any agent or a maintenance run | any agent or compile | no approval step seen (inference from grep of `apply.ts`) | agents; the person in Obsidian or its Control UI | the person in the files |
| Claudia | the agent | the agent | the user, when asked about contradictions | the agent, saying it reads a synthesized page (`SKILL.md:140`) | the agent, striking through |
| Onyx | Auto Organize; ingestion | people and agents | page or folder owner, except AI-managed scopes | filtered by permission | agents delete pages to Trash, never folders |
| RAGFlow | the pipeline | the pipeline | nobody | `wiki_query` tool | a rerun |

**What it is for.** Karpathy: research, a book, a team wiki fed by Slack, meetings and customer calls. Paperclip: a
project's current state (`projects/<slug>/standup.md`, rewritten "to the current truth"), its decisions and history.
OpenClaw: durable knowledge with provenance, and who to ask (`person-agent-directory.md`). Claudia: what is going on
with a person, company or project. Onyx: status, runbooks, meeting records. RAGFlow: answers over a dataset. Hermes
`code-wiki`: reference documentation of a repository. Inference from these, not measured: a page beats memory for
sourced knowledge longer than 2,200 characters, read when needed, and beats a connected document only where it
compiles many; it does not beat a skill for "how to do a recurring job" (Paperclip itself uses skills for that), nor
a repository's `AGENTS.md` or `docs/` for facts about code (Paperclip #16755; a third-party report below).

**What goes in and what stays out.** Page kinds: Paperclip `source|project|entity|concept|synthesis`; Hermes
`entity|concept|comparison|query|summary`; OpenClaw `entities|concepts|syntheses|sources|reports`; Claudia one page
per entity. Create: Hermes for 2+ sources; Claudia not for 1-2 memories, a dormant or a sensitive entity. Size:
Hermes split over ~200 lines; Paperclip sources 300-800 words; Claudia 300-1,500 words. Fact, opinion, inference and
open question are told apart only by OpenClaw (claims with `status`, `confidence`, evidence `kind`, lint
`open-question`, `low-confidence`, `lint.ts:35-45`) and partly Hermes (`confidence`, `contested`). Private and
secret: OpenClaw `privacyTier` with a review report; Paperclip metadata-only assets; Claudia keeps sensitive things
out; nothing on temporary facts anywhere.

**Reading it.** Hermes reads schema, index and log every session; Paperclip per operation; OpenClaw and Onyx only
when the agent searches (OpenClaw's prompt digest is off); Claudia when asked about an entity. Nothing found:
Paperclip and Hermes "say so plainly and suggest sources". **Page against code or the live system: no reference
says what to do** (a gap; Hypomnema's own worker rule, "a document or a memory is a claim; check it in the code",
`internal/node/runner/prompt.go:140`, already answers it). The person sees Obsidian (Hermes, OpenClaw, Claudia,
Karpathy), a plugin page (Paperclip), or a web editor with history and proposals (Onyx).

## The life of a page

```
 something happens ─► worth keeping? ─► look for a page ─► draft with its source ─► check ─► approve ─► publish
 (a source, a       (agent; Hermes     (agent: index,    (agent; Paperclip     (lint,    [PERSON]   (git commit,
  decision, a        2+ sources;        search)           propose_patch)        hash)     Onyx; opt. revision, log)
  correction)        Claudia not thin)                                                    Hermes,
 [PERSON adds                                                                             Paperclip
  sources in                                                                              with a user)
  Karpathy, Hermes]
      ─► found and used ─► questioned ─► corrected ─► stale ─► merged / archived / Trash
         (agents, people)  (contradiction  [PERSON     (30/90 d   (Onyx Auto Organize [PERSON
                            flag)           resolves]   OpenClaw;  unless AI-managed]; Hermes
                                                        7 d Claudia) _archive/; Onyx Trash 30 d)
```

| Step | Starts it | Recorded | Can fail | Undone by |
|---|---|---|---|---|
| Source arrives | a person, a routine, an event | Hermes raw file with `sha256`; Paperclip `wiki_sources` row and an operation issue | Paperclip capture off, maintainer paused or stalled (#7338) | delete the raw file |
| Look for a page | the agent | nothing | duplicates if skipped | merge later |
| Draft | the agent | log line; Paperclip revision | page unreadable; wrong ownership (OpenClaw #118370) | revisions, git |
| Check and approve | lint; a person | OpenClaw `reports/`; Onyx durable rejections | 973 warnings nobody reads (#155908); stale write | `expectedHash` refusal; Trash |
| Use | a question | Hermes logs queries | a superseded page used (#22303) | – |
| Correct, stale, archive | a person, lint | `contested`, strike-through, `_archive/` | silent overwrite (third-party reports) | Trash 30 days (Onyx only) |

Work for a person: Karpathy and Hermes ask per ingest; Paperclip drops it for routines; Onyx only for proposals. **No
reference measures that time.**

## Hard cases

| Case | What the references do |
|---|---|
| Two sources disagree | note both with dates and flag (Hermes, Paperclip, OpenClaw lint, Claudia's top section) |
| A newer source is wrong | not answered; Hermes's "newer sources generally supersede older ones" would accept it |
| A person corrects an agent | Claudia strikes through and cites the clarification; OpenClaw keeps human blocks; Onyx lets the person edit |
| Two agents edit at once | OpenClaw a per-vault queue and file lock (`mutation-coordinator.ts:1-10`); Paperclip optional `expectedHash`; Onyx applies the intent to the current state |
| A source deleted or its access taken away | not answered for pages already derived from it |
| A project ends | not answered; Hermes's archive is the nearest |
| True for one project only | Paperclip spaces, OpenClaw per-agent vaults, Onyx per-path grants (additive, no deny); Hermes #5655 asks |
| A page never read | nobody tracks reads |
| A message or page gives instructions | only Paperclip has a written rule (fail-closed sources, above); OpenClaw cleans terminal output only (`cli.ts`); Hermes, Claudia, Onyx docs: nothing found. Inference: unsolved in the references |

## Does it help?

**None measures whether agents answer better, how often a page is used, wrong pages, or time saved.** OpenClaw
measures its own speed; Onyx counts auto-edits per page per day; Notion's expiry measures freshness. Third-party
reports, each one person, not measured: a 35-page wiki with stale claims beside fresh ones and an overwritten
contradiction (openaitoolshub.org, 2026-05-06); a several-hundred-page wiki whose "how it works" text kept describing
a dead system, with duplicates and orphans outpacing lint (mpt.solutions, 2026-08-13); a summary of the gist's
comments where a note said a page needed admin access while the code let everyone in, so "every lint pass blessed
it" (omiid.me, 2026-08-17); comments that personal wikis "died because [they] had an unclear purpose"
(artificial-ideas.com, 2026-05-27); a 466-page wiki whose orphans rose 149 → 179 in four weeks (dev.to, 2026-11-24).
Every reported success is one person who reads the wiki daily, never a team of agents.

## Search, embeddings, and where an index stops being enough

Left out on 2026-11-16 and 2026-11-18: search over notes and embeddings. Checked again:

| Source | Size | Basis |
|---|---|---|
| Karpathy | the index works "at moderate scale (~100 sources, ~hundreds of pages)", then add search such as qmd | his experience |
| Hermes | add `search_files` at 100+ pages, split a section at 50, topic map at 200 (`SKILL.md:94-96,236-237`) | rule of thumb |
| Hermes PR #47825 (open) | a JSON vector store "suitable for wikis under 500 files" | the author's word |
| OpenClaw | synthetic 1,000 and 12,000 pages; real 901 and 1,085 | speed of compile and status, not recall |
| RAGFlow | text match on compiled pages even at enterprise scale (`engine_service.go:98-102`) | code |

**No reference gives a measured size where an index stops being enough, and none of the five with code uses
embeddings for wiki pages.** Our directories are far below every figure: at most 200 notes of 8,192 bytes each
(`memorystore/notes.go:91-92`).

## The places we have (four, with the two kinds of documents as one), and which fact goes where

Read in code on `main` at `8ed6050f` (Part C, rechecked for the limits in the merge):
- **Memory.** A directory `/memories` worked with by Anthropic's six commands (`memorystore/notes.go:3-27`). `MEMORY.md`
  is 2,200 characters, always in the prompt; notes, at most 200 of 8,192 bytes, are listed and read when needed
  (`memorystore.go:41-44`, `notes.go:91-92`). A Bot's notes are its own; a worker gets its Profile's memory, so every
  worker of one Profile shares notes whatever repository its Task is on (`orchestration/connect.go:355-382`;
  inference from the key, no schema read). A Lark group chat gets no memory (`agentapi/memory.go:38-50`).
- **`USER.md`.** The owner's memory, 1,375 characters (`memorystore.go:43`), read by every worker and Bot. Not split
  by project.
- **Skills.** Immutable revisions with a digest, given per Dispatch and per Bot (`orchestration/skills.go:420,448-462`).
  How to do a job, not project facts.
- **A repository's documents.** `AGENTS.md`, `docs/`, `docs/decisions/`: the only place with history, review and undo,
  because it is git; one owning Bot per repository at most (`docs/glossary.md`).
- **Connected documents.** Google Drive and Docs through a Connection (`integration/catalog.go:265-293`); no
  knowledge layer on top.

| Kind of fact (made up) | Home | Why |
|---|---|---|
| "The owner wants short replies" | `USER.md` | about the person, for every agent |
| "This Bot sends its weekly report on Friday" | the Bot's memory | one agent's habit |
| "To prepare a release summary, do steps 1-4" | a skill | chosen, versioned, shared |
| "Module X must not import module Y" | the repository's `AGENTS.md` or `docs/` | next to the code, checked |
| "Why we chose option 1 over option 2" | `docs/decisions/` | already one home |
| "Client C: never contact before 9 am" | the serving Bot's notes, or C's own repository or document; **never a Profile's note** | a Profile's notes reach every repository it works on |
| A contract | stays in the connected service; a note holds a pointer and a date | one home |

A wiki's niche, inference: project knowledge that is not code, not a procedure, read by more than one agent, and
compiled from many sources. Whether that niche is real here is what the counts below test.

## The need, as counts

Measured by Part C on the control plane's main database on zm (v0.9.151, 2026-11-30 about 05:45 UTC), read-only, no
text selected. `created_at` there is in milliseconds, so a query meant as "30 days" counted all time: **every figure
is all-time.** Not measured again here.

| What | Count |
|---|---|
| Scale | 1,240 Tasks, 3,278 Dispatches, 7 Bots, 14 Profiles that ran a Dispatch |
| Memories at or above 80% of 2,200 characters | 3 of 7 Bots; 0 of 5 Profiles with a memory; `USER.md` at 1,030 of 1,375 |
| Notes | 10 Bot notes in 4 Bots, 43 agent notes in 5 Profiles; 14 of 53 at or above 80% of 8 KB |
| Skills | 16, 14 given to everyone, 42 revisions |
| Two versions of a fact | 1 note path in 2+ directories with different text; 0 identical texts; 0 of 48 context lines in 2+ Bots |
| Looked up again (a proxy, not a measurement: memory-tool calls include writes and views) | 9 chat-search calls and 765 memory-tool calls in 21,855 tool messages; auto-recall in 14 of 1,064 owner-role messages |
| Work passed between agents | 15 of 1,240 Tasks continue another; 77 of 3,278 Dispatches are handoffs; 34 Tasks have dependencies (1.2%, 2.3% and 2.7% of 1,240, 3,278 and 1,240) |
| Repositories shared | 6 with runs; 5 run by 2+ Bots; all 6 under 2+ Profiles |

**Not measured:** how often an agent needed a fact only another one had, or looked the same fact up again. A count
cannot tell it; it needs reading message text, which needs the owner's approval of the number of messages, the model
and the cost. `role = owner` does not prove the owner wrote a message
([2026-11-30-keeping-memory-up-to-date.md](2026-11-30-keeping-memory-up-to-date.md)). The one visible pain is one
Bot's long note (#1468), which a wiki is not assumed to fix.

## Four made-up examples

| Case | Today | With a wiki | Better, worse or the same |
|---|---|---|---|
| A Bot starts on a project it does not know | reads the repository's `AGENTS.md`, its `MEMORY.md` and the code | reads `index.md`, `log.md`, a project page (Hermes, Paperclip) | better only if the page exists and is fresh; the same as a good `AGENTS.md`; worse if stale; tokens every session |
| A worker needs an earlier decision | `docs/decisions/`, an issue, a Profile note | a `decisions.md` per project (Paperclip) | better only when the decision is not in the repository; handoffs are 1-3%; risk of a superseded page (#22303) |
| The owner corrects a fact | tells the agent; the note changes, without history | edits the page or tells the agent; strike-through and history (Claudia, Onyx) | better history; worse: two homes, and the raw source still says the old thing; git docs already have history |
| A client's rule other projects must not see | private in that Bot's notes; **leaks if put in a Profile's note** | safe only with a store per project (OpenClaw agent scope, Onyx grants) | a shared wiki with a filter is worse (OpenClaw: its filter "filters query results, not filesystem access or compiled prompt digests"); the cheap fix is to keep such rules out of Profile notes |

## Options, by complexity

| Option | Moving parts | Failures to expect | Upkeep | From |
|---|---|---|---|---|
| **1. Build nothing; use the four places better** | none new: a rule for where each kind of fact goes (table above), client rules never in a Profile's note, #1468's topic notes | a fact in the wrong home | one rule | Hermes keeps memory, skill and documents apart; Paperclip #16755, "the repository stays the one source of truth" |
| 2. A wiki skill on a repository's `docs/` (Hermes shape) | a skill, a schema, an index and a log in git | one writer at a time; no gate; stale pages | manual lint | Hermes `llm-wiki`, Karpathy |
| 3. A read-only index of pointers to repository docs and connected documents | an indexer and a list | stale pointers | refresh on change | Paperclip #16755, Karpathy's `index.md` |
| 4. A shared wiki with a maintainer, permissions and lint | storage, locks, revisions, routines, an approval queue, per-project stores, privacy tiers | silent stalls (#7338, #22708), superseded pages used (#22303), warning floods (#155908), cross-project leaks (#168937) | a person to gate and resolve | Paperclip, OpenClaw, Onyx |

Ranking by complexity, inference: 1 < 3 < 2 < 4. Option 4 has the most state to keep consistent and every reference
that runs it reports upkeep failures; none reports a payoff for a team of agents.

## Recommendation

Option 1: build no wiki now. Use the four places better, with one rule for where each kind of fact goes (the table
above), keep a client's or company's rule out of a Profile's notes, and let #1468 split the long note first. Reopen
the wiki question only if a later count shows repeated work or two versions of a fact more than the one case seen.
From: the references' missing measurements, Paperclip #16755, and the counts above; the decision rule is inference.

**One question for the owner:** do you accept "not measured" for the part a count cannot reach (a fact needed that
only another agent had), or do you want a model to read a sample of messages first, with a number of messages, a
model and a cost you approve?
