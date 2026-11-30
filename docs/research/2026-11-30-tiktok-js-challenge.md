# yt-dlp and TikTok's JavaScript challenge (2026-11-30)

The owner chose option A of [issue #1583](https://github.com/kl3inIT/hypomnema/issues/1583) on 2026-11-30:
yt-dlp keeps solving TikTok's JavaScript challenge, and when it reports that it cannot, the search stops its
yt-dlp reads and the route rests. This allows this challenge only, not solving a CAPTCHA, signing in, or getting
around a 403, a rate limit or any other block.

Instead of a video, TikTok sometimes serves a "Please wait..." page with a calculation for the browser. yt-dlp
solves it in Python, sets the cookies and loads the page again (`_solve_challenge_and_set_cookies`, added in
[yt-dlp #15672](https://github.com/yt-dlp/yt-dlp/pull/15672); `extractor/tiktok.py:223-259` in `da452a5` and in
`2026.11.23`, the pinned release, read on 2026-11-30). It is not a CAPTCHA that needs a person; that a normal
browser solves it by itself is an inference. Before this change such a failure was `broken`, so one search could
still try all 12 videos and the route rested 2 minutes. Whether this happened on production was not checked.

## Options

| | Trade-off |
|---|---|
| **A (the owner's choice, 2026-11-30):** yt-dlp still solves the challenge. If it reports that it can't, stop and rest the route | Keeps the route. But it still solves an anti-bot step automatically, and if TikTok only changes the page's format, the route rests too |
| B: don't let yt-dlp solve it | Stricter, and closer to #1537's "a fallback must never get around a block". No option turns this off in the TikTok code read, so the route would be removed or yt-dlp maintained by us |
| C: no change | Up to 12 videos are still tried, and the route rests only 2 minutes |

## What the references do

| Project | What it does |
|---|---|
| yt-dlp `da452a5` (the same function in `2026.11.23`) | Solves it. If it can't, it raises the errors below (`extractor/tiktok.py:223-259`) |
| gallery-dl `ceeb5bc` | Solves it. If it still can't read the page data, it can retry up to its retry limit (`extractor/tiktok.py:160-215`). It doesn't stop as we do |
| last30days `2107c76` | Reads TikTok videos with yt-dlp (`shortform_oss.py`), so a yt-dlp version with this code solves it there too. No rule of its own for this challenge was found in its two TikTok files |
| trend-opportunity-radar `efeda5c` | "Stop immediately on captcha…", and pacing "must not … bypass bot detection" (`collection-pacing-contract.md:6,12`). It doesn't mention this challenge; in spirit it is closer to B |

## Design

| What yt-dlp says about a TikTok video | Result | From |
|---|---|---|
| `Unable to solve JS challenge` | `refused` | radar's stop rule. Treating this challenge as a block is an inference |
| `Unable to extract challenge data`, `… challenge expected digest`, `… challenge base hash` or `… challenge cookie name` | `refused` | The same inference. yt-dlp raises these only while handling the challenge page. TikTok changing the page's format could also cause them, so this prefers fewer calls |
| `Unexpected response from webpage request`, or `Unable to extract universal data for rehydration` | `broken`, as before | Neither shows that a challenge failed. The first has neither the video data nor a challenge yt-dlp recognizes; the second can come after a solved challenge, or for another reason |

Only these five full messages match, and only for TikTok, not the word "challenge" alone; YouTube's JavaScript
challenges and rules don't change. A refusal takes #1538's path: the search's yt-dlp reads stop, the videos
already read are kept, and the route rests six hours; with no video read, `site_search` is still asked. The
signed-in account doesn't change and no one is asked to sign in (#1571's rules stay). yt-dlp's version, options
and solver don't change, and nothing is retried.

## Remaining risks

- If TikTok changes the challenge's format, the route rests six hours each time it fails, until yt-dlp is updated.
  The search's attempts show yt-dlp's message.
- A CAPTCHA or another block page that gives one of the two `broken` messages can still lead to more video reads.
- If yt-dlp changes its wording, the failure is `broken` again. The pin instructions in
  `internal/controlplane/listening/ytdlp/release.go` say to check these five messages when the pin moves.
- yt-dlp refusing while the account is still asked later stays out of scope, as in #1571.
