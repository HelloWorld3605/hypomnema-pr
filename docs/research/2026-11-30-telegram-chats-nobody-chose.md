# A Telegram chat the owner never chose

Date: 2026-11-30, for [issue #1532](https://github.com/kl3inIT/hypomnema/issues/1532). The table was gathered for the
issue at the commits named in it. For this note, two lines were read again in the code at those commits:
chigwell `telegram-mcp` `telegram_mcp/runtime.py` `is_chat_allowed` (no allowlist reads every chat; a set one
admits only the listed ids), and OpenClaw `extensions/zalouser/src/accounts.ts:47-48` (`groupPolicy ?? "allowlist"`).
The note [2026-11-27-chats-the-secretary-reads.md](2026-11-27-chats-the-secretary-reads.md) stays as written.
Inferences are marked.

## Hypomnema before

`inboxstore.DefaultReads(kind)` (`internal/controlplane/orchestration/inboxstore/chatreads.go:91` at `3539e546`)
read every direct chat and group the owner never set, the same for every source (owner, 2026-11-27). `skipped` in
`deploy/thu-ky/new-messages.mjs` used his saved choice when there was one. Otherwise it skipped a Telegram chat only
when `telegram_chats` gave it the kind `bot` or `broadcast`. A chat missing from that list had no kind, so it was
read, and since it was not in his list he could not switch it off on the screen.

## The references

| Project | A chat nobody chose | Where |
|---|---|---|
| OpenClaw `zalouser` (a personal account, the closest case) | Groups: allowlist by default, and one not listed is dropped. Direct chats: `pairing` by default, so an unapproved sender isn't let in and gets a pairing challenge | `extensions/zalouser/src/accounts.ts:47-48`, `monitor.ts:282-298,353-359`; `docs/channels/zalouser.md:91,104` (e0cdb71ce) |
| OpenClaw Telegram (a bot) | The same: groups `allowlist`, direct chats `pairing` | `extensions/telegram/src/security-audit.ts:64`, `bot-access.ts:72-77` |
| OpenClaw, when a channel's config block is missing | Groups fall back to `allowlist`, never to a more open default | `docs/channels/groups.md:398` |
| Claude Code's Telegram plugin (a bot) | Groups are off until each is added. Direct chats use `pairing`: the message is dropped until approved | `external_plugins/telegram/ACCESS.md`, `server.ts:130` (73c8cf3) |
| Hermes Telegram (a bot) | When `group_allowed_chats` gates the groups ("a typical setup", in its docs), messages from groups not listed are silently dropped | `website/docs/user-guide/messaging/telegram.md:1339` (e93b3da9a8) |
| chigwell `telegram-mcp` (a personal account) | Reads everything by default. Once `TELEGRAM_ALLOWED_CHAT_IDS` is set, only the listed chats, and ids match exactly by type | `README.md:920-938`, `telegram_mcp/runtime.py:1613-1627` (039b8d7) |

- Most of these don't let an unchosen chat in by default. chigwell does, until its allowlist is set.
- Most of them decide who may talk to an assistant. Hypomnema's check only chooses what the secretary reads by
  itself. Applying their default to reading is an inference; chigwell's allowlist covers reading directly.
- Waha and Evolution API read groups by default (the 2026-11-27 note).

## Decision

| Decision | From |
|---|---|
| On Telegram the secretary reads a chat by itself only when the owner's saved choice for it is on; every other one is off, whatever its kind (new, direct, group, bot, channel or missing from the list) | owner, 2026-11-30; OpenClaw's allowlist, chigwell's allowlist once set |
| Zalo, WhatsApp and Lark keep their defaults: direct chats and groups on, bots off | owner, 2026-11-27 |
| A chat is matched by its account and exact id | chigwell's exact ids; OpenClaw `zalouser`'s matching by id |
| An `inbox_chats` answer with no Telegram default is read as off; when the choices cannot be read, none of his chats is read | OpenClaw's fallback for a missing config block; #1270 |
| No pairing message and no new notice about an unchosen chat | Claude Code plugin's `allowlist` policy, which drops without replying |
| A chat that is off is still kept, and a Bot still reads it when asked | owner, 2026-11-27 (#1270) |

The trade-off: when someone new writes on Telegram, the secretary does not report it until the owner switches that
chat on. No migration and no saved choice changes: a chat without a saved choice is off under the new rule.
