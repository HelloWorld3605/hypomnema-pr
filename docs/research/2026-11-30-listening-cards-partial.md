# Social listening: a source served only by search cards after its own route failed

This note records the comparison and the rule behind the
[design of issue #1611](https://github.com/kl3inIT/hypomnema/issues/1611), from item 5 of section 7 of issue #1537,
which the owner approved on 2026-11-30, including the wider rule: a timeout, a broken answer and a missing program
also count. The build read Hypomnema main at `32e2a072`, after #1610 (PR #1614) added the `search_card` label. It was
tested with made-up answers only: no live call, no Muse question, no sign-in, no production data.

## Problem

When a source's better routes failed and a search card served instead, its coverage still said `ok` with an empty
`code`. In #1537's case 3b (made-up data), both TikTok routes were blocked and one card served, and the state was
`ok`: a Bot could take it to mean that TikTok was read. `runStream` (`listening/registry.go`) set a served stream's
`Code` only when the backend that served it failed in part; the failures of earlier backends were only in `tried`,
and `settle` (`coverage.go`) reads `Code` alone.

## What the references do

From the issue's design; not read again for this note.

| Project | What it does |
|---|---|
| trend-opportunity-radar `efeda5c` | Marks a run `blocked` when a captcha, rate limit, expired login, too few results or another stop keeps it from finishing. "A partial run remains useful" as a snapshot (`references/sampling-contract.md:58`). Keeps the partial results and records the gap (`collection-pacing-contract.md:12`), and does not count public web results as captured posts (`browser-collection.md:30`) |
| last30days `2107c76` | A source's hard failure with items is `partial`, except a failed sign-in, which stays `auth-failed` (`scripts/lib/schema.py`, `record_failure` and `add_items`). It tells the agent to "qualify partial coverage and use only returned evidence" (`SKILL.md:183`). It is not this exact rule: a failed sub-request is not a hard failure, and goes back to `ok` when a sibling stream delivers items. A setup the user has not done is its own state, `skipped-unconfigured` |
| Agent-Reach `8d9ecc1` | Keeps the failed attempts when a public web result serves, and marks it `search_results` or `page_text` with `completeness_verified: false` (`runtime/dispatch.py`, `public_web.py:79-85`). After a block, rate limit or login failure, it does not use that fallback |

`partial` and keeping the gap visible come from the references. The exact condition below is an inference: none of
them has it, and last30days would keep some of these cases `ok`.

## Rule

A served stream is `partial` when both hold:

1. Every item that serves it is a `search_card`, after the date window and before duplicates are merged.
2. A backend of that stream tried before the one serving it failed: asked and failed, or skipped for its own
   earlier failure, a rest or the account's stop.

| What happened before the cards served | State | Why |
|---|---|---|
| Refused, rate limited or limit reached, including a skip during a rest | `partial` | What the owner agreed to |
| An expired session (`need_login`) | `partial` | #1291 still uses the next route, but the source's own posts were not read. From Agent-Reach's final codes; inference |
| A timeout, a broken answer, or a missing program (`need_setup`) | `partial` | Wider than "blocked"; the owner approved it on 2026-11-30. The Bot's risk is the same. last30days' `partial` is not only for blocks; inference |
| No account was ever signed in, or an optional API key is missing | No change | Not set up, so not a failure; otherwise these sources would show `partial` on every search. The `search_card` labels still show what was read. From last30days' separate `skipped-unconfigured`; leaving it out of `partial` is an inference |
| An earlier backend worked and found nothing | No change | It was read and found nothing; the labels show that the items are cards |
| `site_search` is pinned, or comes first in the owner's order | No change | No earlier backend failed |
| At least one item is not a card (an archive copy or a read post) | No change | Some posts or copies were read |

- The web source's own results are cards, but no earlier backend failed: they stay `ok`.
- When several failed, the stream's `code` is the most specific (`specificity`), the failures that do not count left
  out: with no TikTok account ever signed in and yt-dlp refused, the code is `refused`, not `need_login`.
- "Never signed in" and "expired" share the code `need_login`. They are told apart by their cause, carried on the
  attempt as #1600 carries the account's stop: `Session.Ready` finding no account row (none ever signed in, or the
  owner signed it out) marks its failure `unset`. Any other `need_login` (a sign-in page, an account the site asked to
  sign in again, a kept session missing a cookie) counts, as its cause is not known to be a setup never done.
- `tried` still lists every failure in order. A stream that failed in part on its own keeps that code. A stream no
  item serves is not served, and nothing changes.
- A later full read does not change the state: the search still missed part of the source. Its items show their new
  labels.
- The source's state is still worked out by `settle` from its streams. Nothing is asked, retried, added, ranked or
  dropped differently.

## What it shows

- Bots: `partial`, the code and the same `fix` as the Social listening page. `listen_search`'s description, its data
  note and its tool line say to use only the items returned, say what was not read, and draw no conclusion for the
  whole source from a partial one (last30days `SKILL.md:183`).
- The Social listening page: the source is `unverified`, its last error the failed backend with its `fix`, also after
  a restart. One cause of #1603 met these cases and is fixed for them: TikTok's refusal reading counted the attempt
  that served a stream with the stream's own code as refused, which for a stream of cards would have named
  `site_search` and the account's step; it now counts only an attempt that failed in part on its own. The rest of
  #1603 stays separate.
- Notices: none new. A `partial` reading never sends one, and one with items clears the "already told" flag, as
  before. An account's refusal or expired session still sends its own (`accounts.go`, `met`).
