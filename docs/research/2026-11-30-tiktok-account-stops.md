# TikTok account stops and yt-dlp (2026-11-30)

The owner approved [issue #1571](https://github.com/kl3inIT/hypomnema/issues/1571) on 2026-11-30. The
[original signed-in design](2026-11-27-social-listening.md#5b-setup-and-the-sources-screen) offered the next free
backend after an expired session and called for stopping after a block. PR #1363 also let yt-dlp serve after
a refusal. Both TikTok routes send requests from the same control plane. How TikTok links those requests is
unverified.

| Account state | yt-dlp | From |
|---|---|---|
| Ready, or its read was broken or timed out | Allowed | Agent-Reach can fall back after `UPSTREAM_BROKEN` or `TIMEOUT` (`runtime/result.py:32-33`, `runtime/dispatch.py`). |
| No account or its session expired (`need_login`) | Allowed | Issue #1291 and the owner, 2026-11-30. Agent-Reach treats `NEED_LOGIN` as final. trend-opportunity-radar also stops on login expiry. |
| Refused | Skipped until the owner signs in again or signs out | Owner, 2026-11-30. Agent-Reach treats `PLATFORM_BLOCKED` as final for the call. trend-opportunity-radar (`efeda5c`, `collection-pacing-contract.md:12`) stops immediately and requires permission to resume after a safety stop. Applying the refusal across later searches uses the existing saved account state (inferred). |
| Rate limited or quota reached (HTTP 402) | Skipped until the account's existing wait ends | Owner, 2026-11-30, for rate limits. Agent-Reach's cooldown covers all entry points and backends (`runtime/dispatch.py`). Including HTTP 402 follows Hypomnema's existing `Session.Ready` treatment of spent quota as a wait (inferred). |
| Account state unreadable | Skipped with the read error | Inferred. The account may be refused or waiting. |

With an account stop, `site_search` can still serve search cards without contacting TikTok, as approved by
the owner on 2026-11-30. Agent-Reach ends the chain on a block.

Both TikTok routes already use the same request turn. The account records a refusal or wait before releasing
that turn, like `Request.turn` for other signed-in sources. yt-dlp reads `Session.Ready` in its probe, at the
start of its search and inside the turn before each video. Agent-Reach checks cooldown after taking its slot
(`runtime/dispatch.py`). The probe also works for pinned and health-test reads, where each backend runs on its own.
The separate host label preserves fallback on `need_login`. A skip reports the account's reason and deadline
when available. An earlier video still serves as a partial read.

The account refusal survives a restart. Its in-memory waits follow the existing expiry rules. Test again clears
a rate-limit rest and retains a spent quota until reset. These are the existing `Session.Ready` and `clearRests`
rules. Verification for this change uses fabricated TikTok responses.
