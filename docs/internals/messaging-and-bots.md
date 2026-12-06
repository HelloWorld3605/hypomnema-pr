# Messaging, Channels, Bots, and Routines

This layer connects the owner and external messaging platforms to Bots (`pi` running on the control plane host),
Routines, Inbox workflows, and media/meeting pipelines.

## Coordinator and Bots (`internal/controlplane/coordinator`)

- **One `pi --mode rpc` per active chat.** The coordinator supervisor starts `pi` on demand when a chat has queued
  input (`orchestration/chatqueue.go`) and stops it after idle timeout. Restarting reuses the same session ID so `pi`
  keeps its own session file while `orchestration` remains the durable record of chat messages.
- **Bubblewrap isolation under OS user `coordinator`.** `deploy/coordinator/hypomnema-pi` runs each chat's `pi` as OS
  user `coordinator` inside a bubblewrap box with a clean environment. Prompt/instructions/memory/config/skills are
  mounted read-only; only the Bot's folder and the chat's session directory are read-write.
- **RPC protocol invariants.** `pi` speaks LF-delimited JSONL on stdin/stdout (`message_end` authoritative, turn ends
  at `agent_settled`). `pi`'s own auto-retries are disabled so the supervisor owns restart and delivery concurrency
  (`maxDeliveries` bounds concurrent launches on the host, not total running `pi` processes).
- **Compaction summaries are Hypomnema's, reference-only.** `deploy/coordinator/pi-compaction.mts` answers `pi`'s
  `session_before_compact` for every chat: a rule goes under Rules only when the owner stated it as standing; a limit
  given for one list, task or day stays with that item (owner, 2026-12-06, #2176). The summary is stored after a prefix
  saying the latest message and the Bot's memory win over it (Hermes `context_compressor.py:281-320`). `pi` still keeps
  the recent turns verbatim (`keepRecentTokens`), and writes its own summary if the hook throws or its request passes
  its 120-second deadline (OpenClaw's `compactWithSafetyTimeout`, Hermes's compression timeout), from the previous
  summary without the prefix.
- **Scoped host launchers.** File browsing (`HYPOMNEMA_BOT_FILES_COMMAND`), deleted chat cleanup
  (`HYPOMNEMA_CHAT_RM_COMMAND`), background commands (`HYPOMNEMA_BACKGROUND_COMMAND`), and script Routines
  (`HYPOMNEMA_ROUTINE_COMMAND`) all cross the OS-user boundary via narrow `sudo -n -u coordinator` launchers. Never
  give the `coordinator` user access to the control plane's DB, `env`, or vault keys.
- **A Bot's GitHub reach.** A Bot's `repos` say which Runs are its own (issue #1334); its scope of a `github.com`
  Connection says which repositories its `gh` reaches (issue #2237, [controlplane](controlplane.md)). Its prompt names
  them, in a chat and in a group.
- **Live masking.** `secretmask.Masker` redacts agent-read vault values in live streaming frames as well as persisted
  chat messages.
- **Main chat and Bot-scoped new chats.** Each Bot has one `main_chat` (`bots.main_chat`) opened by a click on the Bot
  (except when a secondary chat waits on the owner and the main chat does not, in which case the Bot row opens the
  newest waiting secondary chat) and written to by `POST /chats/main` and `hypomnema chat` (creating one when the Bot
  has none). `POST /chats` (a Bot's New chat, `hypomnema chat --new`, `/new` in web or CLI) creates a separate chat and
  never changes `bots.main_chat` or moves open Runs (issue #2156; replacing OpenClaw `/new` per owner 2026-12-05, after
  OpenMausBot `server/main-thread.ts:24-26` `mainThreadChoice`). Only Set as main chat (`PATCH /bots/{id}` `main_chat`,
  Bot row menu, `hypomnema chats main <chat>`) changes a Bot's main chat; deleting the main chat clears the pointer.

## Channels (`internal/controlplane/channels`)

- **Shared runtime, pluggable transport.** `channels` owns allowlists, deduplication, group/mention rules, `/new` and
  `/stop` commands, reply streaming relays, and interactive question cards. Vendor transports live in subpackages behind
  the `Channel` registry (`channels/lark` and `channels/whatsapp`; `.golangci.yml` `depguard` keeps Lark's SDK inside
  `channels/lark`). What a service cannot do is said by its `Capabilities`, not by checks of its kind: WhatsApp has no
  organization, so only Lark's direct messages are checked against one; only WhatsApp keeps a group's context
  (`GroupContext`) and sends a card's choices as a numbered list (`TextChoices`).
- **Closed by default.** A Channel refuses callers not on its allowlist. A public or untrusted channel never assigns
  work directly — it must pass through a Gate answered by the owner.
- **Several Channels may bind to one Bot.** Each Channel maintains its own persistent connection and maps external DMs
  or enabled groups to chats with its target Bot via `orchestration/channelstore`.
- **Settings are scoped by kind.** Every kind shares `channels.Service`, and each kind's API takes `Service.Of(kind)`:
  the Lark API never lists, changes or removes a WhatsApp Channel, and the reverse. A name is one Channel's across kinds.
- **Groups: off, then mention or reply, else context.** A group is off until the owner switches it on. In one that is
  on, the bot answers a mention of it. A Lark group drops messages with no mentions before they are kept
  (`channels/ingress.go`); messages with other mentions (`@all` included) have their id kept in the de-duplication
  record and never reach the Bot's context (`channels/groups.go`). A
  WhatsApp group (`GroupContext`) also answers a reply to the bot's own message (`Message.ReplyToSender`), or every
  message when the owner set the group so; its other messages from senders the mode allows are kept in memory, the
  last 50 a group, and open the next answered message between OpenClaw's markers (`channels/history.go`); a restart
  forgets them. Imitations of the markers and labels in what people wrote are defused (`channels/labels.go`).
- **A group's chat has no Bot memory.** It is marked `chats.channel_group`, so `pi` starts with `--group` and the
  memory tool is not offered, for every kind.
- **The bot's own WhatsApp number is a Channel, never the owner's number.** `channels/whatsapp` links it as a device by
  QR, with its session in `whatsapp-channels.db`, which `messaging/whatsapp.Sessions` opens and which refuses
  `whatsapp.db`, under its name or a hard link: a Channel never opens, changes or logs out the owner's session. A
  WhatsApp reply is sent once when it ends (no edits), a question is a plain message whose choices are numbered,
  answered by quoting it with a choice's number or label, or with words when it has none, and a linked-again device
  is used from the next start.

## Linked messaging accounts and Inbox

- **Owner's linked accounts (`internal/controlplane/messaging`).** `messaging` manages sessions where the owner links
  their own messaging account (`messaging/whatsapp` via `whatsmeow` + `whatsapp.db`, `messaging/zalo`,
  `messaging/telegram`), mirroring chats and sending replies as the owner. A number of the bot's own is a Channel
  (above), with a sessions file of its own.
- **Inbox (`internal/controlplane/inbox` + `orchestration/inboxstore`).** Separates store from logic: `inboxstore` owns
  to-do items, state transitions, and history; `inbox` reads owner chats as evidence and sends replies from Inbox items.

## Routines (`internal/controlplane/routines`)

- **Two execution modes.** A Routine runs either as a prompt turn delivered into its Bot's chat or as a script launched
  under `coordinator` via `HYPOMNEMA_ROUTINE_COMMAND`.
- **Claiming and grants.** `orchestration/routinestore` owns schedules, due-run claiming, pruning, and owner grants.
  Failing Routines notify the owner through the main Bot's chat and Lark Channels.

## Meetings, speech, videos, and Muse

- **Meetings (`internal/controlplane/meetings` + `orchestration/meetingstore`).** Manages disk recordings, live
  multi-track audio mixing, transcription (`internal/controlplane/speech`), speaker suggestions, and note generation.
- **Videos (`internal/controlplane/videos`).** Composes narrated/captioned demo videos (`compose`, `captions`) using a
  pinned `ffmpeg`/`ffprobe` binary (`videos/ffmpeg`) and voice cache.
- **Muse (`internal/controlplane/muse`).** Drives `muse.ai` accounts inside control-plane-owned browser contexts
  (`browser`) with its own `muse.db` and media directory, isolated from agent browser sessions.
