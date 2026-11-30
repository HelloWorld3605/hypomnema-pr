# Social listening's reads of a page that refuses

This note records the comparison behind the [design of issue #1573](https://github.com/kl3inIT/hypomnema/issues/1573),
which the owner approved on 2026-11-30. The design read Hypomnema main at `e5ce9389`; the implementation read main at
`1c9e21a4`, with [#1540's](2026-11-30-listening-web-page-reads.md) page rules merged, and tested with local servers
and a made-up Jina only.

## Problem

When social listening's web source reads a page in full, `websearch.Fetch` fetches it directly. Until #1573, any
answer outside 2xx except 404 and 410 made `refused` (`internal/controlplane/websearch/fetch.go`) ask Jina Reader to
fetch the same page from Jina's servers, a 401, 403 or 429 included, and Jina got the page's address. #1537's limits
say a fallback must never get around a login, captcha, rate limit or block. The fallback was added on purpose for
the general `web_fetch` (#667: a Cloudflare 403 that Jina could read).

## What the references do

| Project | When a page refuses |
|---|---|
| OpenClaw `e0cdb71ce` | Asks its fetch provider on any answer that is not ok (`src/agents/tools/web-fetch.ts:676-678`). Hypomnema's `web_fetch` follows this. |
| Agent-Reach `8d9ecc1` | Its web reader uses Jina first, then Exa, with no direct request before them; the errors come from those services. A 429 is `RATE_LIMITED`, which is final, so Exa is not asked. A 403 or 401 is `UPSTREAM_BROKEN`, so Exa is still asked (`channels/web.py`, `runtime/result.py`, `runtime/dispatch.py`). |
| trend-opportunity-radar `efeda5c` | "Stop immediately on captcha, rate limit, login expiry, permission request, abnormal redirect…" (`collection-pacing-contract.md:12`), for its platform reads. It names no HTTP codes and does not mention Jina. |
| last30days `2107c76` | Has a Jina page reader as a fallback "only … for public-research fetches" and warns that the address goes to a third party (`web_fetch_keyless.py:1-18`). Only its tests import that module, so it shows no rule for refusals. |

None has this exact rule. OpenClaw does the opposite, and Agent-Reach still tries Exa after a 403. radar's stop rule
and Agent-Reach's final 429 are the closest; one rule for all three codes is an inference the owner approved.

## Decisions

| Decision | From |
|---|---|
| In social listening's web source, a page whose final direct answer is 401, 403 or 429 is never sent to Jina. | Owner, 2026-11-30; #1537's limits |
| It stays a search card with its excerpt and link, never direct; the read note gives the code (`need_login`, `refused`, `rate_limited`, as `HTTPFailure` reads the status) and says Jina was not asked. The code is the page's: no account changes and no one is asked to sign in. | Hypomnema's Voz rule (#1373); radar's `search_card` and `direct_post` (`scoring-contract.md:32`) |
| Every other case stays: a 404 or 410 is not sent to Jina; a 5xx, or a page with nothing readable, still is; a failed connection is not. | #667; the code before |
| The rule travels as `websearch.PageRules.NoReader`, beside #1540's host check, in the context through the metered fetch, so usage is still recorded; `refused` decides by status in one place and fails as a `StatusError`, an `ErrUnreadable`. The agents' `web_fetch` sets no rules. | #1540's `WithPageCheck`, which this generalizes; `websearch.WithPace` |
| The failure rests no site or source, adds no retry and fails no search. | #1573's design; a full read's failure is only its note (`readDocuments`) |

## Limits

- Some articles keep only their excerpt, so no quote is checked against their page. How many is unknown.
- A wall that answers 200 (a login page, a bot check) may still go to Jina when nothing readable is found, and so may
  a bot check that answers 503.
- Other direct reads of the site are not stopped: after a 429, another page of it is read at today's pace. A per-site
  rest and `Retry-After` would be a separate change.
- When Jina is still asked, it sends its own request and follows its own redirects.
- An agent can still read, with `web_fetch` and Jina, a page that listening skipped.
