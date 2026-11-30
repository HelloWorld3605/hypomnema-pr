# Social listening's web page reads

This note records the comparison behind [option A approved on 2026-11-30](https://github.com/kl3inIT/hypomnema/issues/1540#issuecomment-7273536397).
The design was based on Hypomnema main at `e5ce9389`. The implementation work rechecked main at `49807f70` and
used made-up responses.

| Project | Pages of a site with its own reader | When a page refuses |
|---|---|---|
| Agent-Reach `8d9ecc1` | `read <url>` selects the channel by host when it has a read action. The web reader handles other URLs, or Reddit when the caller names `jina` or `exa` (`runtime/cli.py:180-187`). When a channel is missing, an action with a public web route tries it first (`runtime/dispatch.py:235-238`). | Block, rate-limit and login codes are final (`runtime/result.py:33`, `runtime/dispatch.py:295-303`). Its web reader uses Jina then Exa, and its general classifier makes a 403 a non-final `UPSTREAM_BROKEN`. |
| trend-opportunity-radar `efeda5c` | It opens selected Reddit threads with the agent's public web reader (`reddit-mcp-adapter.md`, step 7). | It stops on a captcha, rate limit, login expiry, permission request or abnormal redirect (`collection-pacing-contract.md:12`). |
| last30days `2107c76` | Its public-research Jina fallback warns that the URL goes to a third party (`web_fetch_keyless.py:1-18`). The design did not trace when searches use it. | Web page refusals were not traced. |
| OpenClaw `e0cdb71ce` | No per-site rule was found in the code the design reviewed. | Its general web fetch asks its fetch provider when the response is unsuccessful (`web-fetch.ts:676-678`). Hypomnema's agent `web_fetch` follows this behavior. |

| Decision | From |
|---|---|
| Keep web search cards for the approved domains of X, LinkedIn, TikTok, Zhihu, Weibo, Douyin, Xiaohongshu, Facebook, Instagram, Threads, Reddit and YouTube. Match subdomains too. | Agent-Reach's `can_handle`, Hypomnema's sign-in `Domains` and Agent-Reach's Facebook and Instagram aliases. The list is an inference approved by the owner. IDNA spellings follow Go net/http’s `idnaASCII` lookup. |
| Keep the excerpt and link with a read note when the page is skipped. | Hypomnema's Voz rule (#1373) and the radar `search_card` and `direct_post` distinction (`scoring-contract.md:32`). The references do not skip public reads of all of these sites. |
| Apply the same check to each redirect and to Voz. Pass it in the fetch context so a fetch entering the metered path still records usage. | Hypomnema's existing checked redirect loop and `websearch.WithPace`. Adding a site check to the loop is an inference. The radar stops on an abnormal redirect. |
| Keep ordinary page fallback and the agent's own `web_fetch` behavior. | Hypomnema #667 and OpenClaw. The owner left the ordinary 403 and 429 decision open in #1540. Jina controls the redirects it follows on its own servers. |
