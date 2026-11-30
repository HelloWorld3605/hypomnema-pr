# Social listening: where each item's text was read

This note records the comparison and the route table behind the
[design of issue #1610](https://github.com/kl3inIT/hypomnema/issues/1610), which the owner approved on 2026-11-30,
including the change to which clusters pass the audit. The build read Hypomnema main at `7b188b8d` and checked every
row of the issue's route table, and every place in `internal/controlplane/listening` that builds an item, before
the change. It was tested with made-up answers only: no live call, no Muse question, no sign-in, no production data.

## Problem

An item said where it was read with one flag, `direct`, which the tool told Bots meant "read from the post itself,
not a search card". The flag was set only by X, Weibo, Zhihu, TikTok videos, Xiaohongshu, LinkedIn, Douyin, Reddit
posts and a full read. So records from a source's own API (YouTube, Hacker News, GitHub, Bluesky, reviews, TikTok
comments) and checked Muse posts looked like search cards, while Xiaohongshu's titles and Zhihu's 300-character
excerpts looked like posts read. A Reddit post from Arctic Shift looked the same as one from Reddit, and the dedupe
kept the longer text and the flag of either copy, so a card's text could be marked `direct`. The cluster audit's
`direct_source` used the same flag.

## What the references do

From the issue's design; not read again for this note.

| Project | What it does |
|---|---|
| trend-opportunity-radar `efeda5c` | Search cards whose detail was not opened are `search_card`, not `direct_post` (`references/scoring-contract.md:32`). Its audit counts an item when its detail was captured or its type is `direct_post` or `exported_item` (`scripts/audit_clusters.py:63`). It also scores evidence and caps that score, which is not taken |
| Agent-Reach `8d9ecc1` | Marks public web results `search_results` or `page_text`, with `completeness_verified: false` (`runtime/public_web.py:79-85`): where a text came from does not prove it is complete |
| social-analyzer `c585f42` | Labels results `good`, `maybe` or `bad`, without weights (from #1537) |
| last30days `2107c76` | Labels clusters `single-source` or `thin-evidence`, which Hypomnema already has; no per-item label like this found |

`direct_post` and `search_card` are radar's. `archive_record` and `verified` are inferences that adapt radar's split
to Arctic Shift's copies and to Muse's checked posts.

## Labels

One field, `evidence`, replaces the item's `direct`: where the item's text was read. It is not a score and does not
say that the text is complete or true. Removing `direct`, so two fields cannot disagree, is an inference.

| Label | Means |
|---|---|
| `direct_post` | The post, comment, review or job posting itself, from the site's own API or page, or a web page read in full |
| `archive_record` | A copy of it in an archive (Arctic Shift) |
| `verified` | Found by Muse, and its link passed the checks its `check` names |
| `search_card` | Only a search result, listing or headline: a title, excerpt or snippet, whatever author, date or counts it has |

## Which label each route gives

Checked against main at `7b188b8d`; each row is the item's builder. The rows match the issue's table; no route or
builder was missing from it. One further place merges items, the fusion of streams in `rank.go` (`rank`), which
merges copies with one address or native id: the "same post" rule below applies there too.

| Source / backend | Builder | Label |
|---|---|---|
| web / `web_search` | `sources.go` `webBackend` | `search_card` |
| reddit / `reddit_json` | `sources.go` `redditPost.item` (archived false) | `direct_post` |
| reddit / `web_arctic` | `webThreads` cards; `redditPost.item` (archived true) for the threads Arctic Shift filled | `search_card`; `archive_record` |
| youtube / `data_api` | `youtube_api.go` `search` cards, made `direct_post` by `details` (`videos.list`) for each video it read; `comments` | `search_card` → `direct_post`; comments `direct_post` |
| youtube / `yt_dlp` | `youtube.go` `ytVideo.item` (metadata read without `--flat-playlist`); `youtubeCommentsOf` | `direct_post` |
| google_play, app_store | `stores.go` review builders | `direct_post` |
| hackernews, github, arxiv, bluesky | `apis.go` | `direct_post` (arXiv: the abstract, not the paper) |
| techmeme, devto | `apis.go` | `search_card` (a headline; DEV.to's description, not the article) |
| toutiao, bilibili | `chinese.go` `toutiaoItem`, `toutiaoHot`, `biliItem` | `search_card` |
| careers | `careers.go` `jobPostings` | `direct_post` |
| facebook, instagram, threads / `muse` | `verify.go` `check`, given its label in `muse.go` when it passes | `verified`; an unverified lead has no label |
| x / `graphql` | `x.go` `xTweet.item` | `direct_post` |
| linkedin / `rendered_page` | `linkedin.go` `linkedInItems` | `direct_post` |
| tiktok / `web_api` | `tiktok.go` `tiktokVideo.item`, `tiktokCommentsOf` | `direct_post` |
| tiktok / `yt_dlp` | `tiktok.go` `tiktokYtDlp` | `direct_post` |
| weibo / `weibo_api`, `weibo_page` | `weibo.go` `weiboMblog.item` | `direct_post` |
| douyin / `douyin_page` | `douyin.go` `douyinAweme.item` | `direct_post` |
| zhihu / `zhihu_api`, `zhihu_page` | `zhihu.go` `zhihuObject.item` (excerpt first, at most 300 characters) | `search_card` |
| xiaohongshu / `xiaohongshu_page` | `xiaohongshu.go` `xiaohongshuFeed.item` (a title only) | `search_card` |
| x, linkedin, tiktok, zhihu, weibo, douyin, xiaohongshu / `site_search` | `signed.go` `siteSearchBackend` | `search_card` |

## When labels change

| Case | Rule | From |
|---|---|---|
| A full read works | A web page becomes `direct_post`, also when Jina Reader read it. A Reddit card that Arctic Shift fills in becomes `archive_record`. A Reddit `direct_post` or `archive_record` keeps its label, though its comments come from the archive, and is not fetched again. A read that fails keeps the label; a read whose comments alone failed labels the post read | today's `read.go`; radar's opened detail. The Jina and archive cases are an inference |
| Two copies of one post (one native id or address) | The text, the text kept for the full read and the label come from one copy: the first in `direct_post`, `verified`, `archive_record`, `search_card`, then the longer text. Other fields merge as before | inference; radar only puts direct posts before search cards |
| Near-duplicates that are not the same post | The kept item keeps its own text and label; which item is kept does not change | inference: a post should not show another post's words |

Nothing is dropped because of its label, and there is no score, weight, minimum or new request.

## Cluster audit

The rule stays: at least 1 direct source. It now counts `direct_post`, `archive_record` and `verified`, not
`search_card` (radar counts captured details, direct posts and exports; archive copies counted before; counting
`verified` is an inference, as Muse's check opens the post's own link). The audit's field `direct` keeps its name.

Made-up clusters of three copies of what one route gives, three authors, every member core, so only
`direct_source` can fail (`TestTheAuditCountsWhereTheTextWasRead`):

| Cluster | Before | After |
|---|---|---|
| only Hacker News | failed (direct 0) | passed (direct 3) |
| only YouTube comments | failed (direct 0) | passed (direct 3) |
| only reviews (Google Play) | failed (direct 0) | passed (direct 3) |
| only Muse posts | failed (direct 0) | passed (direct 3) |
| only Xiaohongshu | passed (direct 3) | failed: `direct_source` |
| only Zhihu | passed (direct 3) | failed: `direct_source` |
| only web search cards | failed: `direct_source` | failed: `direct_source` |

Production searches are not kept in a form that can be replayed, so their effect is unknown.

## Limits

- A `direct_post` text can be cut, by Hypomnema or by the site; the label does not say it is complete. Whether Weibo
  and LinkedIn shorten a long post in their search results was not checked.
- A TikTok, Douyin or YouTube video's text is its caption or description (a YouTube transcript is handled as
  before); the label says nothing about what the video shows.
- A Reddit `direct_post` can hold quotes from comments read in the archive.
