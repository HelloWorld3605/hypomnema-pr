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
- **Live masking.** `secretmask.Masker` redacts agent-read vault values in live streaming frames as well as persisted
  chat messages.

## Channels (`internal/controlplane/channels`)

- **Shared runtime, pluggable transport.** `channels` owns allowlists, deduplication, group/mention rules, `/new` and
  `/stop` commands, reply streaming relays, and interactive question cards. Vendor transports live in subpackages behind
  the `Channel` registry (currently `channels/lark`; `.golangci.yml` `depguard` keeps Lark's SDK inside
  `channels/lark`).
- **Closed by default.** A Channel refuses callers not on its allowlist. A public or untrusted channel never assigns
  work directly — it must pass through a Gate answered by the owner.
- **Several Channels may bind to one Bot.** Each Channel maintains its own persistent connection and maps external DMs
  or enabled groups to chats with its target Bot via `orchestration/channelstore`.

## Linked messaging accounts and Inbox

- **Owner's linked accounts (`internal/controlplane/messaging`).** `messaging` manages sessions where the owner links
  their own messaging account (`messaging/whatsapp` via `whatsmeow` + `whatsapp.db`, `messaging/zalo`,
  `messaging/telegram`), mirroring chats and sending replies as the owner.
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
