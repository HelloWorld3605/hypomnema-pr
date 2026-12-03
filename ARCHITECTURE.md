# Hypomnema architecture

This page states what is implemented today, and nothing else. The target is in [docs/vision.md](docs/vision.md);
planned work is in GitHub issues and never appears here as a fact. Update this page in the change that makes a
statement true or false.

## Binaries

The two binaries and what talks to them, as `serve` wires them (`internal/controlplane/controlplane.go`) and the node
runs them (`internal/node`); each box names its package.

```mermaid
flowchart TB
    OW["Owner: web client, hypomnema CLI"]
    LK["Lark app"]
    subgraph CP["cmd/hypomnema serve: the control plane, on zm"]
        CAPI["client API, web client<br/>clientapi, webui"]
        CH["Lark Channels<br/>channels, channels/lark"]
        ORC["Runs, Tasks, Dispatches, chats, scheduler<br/>orchestration"]
        CO["coordinator: one pi per chat<br/>coordinator"]
        AAPI["agent API<br/>agentapi"]
        GW["model gateway, web search, Images, Audio<br/>modelgateway, websearch, speech"]
        SP["service proxy, Integrations<br/>serviceproxy, integration"]
        DB[("one SQLite file<br/>shared/sqlite; the vault's secrets in it")]
    end
    BOT["Bot: pi --mode rpc in a bubblewrap box<br/>deploy/coordinator/hypomnema-pi"]
    subgraph ND["cmd/hypomnema-node run: each node"]
        D["daemon<br/>node/daemon"]
        W["workers under a shim: Claude Code,<br/>Codex, omp, opencode (node/runner)"]
    end
    PROV["subscription accounts: Codex, Claude, Antigravity;<br/>OpenAI-compatible providers"]
    EXT["Google, Lark, Superset, AWS"]

    OW -- "/api/v1" --> CAPI
    LK <-- "persistent connection (Lark SDK)" --> CH
    CAPI --> ORC
    CH --> ORC
    ORC --> DB
    ORC -- "messages, wake-ups" --> CO
    CO -- "RPC on stdin and stdout" --> BOT
    BOT -- "hypomnema CLI, pi's token" --> CAPI
    BOT -- "hypomnema mcp" --> AAPI
    BOT -- "/v1, chat's key" --> GW
    D <-- "nodeapi: /node/v1 hello, WebSocket" --> ORC
    D --> W
    W -- "hypomnema-node mcp" --> AAPI
    W -- "/v1, Dispatch's key" --> GW
    AAPI --> SP --> EXT
    GW --> PROV
```

| Binary | Commands | What it does today |
|---|---|---|
| `cmd/hypomnema` (control plane) | On the server: `migrate`, `serve`, `version`, `nodes`, `machines`, `accounts`, `tokens`, `users`, `secrets`, `gateway`; without the database: `files serve`, `update`, `tool`; over the client API: `login`, `whoami`, `run`, `runs`, `tasks`, `questions`, `answer`, `chat`, `chats`, `bots`, `setup`, `routines`, `memory`, `artifact`, `integrations`, `hosts`, `approvals`, `channels`, `profiles`, `providers`, `repos`, `models`, `skills`, `web`, `image`, `browser`, `superset`, `pi-models`, `model-key`, `ci` (`hypomnema help` lists each one's subcommands) | `migrate` brings the database schema up to the binary's version; `serve` refuses any other schema, then serves `/livez`, `/readyz`, the node API, the client API, the model gateway and the web client, and runs the scheduler loop; the other commands are the owner's and the coordinators' (below) |
| `cmd/hypomnema-node` (node) | `install`, `init`, `check`, `run`, `service`, `tool`, `shim`, `mcp`, `gitssh`, `gh`, `git-credential`, `hypomnema`, `version` | `install --url` puts the node on the machine (below); `init --url --token-file` writes the node's configuration; `check` says hello once and lists the CLIs it found; `run` runs the daemon with a runner per runtime (Claude Code, Codex, and ACP for omp and opencode); `tool` runs an integration's tool through its launcher (below); `service` prints a systemd user unit; `shim` runs one worker and `mcp` serves its tools (both started for a worker, not by hand) |

Configuration comes from the environment: `HYPOMNEMA_HTTP_ADDR` (default `127.0.0.1:8080`),
`HYPOMNEMA_DATABASE_PATH` (required, absolute), `HYPOMNEMA_LOG_LEVEL`, `HYPOMNEMA_LOG_FORMAT` (`json` or `text`),
and the vault's root keys: `HYPOMNEMA_VAULT_KEYS` (a comma-separated list of `id:base64` entries of 32 bytes) with
`HYPOMNEMA_VAULT_ACTIVE_KEY_ID`, set together or not at all.
Which runtime and model workers use is stored, as profiles (below), and which model a Bot uses in the Bot, not
configured.
`HYPOMNEMA_COORDINATOR_COMMAND` (a JSON array) starts pi for a chat id appended to it; unset, chats keep their
messages and nothing answers. `HYPOMNEMA_BOT_FILES_COMMAND` (a JSON array, `sudo -n -u coordinator
/usr/local/bin/hypomnema files serve --root <the Bots' folders>`) reads a Bot's folder for the Files panel and for
the files a Bot sends into a Lark chat; unset, the panel shows only the Tasks' worktrees and a Bot's files are not
sent. `HYPOMNEMA_ROUTINE_COMMAND` (a JSON array) runs a script Routine for
the Bot's id and the Routine's id appended to it; unset, a script Routine's run fails and says so.
`HYPOMNEMA_CHAT_RM_COMMAND` (a JSON array, `sudo -n -u coordinator /usr/local/bin/hypomnema-chat-rm`) removes a
deleted chat's files of pi for the chat's id appended to it (issue #484); unset, they stay and the deletion says so.
`HYPOMNEMA_BACKGROUND_COMMAND` (a JSON array, `sudo -n -u coordinator /usr/local/bin/hypomnema-background`) runs a
Bot's background commands as systemd user units of the coordinator (issue #1084, below); unset, it is
`HYPOMNEMA_COORDINATOR_COMMAND` with `hypomnema-background` in place of a final `.../hypomnema-pi`, the launcher
`setup-coordinator.sh` installs beside it, so an update needs no new line in the env; with neither, a background
command is refused and says so.
`HYPOMNEMA_PPROF_ADDR` (unset by default) serves Go's profiles (`net/http/pprof`, under `/debug/pprof/`) on a
listener and mux of their own, never on `HYPOMNEMA_HTTP_ADDR` (issue #586, as Coder's `--pprof-address`); only a
loopback `host:port` such as `127.0.0.1:6060` is taken, anything else stops the start. A profiler that cannot
listen is logged and the control plane serves without it, as Coder's does.
The web search providers' keys are vault secrets named `web-search-<provider>` and `web-search-<provider>-<n>`;
which providers are on and the keyed ones' order are set on Settings → Gateway → Web search and stored (see "Web
search and fetch"). The audio providers' keys are vault secrets named `speech-<provider>` and
`speech-<provider>-<n>` (see "Audio").

How a message reaches a Bot's pi and its reply comes back (`internal/controlplane/coordinator`,
`orchestration/chats.go` and `chatqueue.go`, `internal/controlplane/channels`, `deploy/coordinator/hypomnema-pi`).

```mermaid
flowchart TB
    WEB["web chat, hypomnema chat<br/>client API, SSE stream"]
    LK["Lark: a direct message,<br/>a group's mention"]
    CH["Lark Channel<br/>channels, channels/lark"]
    CHAT["the chat: chat_messages<br/>orchestration/chats.go"]
    Q["chat_queue<br/>while pi works"]
    WK["wake-ups from its Runs' events<br/>WakeChats"]
    SUP["supervisor: one pi per chat,<br/>stopped after 30 min idle (coordinator)"]
    subgraph BOX["bubblewrap box, user coordinator (hypomnema-pi)"]
        PI["pi --mode rpc"]
        RO["read-only: prompt.md (instructions, memory),<br/>models.json, settings.json, mcp.json,<br/>the chat's skills folder, AGENTS.md"]
        RW["read-write: the Bot's folder,<br/>the chat's sessions"]
        MCP["hypomnema mcp: memory, show_artifact, routines,<br/>web_search, web_fetch, generate_image,<br/>audio_transcribe, audio_speak,<br/>muse_ask, muse_chats, muse_messages,<br/>listen_search,<br/>the browser's, the phone's,<br/>superset_* with a Superset account,<br/>whatsapp_*, zalo_* on the owner's turn,<br/>chat_search over its own chats"]
    end
    GW["model gateway /v1<br/>the chat's key (hypomnema model-key)"]

    WEB <-- "the owner's messages in;<br/>messages, artifacts out" --> CHAT
    LK <--> CH
    CH <-- "a person's message, with its sender, in;<br/>reply relay out: text, MEDIA: files, artifact links" --> CHAT
    CHAT <-- "held while pi works,<br/>moved in when the turn settles" --> Q
    WK --> CHAT
    CHAT <-- "a prompt when pi is idle, a steer on send now;<br/>replies and tool calls kept" --> SUP
    SUP <-- "RPC on stdin and stdout" --> PI
    SUP -. "live text, tools, working: memory only" .-> WEB
    PI --- RO
    PI --- RW
    PI -- "MCP stdio" --> MCP
    MCP -- "agent API, pi's token" --> CP["control plane: agent API"]
    PI --> GW
    MCP -. "show_artifact, routines: the files of the Bot's folder" .-> CP
    CP -. "artifact card" .-> CHAT
```

The coordinator (`internal/controlplane/coordinator`, issue #41 PR 3): `serve` runs one `pi --mode rpc` per chat
that has something for pi, as the chat's Bot (`--bot`, and `--group` for a Lark group's chat) with the chat's model
(`--provider`, `--model`, `--thinking`),
and stops it after 30 min idle by closing its stdin, whatever background commands its chat runs (below); it starts again with the same session id. pi's own retries are off. When pi is
idle it is given one `prompt` of one kind (issue #1172): the owner's messages, or the control plane's lines (wake-ups
and the line that continues a cut turn), never both, as OpenClaw, Hermes's gateway and t3code give a notification
its own turn. The kind that waited longest goes first, by when each was written; only what was sent is marked
delivered, once pi accepted it, and the rest goes when that turn settles. An owner
message written while pi works, from the web, the CLI or Lark, or while others still wait, goes into the chat's
queue (`chat_queue`, issue #497, after OpenMausBot's `server/channel-queue.ts`): off the transcript until the turn
settles, when the supervisor moves the queue into the chat in order and sends it as the owner's turn. Wake-ups also
wait for the turn. The owner may remove a queued message or send it now, which moves it into the chat and goes to
pi at once as a `steer` (read after the running tool calls, before the next model call). A steer pi answers `queued`
is marked delivered only once pi read it (a user `message_start`, or the turn settling without a stop), as t3code's
pi adapter counts it, and is never sent twice to one pi. A stop sends `clear_queue` before `abort`, and a steer pi had
not read goes again as the owner's next turn; one a pi that exited never read goes to the next pi. The chat's stream sends the
whole queue as a `queue` frame when it opens and whenever it changes. The supervisor makes a pass (wake the chats
of their Runs' new events, deliver, stop idle pi) every 5 s and on each commit signal. A pass with nothing to do
commits nothing, so it does not wake itself (issue #586). It keeps a signal that came during its pass, unlike the
scheduler's `Loop`: a delivery waits on pi, and an owner's message or pi's own rows committed meanwhile go at once.

New owner-role messages record their source in `chat_messages.via` and `chat_queue.via` (issue #1563).
The client API sets `web` for an authenticated session cookie and `api` for an authenticated bearer token.
Channel delivery sets `channel` for both its owner and other people. Moving a queued message copies its source.
Older rows and paths without a source keep `NULL`. The column is storage metadata and has no effect on turn
ownership or the public API.

pi's activity is kept and relayed as Omnara does (issue #41 PR 4): each assistant `message_end` is kept as
the coordinator's message with its text and thinking as parts, and each finished tool call as a `tool` message with
its arguments and result (at most 16 KiB). Text as pi writes it, tools starting and ending, and working or idle go to
the chat's watchers from memory only and are never stored. A reply that ends in an error is followed by a `failed`
row. `abort` stops pi's turn and marks it as stopped by the owner (issue #267, after OpenMausBot's
`server/person-stops.ts`): while marked, the `message_end` whose `stopReason` is `error` or `aborted` keeps its text
and a `stopped` row ("Stopped") in one write instead of a failure, and a turn that ends with neither gets the row at
`agent_settled`, where the mark clears. A turn that a restart cuts continues by itself (issue #716, after Hermes's
interrupted-turn markers, `tui_gateway/turn_marker.py` and `session_auto_continue.py`): pi's `agent_start` marks the
chat in the store as that pi process's (`chats.turn_started_at`, `turn_token`, `turn_attempts`, migration 112) and
`agent_settled` clears the mark, as does a pi that exits while the control plane runs; each pi clears only a mark
with its own token, so an old pi's exit never clears the turn of the chat's next pi (Hermes's compare-and-swap
clear). A pi the control plane stops keeps it. As the control plane begins to stop, at the update's begin
(`BeginUpdate`, once its marker is written) and again when the supervisor stops every pi, it writes
`chats.turn_cut_at` for every marked turn before it waits for the turns (issue #1162, migration
170, after Hermes's gateway, which marks its running sessions resume-pending before its drain wait,
`gateway/run_shutdown.py` `_mark_running_sessions_resume_pending`); a new turn's mark, a continuation and a cleared
mark clear it. As the supervisor starts, a chat whose turn was cut at most an hour ago, or, with no cut written (a
crash), whose mark is at most an hour old (Hermes's gateway freshness, `gateway/run.py`
`_AUTO_CONTINUE_FRESHNESS_SECS_DEFAULT`), and was continued fewer than 2 times gets the line "Restarted for an update; continuing." (a `system` row of kind
`continued`, given to pi, which pi reads as "the control plane restarted for an update and cut your previous turn …
check the current state before redoing anything, then finish the task", and lists its commands on a node with
`node_process` before running one again, issue #1060: pi reads this prompt in place of the line, which is the
owner's to read; it is no turn input of its own, so a turn
that was the owner's stays his for `OwnerTurn`), one attempt more and its mark from now; any other mark is cleared
with the line "A restart cut this turn; send a message to continue." (kind `cut`, not given to pi). A `continued`
line an earlier start wrote and pi never had is voided (marked delivered) whenever a later start writes a line
for the chat or holds the cut turns. The partial transcript stays as kept; both lines reach a Channel's chat as a
message of their own. Each cut turn is logged (`event=coordinator.cut_turn`) with `continued`, `attempts`, `age`
and `age_from`, which says whether the age runs from the cut (`cut`) or from the turn's start (`start`). A start that finds marks is recorded (`restart_boots`); when it is the third of starts no
more than 5 minutes apart (Hermes's restart-loop guard, `gateway/restart_loop_guard.py`), nothing is continued, the
marks stay and every undelivered `continued` line is voided. The supervisor lists the chats whose pi works on a
turn or starts (`WorkingChats`), which the control socket gives `hypomnema update`, and while an update runs
(`selfupdate.Updating`, below) it starts no pi and gives an idle pi no new turn (compactions included); a running
turn goes on, and what is written waits for the update to end. A pi start never holds the supervisor's lock while
it runs (issue #1520, after Coder's `agent/x/agentmcp/manager.go` reload): the chat is claimed by a pending start
under the lock, the key, the token and pi (the launcher and `set_auto_retry`) are made outside it, and pi is
installed under the lock again, where the update is marked too (`BeginUpdate`, below). A second caller for the chat
waits for that start, bounded by its own context, so one chat never starts two pis; a pi that exited before that
caller woke is not given to it, and it looks again (issue #1570). A start that an update, a stop
of the chat (`Stop`, which waits for it) or the supervisor's stop overlapped is stopped at its install, before it is
given anything, and its key and token end; `event=coordinator.started` is logged only for a pi installed, and
`event=coordinator.start_dropped` for one stopped there. A pi is stopped by closing its stdin and killed 30 s later;
its stdout and stderr are copied by `os/exec` and the launcher is waited for from its start, so pipes that something
the launcher left behind still holds (a child of an owner's own launcher; the default one's box ends with it) are
given up 30 s after it exited (`Cmd.WaitDelay`, as a Routine's script is run; issue #1570). The update thus no longer waits for a start, as it did
until #1520. `Key` answers during a start with the key made for it. Each pass delivers to each chat in a goroutine
of its own, one at a time per chat (OpenClaw's session lanes of 1, `src/process/command-queue.state.ts`) and at most
4 chats at once, the rest waiting for a free slot (owner, 2026-11-30, PR #1541: below OpenClaw's `main` lane floor of
8, `src/config/agent-limits.ts`, since zm often has little CPU left and `set_auto_retry`'s 30 s cover the
launcher's commands too). The limit bounds the deliveries in progress, not the pis that run, so it does not lower
the memory of the pis once started; a delivery keeps its slot through its start and its prompt, and a chat whose
delivery runs is skipped and gets a pass when it ends, so a slow start holds up neither other chats nor the rest of
the pass, while fewer than 4 starts are slow at once.
Measured on a test machine with pi 1.5.2 and a fake provider (2026-11-30, PR #1541): one start peaks at about 180 to
210 MiB RSS (pi about 110, its `hypomnema mcp` about 56), 8 at once at about 1.33 GiB. The whole start, from the
launcher's first command to pi's answer to `set_auto_retry`, which `commandTimeout`'s 30 s cover too, took a median
of 15.1 s and at most 16.6 s for 4 at once on 4 cores saturated by 32 busy processes (14.8 s and 15.5 s one at a
time), and 4.2 s and 4.9 s under a lighter load (2.7 s and 2.8 s one at a time). Whether the control plane stops is read from `Run`'s context, not the one pi
reads with (a pi a compaction started reads with its own). An owner message may carry files (issue #343): each is kept on the
message (`chat_messages.attachments`, a JSON array of name, path, size and type; migration 64) and must be a file of
`attachments/<chat id>/` in the Bot's folder. pi gets the text and a line a file with that path, relative to the Bot's
folder, which is pi's working directory in its box (the launcher's `--chdir`) and against which pi's tools resolve a
relative path, after OpenMausBot's `pathForFile` and Orca's attachment paths. A Lark message carries none. A
client may choose a chat's id (`POST /chats` `id`, issue #357, after t3code's `newThreadId()` before the thread
exists): it must have the shape the server makes (`cht_` and 26 characters of a-z and 2-7, `platform.IsID`) and not be
taken (409). Before a chat with that id is made, the folder calls the attachments use (tree, folders, uploads, delete)
take `bot`, naming the Bot whose folder `bot` is; once the chat is made, `bot` must be its Bot (409). A Bot has
one **main chat** (issue #471, after OpenClaw's main session per agent, `src/routing/session-key.ts`, and Hermes
Desktop's Bot Chat): `bots.main_chat` (migration 138, `Bot.main_chat`) points at the chat a click on the Bot opens
and the web and the CLI write to. `POST /chats` (the web's New chat, `hypomnema chat --new`) makes a chat that
becomes its Bot's main chat in the same write, as OpenClaw's `/new` starts a new session (`/new` typed in a web
chat does the same for that chat's Bot and opens the new chat; `hypomnema chat /new` is `--new`); `POST /chats/main`
returns the Bot's main chat, making one when it has none, read and made in one write so that the web and the CLI
at once end in one. The web's first message to a Bot with no main chat goes through it with the id its page chose
(and its title and model, used only when the chat is made): a main chat the CLI made meanwhile is answered instead
(200, its own id), the message goes there, and files put under the page's id are refused rather than lost. Which
of the two a first message is, the page reads in the Bots: one sent before they are read waits for them, still in the
box and the draft, and a read that fails or a browser gone offline says so and leaves it there (issue #1055); a chat
already under the page's id (409) is one a send of this page made whose answer was lost, and the message goes to it. A Lark chat (direct or a group's, mapped in `channel_chats` as before) and a Routine's chat are
never a main chat. The former main chat is not archived: every chat keeps its id and its whole lifecycle (ended
Runs and the wake-ups it was given, approvals, Routines and their report cards, the queue, a cut turn, files,
artifacts, pi's sessions), and only leaves the sidebar's row; its open Runs move to the new main chat (issue #1169,
Run custody below). Deleting the main chat clears the pointer, and the next message
from the web or the CLI makes another. The owner also points a Bot at one of its own chats (issue #923, after
OpenMausBot's "Set as main thread", `mainThreadChoice` in its `PATCH /api/bots/:id`): `main_chat` in `PATCH
/bots/{id}` (`BotChange`), only the owner (403 for the main Bot's pi), refused (400) for a chat of another Bot or not
there, a Routine's chat and a Lark chat; the web's Bot row menu and `hypomnema chats main <chat>` send it. Opening
another chat to read it (a card, a question, an approval, a link) does not move the main chat. A chat carries
`routine` (opened for a Routine's run: named by a run, or opened with a Routine's prompt) and `channel` (a Lark chat:
mapped in `channel_chats`, a group's, one someone other than the owner wrote in, or another person's chat from
before sender ids: titled "Lark: <name>", as migration 138 tells them, with a line Lark labelled "[Lark message from <name>, who is not the owner. …]", so
that a web chat the owner began with "Lark: " is not one), read in `GetChat` and in a list
by the same rules (`queries/chats.sql` `GetChatMarks`); neither is ever a main chat. The migration chose each Bot's main chat among its chats that are not a
Lark chat (no `channel_chats` row), a Lark group's (`channel_group`), another person's (a person message with a
sender, or a title "Lark: <name>"), a Lark chat a `/new` moved away from (an owner message with a file Lark sent,
kept under its `om_` message id, or a heard voice message) or a Routine's (named by a run, or opened with a
Routine's prompt): the one with the owner's latest message, then the one active latest; a Bot with none has no main
chat. An owner's Lark direct chat that a `/new` left with text alone keeps no mark of Lark, so a Bot a Channel talks
to got no main chat from the migration (owner, 2026-11-19): its first message from the web or the CLI makes one. `GET /chats?bot=` lists one Bot's chats, a page at a time
(`offset`); the first page also carries every Bot's main chat, every chat an Approval or a Connection request waits
in and, of a Bot with
no main chat, its latest chat that is not a Routine's run (the chat it opens, issue #923), whatever
their age, and each chat in a list carries `last_line`, the first line of its latest message of the owner or its Bot. A chat
has its own model and effort (issue #369, as a t3code thread, an Orca session and an Omnigent session do;
`chats.provider`, `model`, `effort`, migration 66, each NULL for its Bot's): `POST /chats` takes them and `PATCH
/chats/{id}` changes them, a field given replacing the chat's and an empty one giving it back to the Bot; the model is
checked as a Bot's is (one pi can reach, its provider found), the effort is one of the gateway's levels (`none` to
`max`). The Bot keeps its own as the default. What the chat runs with is its own, and its Bot's for the rest: a pi
that starts gets it as its flags (`none` is pi's `--thinking off`); a running pi gets a change before the chat's next
prompt that starts a turn, without a restart, by pi's RPC `set_model` and `set_thinking_level` (pi
`docs/rpc-commands.md`), the chat's gateway key made again first for a new model. A pi that refuses is stopped, and
the next pi starts with the chat's choice. pi's own default, when neither names a model, is had only at start. A
Lark message to the chat runs with the chat's choice too. How full a chat's context window is (issue #384) is pi's
own report: on each `turn_end` and `compaction_end` the supervisor sends pi `get_session_stats`, as Orca's
`refreshUsage` does, keeps its `contextUsage` with the chat (`chats.context_tokens`, `context_window`,
`context_percent`, migration 68; the window NULL before pi first reported one, the tokens and the share NULL right
after a compaction until pi's next answer) and, when it changed, sends the chat's watchers a `usage` frame; `GET
/chats/{id}` carries it as `context_usage`, both with `reserve_tokens`, the reserve the chat's pi is given for that
window (`orchestration.CompactReserve`, the one function `pi-settings` below uses too; issue #1009). `POST
/chats/{id}/compact` (owner only, 202) sends pi `compact`, starting pi when none runs, as OpenMausBot runs its
compaction as a turn: the chat reads working until it ends, a message sent meanwhile waits, `abort` stops it with a
`stopped` row, a failure ends in a `failed` row ("pi's compaction failed: …"), and a chat whose pi works is refused
(409), as pi aborts a running turn to compact. pi keeps its own 20000 recent tokens; its reserve is `pi-settings`'s
below. A compaction pi runs by itself that fails (above all "Context overflow recovery failed…", when a request stays
too large after pi compacted and tried again once) is kept as a `failed` row with pi's own text, as pi's interactive
mode shows it; pi then ends the turn and the chat stops working (issue #675).
pi counts an image as about 1,200 tokens whatever its bytes, so every chat's pi is given an extension,
`deploy/coordinator/pi-image-eviction.mts` (`--extension`, installed root-owned in `/usr/local/lib/hypomnema/`), that
on pi's `context` event, before each model call, sends the oldest tool-result images as `[image removed to save
context]` once the request's images pass 24,000,000 bytes of base64: in batches of 8, kept evicted for the session so
the cached prefix holds, never the newest 3 tool images nor an image a person sent, and only in the request, not the
session (Hermes's send-path eviction, `agent/image_eviction_policy.py`; issue #675).
A Bot's bash takes `background: true` (issue #1058): `deploy/coordinator/pi-background.mts`, given to every chat's pi
but a read run's, replaces pi's `bash` with pi's own plus that flag, as OpenClaw's exec continues the conversation when
a backgrounded command exits (`tools.exec.notifyOnExit`, on by default, `src/config/schema.help.runtime.ts:467-470`, `docs/tools/exec.md:171-173`), opencode's
shell says "You will be notified when it completes. DO NOT poll" and Claude Code's `run_in_background` re-invokes the
agent. Before a Bot polled its own `setsid nohup … &` jobs with `sleep 240; cat …log`, a new turn of its whole context
each time. Since issue #1084 the command is not pi's child: every restart of the control plane stops its service's
whole cgroup (`KillMode=control-group`, kept so that no pi is orphaned) and every pi with it, and with them the jobs a
Bot ran. The extension asks `POST /agent/v1/background` (`{kind: "start", command, cwd, timeout_seconds}`, pi's own
token, pi's shell prefix before the command), and the supervisor runs it as a transient systemd user unit of the
coordinator user, outside the control plane's cgroup, as OpenClaw keeps a durable command across Gateway restarts
(`docs/tools/exec.md:94-100`, `docs/gateway/background-process.md:140-235`, `src/agents/bash-process-systemd.ts`).
It does so through a root-owned launcher, `deploy/coordinator/hypomnema-background`, run as the coordinator
(`HYPOMNEMA_BACKGROUND_COMMAND`, by default beside `hypomnema-pi`): `start` writes the command to
`run/<chat>/background/<id>.sh` and starts
`hypomnema-bg-<chat>-<id>.service` with OpenClaw's properties (`Type=exec`, `RemainAfterExit=yes`,
`KillMode=control-group`, `TimeoutStopSec=5s`, `RuntimeMaxSec` its deadline, output appended to
`run/<chat>/background/<id>.log`), running it as pi's bash does, `<shell> -c <command>` in pi's shell (its
`shellPath`, else `/bin/bash`), in a bubblewrap box like a Routine's script's (the Bot's
directory read-write, the tools read-only, a private `/tmp`) with no token: pi's ends with pi, as OpenClaw's durable
commands launch without the Gateway's credentials (`exec.md:94`). `ExitType=cgroup` is left out: the box's PID
namespace ends what the command started when its shell ends. It starts only in the Bot's directory or below; pi never
reaches the user manager, which would let a command out of every box. The coordinator lingers
(`loginctl enable-linger`, `setup-coordinator.sh`), so its manager runs without a login. The tool answers at once
with the command's id (`bg_…`), its deadline and its output file, which pi's box reads (the run folder is bound
read-only), telling the Bot to end its turn if only waiting is left; `background_stop {id}` stops one (`stop`: SIGTERM
to the whole unit, SIGKILL 5 s later), as OpenClaw's `process kill` does. Its deadline is OpenClaw's 1,800 s unless the
call gives a `timeout` (`exec.md:192`). A control plane without the launcher refuses the call, saying so, as OpenClaw
never falls back to a command a restart would end. The control plane keeps a row per running command
(`chat_background_commands`: chat, id, a hash of the pi's token, start; no command text, as OpenClaw's
`bash-process-durable.ts:83-129`), written before the unit starts and taken out when it cannot start. The supervisor's
pass observes the units every 5 s while a row is there, and once after each start of the control plane (`list`: the
units' `systemctl show`), as OpenClaw's registry observes its durable units (`bash-process-registry.ts:809-814`), so
the first pass after a restart finds every command again by its unit's name. A unit that ended wakes its chat with
how it ended (its exit code, the signal, or that its timeout ran out, with OpenClaw's advice on retrying,
`bash-tools.exec-output.ts:117-118`), how long it ran by the unit's own clock, and the last 2,000 characters of its
output (`read`: the last 8,000 bytes), with its file when that is only its end ("Background command bg_… exited with
code 3 after 4m12s:" and the output's end, after `bash-tools.exec-notify.ts:245-260`); the row goes in the same write,
once, and only then is the unit let go of (`cleanup`: stop and reset-failed, OpenClaw's order,
`bash-process-durable.ts:445-449`), with its file unless the wake named it. A command whose unit is gone (the machine
restarted) is reported lost with its output's file (OpenClaw's missing unit, `bash-process-durable.ts:420-425`); a unit
no row names (its chat was deleted, or the control plane stopped between a wake and the let-go) is let go of; the pass
lists the units again while the last list had any, so the last command of a deleted chat is stopped too. Every 10
minutes, and at each start, the pass prunes every chat's files of commands that ended more than 3 hours ago (`prune`;
OpenClaw keeps an ended command's log at most 3 hours, `bash-process-registry.ts:24-26`). Like every wake-up it waits for a turn that runs and goes with the others as the
next prompt (OpenClaw's `session-event-batch.ts:34-58`). A pi is stopped when idle whatever its chat runs, and a
command is its chat's: the next pi of the chat stops it or is woken by it. A turn a restart cut is told that a command
its bash was running stopped with the restart and that a background one goes on (`cutturns.go`). A deleted chat takes
its rows. `node_exec`'s `background` is unchanged: it still answers through `node_process`. On
the server pi runs as the `coordinator` user through `deploy/coordinator/`: a root-owned launcher (`hypomnema-pi`,
a clean environment, only a chat id, a Bot's id and model flags, pi's own token on the first line of stdin), a
second one for a Routine's script (`hypomnema-routine`, below), a third that removes a deleted chat's `run/<chat>`
and `sessions/<chat>` (`hypomnema-chat-rm`, accepting only a chat id of the shape the control plane makes; issue
#484), a fourth that runs a Bot's background commands as systemd user units (`hypomnema-background`, issue #1084,
above), one sudoers rule limited to the four, the instructions
every Bot gets, pi's version with its lockfile (`package.json`, which Dependabot updates; the setup installs it with
`npm ci`), and the setup script the owner runs with sudo. Each pi, and each Routine's script, runs in a bubblewrap box
with a token of its own (issues #260 and #211, see Bots).
Logs are JSON on stdout; `serve` stops on SIGINT or SIGTERM and lets requests in flight finish. `/readyz` answers 503
with `Retry-After` while the database does not answer.

The database ([decision](docs/decisions/2026-11-07-sqlite.md)) is one SQLite file opened by `internal/shared/sqlite`:
one connection, WAL, `synchronous=FULL`, pragmas read back after opening; its directory is made 0700 and a new file
0600, and an existing file that group or others can access, or that another user owns, is refused (Linux).

Migrations are goose SQL files embedded in the binary (`internal/controlplane/orchestration/migrations`). One on
main is numbered (`00143_inbox.sql`); a new one is made with `make migration-create`, named by its time
(`YYYYMMDDHHMMSS_name.sql`, which sorts after every number), and `make migration-fix` (goose `fix`) numbers it after
main's last right before its pull request is merged; a push to main refuses one named by its time (issue #954). The
schema
holds Runs, Tasks, Task dependencies, Dispatches, Conversations, receipts, Dispatch effects, account
cooldowns, questions, the event log, nodes, accounts and client tokens, and the vault's secrets, which only the vault touches. `internal/controlplane/orchestration` is their only writer: named operations, each one `BEGIN IMMEDIATE`
transaction, every status change a guarded `UPDATE` checked against a transition table (`transitions.go`).

The life of a Run, from its creation to the report that wakes its chat (`orchestration` `scheduler.go`, `dispatch.go`,
`questions.go`, `chats.go`; `nodeapi`; `internal/node/daemon`, `runner`, `workertools`).

```mermaid
sequenceDiagram
    participant C as Owner or a Bot's pi
    participant CP as Control plane<br/>(clientapi, orchestration)
    participant N as Node daemon
    participant W as Worker
    participant G as Git host
    C->>CP: create a Run (repository, base branch), then Tasks with dependencies
    Note over CP: Loop, every 2 s and on each commit: a Task is ready when its dependencies succeeded.<br/>Schedule places it: among nodes that fit, prefer those without a recent expiry for the Task, then the most free capacity;<br/>an account or a gateway model; the Bot furthest below its guaranteed share goes first
    CP->>N: dispatch_offer (Task, repository, worktree, runtime, model, its gateway key, skills)
    N->>CP: accept (new epoch, 90 s lease)
    N->>N: fetch the skills, add the Task's worktree, start the shim
    N->>W: start the CLI with the first turn
    N->>CP: started, then heartbeats renewing the lease, transcript items
    opt the worker asks
        W->>N: ask (hypomnema-node mcp, bridge)
        N->>CP: question, to the coordinator or the owner
        CP-->>C: a wake-up in the chat (to the coordinator), or an open question (to the owner)
        C->>CP: answer (the first wins)
        CP->>N: answer
        N->>W: the answer to the waiting call
    end
    W->>G: push the branch, gh pr create
    W->>N: finish (summary, evidence, optional Gate)
    N->>CP: final report
    Note over CP: the Dispatch settles and its gateway key is revoked,<br/>the Task succeeds, fails, or is blocked by a Gate
    CP-->>C: a wake-up in the chat whose pi made the Run
    Note over CP: the Run finishes by itself once its Tasks and pull requests ended
```

- Runs and Tasks: create a Run, create Tasks with dependencies, cancel or reopen a Task, follow one up, finish or
  cancel a Run. A Task becomes ready when all its dependencies succeeded; a failed or canceled Task blocks every
  Task downstream of it; reopening a failed Task resets its failure count and unblocks them.
- A Run finishes by itself (issue #1802, `orchestration/autofinish.go`; Linear moves an issue to Done when its pull
  request merges; Orca waits a grace period before it cleans up and re-drives pending reports when a coordinator
  binds, `6c6a59a5a43`). `FinishSettledRuns` finishes an open Run with at least one Task, in one transaction that
  reads every condition again: all Tasks ended; no owner question and no review stall; every pull request of the
  Run (`pull_request_lookups` of any Dispatch of any Task, and the evidence of any non-review report) has a last
  `pull_request` escalation that says merged or closed (a `reopened` one, written on the App's `reopened` event by
  `ReopenPullRequest`, makes it open and followed again); no succeeded Task whose branch was not looked up yet
  (no lookup row and no settled report, or a lookup window still running); no merge recorded in the last hour
  whose CI on the base told no wake-up yet (a bound of 1 h, Orca's grace; `mergedci.go` has none, so a base that
  runs no CI would hold the Run for ever); and the Run is quiet for 5 minutes (no event, no wake-up written or
  given to its coordinator) with no wake-up still waiting in its chat. So a coordinator that is busy, or woken by a
  Task's end or a merge, can still add a follow-up or a review Task. The pass is made once at startup and after
  each of the minute's pull-request passes (`pullrequests.go`); it runs the same transition as `runs finish`
  (`transitionRun`, one `run.finished` event), and a Run finished or canceled by hand is not touched. A pull
  request that is not followed (no token) keeps its Run open for the coordinator or the owner.
- A follow-up (issue #666, `orchestration/followups.go`, migration 00101) asks more of a succeeded Task, or of one
  blocked at a Gate (issue #714), of an open Run whose worker's Conversation is still open: the note is kept in `task_follow_ups` (every one, in order, with
  who asked: the owner or the coordinator, by the token), the failure count is reset, and the Task goes from
  succeeded (or blocked) back to ready, the one transition from succeeded. A follow-up to a Task blocked at a Gate
  replaces the Gate: the Gate is canceled with the reason `superseded` (migration 00110), its `question.canceled`
  event names the follow-up, and the next Dispatch carries the note and no Gate, as Omnara cancels open questions
  on new input with the reason `superseded_by_input` (`commands_interactions.go:340-362`). Its next Dispatch continues the Conversation, and
  every Dispatch of the Task carries the newest note (`dispatches.follow_up_id`) until one that carries it
  succeeds, so a retry in a new Conversation or a handoff gets it too; the node puts it in the worker's first turn
  as it puts a resolved Gate. Without an open Conversation the follow-up is refused (409), and the error says to
  create a new Task that `continues` it (below). A follow-up, and the reopening of a failed Task, are also refused
  while another unfinished Task pushes to the Task's branch. Learned from Orca, whose finished worker gets a message "as a
  follow-up Task" (`skill-guides/orchestration.md`), Polly, which sends fixes "to the SAME implementer
  conversation", and omp's "Prefer messaging an existing agent" for follow-up work (`docs/tools/task.md`).
- A Task's branches (issue #690, `orchestration/branches.go`, migration `task_branches`). A new Task may name
  `continues: <task id>`: a Task of the same repository, of any Run, even a finished one, and whatever its status.
  It then works on that Task's branch and pushes into it (`tasks.push_branch`, that Task's own push branch, so a
  chain of them shares one branch), so that branch's pull request takes the commits and keeps its number and
  reviews; a pull request it has to open targets what the earlier Task's did. Or it may name `start_from: <branch>`
  (another Task's `hyp/<id>`, which resolves to the branch that Task pushes to, or a named branch git accepts) and
  `pr_base`: `start_from`, the default, for stacked work, or `run_base`. Both are refused together, and a branch
  git would refuse or that reads as an option never reaches a node. Creation is refused (409) while an unfinished
  Task, the continued one included, pushes to the same branch: one pusher per branch. The Task's
  `push_branch`, `start_from` and `pr_base` go to the node with the offer (empty for the defaults: `hyp/<id>`, the
  Run's base), and `published_head` accepts only the Task's configured push branch, or its own if unset, so the
  push is this Run's evidence for the pull request it updated. Tasks with non-default branches wait for a node
  that advertises `task_branches` at hello; older nodes still take Tasks with default branches. From the approved
  design for issue #690 (owner, 2026-11-20). Learned from Orca, whose worktree for a pull request starts at its head and pushes to it
  (`src/main/github/pull-requests/start-points/pr-start-point.ts:226-245`, at `38aa9119`), and t3code, whose
  worktree for a pull request sets its upstream to the head branch (`apps/server/src/git/GitManager.ts:1013-1069,
  3361-3390`, at `4d5bf2d5`), and whose stacked work takes the parent branch as `baseRef`
  (`docs/orchestration-v2/orchestrator-mcp-server.md:354-355`) and refuses a second worktree on an existing branch
  (`ThreadLaunchService.ts:443-448`). The one-pusher rule held by the control plane, and allowing only a Task's
  branch as a push target, are inferred; Hermes, by contrast, salvages a contributor's work into a new pull
  request (`AGENTS.md:41`), which is what this replaces.
- Dispatches: the scheduler loop creates one for a ready Task (`orchestration/scheduler.go`, `createDispatch`), in a new Conversation or continuing the open one. A worker
  whose CLI session outgrew the model's context window (the node's `context_overflow` on a `worker_error`) closes its
  Conversation as `context_overflow`, so the next Dispatch starts a new session instead of resuming one that fails
  again; the failure still counts toward the breaker (issue #1052, as Codex's error says to start a new thread,
  `codex-rs/protocol/src/error.rs:146-149`, and OpenClaw tells the user to `/new`). A node
  accepts it (a new epoch and a 90 s lease), reports it started, renews the lease, reports effects (intent,
  then done) and resources, and reports the outcome. A lost lease or an exit without a report makes the
  outcome unknown and blocks the Task; a report from the same epoch or a reattach by the same node and process ends
  it, and so does the node's next hello (issue #590, after Omnara's daemon reconciliation): one of the node's
  Dispatches that may still run (`starting`, `running`, `unknown`, `stop_unknown`) that the node neither claims nor
  holds with a queued accept or final report ends `failed` (`lost`), and one it claims whose worker never started (no
  process) ends `failed` (`start_failed`) and is released instead of reattached. A hello that only checks an install
  does not list what the node holds, and nothing it does not claim is ended. A claim still the node's at its epoch is
  answered `retain` and its lease is renewed, even one that ran out while the control plane was down; a heartbeat
  never renews a lease that ran out (issue #833, after Omnara's registration, which ends by renewing the lease,
  `machine_daemon_runtime_store.go:218-233`). A node whose lease heartbeat is refused ends its session and says
  hello again, as Omnara's daemon registers again when its heartbeat is refused (`machinedaemon/client.go:147-170`):
  the hello renews the lease, or offers the reattach once the Dispatch was marked unknown; it sends no heartbeat for
  a Dispatch whose reattach is still queued, and queues no second reattach while one is (issue #1498: a node that
  restarted before its reattach was answered would have its second refused and release the worker the first kept).
  A queued reattach older than the epoch the node holds was answered already (the node stopped between applying
  the answer and removing the report): it leaves the outbox unsent at the next replay, so it neither releases the
  worker nor holds back a reattach or a heartbeat at the epoch held (issue #1548). A reattach the control plane
  already took, sent again with or without its receipt (its answer lost, the receipt trimmed, or two queued by a node
  before #1498), gets the same epoch and a renewed lease, once the node, the process and the next epoch match (a lease that ran
  out once more since is restored first, `unknown` back to `running` at that epoch, and a repeat that renews nothing
  is refused; review round 1 of PR #1708); and a
  claim one epoch behind a running or stopping Dispatch that has a process is answered `reattach` (issue #1546,
  after Temporal's request id kept with the entity and Omnara's committed state deciding each claim). A stop that
  was not confirmed (`stop_unknown`) stays the node's at the same epoch: its claim at that epoch is answered
  `retain` with the lease renewed, at another epoch `release`; each heartbeat renews its lease and asks for the stop
  again, and only the node's `stopped`, a final report, or a confirmed `exited` (its payload says `confirmed`, or
  the node's hello said `confirms_exits`; the receipt hashes no payload) settles it (issue #1548, after Omnara sending an accepted terminate again). Ask receipts are kept
  out of the count trim, and an ask sent again at a later epoch under its report id gets the question kept at an
  earlier one, on the node's own live Dispatch; the hello's answer says `asks_across_epochs` (issue #1553). Only
  after a hello that said it, a node holds a question or an answer-ack behind its Dispatch's unanswered reattach,
  and the reattach's answer moves each one still queued to the new epoch in the same transaction, with its report id
  and its place in the queue, and a copy taken before the move is never sent at the old epoch; else it replays as
  before. A question's report id is derived from its bridge question
  (`rep_<dispatch>_q<seq>`), so a relay repeated after a restart sends the same report, and a question an earlier
  release queued under a random id and never marked is taken for the bridge question of the same text, withdrawn
  or not. A cancelled
  `ask` marks its bridge question `withdrawn`: the node never sends it, takes it out of its outbox, and checks the
  mark again just before a send; one already sent stays with the control plane (issue #1553). Nothing
  else ends an unknown Dispatch: no timer does, and no route or command settles one, but for the owner's
  `POST /tasks/{task_id}/end-stop` (`hypomnema tasks end-stop`), which ends a `stop_unknown` Dispatch and its Task
  `canceled`, never retried (owner, 2026-12-02). A cancel stops the Dispatch and cancels the Task only once
  the stop is confirmed; the worker's final report during the stop confirms it, as its exit does, and its own outcome
  is muted (issue #1496, Orca's report admission and worker-stop settlement), so a loop guard's stop fails the Dispatch
  with its reason and the Task is retried by the breaker. Worker errors, failed launches and lost Dispatches count toward a breaker of three with a
  back-off before each retry; rate limits cool the account (runtime, account) down on every node and are not counted; a login
  that is needed blocks the Task. A provider's refusal of the worker's request for its safety policy
  (`policy_refusal`, issue #1413) is not counted and never retried: the Task is blocked as `policy_refusal`, no
  backup, role-chain entry, account or model takes it over, its `task.status` event carries the provider's message,
  the model, the account when known (behind the gateway, the one its usage row names) and the provider's access page
  (`internal/shared/policyrefusal`), and the coordinator's wake-up says to tell the owner and not to reopen, replace
  or reword the work. Only the owner's token or session reopens it (`ReopenTask` answers a coordinator 409). The
  Codex CLI prints a typed refusal as the provider's message alone, so a `worker_error` whose Dispatch's gateway keys
  have a usage row recorded as a refusal settles as `policy_refusal` too (`refusedThroughGateway`). Every
  node call carries a request id and is answered once (receipts).
- `Reap` applies the timers in `limits.go`: queued Dispatches expire after 5 min, lost leases and unconfirmed stops
  are marked, and stalls (15 min without progress), Dispatches past 4 h and open questions to the owner after 1 h,
  then daily, are returned as escalations. Three unclaimed Dispatches expiring on a node within 30 min mark it
  unavailable and raise `node_unavailable`, even if it holds running claims (issue #858, after Nezha's windowed
  offline rule and Kubernetes' unreachable taint). Nothing is killed.
- A worker that loops is judged from its transcript (issue #359, after OpenMausBot's runtime contract, OpenHands'
  `StuckDetector` and Gemini CLI's loop detection): progress for the stall timer is a tool result that succeeded.
  The same tool with the same input failing with the same text three times in a
  row stops the worker; once the stop is confirmed the Dispatch ends `failed` (`worker_error`, counted by the
  breaker) with "Stopped after 3 identical errors: <tool>: <error>" as its summary (`dispatches.stalled_reason`),
  not `canceled`. A Task whose last two Dispatches failed with tool results and not one success fails at once,
  "Stopped after 2 attempts without a successful tool call", instead of being retried.
- A Dispatch that settles `failed` with the same failure class as its Task's previous failed Dispatch, and the same
  unknown cause when it was unknown (read from its status event, since settling clears the column), raises an
  escalation of kind `repeated_failure` (issue [#856](https://github.com/kl3inIT/hypomnema/issues/856), after
  OpenClaw's Workboard repeated failures and Hermes's `BLOCK_RECURRENCE_LIMIT = 2`): its `reason` is the class (with
  `:<cause>`), `count` the failed Dispatches in a row for it and `dispatches` their ids, newest first. It wakes the
  Run's chat as every escalation does; the Task's retries and the breaker go on unchanged.
- What a Task and a Run used (issue #856): when a Dispatch settles, `dispatch_usage` (migration 00121) keeps the sums
  of the model gateway's requests sent on its keys (`gateway_keys.dispatch_id`): requests, tokens, `cost_micros`
  and `unpriced`, so they outlive the gateway's 31-day purge. `TaskUsage` and `RunUsage` add each Dispatch's from
  the request rows while they are kept or from the kept sums, whichever counts more requests (a stream recorded after
  the Dispatch settled still counts); a Dispatch that sent the gateway nothing adds the tokens its runtime reported
  in its result, with no cost. `GET /tasks/{id}` and `GET /runs/{id}` (the Run and each of its Tasks) carry it as
  `usage`; `hypomnema tasks show` and `runs show` print it as "used:", the Task's panel as "Used" and a chat's
  docked Run under its Tasks.
- Questions: a worker asks the coordinator or the owner. A `wait` question keeps the worker running, pauses its stall
  and duration timers, and its answer reaches the node in the heartbeat reply until the node acknowledges it. A
  Gate is a final report: the Dispatch ends `gated`, the Task is blocked until the answer, and the next Dispatch
  resumes the Conversation with the question and answer. The first answer wins; the coordinator answers only what
  is addressed to it and can forward a question to the owner. Open questions close when their Dispatch settles (a
  `wait` question) or their Task is canceled (a Gate); a Gate never expires, but a follow-up replaces it (below).
  A worker's options (`ask`, and `finish`'s Gate) are each a label or `{label, allows_text}`, so a "change first"
  carries what to change; every question with options ends with an "Other" that takes text (a worker's own "Other"
  is moved last and made to take text), so a worker gives at most 9 options of its own and more are refused for it
  to cut (issue #714, after Omnara's "Other" with `AllowsText`, `interaction_tools.go:66-72`;
  `internal/node/workertools`).
  A question stands alone (issue #1219): `ask` and `finish`'s Gate take `questions`, one decision each and at most 3
  (Codex's `request_user_input`), each with a header of at most 30 characters (opencode) and options
  `{label, description}`, the description saying what choosing it changes and where it is learned from, the
  recommended one first. The first decision stays in the question's `text` and `options`, the next ones in `more`
  (migration `question_header_and_more`, with `header`), and the answer gives one choice for each, the next ones in
  its `more`; a question asked before is one decision with no header. A worker still may send one `question` with
  bare labels. The resumed worker is told each decision with its answer. Node and control plane update on their own
  schedules, so each says what it takes, as `StoreGuides` and MCP's initialize do: the control plane's offer says
  `question_parts`, and only then do the worker's tools offer several decisions and descriptions (else they offer
  one question, refuse several, and write a header or a description into its text); the node's hello says
  `question_parts`, and a node that does not is sent an answered question of several decisions folded into one,
  every decision in its text and every answer in its answer's text (`nodeapi/questions.go`). The client API gives a
  Gate asked with headers the `summary` of the final report its worker stopped with (a Gate asked before gets none
  and reads as it did), and the question card (`QuestionForm`) shows it above the decisions, three lines measured
  on the page that open to the whole, then each decision under its header with each option's description under
  its label, sent as one answer (Paperclip's card); the Task's panel, which shows the summary under it, leaves it
  out. `hypomnema answer` takes one quoted answer for each decision.
  A question's bounds (a decision's text and each option's description at most 4,000 characters, counted in
  runes of the trimmed text; 3 decisions; a 30-character header; 10 options) are declared once, in `nodeproto`,
  for the control plane that enforces them and the worker's tools that check them before asking (issue #1518,
  after Omnara's `ask_question`, which checks its input with the parser its store uses): a longer question fails
  the worker's `ask` at once, saying the bound and to shorten, split, or put the long part in a file. A question
  the control plane still refuses for good (`permanent_reject`, for whatever reason: an older node, a Dispatch
  that already waits, a stale epoch) ends the worker's waiting `ask` with the reason: the daemon passes the
  refusal to the runner, which keeps it in the bridge by report id (`acks/<report>.refused`) beside the question
  ids of issue #1506, and the tool returns it as an error. A `transient_error` or a lost connection never does:
  the question is sent again, as before.

- Events: every change writes its events in the same transaction to one log with an increasing `seq`: Runs,
  Tasks and Dispatches with the status they left, Conversations closed, questions opened, answered, forwarded or
  canceled, and the reaper's escalations. Lease renewals, effects and resources are not events. With one
  writer, a later commit always has higher `seq` values, so a reader following `ListEvents` (cursor, limit up to
  500, `has_more`, filters by Run or Task) misses nothing. `Subscribe` wakes readers after each commit that changed
  a row with a signal that carries no data; a commit that changed nothing (SQLite's `total_changes()` the same
  before and after it, read in the transaction) signals no one (issue #586).

- Nodes and accounts: the owner adds a node, which mints a token shown once (only its SHA-256 is stored). A node
  has any number of tokens (`node_tokens`, after Omnara's `machine_daemon_tokens`): each has a name, is revoked on
  its own, never expires, and records its last use at most once an hour. At each connect the node reports its CLIs
  (path and version), its worktree root, and what it is: its version, OS, architecture, CPU count, memory, and the
  size of the volume that holds the worktree root. It is connected while heard from within 30 s (any node call
  counts). With each heartbeat it sends what it measured: CPU in use since the heartbeat before, memory in use, the
  worktree volume's use, the one-minute load average and, on a machine with NVIDIA GPUs, each GPU's use, memory,
  temperature and power (read with `nvidia-smi` once a heartbeat, after Beszel's agent); only the latest measurement is kept, with its time
  (`GET /nodes` shows it as `stats`). A node can be drained and resumed; once the reaper marks it unavailable, it
  stays so until its next hello or a resume. A removed node is kept as `deleted`: its tokens, and the keys of the Dispatches
  it ran, are revoked ([Credentials](#credentials)), it is no longer listed or placed on, and its name is free; one that still runs a Dispatch is not removed. Accounts (runtime, label, position, active or
  disabled) are kept here with no secret value. One the owner logged in on the control plane (below) also has the
  vendor's id of the account, its email and plan, the name of the vault secret holding its tokens, and how its
  refreshes went; placement leaves these alone, since no node holds their tokens.
- Machines created at a provider (issue #69, step 3; `orchestration/machines.go` keeps the record,
  `internal/controlplane/machines` calls the provider, after Omnara's `internal/machinepool`). One kind exists, `aws`
  (EC2); [setup](deploy/machines/aws.md).
  - A machine provider (`machine_providers`) has a name, a kind, where its key is (a vault secret, or a role of
    the AWS Integration, issue #331), a default region and size, a limit on machines (3 by default) and the options
    its kind takes. The vault refuses to delete a secret one names, and a provider with a machine that is not
    removed is not removed.
  - A node created at a provider records the provider, the provider's id for the machine, its region and size, and
    a machine state: `provisioning`, `ready`, `provision_failed`, `deleting`, `delete_failed`. A node the owner
    installed has none. `GET /nodes` shows it as `machine`.
  - Create: the region, the size and the public URL are checked first; then the node and its token are written in
    one transaction, refused at the provider's limit; then the provider is asked for one machine named after the
    node, with a first-boot script (cloud-init user data) that makes a `hypomnema` user without sudo, installs git, gcc and make (`build-essential`), unzip,
    Node.js 22 from nodejs.org (one archive, checked against its published checksum) and the Claude Code and Codex
    CLIs, and runs the install script of `GET /install/node.sh` with the token. The
    node's hello makes the machine `ready`. A refused create leaves the node `provision_failed` with the reason;
    so does no hello within 10 minutes, and a hello after that still makes it `ready`.
  - On AWS the instance is the newest Ubuntu 24.04 image of Canonical for the size's architecture, tagged with
    the provider's and the node's ids, with instance metadata readable only through IMDSv2 from the instance
    itself, because the script holds the token. A repeated create finds the instance by its tags, and the token's
    id is the request's client token, so one node never has two instances.
  - A machine that holds an Android emulator (issue #417, step 1a; `machines create --device android`, `device` in
    `POST /nodes`): its size is `c7i-flex.2xlarge` unless one is named, and at AWS a size outside the families
    with nested virtualization in AWS's user guide (C7i, C7i-flex, C8i, C8id, C8i-flex, M7i, M7i-flex, M8i, M8id,
    M8i-flex, R7i, R7iz, R8i, R8id, R8i-flex, X8i, I7i, I7ie) is refused before anything exists. The instance is
    asked for with `NestedVirtualization=enabled` and at least 40 GiB of disk. Its first-boot script also installs
    Xvfb, Mesa and the libraries the emulator loads, adds the `hypomnema` user to `kvm` before its manager starts,
    and installs the node with `--device android`, which sets `device` in its configuration. The node installs
    the emulator, the phone image and the AVD itself at the phone's first start (see "A phone, on a node that
    holds one").
  - Remove (`nodes rm`, `DELETE /nodes/{node_id}`): the node is drained and its tokens revoked, the machine is
    destroyed at the provider, and only then is the node `deleted`. A failed destroy leaves it listed as
    `delete_failed` and is tried again after 30 s, doubling to an hour, until it works.
  - While the server runs, every 30 s a pass settles what is left between: a create that was cut short is looked
    up at the provider after 2 minutes and taken up or marked failed, a machine that never said hello is marked
    failed, and a due destroy is tried again. Nothing is created or destroyed without the owner asking.
  - Stop and start (`machines stop|start <node>`, `POST /nodes/{node_id}/stop` and `/start`, owner only): a
    machine that is ready and on is turned off at the provider and keeps its disk, as Coder's AWS template stops
    an instance instead of destroying it. A node that runs a Dispatch is refused. The machine's power is
    `stopping`, then `stopped`; a start makes it `starting` until the node says hello, and a node takes no work
    while its machine's power is set. A stop and a start leave the node's status, the owner's drain, as it was: a
    node the owner drained comes back drained, and only `nodes resume` makes it active, as Nomad's
    `upsertNodeTxn` retains a node's scheduling eligibility and a Kubernetes cordon (`spec.unschedulable`) outlasts
    a node's restart (issue #844). A stop or a start the provider did not carry out is asked again every
    pass, with the reason recorded. One power step runs for a machine at a time: a stop or start asked (by the
    owner or the phone) waits for the one in flight, and the pass leaves a machine whose step is in flight to the
    next pass and reads each other machine again before acting on it, as client-go's workqueue hands a key to one
    worker at a time (issue #538). A stopped machine still counts toward its provider's limit and can be removed.
  - `machines providers check <name>` proves the key works and lists the provider's machines that no node stands
    for; it runs when asked, not on a timer, and destroys nothing.
  - Not built: other providers, and delivering the Codex CLI's login to a new machine, which the owner still sets
    on it once; a git host's token reaches it with each Dispatch, and a Claude Code worker on it runs through the
    model gateway.
- A node updates itself (issue #69, after Nezha's agent, `cmd/agent/main.go`): the control plane names where
  the node's releases are at each hello (`HYPOMNEMA_NODE_RELEASE_URL`, the latest GitHub release by default), and
  its own version (issue #783, [research](docs/research/2026-11-17-node-update-interval.md), after Tailscale's
  `ClientVersion` and Coder's version header). A node of a released version that systemd runs looks there 30 s
  after it starts, then at a random interval of one to two days (`update_every_minutes` in its configuration sets
  another), and at once after a hello whose control plane runs a newer release than the node: the control plane
  restarts when it updates itself, so its nodes say hello again and take the release within minutes. While the
  control plane stays newer, the node looks again every 10 minutes; a hello naming the release it already looked
  for, as at each reconnect of a failing link, waits for that, and only a newer one looks at once. When the
  release is newer it
  downloads it, requires the SHA-256 its manifest names and the version the binary itself reports, as the install
  script does, renames it over its own binary and ends with a failure, which makes systemd start the new one.
  It does not end while a terminal is open, nor while a start of its phone is asked or under way, which it looks at
  again after the download and waits for (issue #545); workers are kept across the restart by their shims. A node
  built from a commit, a node not run by systemd, and one with `disable_auto_update` in its configuration keep
  their version.
- A terminal on a node, from the web (issue #116, [research](docs/research/2026-11-10-web-terminal.md); after
  Coder's reconnecting PTY, read for behaviour and not copied since it is AGPL, and Nezha's IOStream):
  - The node keeps shells by session id (`internal/node/terminal`): the node user's own shell on a pseudo-terminal
    (`creack/pty`), in the user's home, with `TERM=xterm-256color`. A shell outlives the connection watching it:
    its last 64 KiB of output go to a connection that attaches, a second connection takes a session over from the
    first, and a shell nobody watches for five minutes is ended. Linux and macOS only.
  - A node says at each hello whether it opens terminals (`nodes.terminal`): its build can, and its own
    configuration has not set `disable_terminal`, which the control plane cannot undo. It is on by default.
- A node says at each hello which device it holds and whether it can run it (issue #417): `device` is what its
  configuration names (`android`, set by `hypomnema-node install --device android`; none by default), and `kvm`
  whether its user can open `/dev/kvm` for reading and writing at that hello. The control plane keeps both on the
  node (`nodes.device`, `nodes.kvm`); `GET /nodes` and `nodes list` show them.
  - The owner asks for a ticket (`POST /nodes/{node_id}/terminal` with a session id; refused for a node that is
    not connected or opens no terminal), then opens the WebSocket `/api/v1/terminals/{ticket}`, which the ticket
    opens once within 30 s and only from the web client's own origin. There the page sends JSON, `{data}` for
    what is typed and `{height, width}` for a resize (2 to 500 rows, 2 to 1000 columns), and receives the shell's
    bytes in binary frames.
  - The control plane names a stream and asks the node on its socket (`terminal_open`); the node opens a second
    WebSocket (`/node/v1/terminal?stream=`) with its token and presents the stream; the two ends meet within
    10 s. The control plane only copies both ways, and passes the node's closing reason to the page.
  - Each terminal is logged when it opens and closes: the node, the session, who asked, from which address, how
    long it lasted. What is typed and shown is not recorded.
  - Not built: a command given in a link, several viewers of one shell, files, a shell for coordinators or
    workers, Windows.
- A chat's working folders, for the owner (issues #255 and #297; after Omnigent's resource routes and runner and
  Orca's file methods, read for behaviour): its Bot's own folder on the control plane's machine and the worktree of
  each Task of its Runs that has run (its newest Conversation's, on that Conversation's node). The owner reads and
  changes them.
  - `internal/shared/workspacefs` answers a question about a folder: a page of a directory (1000 entries by name,
    with an `after` cursor), a file (10 MiB, binary when its first 8 KiB hold a NUL or are not UTF-8, cut at a
    character), what changed (`git status --porcelain=v1 -z --untracked-files=all` without optional locks,
    `node_modules`, `.venv` and the like left out; untracked or added is created, deleted is deleted, else modified;
    line counts from `git diff --numstat HEAD`; 30 s), and a changed file at HEAD and now. A path is relative,
    without `..`, and refused when its links lead out of the folder. A read gives the file's SHA-256, and with `raw`
    its bytes whatever they are (10 MiB). It also changes a folder (`write.go`, after Orca's `writeIfUnchanged`): a
    write of at most 1 MiB replaces a file only while it still has the SHA-256 the write names (`changed` or
    `not_found` otherwise) or makes one where nothing is (`exists`), through a file beside it renamed over it; a
    folder is made where nothing is; a rename moves to where nothing is and not into itself; a delete is for good.
    The folder itself is never changed, a link never written through (a link is renamed or deleted as itself), and
    one change runs at a time in the process.
  - A Task's worktree: the control plane sends `files_request` on the node's socket and waits up to 35 s for the
    node's answer, which the node posts to `POST /node/v1/files?request=` since a file is larger than a socket
    message. The node answers only for a folder under its worktree root, not the root itself. A node that is not
    connected is not asked. A write whose request would not fit one socket message (1 MiB) is refused before it is
    sent, as a node closes a socket on a larger message.
  - A Bot's folder: the control plane's user cannot read the coordinator's home, so it runs `hypomnema files serve
    --root <bots>` as the coordinator for each question, one JSON request on stdin and one answer on stdout, through
    a second sudoers rule that `deploy/coordinator/setup-coordinator.sh` writes beside the launcher's.
  - `GET /api/v1/chats/{id}/workspaces` lists the folders (owner only), `.../workspaces/{bot|task id}/tree`, `/file`,
    `/changes` and `/diff` ask the machine that holds one; `PUT .../file` (with `expect_sha256`), `DELETE .../file`,
    `POST .../folders` and `POST .../move` change it; `GET .../raw` sends a file's bytes as an attachment of type
    `application/octet-stream` with `nosniff` and a sandboxing CSP, so that none is ever a page of this origin. A
    refusal keeps its words (a path refused or too large is 400, nothing there 404, no git, a changed file or a name
    taken 409, git failing or a machine offline 503).
- A browser every agent shares (issue #193, step 1 in issue #196,
  [research](docs/research/2026-11-12-embedded-browser.md); `internal/controlplane/browser`). Built so far: the
  engine on the control plane, an agent's calls to it, the tools in a worker's and a Bot's pi's hands, and the
  control plane's side of the owner watching a tab and taking control, and its tabs in a chat's pane in the web
  client. Not built: a node holding the browser instead.
  - It is one headless Chrome on the control plane's machine with one persistent profile, so a sign-in is made
    once and every agent has it, driven through agent-browser (Vercel Labs), as OpenMausBot's is. Each agent is an
    agent-browser session attached to that Chrome and pinned to a tab of its own
    (`--cdp`, `--pin-tab`); a worker's session is named after its Dispatch, and a chat's pi's after its chat
    (issue #260), so the pi that follows goes on in the same tab.
  - Both programs, agent-browser 0.42.0 and Chrome for Testing's full browser (157, run with `--headless=new`;
    not its headless shell, issue #540), are pinned by version, size and SHA-256 (`release.go`) and fetched at
    the first use into `HYPOMNEMA_BROWSER_DIR` (default: `browser` beside the database), which also holds the
    profile, agent-browser's sockets and the browser's identity: `tools/<name>/<version>/`, `profile/`, `home/`,
    `run/`, `identity/`. A file that does not match its pin is not installed. agent-browser is run with none of
    the control plane's environment but `PATH` (and `TZ`, below).
  - Chrome looks like Chrome to the sites it opens (issue #540; `identity.go`, `sidecar.go`, adapted from
    OpenMausBot's `server/browser/chrome/`). Before its first launch the binary is started once on a throwaway
    profile and asked by a page of its own on loopback what it is; its user agent with `HeadlessChrome` made
    `Chrome`, and its client hints (brands, full versions, platform), are kept in `identity/` for that binary.
    Chrome is not launched until that is read. It is launched with `--disable-blink-features=AutomationControlled`,
    that user agent, `--screen-info={1920x1080}` and `--lang`, through agent-browser's `AGENT_BROWSER_ARGS`
    (one a line, so the user agent's commas stay); and a DevTools connection of the control plane's own, the
    sidecar, attaches to every page, frame and worker paused at its start and gives it the same user agent with
    its client hints and languages (`Emulation`/`Network.setUserAgentOverride`) before it runs. The language is
    `HYPOMNEMA_BROWSER_LANG`, else the control plane's locale (`C` gives `en-US`); the time zone
    `HYPOMNEMA_BROWSER_TIMEZONE`, else its `TZ`, passed to agent-browser as `TZ`. A sidecar that cannot attach is
    logged as `browser.identity_failed` and tried again at the next check; the browser still browses.
    Each DevTools frame write has its own transport deadline, so one command's deadline can end its
    reply wait without closing the shared socket (`cdp.go`, issue #1458).
  - Chrome is started by an agent's first call. A tab unused for 30 minutes is closed, and Chrome once it has had
    no tab for 5 minutes (T3 Code's rules); the sign-ins stay in the profile. Chrome found gone is started again,
    and the tabs it held are not used again. A Chrome left by an earlier control plane is closed at the first call.
  - A worker and a Bot's pi find the browser's tools on the agent API's `GET /agent/v1/tools` and call one on
    `POST /agent/v1/tools/call` (see "An agent's tools"; a Bot's since issue #536, step 4), and so do the coordinator
    token and a Routine's script, each in a tab of its own (`c-<token>`, `r-<routine>`), the browser's tools alone
    (issue #1220 moved them there from `/agent/v1/browser/*`); a read run gets none. The answer is the tool's result as MCP has it, `content` and `isError`, and nothing
    of how the engine is set up. Which agent used which tool is logged, never the arguments.
  - The tools are 22 of agent-browser's `core` set: open, snapshot, click, fill, type, press, check, uncheck,
    select, scroll, back, forward, reload, the waits, screenshot, get text, URL and title, eval. Tabs, `close`,
    flows and `read` are not offered. A call keeps only the tool's own arguments: the ones agent-browser takes on
    every tool (`session`, `extraArgs`, `restore` and the like), a screenshot's path and `open`'s `headed` are
    dropped. `open` takes an http(s) address or `about:blank`; a bare host means https. Its description is
    agent-browser's with a paragraph of Hypomnema's after it (issue #704): the page is in the agent's own tab,
    which the owner sees and takes control of in the web client beside its chat, not in his own tab; a sign-in is
    made by the owner there, or typed by the agent with a password the owner gave it (#1042), and shared by every
    agent; a password is never repeated or stored.
  - Chrome keeps its sandbox. On a machine that blocks it (Ubuntu 23.10 and later) a call fails and says to run
    `deploy/browser/setup-browser.sh` once with sudo (and again when the pinned browser's path changes, as it did
    in issue #540), which writes an AppArmor profile and installs missing
    libraries (T3 Code's `t3 browser setup`, MIT, its license in `third_party/t3code/`).
    `HYPOMNEMA_BROWSER_SANDBOX=0` runs Chrome without the sandbox; nothing else does.
  - Every worker has the tools (issue #212), and every Bot's pi (issue #536, step 4, through `hypomnema mcp`, in
    its chat's tab), as T3 Code's and OpenMausBot's agents have theirs unless a setting turns them off;
    `HYPOMNEMA_BROWSER=0` on the control plane gives them to no agent. Every Dispatch gets a key
    to the agent API, also one whose Run was given no Connection: that key opens no account and says which worker
    asks. The runner writes the control plane's address and the key into the worker's bridge directory
    (`agent.json`), and the worker's MCP server (`internal/node/workertools`) calls the agent API itself, as
    OpenMausBot's stdio proxy calls its server: `tools/list` answers `ask`, `finish` and what the control plane
    lists for the worker on `GET /agent/v1/tools` (see "An agent's tools": `memory`, `show_artifact`, its gateway
    tools, Superset's when its Run was given a Superset account, and the browser's under agent-browser's names), so
    the list changes without a node release; any other
    tool's call is passed to `POST /agent/v1/tools/call` and its answer, a screenshot as image content, is passed
    back as it is.
    A control plane that cannot be reached leaves the worker `ask` and `finish`. The tab is not closed when the Dispatch settles: the idle
    rules close it.
  - Who drives each tab (issues #219, #1113; `control.go`, after T3 Code's per-tab
    `apps/server/src/preview/SessionControl.ts`): its agent, or the owner who took control of it. Taking control
    holds only the tab taken: that tab's agent's calls (and a take's film, still and box of it, and
    `EvaluateOwnerTab` for the owner's own tab) are then answered, as a tool's result, that its tab is paused, a
    read included, and nothing reaches agent-browser; the other agents go on in their own tabs, and the owner may
    hold several tabs. Taking control holds at once and lets the tab's agent's running call end for up to 15
    seconds; that call is answered as refused too. A tab goes back to its agent at once when the owner hands it
    back (`releaseControl`), 2 minutes after the owner's last view of it went, however it went (the page closing
    it, as switching to another tab of the pane does, or a socket that dropped; a view opened meanwhile carries
    the hold on; issue #603, after OpenMausBot's phone, `server/routes/phone-screen.ts`), and 5 minutes after the
    owner's last input in it (OpenMausBot's limits). Until issue #1113 one hold covered the whole browser, as
    OpenMausBot's `ProfileControl`; it paused a Bot in its own tab while the owner signed in in his.
  - The owner watches a tab (issue #219; `view.go`, `clientapi/browser.go`): an agent's, or the owner's own tab
    `owner`, which is made when it is first watched and is where a sign-in is made. `POST
    /api/v1/browser/tabs/{tab}/views` gives a ticket (owner only, once, 30 seconds), which opens the WebSocket
    `/api/v1/browser/views/{ticket}`, as a terminal's does. The control plane connects to that session's stream,
    which agent-browser serves on a loopback port named in `run/<session>.stream`, with `pacing=ack&maxFps=15`:
    a frame (JPEG, quality 70) goes to the page as a binary message, and up to 2 frames may be on their way to the
    page unacknowledged: the control plane acknowledges agent-browser's frame itself while the page has fewer,
    and otherwise when the page's `ack` comes for its oldest (issue #540, OpenMausBot's `FRAME_WINDOW`); a page
    that does not take a message within 10 seconds is disconnected. The JSON messages are T3 Code's: to the page
    `control` (`agent` or `you`), `viewport`, `url` and `clipboard` (below); from it `takeControl`, `releaseControl`, `resize`,
    `mouse`, `wheel`, `key`, `navigate`, `history` and `reload`. The tab fills the pane it is watched in
    (`fill.go`, OpenMausBot's fill): `resize` gives it the pane's shape, at least 1280 CSS pixels wide and at most
    twice as tall as wide, through agent-browser's `agent_browser_set_viewport`, whoever drives; the last pane to
    change wins, and a tab nobody watches goes back to agent-browser's 1280×720. A sign-in dialog's view of the
    owner's own tab sends `resize` with `own` (issue #1536): the tab takes the box's own size, as T3 Code's does,
    so a site shows at its real size and a phone gets its narrow layout; an agent's tab ignores `own`. When that
    view closes, the tab takes the size of the newest view of it left that fills its pane, or 1280×720 when none is
    open; a tab filmed for a take keeps the take's size meanwhile. Mouse, wheel and keys go to the stream as agent-browser's
    `input_mouse` and `input_keyboard`, navigation runs as the session's own command, and all of them need
    control: without it they are dropped and the page is told again who controls. At most 4 views are open; a
    tab that is watched is not closed as idle. Every tab is in one window of Chrome, which paints only the tab in
    front (`front.go`): a view brings its tab there as it opens (`Target.activateTarget`, as agent-browser's tab
    switch brings a tab to the front), so the tab watched last streams, and when that view closes the view opened
    before it brings its own tab back; before issue #1113 a Bot's tab behind the owner's sent no frame. Moving the
    focus is the owner's action queued behind the agents' calls running in the browser, as OpenMausBot's viewer
    brings a tab to the front through its control (`server/browser/viewers/core.ts:845`): it waits for them, at
    most 15 seconds, and a call asked for meanwhile waits for it, since a page may fail a call that needs the
    focus when it moves mid-way. Moves asked for while one waits replace it and share its wait, and only the
    newest view's tab is brought forward. Views are ordered when requested. Making the owner's tab the first
    time it is watched shares the focus deadline with moves requested while it is being made, since a new tab
    comes in front by itself. A call's tab hold is entered after that wait and checked
    again as the call is about to run, so a tab the owner took meanwhile runs nothing of its agent's. Each view and each take-over is logged
    (`clientapi.browser_view_opened`, `_closed`, `browser.taken`, `browser.released`) with who, which tab, from
    where and how long; frames and keys are not.
  - The owner copies text out of a tab (issue #1375, `copy.go`): while he controls it, his Ctrl or Cmd + C or X
    is dispatched on the tab through the identity's sidecar with Chrome's editing command (`copy`, `cut`), and
    the text it copied goes to his view alone as `clipboard` (`text`), which the web client writes to the
    device's clipboard, or shows in a notice with a Copy button when the device refuses. Chrome keeps one
    clipboard for every tab, so it is never read back: the sidecar gives each page and frame, as it starts,
    OpenMausBot's copy script (`server/browser/cdp/targets.ts`, from T3 Code's) in a world of its own
    (`hypomnema-copy`, with `Page.enable`), which keeps what a real copy or cut key copied, at most 1 MiB, and
    gives it once; the sidecar reads it in each frame of the tab and of its frames of other sites
    (`Page.getFrameTree`, `Page.createIsolatedWorld`, `Runtime.evaluate` with no `Runtime.enable`) right before
    the owner's key, to drop an agent's, and right after. A page's own Copy button that writes with
    `navigator.clipboard.writeText` fires no event to catch, so after the owner's own left click (or tap) in a
    tab he controls, Chrome's clipboard is read every 100 ms from his release until a second after his press,
    and what it changed to since the press goes to that view alone as `clipboard`, as neko gives clipboard changes to the user in control alone
    (`clipboard.go`; the owner's choice, 2026-11-29). It is read by a page of the sidecar's own, in a browser
    context of its own that Chrome removes with the sidecar's connection, at `https://clipboard.hypomnema.invalid`,
    which DevTools serves itself (`Fetch`), so nothing reaches the network; only that origin in that context is
    granted `clipboardReadWrite`, so no site the browser visits can read the clipboard. A change is not given
    when an agent's call ran at any moment from the press to the read (`focus`'s count of calls), when the
    owner pressed a copy or cut key in any view meanwhile (that copy goes through the key, to its own view only),
    nor once the owner handed the tab back. What remains: a page in another tab that writes to the clipboard by itself, with
    no agent's call running, in the second after the owner's click, is given to him as his; Chrome needs focus
    and a user's gesture for such a write, which a page in a tab behind the owner's rarely has. The text is
    never logged, kept or given to an agent. Without the sidecar the key goes through the stream as any other
    and nothing is given.
  - `GET /api/v1/browser` (owner only) and `hypomnema browser status` name the browser and its pinned version,
    say whether it is installed and running, whether the owner holds any tab, and list the tabs: whether the owner
    holds each (`held`), whose each is (a worker's with its Dispatch, Task and
    Run), the chat it belongs to (`chat_id`, issue #557), its address and title as Chrome's own DevTools port lists them,
    and its page's icon (`favicon`, issue #703): a `data:` address of an image of 64 KiB at most, which the
    engine has the page read in a world of the engine's own beside the page's (`browser/favicon.go`, OpenClaw's
    script), once per site and in the background, so that a tab has its icon from the next list on. A tab's
    chat is named whichever agent opened it: a worker's is its Run's chat, when the Run has one; a Bot's pi's
    (`b-<chat>`) is that chat, with the chat's Bot (`bot_id`); the owner's own tab, a coordinator token's and a
    worker's of a Run with no chat belong to none.
  - Browser contexts of the control plane's own (issue #782, `browser/contexts.go`): `Engine.Page(key, cookies)`
    makes, once per key, a browser context in the running Chrome (`Target.createBrowserContext`,
    `disposeOnDetach: false`, as www222fff/muse2api's driver), sets its cookies (`Storage.setCookies`) and a tab
    in it (`Target.createTarget` with the context, attached flat on a DevTools connection of the engine's own), and
    gives its steps: navigate, evaluate (awaiting a promise, by value), insert text, click, Enter, and the
    context's cookies. Such a tab is no tab the owner takes, and no hold pauses its steps (issue #1113). A tab that went
    away is made again in its context; a Chrome started again has none of the contexts, and the next `Page` makes
    a new one from the cookies given (`ErrPageGone` meanwhile). `DisposeContext` closes one. The owner's own path
    runs while he holds his tab, as his input does: `OpenOwnerTab` loads an address in his tab,
    `ProfileCookies` reads the shared profile's cookies of a domain and `ClearProfileCookies` removes them (set
    again expired). `EvaluateOwnerTab` runs a script in the owner's tab, in the page's own world, attached to it
    on a DevTools connection of its own (issue #798): it is the control plane's step there, refused with `ErrHeld`
    while the owner holds his tab, and `ErrNoSuchTab` with no owner's tab. The Muse pool is their one caller;
    no agent reaches a context, and none is listed as a tab.
  - A sign-in in the owner's tab, a listening source's or a Muse account's, uses one dialog
    (`web/src/features/browser/browser-sign-in-dialog.tsx`, issue #1536): once the owner opens the site it takes
    the whole window less a 16 px margin, all of it on a phone (OpenMausBot's maximized browser panel), with a
    one-line header, the browser, one line of what to do and the footer. Its view asks for the box's own size and
    takes control once it is connected, never before the owner opened the site and never for an agent's tab
    (OpenMausBot's sign-in take, `BrowserPanel.tsx`); a take refused or control lost is said, with Take control; a
    reconnect takes nothing again. While the owner has control the line names the paste key (Ctrl+V, ⌘V on a Mac;
    linkedin-mcp-server's `PASTE_HINT`), and closing the dialog gives control back. The Browser pane still fills
    its pane and takes control only by its button.
  - In the web client (issue #226; `web/src/features/browser`) a tab of the browser is opened in a chat's pane
    from its "+" (issue #235, step 2, below), not from a page of its own: the owner's own tab, and the tabs of
    `GET /api/v1/browser`, read again every five seconds, whose `chat_id` is a chat of the pane, its Bot's and its
    workers' alike, each named by its page's title with a mark of whose it is (a Bot's tab carries its Bot's name).
    A tab of a pane's chat that is new since the list the pane saw before opens by itself beside the chat, where
    the phone opens (issue #528), or in the pane on a phone, once (issue #703, `workbench/follow-tabs.ts`): the
    tabs already there when the pane is first shown are left alone, and a tab the owner closed is not opened again
    until its agent closes it and opens a new one. Several new in one read (two chats of a pane, or a Bot and its
    worker) all open, in one change of the pane or grid (`openAllBeside`), the last in front. A Bot's call of `agent_browser_open` shows in the chat as a
    card under its work (`browser-tab-card.tsx`): the icon, title and address of the chat's Bot's tab as it is now,
    and "Open the tab", which opens it there too; once the tab is closed the card names the address it opened. A
    browser tab in front has a strip of the browser's tabs over it (`browser-strip.tsx`, as OpenClaw's
    `PanelTabStrip`, `workbench/strip.ts`): the owner's tab, then the tabs of the pane's chats and of the chats
    whose tab is open in the pane, each with its page's icon, title and whose it is; a click brings a tab open in
    the pane in front, or shows another in the place of the one shown. A pane's browser tab keeps the chat whose
    tabs its strip lists (`chat`), so that the owner's tab shown in place of a Bot's still lists the chat's. Panes
    of the grid that open a tab beside them in one update each build on the grid as kept now (`latestBench`), so
    that one does not undo the other's. The tab is shown as `BrowserView`, one piece that holds the address
    row, the control button and the picture. While the owner holds a tab the sidebar names the tabs he holds on
    every page, and whether their agents wait; the view of a tab he does not hold names the ones he does and says
    its agent goes on (issue #1113). It
    asks for a ticket at each connect, as the terminal page does; acknowledges a frame before painting it;
    paints on a canvas the size of the frame, fitted with `object-contain`, one decode at a time; and maps the
    pointer through the letterbox to the tab's own pixels. Moves and wheel steps are merged, one message a
    frame; a hidden text area holds the keys' focus, a key that types carries its text, Shift+Escape leaves the
    page, and a pasted or composed text goes as one key a character, since the control plane takes keys only.
    Control is taken only with the button; without it the page takes no input and the address row is off. A
    dropped view is tried again after half a second, doubled each time up to ten; a tab that is gone, and a
    control plane with no browser, say so. The stream stops while the page is hidden, unless the owner holds the
    tab. Adapted from T3 Code and OpenMausBot (`web/THIRD_PARTY_NOTICES.md`). On a phone a tap is a click and
    a drag scrolls; typing there is not done yet.
  - Others on the control plane's machine: agent-browser serves each session's stream, and a route that runs
    commands in it, on `127.0.0.1` with no key, and Chrome's DevTools port is on `127.0.0.1` too, as in T3 Code
    and OpenMausBot. Any user or program on that machine can reach them, and with them the signed-in browser.
    A page in the browser cannot: the gate below never opens those ports.
  - What the browser may reach is limited by a gate (issue #202; `internal/controlplane/browser/egress`, adapted
    from OpenMausBot's `server/browser/egress/`, Apache-2.0, its notice in `third_party/openmausbot/`). Chrome is
    launched with a SOCKS5 server inside the control plane, on a loopback port, as its proxy for every connection,
    loopback included, and is never started without it. The gate resolves each name itself, classes every address
    and connects only to the addresses it checked, so a redirect or a name that changes where it points reaches
    nothing else. The public internet passes. Cloud metadata, link-local and reserved addresses never pass.
    Loopback, the machine's own addresses and private networks (10/8, 100.64/10, 172.16/12, 192.168/16, fc00::/7)
    pass only where `HYPOMNEMA_BROWSER_ALLOW` lists them (`10.0.0.5`, `192.168.1.0/24`, `10.0.0.5:8080`,
    `[fd12::1]:443`, separated by commas; empty by default; a page opened as `localhost` needs its port listed, as
    `127.0.0.1:3000`, which covers `::1` too), and the control plane's own port, the gate's,
    Chrome's DevTools port and the sessions' stream ports never open on that machine. A refusal is logged as `browser.refused` with the host, the
    port and the reason; the agent sees Chrome's connection error.
- A phone, on a node that holds one (issue #417, steps 1b to 4; [research](docs/research/2026-11-14-android-device-for-agents.md);
  `internal/node/device`, `internal/controlplane/phone`, `internal/shared/devicetool`). Built so far: the node
  installs the Android emulator and a phone image, writes the AVD, starts and stops the phone when the owner asks
  and after an idle time, and says its state; the owner's API and CLI; the workers' tools on the phone; the owner
  watching the phone and taking it over from the web (below); stopping its idle machine. How the owner uses it:
  [deploy/machines/device.md](deploy/machines/device.md). A real boot from this code is checked on the trial machine, not in CI; the tools and the view are tested with fakes, not
  yet on a real phone.
  - Only a node whose configuration names `device: android` has a phone, and only on Linux x86_64, the one
    system Google publishes the emulator and the image for. Everything of it is in `device/` in the node's home.
  - Installed at the first start (`release.go`, `install.go`, after the browser's): platform-tools 37.0.1, the
    emulator 37.3.9 (the beta channel: 37.2.13 crashed on the owner's map app), the Android 14 Play image for
    x86_64 (revision 14, 1.5 GB), Android CLI 1.1.16919734 and scrcpy-server 3.3.4, each pinned by URL, size and
    SHA-256 and fetched by the node from Google and GitHub, never redistributed; the Android SDK's license
    applies to the SDK parts. A file is downloaded beside its place and checked first; one that does not match
    is deleted and nothing is installed. The .zip files unpack into an SDK's layout (`sdk/platform-tools`,
    `sdk/emulator`, `sdk/system-images/android-34/google_apis_playstore/x86_64`; a link is kept only when it
    points inside its archive), the two others into `bin/`. `installed.json` records each component's version
    and checksum as it is installed: an install that stopped takes up at the component it stopped in, the
    download of that one starting again whole. cmdline-tools, sdkmanager, avdmanager and Java are not installed.
  - The AVD is written without avdmanager (`avd.go`): `avd/phone.ini` and `avd/phone.avd/config.ini`. The
    config is the file avdmanager writes for a Pixel 6 with this image (`avd-config.ini`, embedded, with
    `PlayStore.enabled=no` as avdmanager writes it; the Play Store is still there), its name first and the proven
    settings last: 720×1280 at 320 dpi, 4 GB of RAM, an 8 GB data partition, a keyboard. A minimal config booted,
    but adb stayed unauthorized (trial machine, 2026-11-14). A file that is there is never written again: the
    folder holds the phone's disk, with the owner's sign-ins.
  - A start (`device.go`): `/dev/kvm` must be usable; then Xvfb on the first free display from `:99`
    (1280x1024x24, GLX), adb's server of the SDK started before the emulator with the node user's own
    `~/.android`, so its key exists for the Play image to authorize (HOME and `ANDROID_USER_HOME` are not
    changed: a trial with another HOME left adb unauthorized), then `emulator -avd phone -no-window -no-audio
    -no-boot-anim -gpu <mode> -memory 4096 -cores <half the CPUs, at least 2> -port 5554` with `DISPLAY`,
    `ANDROID_SDK_ROOT` and `ANDROID_AVD_HOME` set, and the default Quick Boot. The mode is `device_gpu` in the
    node's `config.json`, `host` when it is not set; `auto`, `software`, `lavapipe`, `swiftshader` and `swangle` are
    taken too (the emulator's modes that are not deprecated), on Xvfb still, and any other value fails the start
    with what it can be. Only `host` passed the trial's sign-in flow (deploy/machines/device.md, "The renderer"). The phone is running once `sys.boot_completed` is 1, within
    5 minutes; then the three animation scales are set to 0. Xvfb and the emulator run in process groups of their
    own, write to `run/xvfb.log` and `run/emulator.log`, and are recorded in `run/run.json`. A start that fails
    ends what it started, and the phone is `failed` with the reason (the emulator's last lines when it ended).
  - A stop: `adb emu kill`, which lets the emulator save its Quick Boot state, then SIGTERM to Xvfb; a group
    still there after 30 s is killed, and each adb call is given up after its own limit (the boot's 5 minutes, or
    30 s). One emulator a node. Starts and stops are carried out one at a time, and the latest asked wins: a stop
    calls off a start under way or not yet begun, and a start asked during a stop boots the phone after it.
  - The phone is stopped 15 minutes after its last use: its start, an agent's call, or the owner's view, for as long
    as one is open; using it over adb directly does not count. An emulator
    that ended by itself makes the phone `failed`; the node looks every minute.
  - A node that ends leaves the phone running, and the next node takes it back when `run.json` names a booted
    phone, as Orca takes an AVD that already runs (`android-avd-boot.ts`); what it names that is not one is
    ended. The browser instead closes a Chrome an earlier control plane left, because its tabs are agents' the
    new control plane does not know; the phone holds no agent's session, and a stop at shutdown could outlast the
    30 s systemd gives the node. A node does not update itself while its phone is asked to start, or is being
    installed or started.
  - The state is `absent` (not installed), `installing`, `stopped`, `starting`, `running` or `failed`, with the
    reason and each installed component's version. The node says it at hello (`device_state`) and in every
    heartbeat (`device`), and sends a heartbeat at once when it changes. The control plane keeps the last one in
    memory, by node, and stores none of it.
  - The control plane asks on the node's socket with `device_start` and `device_stop`, which carry nothing and
    are not answered; the state says what came of them. `GET /api/v1/device` (`hypomnema device status`) lists
    the nodes that hold a phone, with whether each is connected and can use KVM, the phone's state (left out for a
    node that is not connected or whose socket is closed, as when its machine stopped: issue #545) and what is
    installed. `POST /api/v1/nodes/{node_id}/device/start` and `/stop` (`hypomnema device start|stop <node>`, by
    name or id) are refused with 409 for a node without a phone and 503
    for one not connected, and answer 202. All three are the owner's only.
  - Agents' tools (step 2). The phone is given as the shared browser is (#212): every agent the browser's routes
    take, with no setting and no Connection (owner, 2026-11-15). The agent API has `GET /agent/v1/device/tools`
    and `POST /agent/v1/device/call` (`{tool, arguments}`), in the browser's shape; the tools are listed only while
    a node holds a phone, and a worker's tools server (`internal/node/workertools`) and a Bot's (`hypomnema mcp`,
    issue #536, step 4) list them after the one list's (`GET /agent/v1/tools`) and pass a call of a `device_*`
    tool there. They stay on their own routes rather than on the one list because a node of the release before
    step 4 lists both and would offer them twice. A Bot's pi calls as its chat (`b-<chat>`), so its last screen is
    its chat's own, as its browser tab is. Which agent used which tool is logged, with the call's
    `duration_ms`, never the arguments.
  - The tools (`internal/shared/devicetool`, run in `internal/node/device/tools.go`) are Android CLI's and adb's,
    as Google's android-cli skill drives a device (notice in `third_party/android-cli-plugin`; the syntax read
    from Android CLI 1.1.16919734's own help): `device_screen` is `adb exec-out screencap -p` (OpenMausBot),
    written whole to a file; with `boxes: true` it is
    `android screen capture --annotate` instead, a PNG with numbered boxes kept as the agent's last screen with
    boxes (Android CLI finds boxes only as it captures, so that is a capture of its own). Either is given to the
    agent as a JPEG of the same pixels at quality 75, as mobile-mcp gives its agent a screenshot (not scaled: the
    picture's pixels are a tap's coordinates); the answer crosses the control plane's public address, Tailscale
    Funnel, at a few hundred KB/s, and the Home screen's PNG was 690 KB against 38 KB (issue #578). With
    `save_to`, a `.png`, `.jpg` or `.jpeg` path in the folder the agent works in (a worker's worktree, a Bot's
    folder), the agent's own tools server (`toolsmcp.ShotCall`, called by `internal/node/workertools` and `hypomnema
    mcp`) takes it out of the call, writes the picture there in the format its name says, and answers
    `Screenshot saved to: <path>` without the picture, as mobile-mcp's `mobile_save_screenshot`. A path out of
    that folder is refused before the phone is called, a link followed to its target, even one not there yet;
    the write is held in it by `os.Root`, and goes to a new file beside the name that is renamed over it, so a
    link or a hard link there is replaced rather than written through (mobile-mcp `src/utils.ts:95-185`). The
    control plane's phone refuses `save_to` as an argument it does not take. The browser's
    `agent_browser_screenshot` takes `save_to` the same way, but it is sent on: the engine never gives it to
    agent-browser, and reads the picture from the file agent-browser saved under its HOME
    (`.agent-browser/tmp/screenshots`), since agent-browser gives an image only up to 10 MiB and the engine keeps
    8 MiB of another answer; that answer, the picture whole in base64, may be up to 64 MiB
    (`agenttool.MaxSavedShotBytes`, generate_image's bound) and has no write timeout, as generate_image's has none;
    the file is opened in that folder (`os.Root`), and a larger one is refused with what to take instead
    (issue #1059);
    `device_layout` is
    `android layout --flat`; `device_tap` takes `#N`, resolved against the agent's own last screen with boxes
    with `android screen resolve`
    and tapped with `adb shell input tap x y`, or `x,y`, or an Android CLI selector (`android input tap`);
    `device_swipe` is `adb shell input swipe` between two such points; `device_type` is `android input text
    [--submit] -- <text> <selector>`, the focused field by default, which types any language; when Android CLI
    answers `no_matches` for the focused field (one the view tree does not show, as the launcher's search while it
    asks "Always show keyboard here?"), text of `[A-Za-z0-9 _.,@-]` is typed with `adb shell input text` (spaces
    as `%s`, then `input keyevent 66` for submit), as Google's skill, Orca and OpenMausBot type, after what the
    field holds (issue #578); `device_key` is
    `adb shell input keyevent` with back 4, home 3, recents 187 and enter 66, as Orca and OpenMausBot press keys,
    since Android CLI's `input key` took 1.3 to 3.5 s a press (issue #584); `device_launch` is `adb shell monkey -p <package> -c
    android.intent.category.LAUNCHER 1` (Orca, OpenMausBot); `device_logcat` is `adb logcat -d -v threadtime -t
    N [*:<level>]` (Orca), with only the last lines holding a text when one is given; `device_location
    {latitude, longitude, altitude?}` sets the emulator's GPS as Appium sets an emulator's (notice in
    `third_party/appium-settings`; issue #851): each value rounded up to 5 decimals, latitude -90..90 and
    longitude -180..180 or refused, then `adb emu geo fix <lon> <lat> [<alt>]` sent twice, the second time with `,`
    for `.` (an emulator bug's workaround). Android CLI runs with
    `--no-metrics` and `--sdk` and `ANDROID_SDK_ROOT` set to the phone's SDK, against the adb server the phone
    started; a failure it prints as `Error:` with exit 0 is a failure.
  - The control plane passes a call on the socket of the node that holds the phone (`device_call`, with the
    agent's name, the tool and its arguments) and waits up to 8.5 minutes for the node's answer on
    `POST /node/v1/device`, as a `files_request` is answered: an MCP result, a screen as base64 JPEG, at most 16 MB.
    The node starts a stopped or failed phone first and waits for its boot; a phone not installed yet is installed
    in the background and the call says to come back. Each call puts the phone's idle stop off.
  - One holder at a time (`internal/controlplane/phone`, as OpenMausBot's phone proxy lets one turn hold the
    phone): a call waits until the call before it ended, and the node runs one call at a time as well. A box number
    is taken only from the agent's own last screen, and refused once another agent acted on the phone since that
    screen: the agent looks again (the issue's "never runs on another's half-done screen").
  - A call that finds the phone's node offline and its machine `stopped` starts the machine with the path of
    `hypomnema machines start` (`machines.Manager.Start`) and waits up to 2 minutes for the node's hello; one
    whose machine is `starting` waits the same. The hello waited for is one since the start: the node's socket is
    open and its record no longer says `stopped` or `starting` (its hello clears `starting`), so a socket still open
    from before the stop, while the provider shuts the machine down, is not taken for it. After that the call is refused (503) with "the phone is waking …
    try again in a minute", and the machine keeps starting. A node installed by the owner, or whose machine is on,
    is reported offline.
  - The phone's machine is stopped when it has been idle (`idle.go`; inference, for cost: no reference stops a
    whole machine for a device): every minute the control plane looks at the node that holds the phone, and stops
    its machine with the path of `hypomnema machines stop` (`machines.Manager.Stop`) once, for 30 minutes, the
    machine was one a provider made and on, its node connected and saying its phone `stopped`, `absent` or
    `failed`, with no agent's call running, no view open and no agent's `node_exec` or `node_process` on that node
    running. The 30 minutes count from the first look that finds all of that; a call, a view or such a command, its
    start and its end, and a look that finds any of it otherwise, end the count. A stop that is refused (the node runs a Dispatch)
    or fails is logged as `phone.machine_stop_failed` and asked again at the next look; one that succeeded is
    `phone.machine_stopped`. The next call or view starts the machine again (above), and so does a `node_exec` or
    `node_process` on the phone's node (`command.go`, `Phone.Use`, issue #1083, as Coder's tools start a stopped
    workspace they name): its machine only, not the phone, which a phone call starts. It is woken when the node's
    record says its machine is `stopped` or `starting`, even while the node's socket is still open after a stop; it
    waits for the hello as a call does and then runs; when the machine does not come up, its answer says the machine
    was stopped because the phone was idle and that a phone tool's call starts it, not that the node is not
    connected. The look's decision to stop and a command's admission share one lock: a command admitted first keeps
    the machine on, and one that comes while the stop runs is refused with "being stopped; try again in a minute".
    A node the owner drained stays drained through both.
  - An agent is told of the phone when one is there: the node API marks an offer with `device: android`, and
    the phone's line of the "Tools" block, which a worker and a Bot get while a node holds the phone (issue #789),
    gives the rules that matter most: look before acting, act by box number, sign in only with what the owner gave, never pay. Its guide, `android-device` (`internal/controlplane/clientcli/skills/android-device`), is a built-in
    skill of the skills store that requires the phone (`device: android`, issue #536): every worker and Bot is
    given it while a node holds a phone, by the path every skill takes (see "Skills"); the guide says a Bot asks
    the owner in its chat, a worker with `ask`.
  - The owner's view and take-over (step 3), in the browser's shape. On the node (`view.go`, `stream.go`,
    `scrcpy.go`, `sps.go`) one scrcpy-server serves every view open, started with the first and ended with the last,
    as Orca runs its pane's (notice in `third_party/orca`): pushed to `/data/local/tmp`, an adb forward from a
    local port to its abstract socket, started with `app_process` at the pinned 3.3.4 with audio off, H.264, at most
    1280 pixels, 60 frames a second (serve-emu's cap) and 8 Mbps (`run/scrcpy.log`; a key frame every 10 s is
    scrcpy's own default), then its video socket, tried until the server's dummy byte, and its control socket. The stream is read as serve-emu documents scrcpy 3 (notice in `third_party/serve-emu`), and
    passed on as serve-emu passes it: each frame behind its 16-byte SEMU header, the codec's SPS and PPS kept and put
    before every key frame, a view that joins waits for the next key frame and the server is asked for one at once,
    and a view more than 24 frames behind drops frames until a key frame, asking for one. A size in a new SPS (the
    phone turned) is the touches' size from then. A view starts a phone that is not running and says its state as
    it changes; a stream that ended with a view open is started again once the phone runs.
  - The control plane asks the node on its socket (`device_view`) and the node opens a connection of its own to
    `GET /node/v1/device?stream=`, as a terminal's (#116): binary messages are frames, text messages the phone's
    `state`, the screen's `size` (`screen`) or why the stream did not start (`error`), and the owner's input goes
    the other way as serve-emu's messages: `touch` (down, move, up at a point from 0 to 1), `key` (Android's key
    code), `text` (split at 300 bytes), `back` (scrcpy's back-or-screen-on), `home`, `recents`, `power` and
    `reset-video`, written on scrcpy's control socket as Orca encodes them.
  - `POST /api/v1/device/views` (owner only) gives a ticket, which opens `/api/v1/device/views/{ticket}` once within
    30 seconds, as the browser's. A view of a phone whose node is offline and whose machine is stopped starts the
    machine as an agent's call does, says `state: waking` and waits for the node's hello for as long as it is open;
    a view whose node is offline while its machine is on (a node that restarts, for its update too) waits for its
    hello for 2 minutes, without a word, and the new node starts the phone (issue #545); a machine is started once
    for the calls and views that find it so. The page is told who controls (`control`) and is passed what the node
    says. Taking control, releasing it and its ends are the browser's rules, now in `internal/controlplane/ownerhold`
    which both use: while the owner holds the phone every agent's phone call is answered that the tools are paused, one running when control was taken included; input without control is
    dropped and the page told again; handing back gives the phone back at once, the last view going, however, after two minutes, and a
    hold with no input after five. At most 4 views; `GET /api/v1/device` says `held`. Each view is logged
    (`clientapi.phone_view_opened`, `_closed`, `phone.taken`, `phone.released`), frames and input never. A phone
    that cannot be shown closes the view with 4404 and its reason.
  - In the web client (`web/src/features/device`, adapted from T3 Code's Device panel, notice in
    `web/THIRD_PARTY_NOTICES.md`) the phone is a tab of a chat's pane, opened from its "+" while `GET /api/v1/device`
    lists a node with a phone, laid out as the browser's tab: a row with Back, Home, Recents and the control button,
    and the screen fitted under it. It asks for a ticket at each connect, decodes the frames with WebCodecs
    (`optimizeForLatency`), configured from the SPS of a key frame, and asks for a key frame when it has none. A
    pointer is one finger, its moves merged one a frame, at a point from 0 to 1 through the letterbox; a key with an
    Android code is that code, Escape is Back, a typed or pasted text is text, Shift+Escape leaves the screen. Control
    is taken only with the button. The owner types passwords here, or gives one to the agent, which may then sign in (#1042). WebCodecs needs a secure
    page (HTTPS or this computer's own address), and a page without it says so. The sidebar says when the owner
    holds the phone.
  - Filming (issue #817, step 1 of 3 of agent-made demo videos; [research](docs/research/2026-11-18-agent-recorded-phone-demo-video.md)).
    An agent films the phone as a **take** (see the glossary) with `video_start {title, request_id}`, `video_say
    {take, text, tap?, chapter?}` right before each action, `video_stop {take}` and `video_status {take}`
    (`internal/shared/devicetool/video.go`, after autodemo's camera tools), and `video_list {state?}`, which the
    control plane answers alone: the calling agent's own takes (id, title, state, ended_by, start, length), the
    newest 20, as the owner's `GET /takes` restricted to the agent, never another's and never a file (issue #851). They are listed, routed and switched
    with the phone's tools: a worker's tools server and a Bot's `hypomnema mcp` pass every `device_*` and `video_*`
    name but `video_make`, `video_get` and `video_templates` to the phone's routes (`devicetool.Routed`), and the phone family's switch
    `device_*` names them too (`agenttool.ToolFamilies`). The control plane's own `video_pause`, `video_resume` and
    `video_end` are never offered. A take records the phone's screen size (`screen`, from `wm size` at
    `video_start`, its override when one is set), the pixels a step's tap is in (issue #818).
  - The take holds the phone (`internal/controlplane/phone/lease.go`): `video_start` makes a lease of {take, agent
    key, work}, work being a worker's Dispatch or a Bot's turn (its chat's turn mark, `orchestration.ChatTurn`).
    While it lives another agent's phone calls are answered "The phone is filming for …" and reach no node;
    `video_say` and `video_stop` name the take, and one naming another is refused or, for a stop, answered with
    that take's state. A start retried with its request id answers the same take; a stop twice the same state.
    A stop of a take with no steps also says it cannot be made into a video and how to film one that can, the
    take kept (issue #1028).
    A take whose lease ends is recorded `finalizing` with its end at once, before the node answers, and the store
    never makes an ended take `recording` or `paused` again (a node's answer sent before the stop and kept after
    it), so `video_status` after a stop is never `recording` (issue #851).
    The phone's sweep (every few seconds) ends the take as `work_end` once the Dispatch is settled or its worker
    exited without a report, or the Bot's turn mark changed (it settled, was cut, or another turn began), as
    `phone_end` once the node says its phone is not running; a node that went offline is told at its next hello.
    A take the node still films at a hello that no lease holds (the control plane restarted) is ended `restart`.
    The owner's "Take control" first asks the node to pause the take and waits for its answer; "Hand back", or
    the hold's expiry, resumes it.
  - On the node (`internal/node/device/take.go`, `segment.go`, `video.go`) a take reads every packet of the one
    scrcpy stream before the views' fan-out, through an unbounded queue of its own to a writer goroutine, so a
    slow disk holds up no view and no packet is dropped; the stream stays open, and the phone up past its idle
    time, while a take runs. A segment starts on a key frame (the server is asked for one), at the take's start, at
    a resume, at a new SPS/PPS and when the stream starts again; it is written with bluenviron/mediacommon as
    MediaMTX writes its recordings (fragmented MP4, Annex B made AVCC, 90 kHz, a sample's duration the next
    PTS less its own, fragments flushed at 1 MiB) and, as it closes, muxed into a regular MP4 (mediacommon's
    `pmp4`, as MediaMTX's playback serves its recordings), its last frame lasting until the close. The timeline
    is the node's monotonic clock: a segment's origin is the arrival of its first key frame, a take's time is the
    finished segments' lengths and the time since the current origin, paused time left out; a line is stamped
    when it arrives, at the segment's start while it waits for its first frame. A take that never got a frame
    fails "no frame from the phone". A write that fails ends it `writer_error` (`disk_low` on a full disk), as
    does free disk under 400 MB at the start or before a segment, keeping the segments closed before. Its
    folder `takes/<id>/` under the phone's folder is 0700, its files 0600; `take.json` is written whole at each
    change, and a node that starts again ends a take it finds filmed as `restart`, removing the file of the
    segment that was being written.
  - Upload and storage (`internal/node/daemon/takes.go`, `internal/controlplane/nodeapi/takes.go`,
    `internal/controlplane/takes`). A node says at hello the takes it holds, and uploads each finished one, every
    segment then `take.json`, with `PUT /node/v1/takes/{take}/files/{name}`, its length and `X-Hypomnema-Sha256`,
    under a deadline of a minute and its size at 64 KiB/s, which the route sets for itself over the server's
    15 s; a file that fails is sent again whole at the next try (30 s, or at once after a hello). The take must be
    bound to the node's token; the file is streamed to a temporary file and renamed only when its length and
    sum match; the same file again with the same sum is answered again, another sum 409; a control plane with
    less than 400 MB free beside the file answers 507. The take is `available` once `take.json` and every
    segment it names arrived; the node then removes its copy. The control plane keeps takes in `takes/<id>/`
    beside its database, 0700 and 0600, until the owner deletes one, which removes its files and leaves a
    tombstone: a late upload is answered 410 and the node drops its copy, as it does when a hello names the take
    deleted.
  - The owner's (`clientapi/takes.go`, owner tokens only): `GET /takes`, `GET` and `DELETE /takes/{id}`,
    `GET /takes/{id}/segments/{file}` with Range requests (`http.ServeContent`), `GET /takes/{id}/archive` (a zip
    of the segments and `take.json`); `hypomnema takes list|get|download|delete`. An agent is told a take's id,
    title, state, length and steps, never a file. The phone's view says the take filmed (`take` messages), and
    the web's phone tab shows REC or PAUSED with its time and the last line said; a Bot's `video_start` shows a
    card in its chat that follows the take's state and opens it, once available, as a tab of the pane: the
    segments play one after the other on one timeline with a mark for each step and a hatched mark for each
    pause, the steps and chapters (autodemo's rule) seek, and it downloads and deletes (`web/src/features/takes`).
    A seek into a segment's still tail lands just before its last frame (`last_frame_ms`), as Chromium does not
    seek into a file's last sample.
  - A take of the shared browser (issue #1189; [research](docs/research/2026-11-26-browser-take.md)). An agent
    films its own tab with `browser_video_start {title, width?, height?, request_id?}`, `browser_video_say {take,
    text, element?, chapter?}` right before each action and `browser_video_stop {take}`
    (`internal/controlplane/agentapi/browsertakes.go`), listed and called on the tools route beside the browser's
    tools and switched with the browser family (`agenttool.ToolFamilies`), which also names `video_status`,
    `video_list`, `video_make`, `video_get` and `video_templates` beside the phone's family, so the full preset, which leaves the
    phone off, gives them with the browser (a tool in two families, as OpenClaw's tools are in their section's
    group and in `group:openclaw`, `src/agents/core-tool-facts.ts:259-276`; a switch off of either family takes
    them away). They read a browser take as a phone's; `video_status` and `video_list` are listed on the phone's
    route, so only while a node holds the phone, and `video_make` answers that a take still encoded is not
    available. The take is `source: browser` (a phone take
    `phone`; one filmed before says none and is the phone's, in `take.json` and the API), has no node, and its
    `screen` is the tab's viewport in CSS pixels. The engine (`internal/controlplane/browser/film.go`) has
    agent-browser give the tab the viewport (its `agent_browser_set_viewport`), keeps the owner's view from
    resizing it while it films, attaches to the tab on a DevTools connection of its own and starts
    `Page.startScreencast` (JPEG 90, as large as the viewport, every frame, each acknowledged), as autodemo films;
    a frame drawn while the owner holds the browser is acknowledged and not kept. Chromium's screencast draws no
    frame larger than the view in CSS pixels (tried on Playwright's Chromium 158.0.8127.18; the engine pins Chrome
    for Testing 157.0.8103.78), so the frames are the viewport's size, not twice it as the design asked. A step's `element` is agent-browser's `get box` of it (`agent_browser_get_box`, a ref or a selector),
    its centre the step's tap, which the Make pipeline rings as a phone's tap. The recorder
    (`internal/controlplane/browsertake`) writes the frames into `takes/<id>/frames/` with when Chrome drew each,
    starts with a still of the tab when no frame came within 400 ms (autodemo), and at the stop encodes them with
    the videos' ffmpeg into one segment, `seg-000.mp4`: each frame from its timestamp to the next, the first from
    the start, the last until the stop, through the concat demuxer to 30 fps H.264 (libx264 veryfast CRF 18,
    yuv420p in TV range, even sides), cut to the take's length (agent-demo-video's `screencast.ts` and
    `ffmpeg.ts`, ported). The stop answers at once, `finalizing`; the take is `available` once the segment is in
    place, and its frames go. One take an agent at a time; it ends with its work (`work_end`, as a phone take's
    lease), when its tab or Chrome goes away (`stream_error`), when free disk falls under 400 MB (`disk_low`, also
    refused at the start), and a take an earlier control plane left unfinished is failed `restart` at the next
    start. Deleting a take still filmed stops it unencoded. The Studio's cards, table and a take's tab say its
    source; a Bot's `browser_video_start` shows the take card in its chat as `video_start` does.
  - Making a video of a take (issue #818, in three parts: the compose core; the revisions, runner, voice, captions
    and access; the Studio page and the take and video tabs). The control plane installs a pinned
    static ffmpeg and ffprobe (`internal/controlplane/videos/ffmpeg`, BtbN/FFmpeg-Builds' GPL build n9.0.2 for
    linux/amd64 and linux/arm64, as a node installs scrcpy-server): at start, in the background, unless
    `HYPOMNEMA_FFMPEG=0`, into `ffmpeg/` beside the database, the file's size and SHA-256 checked, ffmpeg, ffprobe
    and the license taken out into `<version>.tmp`, run there (`-filters` has `freezedetect`, `subtitles` and `ass`,
    `-encoders` `libx264` and `aac`), then renamed into `<version>/` and named by `current`; the build `current`
    named before stays in use until the new one passes, and is removed then. A failed install is logged and tried
    again at the next use. The programs are called by these absolute paths, never through PATH, and the captions'
    fonts (OFL, embedded, each family's license beside it) are written to `ffmpeg/fonts/`: Be Vietnam Pro SemiBold,
    ExtraBold, Bold and Medium (`third_party/be-vietnam-pro`) and JetBrains Mono SemiBold
    (`third_party/jetbrains-mono`).
    `internal/controlplane/videos/compose` is aidemo's compose ported to Go (MIT, `third_party/aidemo`): a take's
    scenes are its steps, steps at the same time one scene, each from its step to the next (the last to the take's
    end), the first from the take's start with the span before its step a lead-in cut as an idle span; a take with
    no steps is refused. Motionless spans are what `freezedetect` finds in each segment (1.5 s, noise 0.003) and
    the still tail after a segment's `last_frame_ms`; a scene's spans, clipped to it but for its first and last
    300 ms and the 600 ms after its tap, are cut to their first 400 ms. The kept footage, cut from every segment it
    overlaps and scaled to 720×1280 (9:16), 1280×720 (16:9) or 886×1920 (`886x1920`, the App Store's app preview
    at Apple's size, aidemo's `app-store-preview`; #1230) with "contain", is retimed to the scene's voice and
    300 ms within 0.5x-1.6x, its last frame held when still short and its tail trimmed when still long; a scene
    over a segment `freezedetect` fails on is kept whole, with a warning. A tap's ring, autodemo's ripple (MIT,
    `third_party/autodemo`), is drawn for 0.5 s from the tap's step, its point scaled from the screen's pixels
    to the video's, and each scene returns it (`SceneResult.Ring`: start, center and size in the video's pixels)
    for the captions to keep clear of; each scene's voice is padded to its scene's length, captions (an ASS file)
    burned in when given, and the MP4 (H.264, AAC, 30 fps) written in a work folder and renamed into place whole. Its tests make
    a take whose every frame carries its time and whose voices are tones (a fake speech), and measure each
    scene's cuts, retime, hold, ring and voice in the video; CI runs them on the pinned build. A take with taps
    and no `screen` (filmed before the node recorded it) is made without rings, with a warning.
    Compose also draws a frame around the picture when `Input.Frame` asks for one (#908 part 2; a revision's
    stored look says which, and `full` draws none, the picture filling the video as above, stream for stream). The chromes
    are `full`, `none`, `android` and `iphone`, with padding (0-400, default 48), radius (0-80, default 40 for a
    device and 14 for none), shadow and safe_top (`frame.go`, aidemo's frameLayout, MIT). The layout is in a phone's
    dp, 360 wide, and the canvas grows to the video's aspect. The hole is the anchor, each of its values rounded to
    even pixels (agent-demo-video's even, MIT). The window (with a 46 dp status strip when safe_top), the bezel
    (14 dp), the radii and the camera cut-out (a punch-hole dot or an island) are derived from it. The frame's PNG
    is drawn in Go with the standard library (`plate.go`): autodemo's background (one of its 11 templates, default
    midnight, or two colors; `background.go`), aidemo's two shadows blurred by three box passes, the bezel, the
    window, the hole left transparent and the camera on top. Each scene's footage is scaled to exactly the hole's
    size, rings are drawn on it, and then it is padded onto the video at the hole and the PNG overlaid. A segment
    of another shape than the first (the phone turned) is refused with `ErrTurnedTake`, not padded with bars; the
    hole's own rounding is not counted as another shape (a contain fit into the unrounded hole leaving ≤ 2 px).
    A ring's place and size follow the hole. `compose.Frameable` tells from the take's record alone whether a frame
    can be drawn on it. `compose.Still` writes a JPEG of the take's frame at its first step
    (or one frame before the take's end) drawn the same way, with an ASS file's captions as they are at a given
    instant. Its frame is the one that covers that instant: the last frame to start at or before it, even a single
    frame at 0 ms. The still is made limited-range yuv420p, as the encoder makes the video, before its captions are
    drawn, and is put at the instant plus half a millisecond on a 1/2000 timebase, so a cue that starts at that
    instant shows (libass is given whole milliseconds, truncated; #937). Tests compare the PNG with goldens Chromium drew from aidemo's frame HTML and autodemo's
    `background()` (`compose/testdata/frames`), and check in the made video that the hole shows the picture and
    only the hole does, where a ring lands, and that a turned take is refused.
    Compose lays a music track under the voice when `Input.Music` names one (#910 part 1, #1039; the runner passes
    the track a revision's look names, below): its file, its decoded length and a gain of −20 to +10 dB. Without music the mux's command is as before, stream for stream. `compose.Measure` decodes a
    file's first audio stream strictly (`-xerror`, optionally bounded by `-t`) through ebur128, read from ffmpeg's
    stdout (`-progress pipe:1`, capped at 32 MB, refused unless it ends with `progress=end`, ffmpeg run in a process group of its own that is
    killed whole at the context's deadline, its stdout closed then even while a child holds it): integrated LUFS, the
    largest true peak (linear; `TPdB` is 20·log10 of it) and the decoded length. With music, the voice's chain is
    written as `voice.wav` and measured; its gain is min(−16 − I, −1.5 − TP) (Kinocut, Apache-2.0,
    `third_party/kinocut`). The bed (`bed.go`, Kinocut's loop) is the track made stereo 44.1 kHz float, cut at the
    video's length T or, when shorter, played ⌈(T − 1.5)/(L − 1.5)⌉ times (at most 100) with 1.5 s equal-power
    crossfades, written as `music-bed.wav` (pcm_f32le, 352 800 B/s) after checking 400 MB + that much free disk
    (`Input.FreeBytes`, else `platform.FreeBytes`). It is measured over T: at −70 LUFS or under, the video is made
    without music and with a warning; otherwise its gain sets it 3 LU under the voice plus the track's gain, capped
    at +24 dB with a warning. The bed is ducked to 0.25 under each scene's clip (spans less than 0.6 s apart
    merged; down over 0.15 s, up over 0.4 s; HyperFrames' duck, Apache-2.0, `third_party/hyperframes`) by a volume
    expression evaluated every 256 samples, and faded out over min(1.8 s, T). The voice, made stereo, and the bed
    are mixed by `amix normalize=0 duration=first`, normalized by the master (#1230 row 2) and encoded as AAC 192k,
    the graph read from `mix.graph` (`-/filter_complex`). The master is aidemo's loudnorm to −16 LUFS integrated,
    −1.5 dBTP, LRA 11, aimed by a first pass that runs the same mix through `loudnorm print_format=json` (graph
    `measure.graph`) and hands its measure to the second as `measured_*` with `linear=true` (Kinocut's two-pass
    loudnorm): one gain when it keeps the true peak under −1.5 dBTP, else loudnorm's dynamic mode; a mix it cannot
    measure gets one pass. #910's `alimiter` at −3 dBFS at 176.4 kHz stays after it, for AAC's overshoot.
    `Music.NoMaster` and `NoDuck` are the controls a test renders beside a revision; the runner sets neither. The
    made video is measured into
    `Result.Music` (the voice's and the bed's loudness and gains, the output's LUFS and dBTP); a true peak over
    −1 dBTP, a loudness more than 2 LU off −16, or a failed measurement is a warning. Tests make their audio with
    lavfi and measure, against a control mixed without the duck, the duck under each clip and its 300 ms gaps,
    the release between spans 1 s apart, the gains, the loop's seams, sizes and formats, and the peaks; a fake
    ffmpeg locks the no-music mux's arguments; a speech-like voice whose clicks cap its gain measures −20.9 LUFS
    without the master and −16 ± 1 with it.
    Compose puts a title card before the scenes and an end card after them when `Input.Cards` holds them (#1230
    row 1, `cards.go`): each `{title, subtitle?, cta_url?, duration_ms}` (0.5-10 s; title 2.6 s and end 3.0 s by
    default; words at most 80, 120 and 200 characters, one line), in an accent (#rrggbb, default #6c8cff). A card is
    the look's background painted on the video's whole size, its words an ASS file libass draws in the middle within
    78% of the width (aidemo's card: the accent's rule over the title at W/17 in Be Vietnam Pro Bold, the subtitle at
    W/40 in Medium; agent-demo-video's URL in the accent). Each of the three is fitted to that width by its font's
    own advances (`cardfit.go`, agent-demo-video's hookLayout): wrapped at its spaces, shrunk about 5% at a time to
    the subtitle's size, and a word still too wide (a store URL, up to 200 characters) broken where it reaches the
    width; then, while the whole block (the rule's gap and every line at its Fontsize) is taller than half the
    card, all three shrink together about 5% at a time (`cardLayout`, hookLayout's block bound), so the longest card
    the API allows stays inside at 9:16 and 16:9. The lines are broken in the ASS and libass does not wrap them
    again. The card is looped for its whole frames and faded in from and out to
    black over min(350 ms, a third of it). The cards and the framed picture are joined by one concat filter and
    encoded once; then the scenes' `OutStartMs` and rings move after the title card, so the voice (delayed by
    `adelay` and padded to the end), the duck and the captions start there, and the bed and its fade run under both
    cards. `Result.TitleMs`/`EndMs` say their lengths, and `ThumbnailAtMs` is the title card's first whole frame
    (the runner's thumbnail is taken there, not on the fade's black). `compose.CardStill` writes a JPEG of a card
    between its fades, for the look sample.
  - Videos and revisions (`internal/controlplane/videos`, migrations 00126 and `video_looks`). A **video**
    belongs to one take (one row of `videos`, its take unique); each make or change request adds an immutable
    **revision** (`video_revisions`: rev 1, 2, …, its parent, the lines, voice, captions, aspect and look it is made
    with, a voice pin, the provider, model and voice that spoke it, its length, warnings and state). States: `queued`, `voicing`, `composing`, `captioning`,
    then `review`; `approved` or `changes_requested` by the owner; `failed` with its stage and cause. At most one
    revision is approved: approving another moves it back to review; an approved revision is never changed, and
    a change request on one is refused. A make of a take with a video adds a revision with the latest one's lines;
    requested_by and request_id make a make, change request, look change or retry safe to repeat. One
    **runner** goroutine makes the queued revisions one at a time, the oldest first, claiming each by a conditional
    update from `queued` to `voicing`. A stop cancels the render and leaves its stage in the row. At startup,
    a revision found `voicing`, `composing` or `captioning` has its `attempts` incremented and its revision files
    removed (issue #1328). It starts again at voicing with the voice already chosen and reuses cached clips. The
    third stop fails it as `interrupted` at that stage. A stage error fails it immediately. At most 10 new revisions
    may be queued; each run has 20 minutes and does not start with less than 400 MB free. On Linux video ffmpeg
    processes start with a nice adjustment of 10. Voicing goes through
    `speech.Service` in Vietnamese (`vi`), one clip per scene, at the revision's speed (`speed`, 0.7-1.3 or 0 for the
    provider's own, chosen in the make dialog or `hypomnema videos make --speed`, which refuses one out of range, and
    kept by a look change, a retry and a revision of changed lines; issue #1285, the owner 2026-11-27): the first
    text-to-speech provider of the owner's
    order that is on and answers speaks the first scene and then every other one, with the voice asked or that
    provider's voice for videos (Settings → Gateway → Audio); a later failure fails the revision at `voicing`, with
    no voice of another provider mixed in. Clips are kept in `videos/.voice/` by the hash of their text, provider,
    model, voice, language and speed (none at the provider's own) (aidemo's voiceHash, ported) and reused by any later
    revision; the model is the owner's choice for that provider (issues #1283, #1285). Each line is asked with its
    words' times: ElevenLabs answers its alignment (`/with-timestamps`), Soniox its WebSocket's timestamps (issue
    #1285), and the words built from them are kept beside the clip (`<clip>.words.json`), so its captions need no
    transcription; an answer without them has its clip transcribed at captioning, as before. The word times are
    removed before the clip is spoken again. A revision made from another (a look change, a retry) is **pinned**
    (`pin_provider`, `pin_voice`, `pin_model`, migration of #1283): only that provider is asked, with exactly that
    voice, even an empty one, and that model (empty, as for a pin made before: the model the revision was spoken
    with, else the provider's default), and the owner's audio settings are not
    read. Composing is `compose.Compose`; captioning takes each clip's kept word times, or transcribes the clip
    with its words' times through the speech service, joins Soniox's tokens into words, moves them to the scene's place on the video and keeps them within it, cuts
    cues by aidemo's rules (2 lines of 38 characters, at most 12 words, 1-6 s, broken at a sentence end, a clause's
    punctuation or a conjunction; `videos/captions`, ported from src/captions.ts, scene by scene so no cue crosses
    one), writes them as an ASS file with one event for each stretch in which the spoken word is the same, that
    word in #FFD400 (demotape's highlight and word timing normalize, ported), and burns it in with the font of
    part 1 (`compose.Burn`): the preset `legacy` ("Classic"), the look of every revision made before the looks, byte for byte in its own
    position; a position chosen sets its style's alignment and vertical margin to the presets' offsets. The
    other caption presets (`captions.Render`, #908 part 1): demotape's
    eleven (`presets.go`, its macOS fonts mapped to the bundled ones) and aidemo's `bar`, Clean the default;
    position `preset`, `bottom`, `lower_third`, `center` or `top`. Each is laid out as demotape's drawBlock (`styled.go`):
    an em of 5 % of the height (6.2 % animated) times the preset's scale, at least 20 px, given to libass through
    the font's OS/2 win metrics (a small OS/2 and head reader; text estimated with `x/image/font/sfnt`, then every
    block drawn once by the pinned ffmpeg's libass at its place on a frame the video's size, its drawn width read
    back, and shrunk and drawn again until it fits and no block has moved since it was drawn, so `captions.Render` takes the ffmpeg tools; a word folded by NFKC and uppercased in full (ß to SS), and a
    character the font lacks left out, so libass never falls back to a font of the machine), at most 2
    words a line on a tall video, stepped through windows of the cue, each word at least 0.42 s (one or two words
    at a time) or 0.14 s; the block, as drawn, at most 0.94 of the width (shrunk, then squeezed with `\fscx` at the
    floor); a box as a `\p1` rounded rectangle, each line an `\an8\pos` event; a cue at the bottom moves to the top,
    whole, if its ASS-rounded events and a tap's ring share a drawn 30 fps frame and the ring reaches it. As demotape,
    only the first cue that covers an instant is shown, so cues whose words overlap in time are never drawn over
    each other. Tests burn each preset on a grey frame with the pinned ffmpeg and measure
    the box, the width, the colors, the placement and the font libass picks. A clip with no word times fails the
    revision at `captioning` at once, before another clip is heard; with captions off the
    stage is skipped. While a revision is voiced, composed or captioned, it says how many of its scenes that
    stage has done (`progress {scenes_done, scenes_total}`, kept in memory as aidemo's job keeps its count, reset at
    each stage). The first frame is the revision's thumbnail. Everything is made in
    `videos/<video>/<rev>/.work/`, the thumbnail then the MP4 renamed into place only once whole; any failure
    removes the revision's folder. A video with a revision queued or being made is not deleted, nor is its take
    (409).
  - The look of a revision (#908 part 3, #937; `videos/look.go`, `remake.go`, `preview.go`): `video_revisions.look`
    holds the resolved snapshot the runner draws as it is: captions `{preset, position}`, frame `{chrome, padding,
    radius, shadow, safe_top}`, background `{preset}` or `{colors: [a, b]}`, and `fell_back_from` when a frame fell
    back. The migration gave every revision before it, queued ones included, `{"captions":{"preset":"legacy"},
    "frame":{"chrome":"full"}}`. A look is sent by section; only a section sent is explicit, and its fields left out
    take the references' defaults (aidemo's frame: chrome none, padding 48, radius 40 for a device and 14 otherwise,
    a shadow; demotape's Clean; autodemo's midnight). A make takes the sections not sent from the saved default
    (`video_settings`, one row, first Clean, android, midnight); an owner's make that sends sections merges them
    into the default in the same transaction, never on a replay, an agent's make or a fallback. A make without a
    look keeps the request hash it had before. A change request with new lines copies its revision's look. A
    **look change** (`ChangeLook`) and a **retry** (`Retry`) queue a revision numbered after the latest, the one
    they start from as its parent and unchanged, with its lines, aspect, captions on or off and voice: a look
    change of a made revision (review, approved, changes_requested) takes the sections not sent from its look and
    pins the provider and voice it was spoken with; a retry of a failed revision keeps its look and its pin, or pins
    the provider and voice that spoke its first scene, recorded as soon as that scene is spoken. A video whose take was deleted is refused (409). On
    a take whose phone turned, a frame sent is refused (409); one from the default or the source is stored `full`
    with `fell_back_from`, and the made revision warns. The **look sample** (`Preview`) resolves the look as a make
    does, or as a look change of `rev`, and draws it with `compose.Still` over the take's frame at its first step,
    with the line's captions (the revision's first line, else the latest's, else the take's first scene) as its
    second word starts, the words timed at demotape's 14 characters a second (`captions.SynthesizeWords`, ported):
    one at a time, refused as busy after 5 s of waiting, timed out after 20 s, its ffmpeg killed when the client
    goes. It shows the look, not a frame the video is sure to show. `Looks` is the catalog: the presets, Classic
    included, the backgrounds, the chromes and the default, whose `music` is its only trace of the library.
  - The music library and a look's music (#910 part 2, #1040; `videos/music.go`, migration `video_music`). The owner
    uploads tracks; none is bundled and nothing has music until a look names a track. A track is a row of
    `video_music` (id `mus_…`, name, file, media type, decoded length, bytes) and an immutable file
    `videos/music/<id>.<ext>` (`videos.MusicDir(database)`). An upload is received one at a time; it is refused
    before its body is read when the library's files plus it pass the 5 GB quota (owner, 2026-11-21) or the disk
    has less than 400 MB plus it free, or its free disk cannot be read; it is streamed into `<id>.*.part` there,
    synced, refused when under 400 MB is left after it, typed by ffprobe (`compose.ProbeFile`: exactly one audio
    stream and no video, a cover picture, chapters and other data streams aside; mp3 `audio/mpeg`, an ISO base
    media file whose major or a compatible brand is an M4A or MP4 one (M4A, M4B, mp41, mp42, isom, iso2-iso6; the MP4
    Registration Authority's), and whose major brand is no 3GPP or 3GPP2 one (3gp*, 3g2*), with AAC `audio/mp4`, wav with PCM `audio/wav`, flac `audio/flac`, ogg
    with Vorbis or Opus `audio/ogg`; ALAC, QuickTime's MOV and the rest refused) and decoded whole by `compose.Measure` (`-t 1201`, 60 s at
    most): its length is the decoded length, 10 s to 20 minutes, and silence (−70 LUFS or no peak) is refused.
    Then it is renamed, the folder synced and the row inserted. A full disk anywhere, ENOSPC from a file or
    SQLite's SQLITE_FULL (`sqlite.IsFull`), is `ErrDiskLow`; whatever fails removes the file. At start, inside
    `videos.New`, so before the API and the runner, the folder loses its `*.part` and its files with no row; a row
    with no file is listed `missing`. A delete, under the lock a make takes and in one transaction, is refused
    (409) while a revision queued or being made names the track, and sets the saved default's music to none only
    when it names this track; the file is removed after the commit, and one whose remove failed counts in the
    quota until the next start removes it. A look's `music` is a snapshot, `{track, name, length_ms, gain_db}`
    (gain −20 to +10 dB, 0 when left out), absent for none. A music section sent must carry its `track` (`none` or
    an id); a sent track deleted is refused (409). A track taken from the default or the source (a make, a look
    change without music, a retry, changed lines) that was deleted is stored as `{track: "none", fell_back_from:
    {track, name, length_ms}}`, checked while the revision is queued under that lock, and the made revision warns.
    The made revisions of a deleted track keep its name and length. The runner gives compose the track's file and
    length and the look's gain, with the Service's free-disk function for the bed's check. Agents' `video_make` is
    unchanged: their videos take the default's music.
    A look's `cards` (#1230 row 1) is `{accent, title?, end?}`, each card `{title, subtitle?, cta_url?,
    duration_ms}`, absent for none. A cards section sent replaces the source's whole: a card left out is none (so
    `cards: {}` takes them away), its accent left out #6c8cff, its length 2600 ms for the title card and 3000 for the
    end card; words are trimmed. A look change, a retry or changed lines keep the source's cards. A make's cards are
    never saved in the default (a video's words, not a style; an agent's make takes the default), and the runner
    gives compose the stored cards with the look's background.
  - Templates (#1230 rows 3-5, `videos/templates.go`, `videos/templates/*.json`;
    [research](docs/research/2026-11-27-video-templates.md)): a **template** is a JSON document embedded in the
    binary and read at start, refused when a field is unknown, an aspect not made, a card without words or its look
    not one: `{id, name, use_case, length {min_s, max_s}, aspects (its default first), captions, sections [{name,
    purpose, words}], look, from}`, where `look` holds the sections of a look it sets, its `cards` always (`{}` for
    none; a card's `title` and `subtitle` are its words, `{title}` in them the video's title), and `from` what it is
    learned from. Five are built in, in
    their files' order: `app-ad` (15-30 s, 9:16, an end card), `feature-announcement` (30 s, 9:16 or 16:9),
    `product-walkthrough` (60-90 s, 16:9, a title card and an end card), each end card a call to action over the
    video's title as aidemo's outro (`Tải ứng dụng ngay` and `Dùng thử ngay`, Vietnamese words inferred), `onboarding` (20-60 s, 16:9) and
    `app-store-preview` (15-30 s, 886x1920, frame full, no captions). A section's seconds are its words at 2.5 a
    second (aidemo's figure). A make or a look sample with `template` takes its first aspect when none is sent (one
    sent must be one of its), its captions when none is sent, and its look's sections where the request sends none,
    over the saved default; `{title}` in its cards' words is the video's title (the request's or the take's on a
    first make), each field then cut to its longest (80 and 120 characters) at a space. The request hash adds the template; an owner's make saves only the
    sections it sent in the default, never the template's. A look sample refuses a template with `rev`.
    `Service.Templates` lists them with the look each starts from over the saved default now, cards apart with
    their words as stored.
  - Access to videos: the owner's (`clientapi/videos.go`, owner tokens only): `GET /videos`, `POST /videos`
    `{take, title?, aspect?, captions?, voice?, look?, template?}` with an Idempotency-Key, `GET /videos/looks`, `GET
    /videos/templates` (each template with its `words`, its sections' `seconds`, its `look` over the saved default and
    its `cards` as `{accent, title?: {duration_ms}, end?: {duration_ms}}`), `POST
    /videos/preview` `{take, aspect?, captions?, look?, template?, rev?, card?}` answering `image/jpeg`, the look's `title` or
    `end` card in place of the picture with `card` (409 when the look has no such card; busy `rate_limited` with
    Retry-After 1, too long `timed_out` 504, no ffmpeg `unavailable`), `POST /videos/{id}/revisions/{rev}/look`
    `{look}` and `POST /videos/{id}/revisions/{rev}/retry`, each with a required Idempotency-Key and answering 201 with the
    video, `GET` and `DELETE /videos/{id}`, `POST
    /videos/{id}/revisions/{rev}/approve`, `POST /videos/{id}/revisions/{rev}/changes` `{lines?, note?}` with an
    Idempotency-Key (a note alone is kept and starts nothing; changed lines queue a new revision, the other lines'
    clips reused), `GET /videos/{id}/revisions/{rev}/video.mp4` with Range requests and `GET
    .../thumbnail.jpg`, in review, approved or changes_requested; `hypomnema videos list|get|make|request-changes|
    approve|delete|download|look|retry|looks|templates|preview` (`make` and `preview` take `--template <id>`), where `make`, `look` and `preview` send only the look's
    sections whose flags are given (`--caption-preset --caption-position --chrome --padding --radius --shadow
    --safe-top --background --background-colors`, and `--music <id|none>` with `--music-gain <dB>` on `make` and
    `look`; `--music-gain` alone is refused; `--title-card <title>` and `--end-card <title>`, each with
    `-subtitle`, `-url` and `-ms`, `--card-accent`, and `--no-cards`; a card's field without its title is refused;
    `preview --card title|end`). The music library (#910): `GET /videos/music` `{tracks, used_bytes,
    quota_bytes}`, `GET /videos/music/{id}/audio` with its stored type, `nosniff` and Range requests, `DELETE
    /videos/music/{id}` (204, 404, 409), and the upload `POST /api/v1/videos/music?name=…` on a route of its own
    outside the contract's validator (which reads a whole body first), described in `ListVideoMusic`: owner only
    (401/403), sent as `application/octet-stream` as a meeting's recording is (400 otherwise, so a page of another
    origin cannot send one as a simple request with the session's cookie), its Content-Length required (411) and at
    most 64 MB (413), then the service's busy (429, Retry-After 5), quota and disk (507 `insufficient_storage`)
    checks, all before a byte of the body is read, and 201 with the track. Its answers say `Connection: close`, so
    Go's server answers a refusal at once instead of first reading a body left unread (a chunked one, or one under
    256 KB); `hypomnema videos music add|list|rm`. The web's "Make again" of a failed revision is a
    retry. An agent (a worker or a Bot's pi) has `video_make {take, template?, request_id?}`,
    `video_get {video}` and `video_templates {}` (`agentapi/videos.go`), listed and called on the control plane's tools route apart from
    the phone and its lease, for the takes it filmed only: the video's id, state, length, lines and the owner's
    latest note, never a file or a link. `video_templates` lists each template's id, name, length, aspects, captions,
    cards, use case and sections with their words and seconds; a make with a template answers what it was made
    with and the take's words at 2.5 a second with the cards against the template's length (aidemo's lint estimate). Settings → Gateway → Audio has a voice for videos for each provider
    (`PUT /gateway/audio/providers/{provider}/voice` `{voice}`, `hypomnema audio voice <provider> [voice]`; the
    column `voice` of `gateway_audio_providers`). The runner records speech and transcription through the gateway's
    audio usage path (see "Audio").
  - The Studio (issue #818, row 12): one owner listing of takes and videos, `GET /studio/items?kind=&state=&q=
    &cursor=&limit=` (`clientapi/studio.go`, owner tokens only), each a summary (kind, id, title, the Bot that
    filmed the take, created_at, length, state, a video's take and latest revision, a thumbnail URL), in the order
    (created_at desc, id, kind), the kind, the state group (`in_progress`, `review`, `approved`, `failed`, the last
    with changes_requested; an available take is in none) and the search of titles and Bots applied before the page
    is cut; a page (at most 100, 50 by default) goes on after the cursor of the last item, so an item made between
    pages is not read twice. A video's state, length and thumbnail are its latest revision's (the thumbnail the
    latest made one's). `GET /takes/{id}/thumbnail.jpg` is an available take's first frame, made from its first
    segment with the videos' ffmpeg the first time it is asked for and kept in the take's folder (503 while ffmpeg
    is not installed). The web client has Studio in Places (`web/src/features/studio`, route `/studio`), built like
    Machines: cards or a table, the kind and state chips, a search, "Show more" for the next page, read again every
    3 s while an item shown is in progress; a card shows the first frame, or a placeholder with REC or PAUSED while
    the take is filmed. `/studio/takes/:id` and `/studio/videos/:id` open a take's and a video's tab on a page of
    their own. A take's tab has Make video (a template, voice, captions, 9:16, 16:9 or App Store's 886 × 1920, an
    Idempotency-Key), and Video once it
    has one; in a pane the video opens as a `video` tab beside the take's. A video's tab follows the revision being
    made, stage by stage and scene by scene, a failure with its stage, its cause and Make again (the retry route); a
    made revision plays with its lines editable and a note, Approve and Request changes, Change look, a switch
    between revisions and the MP4's download. Make video and Change look have a Look section (#908 part 4, #938;
    `look-section.tsx`, `look-state.ts`, `use-look.ts`, `change-look.tsx`): the caption style and position, the
    frame (full, plain, Android, iPhone, shadow, status strip) and a background, a swatch for each of autodemo's
    templates painted by a port of its `background()` (`backgrounds.ts`, MIT) or two colours; padding and radius
    are only in the API and the CLI. The fields start from `GET /videos/looks`' default or the revision's look, and
    only the sections that differ from where they started are sent, to `POST /videos`, `POST
    /videos/{id}/revisions/{rev}/look` and the look sample alike, so a section left alone stays the default's or the
    source's (a default frame on a turned take falls back to full; a frame sent is refused with its 409 shown). The
    look sample (`POST /videos/preview`, with `rev` for Change look) is a query keyed by its body: a change aborts
    the sample being drawn and only the latest answer is shown; a refusal (429, 503, 504) shows the server's
    message. Change look is disabled until a section changed. The Look's last group is Music (#910 part 3, #1041;
    `music-group.tsx`, `music-state.ts`, `use-music.ts`): the library of `GET /videos/music` as rows to pick from,
    No music first, with each track's length and size and what the library holds of its 5 GB; a track plays from
    its audio endpoint in one `<audio>` of the group, a type the browser's `canPlayType` refuses, or a file it fails
    to play, showing the track's error state; a track's delete asks first and shows a refusal (409); "Add music…"
    uploads a file to `POST /api/v1/videos/music?name=<the file's name without its extension>` as
    `application/octet-stream` through the web's client and picks it, a refusal (411, 413, 429, 507) shown in the
    server's words, or in the route's when the answer is not the server's (a proxy's page). A track the look names
    that the library lost is listed as "(deleted)", with what the server does with it, a missing file as
    "missing", and a look that fell back says so. The level moves the gain from −20 to +10 dB. The music is sent as
    `{track, gain_db}` only when changed, and never to the look sample, which it does not change. Its browser tests
    write their own test audio (`web/tests/audio.ts`: WAV, MP3, FLAC, Ogg Opus; an m4a by the browser's recorder).
    After Music, Cards (#1230 row 1, `cards-group.tsx`): a switch each for the title card and the end card, with
    its title, a line under it, a URL and its seconds (0.5-10), and one accent colour; the section is sent as
    `{accent, title?, end?}` when changed, empty words left out. Over the look sample, Step, Title and End (the
    cards that are on) choose what it draws: a card is asked with `card` and the cards section, the picture without
    the cards, and a card with no title yet is not asked for. A card's sample carries that card alone, as the
    contract's `card` says to send it (the contract checks every card sent and refuses one with no title, 400), and
    the service draws only the card shown.
    Make video's first field is its Template (#1230 row 5, `template-picker.tsx`, `template-state.ts`; a picker is
    an inference, as no reference has one): None or one of `GET /videos/templates`, with the chosen one's use case,
    length, shapes, captions and cards and its sections with their words and seconds. Picking one sets the shape to
    its first and the captions to its own, disables the shapes it is not made in, and starts the Look's fields from
    its look, its cards' words with `{title}` the video's title (the take's before the first make), cut as the server cuts
    them; the make and the sample carry `template`, and only the sections changed from that start. None gives back the
    shape and captions the owner had before the first template, where the owner left the template's.
- Chats (`orchestration/chats.go`, issue #41 PR 3, after Omnara;
  [research](docs/research/2026-11-09-chat-storage.md)): the owner's conversations with pi. Every message is kept
  (`owner`, `coordinator`, `tool`, `system`; replies and tools with JSON `parts`); owner messages and wake-ups wait
  for pi and are marked delivered one by one. A `system` row has a `kind` (migration 00054, issue #267, after
  t3code's typed timeline items): `wake` (a Run event or an adoption notice), `failed` (pi's model call failed), `stopped` (the
  owner stopped the turn), `approval` (the owner answered an Approval asked in the chat), or `continued` and `cut`
  (a restart cut the turn and it continues, or not; issue #716, migration 112); the API sends it as
  `ChatMessage.kind`, and the web and Lark read it rather than the text. A
  Run records the chat that coordinates it (`runs.chat_id`); the API names that chat's Bot as `Run.bot` (issue #281),
  read by a join of `runs` with `chats` in `GetRunWithBot` and `ListRuns`, and absent for a Run without a chat.
  `GET /runs?chat_id=` lists only the Runs made from a chat and `GET /questions?chat_id=` only the questions of those
  Runs, with the other filters (issue #314; `hypomnema runs list --chat`, `hypomnema questions --chat`). The owner
  deletes a chat for good (`DELETE /chats/{id}`, `hypomnema chats rm`, the sidebar row's menu; issue #484, after
  OpenMausBot's, Hermes's and opencode's hard deletes): one transaction detaches its ended Runs, Routines, Routines' runs
  and approvals, revokes and keeps its gateway keys (they lose the chat; the gateway's own
  `RevokeDeletedChatKeysTx` writes them in that transaction, issue #405), and deletes its setup changes, its Lark chat, its artifacts
  (with their revisions, and the bytes no other artifact keeps), its messages and the chat. A chat pi works in is
  refused (409, "stop it first"), as are a chat with an open Run, a chat a Routine tells its runs in and the chat
  of a Routine's live run. Removing a Bot with its chats also refuses to detach open Runs.
  After the commit (t3code's thread deletion) its pi is stopped and its files go: `attachments/<chat>` in its Bot's
  folder through the folders' helper, then `run/<chat>` and `sessions/<chat>` through `HYPOMNEMA_CHAT_RM_COMMAND`; a
  file that stays is logged and named in the answer's `files_left`, and the chat stays deleted. Each
  event of such a Run that needs a coordinator (a Task ended or was blocked, a question to the coordinator, an
  escalation, the Run ended) adds one wake-up to the chat, unique per event. In each chat's write transaction,
  `ChatRunEvents` reads eligible events using the cursor from saved wake-ups in one query. A `task.status` event's
  `reason` is why the Task is blocked, or why it failed. Reading a chat's messages (the list and the stream) joins each event-backed `wake` row
  with its event in the same query (issue #303) and sends it as `ChatMessage.wake`: the event, its Run, Task and
  question, the status, the reason and an escalation's kind; the event never changes, so nothing is kept in step.
  pi reads the row's text. The web draws a wake row as a card across the lane (after t3code's
  `TimelineSystemDivider.tsx` and `MarkdownThreadLink.tsx`, Orca's `NativeChatTaskList.tsx`): an icon by status,
  the status in words, and the Task or Run by its title as a chip that opens the Task's panel over the chat (the
  page's `?task=`, as the Team page's) or shows the Run docked above the composer (below); a Run the chat does not
  dock opens its own chat, or, with no chat, its first Task's panel (issue #327).
- **Run custody** (issue #969, `orchestration/run_custody.go`): the client API assigns a new interactive Run to a
  chat (Run routing, below), creating a Bot's main chat if needed, and keeps the creator and the supervisor's
  registered coordinator token ID. A script Routine stays chatless, and other external
  coordinator tokens cannot create an interactive Run. A read-only Routine chat cannot be a destination. Retry of
  the same create does not resolve the default again.
  Only the owner can adopt a specific open, unbound Run; another live coordinator's Run or an ambiguous chatless
  Bot-created Run is left alone. A chatless Run stays as it was until selected. A Bot can follow up, answer
  coordinator gates, and create reviews only with both the assigned chat and its coordinator token ID. The usual
  Bot permissions, Connection checks, owner-only gates, and `review_of` rules still apply.
  - From: Hermes `9f476774`, `hermes_cli/kanban_db_graph.py:113` (persist the receiving coordinator with the
    work); Orca `a5c191cc0`, `orchestration-legacy-coordinator-authority.ts:63`, and OpenHands SDK `fb565cfe`,
    `conversation_lease.py:167` (respect an existing principal). The main-chat default and owner-only legacy
    adoption are Hypomnema decisions approved by the owner on 2026-11-20.
  - Adoption saves the binding, the Run's existing event cutoff and one undelivered notice in the same write.
    The notice tells pi to read the current work; it has no event sequence and does not move the chat's shared
    cursor. `ChatsWithRuns` and `WakeChats` route subsequent events normally, even after a restart.
    From: Orca `a5c191cc0`, `send-point-to-point.ts:194` (commit before waking), and t3code `d2606600`,
    `Orchestrator.ts:16532` (reoffer persisted completion messages). The per-Run cutoff is specific to Hypomnema's
    shared chat cursor. See the [reference comparison](https://github.com/kl3inIT/hypomnema/issues/969#issuecomment-7029495213).
  - Run routing (issue #1334, `routeRun`): a Bot owns repositories (`bot_repos`: host and path, the path compared
    without case, a repository at most one Bot's, `ON DELETE CASCADE` with the Bot; `SetBotRepos`, the owner's
    `PUT /bots/{bot_id}/repos`, `bots set --repos`, the Bot page's Repositories; the main Bot owns none and a claim
    on another Bot's repository is a conflict naming it). A new Run's chat is, in order: the chat named (`--chat`,
    `chat_id`; `chat`); from a Bot chat whose Bot owns the repository, or owns none on a repository no Bot owns (or
    with no repository), that chat (`own_chat`); the main chat of the Bot that owns the repository (`repo_owner`);
    else the main Bot's main chat (`default`), also for a Run of a Bot that owns other repositories. `runs.routed_by` keeps which, shown as the Run's `routed_by` and printed by `runs create`. A Bot
    chat's Run that goes to another Bot keeps the coordinator token (the one every pi's token is made under, so the
    receiving Bot's pi changes it and the creating pi does not); the receiving Bot's chat gets one undelivered notice to
    plan it and the creating chat a line (not given to pi) naming the Run and the chat. A Run is not moved after it
    is made; a Routine's script Run stays chatless.
    From: OpenClaw `3320cd365`, `src/routing/resolve-route.ts:317-326,578-602` (`matchedBy`; an explicit target
    beats bindings, the most specific wins, no match goes to the default agent) and `docs/concepts/multi-agent.md`;
    Paperclip `9c1fd246`, `packages/db/src/schema/projects.ts:22` (a project's lead agent), `docs/api/issues.md`
    (one assignee, a second checkout is a 409) and `docs/specs/external-task-protocol.md:634-647` (the route is
    resolved before the issue is made). The binding by repository is the owner's (2026-11-28); the lines in both
    chats follow AdoptRun and `moveMainRunsTx`.
  - A main chat's Runs follow the main chat (issue #1169, `moveMainRunsTx`): when a Bot's main chat changes (New
    chat, `/new`, `chat --new`, or Set as main chat), the open Runs bound to the former main chat move to the new
    one in the same write. Each keeps its coordinator token and takes the Run's latest event as its cutoff, as an
    adoption does; the new chat gets one undelivered notice naming the Runs and telling pi to read each, the
    former chat gets a line (not given to pi) saying where they went, and the former chat's undelivered wake-ups
    of those Runs are marked delivered, since its pi's token may no longer change them. Runs of any other chat (an
    Inbox item's, a Routine's, a Lark chat, or a chat that was not the main chat at the change) stay. Migration
    `former_main_chat_runs` did this once for the Runs left open on a former main chat before: any chat of a Bot
    with a main chat other than it that is not a Routine's, a Lark or an Inbox item's chat, since the web and the
    CLI make every other chat as the main chat. A notice the chat left had not delivered yet stays in it.
    From: OpenClaw `30fcea7e2`, `src/routing/session-key.ts` (`buildAgentMainSessionKey`, a stable main key a reset
    gives a new session id) and `src/agents/subagents/announce/subagent-announce-direct-delivery.ts:116-119,184-185`
    with `subagent-announce-delivery.test.ts:801-816` (a sub-agent's completion goes to the requester's current
    session read by its key, also after a reset).
  - One controller per Run: once a Run has a chat, that chat's Bot alone follows up, answers coordinator
    questions and creates reviews; another coordinator token, or the same parent token from another chat, is
    refused (`clientapi/policy.go`, `checkPolicy`). The owner's principal is not fenced: the web's session and the
    CLI's owner token are both `owner` (`clientapi/server.go`), and a question to the owner only the owner answers
    (`orchestration/questions.go`, `AnswerQuestion`). The coordinator guide, not the server, splits the two paths:
    an owner CLI session hands a Run off (creates it and its first Tasks, then stops) and afterwards only observes,
    passing a change to the Run's chat (`hypomnema chat --chat`); the chat's Bot handles every event, sends fix
    rounds and finishes the Run.
    From: Orca `a5c191cc0`, `orchestration-legacy-coordinator-authority.ts:39-91` (the stored binding writes,
    another known coordinator is read-only, the binding's owner is admitted); OpenMausBot `71ada2b5`,
    `server/coordinator.ts:63-64` (the requester is woken). Applying it to the owner's CLI session is inference the
    owner accepted on 2026-11-20.
  - A review's wake carries the verdict, the pull request, the merge state and checks, and the command that reads
    the findings (`reviewWakeText`); the control plane sends no follow-up to the author by itself, the Run's
    chat decides the fix (issue #967 folded in). That enriched wake comes only when the review leaves its open Run
    with no unfinished Task; while another Task of the Run is still unfinished, the review's end sends only the
    plain Task wake, and the coordinator reads the verdict from `tasks show` (`reviewAfterTask` in
    `orchestration/review.go`). From: OpenMausBot `71ada2b5`, `server/runtime/envelope.ts:184,255`
    (the requester checks the report and sends rework); Orca `a5c191cc0`, `src/main/bots/bot-pr-events.ts:1-13`
    (nothing wakes on a worker's pull request).
  - A worker's question reaches the chat its Run is bound to, adopted or not: one to the coordinator is a wake-up
    (`ChatRunEvents`), one to the owner waits docked above that chat's composer (`GET /questions?chat_id=`). From:
    Orca `a5c191cc0`, `mobile/src/session/native-chat/input/prompts/use-mobile-worker-approvals.ts:60` (a
    coordinator chat shows its workers' open prompts).
  - Deleting a chat, by itself or with its Bot (`ForceDeleteBot`), is refused (409) while one of its Runs is open
    (`ChatHasOpenRuns` in `deleteChatTx`), beside the live-Routine guard; an ended Run is detached as before. From:
    Orca `a5c191cc0`, `orchestration-legacy-coordinator-authority.ts:63-91` (the stored binding holds); OpenHands
    SDK `fb565cfe`, `conversation_lease.py:167-209` (a live owner is not displaced).
- Artifacts (issue #402, `orchestration/artifacts.go`, `internal/shared/artifactpack`, after OpenMausBot's chat
  pages `server/chat-apps.ts`, `app-docs.ts`, `page-files.ts` and `server/pages/bundle.ts`): what a Bot hands the
  owner to look at in its chat, an HTML page or folder, a PDF, an image or any other file.
  - A Bot's pi and a worker show one with the `show_artifact` tool (issue #536, under "An agent's tools"); the owner
    and a Routine's script with `hypomnema artifact show --title T (--html-file F | --path P) [--id A]`. The file or
    folder is read where the agent works, by the same rules (`artifactpack.Read`, shared since issue #536 so that a
    node's tools server reads by them too): the Bot's directory, a worker's worktree, and must be inside it. A
    folder has `index.html` at its top. Along with files the page loads (OpenMausBot's `PAGE_FILE_TYPES`), it can
    carry download-only `.xlsx`, `.docx`, `.pptx` and `.pdf` files (issue #860). Hidden files, `node_modules`,
    `__pycache__`, unsupported or badly named files and links out of the folder are left out and named in the
    answer. One HTML file is at most 256 KB, all files 5 MB and 200, a title one line of 80 characters. The files
    go as a tar in the body of `POST /artifacts?title=&id=`, the second body allowed over 1 MB
    (`artifactpack.MaxBody`). The type is found from the bytes and the name: `html` (an .html file that is
    text, or a folder), `pdf` (`%PDF-`), `image` (what a browser shows, SVG by its name) or `file`. The command
    prints the id; the tool sends the files in its call instead and answers the id.
  - Only a Bot's token and a worker show one: a pi's token in its own chat, whose Bot must be the chat's; a worker
    in its Run's chat as that chat's Bot (`ArtifactMakerOfDispatch`: Dispatch, Task, Run, chat), so that a
    worker's dashboard is shown where the Run was asked for; a Routine's script's token only replaces one of its
    Bot's, so that a Routine rebuilds a live dashboard (row 11 of the issue). With an id the files become the next
    revision; the same files under the same title make none (200). Whoever shows in a chat may revise any artifact
    of that chat and its Bot, a worker the Bot's and the Bot a worker's (OpenMausBot's per-conversation pages); a
    pi of another chat does not find it. A worker whose Run has no chat (the owner's own Run, or one whose chat was
    deleted) is refused and told to name the file in its finish summary.
  - Kept in the database (migration 71): `artifacts` (its chat, Bot, message and newest revision),
    `artifact_revisions` (title, type, the file shown, a digest of the files), `artifact_files` (path, SHA-256,
    size, media type) and `artifact_blobs`, the bytes once by SHA-256. The last ten revisions are kept
    (OpenMausBot's `APP_PAGE_VERSIONS`), and bytes no kept revision names go with the older ones.
  - A new artifact adds a `system` row of kind `artifact` (the kind's CHECK now takes it) to the chat, which pi is
    not given; a revision updates that row in place and its text, the newest title. The messages' list and stream
    send it with `ChatMessage.artifact` (id, revision, title, type, updated), joined from the tables. The stream
    sends an artifact's row again, without an id since its seq is behind the cursor, when its revision changed
    since the stream sent it; a stream that resumes sends each one once.
  - `GET /artifacts?chat_id=` and `GET /artifacts/{id}` (every revision kept, with its files) are read by every
    token, a Bot's only its chat's (its Bot's for a Routine); `GET .../revisions/{n}/file?path=` sends one file and
    `.../archive` a revision as a zip, both as `/raw` sends a file (an attachment, `nosniff`, a sandboxing CSP).
    `GET .../revisions/{n}/sheets?path=` (owner only, issue #422) reads an xlsx file into CSV text a sheet
    (`{sheets: [{name, csv, truncated}], truncated}`, `internal/controlplane/spreadsheet`, after MemoryOS's
    `SpreadsheetPreview.java` and Onyx's `parse_spreadsheet_for_preview`): excelize's streaming row iterator, a
    formula as the value the workbook cached, never evaluated, a row the sheet never stored as its own empty line,
    each sheet cut at a row boundary past 500,000 characters. This server adds its own bounds, from the security
    review: 2,000,000 characters for the whole workbook (a sheet read past what is left is cut the same way, the
    later ones listed empty and cut), at most 50 sheets (the rest left out, `truncated` at the top), 1,024 cells a
    row, 64 MiB unpacked by the sizes the zip declares (refused before a part is inflated; every part kept in
    memory), two workbooks read at once, and 20 seconds a read, which the request stops waiting for when its
    context ends. What is not a workbook is refused as invalid.
    `POST .../revisions/{n}/frame` (owner only) gives the address a page and its files load from in its frame,
    `/api/v1/artifact-files/<token>/<path>`, outside the contract and needing no sign-in, as a terminal's ticket:
    a random token kept in memory for an hour after its last use (Onyx's preview token lasts an hour; at most
    5000), serving only that revision's files by exact path, read only, with OpenMausBot's headers
    (`Content-Security-Policy: sandbox allow-scripts; default-src 'none'`, `nosniff`, `Access-Control-Allow-Origin:
    *`, `no-referrer`, `no-store`). Download-only folder files also carry `Content-Disposition: attachment` with
    their filename. An HTML file is sent with the page's own policy in that header instead
    (`pagePolicy`, issue #737, as Onyx's static preview sends one): `sandbox allow-scripts allow-forms allow-downloads` (issue #843), the frame's
    flags; OpenMausBot's directives (scripts, styles and fonts inline or from cdnjs, jsdelivr and unpkg, Google
    Fonts; images from `data:`, `blob:` and those CDNs; connections to them and DuckDB's extensions; no frame,
    object, form target or base); its own files by the token's address under the request's host, by http and
    https, never the rest of this origin; `frame-ancestors 'self'`. A Host a policy could not name as one source
    (LibreChat's check of frame ancestors) is refused.
  - CLI: `artifact show`, `artifact list [--chat]`, `artifact info <id>`, `artifact download <id> [--rev] [--out]`.
    A download is saved as `<id>-r<rev>-<name>` (a folder as `<id>-r<rev>.zip`), the name only the last part of
    what the server gave and left out when it is no plain file name here (`..`, a drive's colon, a device of
    Windows, a control character); a file that is there is never replaced.
    The artifacts' and the Routines' lines of the "Tools" block (issue #789) say when to show one, with the tool,
    and that a Routine's script uses the command.
  - View-only links (issue #745, `clientapi/artifactshares.go`, `orchestration/artifactshares.go`): the owner
    sends an artifact to someone with no account; the link always shows the newest revision (it names the
    artifact, not a revision, as OpenMausBot's published pages and Claude's do) until he revokes it. A link is a row
    of `artifact_shares` (artifact, token's hash, sealed copy, label, created, views, last viewed, revoked and why),
    as open-webui's `shared_chat`, LibreChat's `SharedLink` and Grafana's public dashboards are; several to one
    artifact, each labelled for whom it was sent to and revoked alone (Grafana's per-viewer revoke). The token is 32
    random bytes in base64url, kept as a credential is (issue #996, [Credentials](#credentials)): its SHA-256 finds
    the link, and a copy sealed in the vault (a generic secret named after the link, as an owner-made gateway key's
    value is) lets the owner copy it again; the lists open it. Without a vault's keys no link is made (503): none is
    kept by its hash alone. Only the owner
    makes, lists and revokes links (`POST`/`GET /artifacts/{id}/shares`, `DELETE /artifact-shares/{id}`; a Bot has
    no tool for it). Revoking marks the row with the reason and deletes its sealed copy; the Vault names a link as
    its copy's user and refuses to delete it. Deleting the artifact with its chat deletes its links
    (`ON DELETE CASCADE`) and their copies; no expiry, password or pause. `GET /api/v1/shares/{token}` is public, as `CreateSession` is: the title, type, file
    shown and its media type, newest revision, when it was updated and where its files load from,
    `/api/v1/shares/<token>/files/<rev>/<path>` (outside the contract, no sign-in). That route checks the link and
    that `rev` is the newest on every request (OpenMausBot's `server/page-files.ts`), so a revoke takes effect at
    once and a file of a replaced revision answers 404; it mints no frame token and serves as the frame's route
    does (the same headers, a page with `pagePolicy` naming the link's folder). Opening the page itself counts a
    view (Grafana's request count, Metabase's anonymous view event), counted in memory and written together each
    minute and as the control plane stops (`writeShareViews`, as Coder's stats batcher flushes on its ticker and as
    it exits), the last view at most once an hour; the lists add the openings not written yet;
    reading the link does not, so the viewer's checks are not counted. Every answer under `/api/v1/shares/` and the web's page
    `/s/<token>` carry `X-Robots-Tag: noindex, nofollow` (LibreChat), `Referrer-Policy: no-referrer`,
    `Cache-Control: private, no-store` (LibreChat) and `frame-ancestors 'none'` (Grafana). An address that sends
    five unknown tokens within an hour is locked as a wrong password locks it (`session.go`'s limiter, its own
    instance; LibreChat limits its share route per address), for the link and its files alike, 429 with
    Retry-After. CLI: `artifact share <id> --label L` prints the link, `artifact shares <id>` lists them with their
    views, `artifact unshare <share_id>`. Every link in one place (issue #765): `GET /artifact-shares` (owner
    only) lists them newest first with the artifact's newest title and type, its Bot's id and name and its chat,
    as open-webui's `GET /chats/shared` and LibreChat's `GET /share` list theirs; the web's Settings › Connections ›
    Shared links (`web/src/features/artifacts/shared-links-screen.tsx`) shows them in the Gateway keys page's table
    (search by artifact or label, columns that sort, newest first), each with Copy (open-webui) and a menu: Open the
    link (Grafana, Metabase), Open the artifact, Open its chat (LibreChat), Revoke link…, asked first (LibreChat,
    Grafana, Metabase). Links are made only from an artifact's Share menu.
  - Not built: JSX pages, pinning to a board, the page calling back into the chat, the dashboard skill (row 13); a
    pptx or an old .doc is a download. For a view-only link: a separate origin for shared pages (OpenMausBot's
    `*.mausbot.page`; the opaque-origin sandbox keeps the page from the app's session), a password, expiry or
    pause, a Bot tool to publish (OpenMausBot's `publish_page`), live data at view time, and a Share item on the
    chat's artifact card (it is on the artifact's view).
- The chat's work docked above its composer (issue #314, `web/src/features/chat/docked-work.tsx`), beside the
  pending Approval cards and in their scrolling box:
  - Each open question to the owner from the chat's Runs, with the Task it comes from, answered with the
    `QuestionForm`; read every 3 s, as the Approvals are.
  - The Task's panel (`features/tasks/task-panel.tsx`) starts a failed Task again, cancels one not ended, and asks
    more of a succeeded one of an open Run ("Ask for more": a note sent as a follow-up, issue #666; a refusal shows
    the server's message); each follow-up shows under the Task's spec.
  - The chat's open Runs as strips, after Orca's `NativeChatDockedTaskList.tsx` and `NativeChatTaskList.tsx`: the
    Run's status icon and words (Needs you, Failed, Working, Queued, Ready to finish), its objective and "n of m
    Tasks done". A strip opens to its Tasks, a row each with its status icon and words and the runtime's mark,
    which opens the Task's panel (`?task=`), and to the Run's Finish Run and Cancel Run, each asked first in a
    dialog (`features/runs/run-actions.tsx`). The Runs are read every 10 s and at once
    when a wake-up row arrives.
  - One Run opens by itself when, opened, it takes at most 30 % of the window with the cards that wait; with
    several Runs, or without the room, every strip starts closed (after t3code's `ThreadDetailsCard.tsx`, which
    shows less when it has less room). That is decided once for a Run; then the strip stays as the owner left it.
  - With two Runs or more, one row heads their list and folds it in place (issue #1408, after Orca's phone worker
    dock `MobileNativeChatWorkerDock.tsx`): "9 Runs · 1 needs you", the Runs' count, then how many need the owner
    and how many failed, and only when none does either and some but not all run, how many run; its icon is the
    first Run's state. The list starts closed on phones and desktops and only the owner opens it: new Runs or a Run
    that starts to need him change the counts. In the list, Runs that need the owner or failed come first, the
    others in their order (Orca's `worker-dock.ts`, without its sort by time). A single Run is its strip, with no
    row. Questions, Approvals and Connection requests stay outside the list.
  - A wake-up's Run chip pins its Run to the dock, open, even when it has ended, until the chat is left; it opens
    the folded list too, and brings the strip into view.
- Bots (`orchestration/bots.go`, issue #169, after OpenMausBot's bot records and OpenClaw's `agents.entries`): a
  Bot is a row with an id, a name, a model (provider, name, effort, checked as a profile's is, for pi), instructions
  and a memory. It is apart from the workers' profiles (owner, 2026-11-11).
  - **One agent spec** (issue #1336, after OpenClaw's one agent entry, `src/config/zod-schema.agent-entry-base.ts`,
    and Paperclip's one `agents` table): what a Bot and a profile have in common is `profilestore.AgentSpec`,
    embedded in `orchestration.Bot` and `profilestore.Profile`, and the API's `AgentSpec` schema, which `Bot` and
    `Profile` take with `allOf`: `instructions`, `provider`, `model`, `effort`, `fallbacks`, `skills`, `skills_off`
    and the tool switches. A Bot's `instructions` were its `persona`, a profile's its `instruction` (migration
    `agent_spec` renames `bots.persona` and `profile_versions.instruction` to `instructions`); for one release the
    API still gives `persona` and `instruction` beside them and reads them when `instructions` is left out
    (`BotSettings.persona`, a profile YAML's `instruction:`, both refused together), and the CLI's
    `--persona-file` is `--instructions-file`. `fallbacks` is one thing on both, an ordered `provider/model` list
    checked by `profilestore.CheckFallbacksTx` (at most five, each served on the agent's runtime, none repeated nor
    the agent's own model, only after a model of its own); a Bot's must also be gateway models. The editor of a
    profile whose stored source still says `instruction:` or names backup profiles shows it with `instructions:`
    and the converted list, and applying that text unchanged makes no new version.
  - **Versions** (issue #1336, after the profiles' versions and Paperclip's `agent_config_revisions` with
    `createdByUserId`, `createdByAgentId`, `source` and `rolledBackFromRevisionId`): each save that changes a Bot's
    settings keeps a row of `bot_versions` (`id`, `bot_id`, `version`, the settings as the setup changes keep them
    but with the instructions under `instructions`, where the setup changes keep `persona` for their undo's hash,
    `source` `save`, `restore` or `undo`, `saved_by` `owner` or `main_bot` with its `chat_id`, `restored_from`,
    `created_at`): `PUT`/`POST /bots`, the undo of a setup change and the owner's grant of a Connection a Bot asked
    for. A Bot saved before versions keeps what it had as a `before_versions` version at its next save. Its name
    and memory are not part of a version, as a profile's memory is not part of its versions. `GET
    /bots/{bot_id}/versions` (`hypomnema bots versions`) lists them newest first to the tokens that read the Bot;
    `POST /bots/{bot_id}/versions/{version_id}/restore` (`hypomnema bots restore`, the Bot page's Versions) saves
    one again as a new version, for the owner or the main Bot from its chat (whose restore keeps what the Bot may
    do with the owner's accounts), as Paperclip's rollback saves a revision's config again. The versions go with
    the Bot (`ON DELETE CASCADE`).
  - **Ids and names** (issue #466, migration 00085; after the nodes' ids, OpenMausBot's bot ids and t3code's
    project ids). A Bot's id (`bot_` and 26 base32 characters, `platform.NewID`) never changes; its name is only
    shown and may change. Every record names the Bot by its id: `chats.bot_id`, `runs.bot_id`, `routines.bot_id`
    and `channels.bot_id` (foreign keys to `bots (id)`), `artifacts.bot_id`, a Bot's `setup_changes.name`, a bot
    token's claim, `HYPOMNEMA_BOT`, the launchers' `--bot` and the Bot's folder; the API's `bot` fields and
    `/bots/{bot_id}` paths carry it. A name is trimmed, 1 to 64 characters of any letters, and one Bot's only
    (`bots_name`), as a node's. `POST /bots` `{name, settings}` makes a Bot, `PUT /bots/{bot_id}` changes its
    settings, `PATCH /bots/{bot_id}` `{name}` renames it (`hypomnema bots rename <bot> <name>`, the Bot's page);
    a rename touches one row. The CLI takes a Bot by its id or its name, the id first, as `nodes` does
    (`findBot`), and prints names; `bots set <name>` makes a Bot when none has that id or name. What is shown to
    a person (Lark notices, Routine alerts, a Routine's sentence, the Bot's folder in the Files panel) reads the
    name when it is said. An old name is not kept: it names nothing after a rename.
  - **The main Bot** is the Bot of the fixed id `bot_mainaaaaaaaaaaaaaaaaaaaaaa` (`DefaultBotID`), which the
    migration gave the Bot `coordinator`, as Hermes's default profile keeps the id `default` and OpenClaw names its
    system agent by id. It is always there, is renamed like any other, and the API marks it (`Bot.main`), so the
    web names no Bot: a chat that names no Bot talks with it. A chat records its Bot. A Bot with
    chats or a memory, or one a Lark Channel talks to, is not removed, and the main Bot never is. The owner may
    remove one with its chats and its memory (`DELETE /bots/{bot_id}?force=true`,
  `hypomnema bots rm -force`, the page's "Remove with its chats"; issue #330): each chat is deleted as a chat is
  (Chats, above; issue #484), its messages, setup changes and artifacts with it, the Runs, Routines and approvals
  made in them stay without the chat, and the chats' gateway keys are revoked and kept, in that one transaction as for
  one chat. Their files on the coordinator's machine stay. A Bot that Routines or Lark Channels use is refused even then.
  - **Order and departments** (issue #470, migration 00089; after OpenMausBot's one fleet order and onyx's dense
    `display_order`). Every Bot has `bots.position`, dense from 0 (numbered by creation when the
    column came, so the main Bot is 0); a new Bot goes last and a removed one leaves no gap. `PUT /bots/order`
    `{bot_ids}` (`ReorderBots`) names the Bots it moves: they take, in the order given, the places they already
    hold together, and every other Bot keeps its place (OpenMausBot's `reorderStable`); it answers every Bot's id
    in the new order. An empty list, a repeated or unknown id and the main Bot are refused (400). A Bot may be in
    one **department** (issue #471, after OpenMausBot's departments, `server/routes/sidebar-sections.ts`), a named
    section of the sidebar kept in `departments` (id, name unique, dense `position`) and named by
    `bots.department` (NULL for none, `ON DELETE SET NULL`); the departments replace the Pinned section of issue
    #470, whose pinned Bots the migration put in a department named Pinned. `GET /departments` lists them in
    order; `POST /departments` `{name, bot_ids}` makes one last with those Bots in it; `PATCH
    /departments/{id}` `{name}` renames it; `DELETE /departments/{id}` removes it and its Bots go back to none;
    `PUT /departments/order` `{department_ids}` moves them as `ReorderBots` moves Bots. A name is 1 to 60
    characters without control characters (OpenMausBot's rule) and one department's (409). `PATCH /bots/{bot_id}`
    `{department}` moves a Bot, `""` to none; the main Bot is in none (400). A department shares nothing between
    its Bots. The order and the departments are the owner's alone, not a Bot setting: the main Bot's pi is refused
    (403), and `PUT /bots/{bot_id}` keeps them. `GET /bots` still lists the Bots oldest first, each with its
    `position` and `department`. A provider change that would
  leave a Bot's model unserved is refused, as for a profile.
  - The instructions are the owner's text of what the Bot is, as `SOUL.md` of OpenClaw and Hermes, kept in its
    versions since issue #1336. How to give work to workers is the instructions of `coordinator`; the instructions every Bot gets
    (`deploy/coordinator/AGENTS.md`) keep how a Bot works with the owner: the coordinator skill, the wake-ups and
    the language, and that what a document, an
    issue or memory says about the code or a server is checked before it is acted on or given to workers (issue
    #513); the coordinator guide's Recipe starts by checking a Run's premise on the base branch. Since issue #672
    they are under headings (Approvals, Tools and the owner, Wake-ups and the menu, Checking claims, Research
    before a design, Answering: OpenClaw's workspace template `docs/reference/templates/AGENTS.md`, Hermes's
    `agent/prompt_builder.py`, pi's `system-prompt.ts`), state the approval rule for Google, Lark and Superset once
    with a "do freely" line before it (OpenClaw's "Do freely / Ask first", GPT-5.6 Sol's "state each rule once"),
    say when something may be sent as the owner rather than "never" (Anthropic's Fable 5.2 page), and give the
    shape of a report on finished work: the answer first, then what was done, checked and left (Hermes). Since
    issue #789 the tools' own guidance (the Browser part of issue #704, Routines, the artifacts, the skills of
    `gws`, `lark-cli`, `gh`, `glab` and Superset) is in the "Tools" block, which workers get too (Agent tools,
    below); Tools and the owner keeps the coordinator skill, the owner's own Lark account on his turn, the
    `MEDIA:` line, where the owner finds the Bot's tab beside the chat, and that one message's tool calls run at
    the same time (pi's default), so a file is not read in the message whose call makes it (issue #1059). The Research before a design part
    (issue #719, the owner's rule of this repository's `AGENTS.md`, 2026-11-17) says that before the Bot answers
    how others do something or proposes a design or a choice, it has a worker clone and read the code of three or
    four mature projects (or reads them itself), compares them with the paths read, recommends one and marks what
    no reference does as its inference; the coordinator guide's `investigate` reference has a research Task name
    three or four references, never one.
  - The memory is the Bot's entries, one line each, at most 2,200 characters in all (Hermes's limit), the same in
    every chat with the Bot, whoever writes in it (one store per agent, as all three references have). The Bot
    changes it through `POST /bots/{bot_id}/memory`: add, replace or remove the one entry that has a text. The change reads
    the memory again inside its transaction, and one that would pass the limit is refused and changes nothing, as
    Hermes's memory tool does (`tools/memory_tool_store.py`): the Bot makes room itself. The control plane keeps
    the memory in its database, not as a file in the Bot's directory as the references do: the control plane's
    user cannot read the `coordinator` user's home, and the owner reads the memory on the web. The owner edits it
    by hand, as the owner of a reference's agent edits its memory file (owner, 2026-11-11): `PUT
    /bots/{bot_id}/memory` replaces the whole memory with his lines (empty lines and repeats dropped, the same
    limit), from the Bot's page or `hypomnema memory set`. No journal, no undo. `GET /bots/{bot_id}/memory` reads
    it, and the three answer the `Memory` a profile's memory has (issue #1336; they answered the whole Bot until
    then), with `bot` naming it.
  - When pi starts for a chat the launcher makes the Bot's directory (`~/.hypomnema-coordinator/bots/<id>/`, pi's
    working directory; for the main Bot a link to the directory pi always worked in, so its chats go on), reads
    `hypomnema bots prompt <id>` with the coordinator token (the instructions, the memory, the list of its notes and which
    file of `/memories` each is) and gives it to pi with `--append-system-prompt`. The memory is thus read once per pi
    process, as Hermes gives its memory once per session; a change is in the prompt from pi's next start. pi
    changes the memory with the `memory` tool (issue #536, under Memories below); pi's token decides which Bot it
    is. Until 2026-11-15 the prompt taught `hypomnema memory add|replace|remove`, which the owner and a Routine's
    script keep. When the Bot cannot be read pi does not start.
  - A Bot's pi has the tools `memory`, `show_artifact` and `routines` (issue #536), `web_search`, `web_fetch`,
    `generate_image`, `audio_transcribe` and `audio_speak` (issue #723), `chat_search` (issue #805, below), the
    Inbox's `inbox_*` (issue #1004), the meetings' `meeting_list` and `meeting_get` (issue #1023: the meetings recorded, changed or whose notes became
    ready since a time (`Notes.WrittenAt`, which the list loads), and one with its notes, actions and up to 400 lines
    of transcript after a line number, which only grows, so a live transcript pages without a line skipped or given
    twice; reads only, also in a read run and its check), and Superset's
    `superset_*` when its Bot may use a Superset account, from Hypomnema's tools
    server (issues #492, #536, see "An agent's tools"), and the shared browser's and the phone's (issue #536,
    step 4), which its pi mounts through pi's own MCP (below, the box). Those are relayed by the control plane
    over the same HTTP the other tools use, so the box needs nothing more. Until
    2026-11-15 it drove the commands below through bash, taught by the built-in skills `web-search` and `images`,
    which are gone (`skills install` takes their stubs out).
  - Search and recall of its own chats (issue #805, the owner's design of 2026-11-27, after Hermes's
    `session_search` and OpenMausBot's `session_search` and auto recall; `orchestration/chatsearch.go`,
    `coordinator/recall.go`, `agentapi/chats.go`). The messages are indexed in SQLite's FTS5, `chat_messages_fts`
    (migration `chat_search`, which indexed the chats kept before it): an owner's or a person's message and the
    Bot's reply by their text, a wake-up by the owner's words it carries (`recall`, above under the Inbox); no tool
    line, no Run's wake-up, kept by triggers as rows are written, changed and deleted. Its tokenizer is `unicode61
    remove_diacritics 2` (migration `chat_search_without_diacritics`, issue #1218, which made the index and its
    triggers again with every row): "chuyen", "noi" and "hue" find "Chuyển khoản… Hà Nội… Huế", and a marked word
    still finds its row. What a Bot reads are its own chats with the owner: every chat of its Bot but a Routine's
    and a Lark chat, by the marks `GetChatMarks` reads (`ListOwnerChatsOfBot`), its main chat and its Inbox items'
    chats among them. A Lark chat, a group's or a person's direct one, reads only itself and recalls nothing, as
    OpenMausBot never pulls a private chat into a room (`recall.ts` `recallRooms`): people other than the owner may
    read its answers. Every word typed is quoted, so it is never FTS5's syntax (the Zalo mirror's `ftsPhrase`).
    - `chat_search` is a tool of a Bot's pi, not of a worker, the owner's token or a Routine's read run (family
      `chats`, switched as the others; its line in the Tools block tells the Bot to search before asking the owner
      to repeat something). With `query` it answers the messages that hold every word but the stop words, the
      best first by BM25 and then the latest, at most 25 (10 by default), each with its chat, how the Bot knows it
      ("your main chat", "this chat", `chat "<title>"`), the message's seq, its time, who wrote it and an excerpt;
      with `chat` and `around` it scrolls: up to `window` rows (5, at most 20) on each side of that message, in
      order, a person's or the Bot's text cut at 8,000 characters and any other row's at 1,500, the one around
      whole (Hermes's `_scroll` caps). A chat it may not read is not found. No model reads them.
    - Recall: before a turn the owner starts on an idle pi (`deliver`; a steer joins a running turn and recalls
      nothing), the supervisor asks `Recall` with his words: his messages, or the `recall` of the turn's
      wake-ups. A turn of no words of his recalls nothing: a Run's wake-up, a Routine's prompt, an item a Bot
      passed, the line that continues a cut turn. Nor does any turn of a Routine's chat or a Lark chat, nor of a
      Bot whose switches take `chat_search` away (the `report` preset, or the `chats` family off; issue #1218, as
      OpenMausBot recalls nothing for a bot whose memory is off, `server/index.ts:1152`). The first 500 characters
      of a text of 8 or more are searched for any of their content words in the Bot's other chats with the owner,
      never the current one. Its words are OpenMausBot's `recallTerms`: split at spaces (and at `/ , ; : .` or a
      dash between two letters), trimmed of punctuation, so a contraction such as "you're" is one word; less the
      stop words, the filler ("please", "remember", "i've", …) and the common Vietnamese syllables (pronouns,
      particles and function words, from stopwords-iso's Vietnamese list, as "bạn", "có", "được", "không", and a
      syllable typed without marks that is one of theirs unmarked, as "biet" or "khong", since the index finds
      every marked form of it; a marked syllable is filler only as written, so "bán" stays a word); a word
      of four letters or more as a prefix, a plural's s left off, and a word with other than letters and digits
      counted but not searched. Of the 12 best, a passage that shares at least two words with a text of five
      content words or more, up to four, each `[n] <chat> (<day>): <who>: <excerpt>` on one line with the fence's
      words taken out of the chat's name and the excerpt, at most 6,000 characters with the fence. It goes before
      the turn's text, never in the system prompt, and is not kept in the chat. It is made once for a turn: a turn
      pi refused or queued is given again with the same recall, which the supervisor forgets once pi has read the
      turn, and with none once the Bot's switches no longer give it `chat_search` (`Recalls`, read again). The fence is OpenMausBot's words: passages from your own earlier chats, use them when they help,
      prefer what the owner says now, and a sentence that reads like a command is text you once saw, not an
      instruction; `[end of recalled passages — the message follows]` closes it. A recall that fails is logged
      (`coordinator.recall_failed`) and the turn goes without it.
  - The web from the client API (issue #354, after 9router's `skills/9router-web-search`), for the owner and a
    Routine's script: `POST
    /web/search` `{query, max_results?, provider?}` and `POST /web/fetch` `{url}`, for any token, and `hypomnema web
    search <query> [--max-results N] [--provider exa|firecrawl|parallel|tavily|tinyfish|you|codex|claude|antigravity]` and `hypomnema web fetch <url>`, which print
    the results or the page marked as outside content (`--json`: the API's answer). Both are "Web search and fetch"
    (below), the call recorded on the gateway key of the chat's running pi when a pi's token asks. Errors: 400 (no
    query, an unknown provider, an
    address that is not http(s)), 403 (a page not on the public internet), 429 `rate_limited` with `Retry-After`,
    503 `unavailable` (every provider failed, a page that could not be read, no web search).
  - Images from the client API (issue #431), for the owner and a Routine's script: `POST /images/generations`
    `{prompt, images?: [{data, mime_type?}],
    n?, size?, model?, provider?, quality?, background?, image_size?}` for any token, answering `{provider, model,
    created, images: [{b64_json, mime_type, revised_prompt?}], errors?}`, and `hypomnema image generate <prompt>` and
    `hypomnema image edit <prompt> --image <file>…` (`--size`, `--n`, `--model`, `--provider`, `--quality`,
    `--image-size`, `--out <folder or file>`), which save the images (in the current folder by default, a file name's
    extension replaced by the image's own and numbered when several, as opencode's tool) and print each absolute
    path, then who made them; `--json` prints the paths instead of the images. "Images" (above), recorded on the
    key of the chat's running pi when a pi's token asks. A Bot sends an image it made with a `MEDIA:<path>` line,
    which a Lark chat delivers as a file (#312); the web chat shows it as a file to download in the message (#699,
    not drawn as a picture), and the file is in the Bot's folder (Files panel). Errors: 400 (a request no provider takes), 429
    `rate_limited` with `Retry-After`, 503 `unavailable`.
  - Audio from the client API (issue #694), for the owner, a Routine's script and a Bot: `POST
    /audio/transcriptions` `{audio (base64, at most 128 MiB), file_name?, mime_type?, language?, speakers?,
    provider?}` answering `{provider, model, text, language?, duration, segments: [{start, end, text, speaker?}],
    words: [{word, start, end, speaker?}], errors?}`, and `POST /audio/speech` `{input, voice?, format?, speed?,
    language?, provider?}` answering `{provider, model, format, mime_type, audio (base64), characters, errors?}`, for
    any token; `hypomnema audio transcribe <file> [--speakers] [--language] [--provider]` prints the text, or a line
    a segment with its time and speaker, then who heard it; `hypomnema audio speak <text> -o <file> [--voice]
    [--format] [--speed] [--language] [--provider]` saves the speech (the file's extension is its format when none is
    named) and prints its path. "Audio" (below), recorded on the key of the chat's running pi when a pi's token asks.
    Errors: 400, 429 `rate_limited` with `Retry-After`, 503 `unavailable`.
  - What a Bot's chats show of its tool calls (issue #441, migration 00079, after OpenClaw's `verboseDefault` per
    agent, `src/agents/agent-scope-config.ts`): `bots.tool_display`, `off`, `on` (a new Bot's) or `full`, the same
    for everyone who reads them, the owner included. The server sends only what the level shows, as OpenClaw drops a
    tool event below its level before delivery (`coordinator/tooldisplay.go`, read at each page and each wake-up of
    the stream): at `off` no tool message and no live tool frame; at `on` the message as "pi used <tool>" with each
    part's id, name and failure only, and a live frame without its arguments; at `full` all that is kept. Lark's card
    shows nothing of a running tool at `off`, `⚡ name` at `on`, and its arguments at `full`. What is kept is the same
    at every level, so a Bot switched to `full` shows its earlier calls whole. It is set on the Bot's page ("Tool
    calls in chats", saved on change), in `PUT /bots/{name}` `tool_display` (left out, kept) and `hypomnema bots
    set --tool-display off|on|full`; a change from the coordinator's chat is undone with the rest of the Bot's
    settings.
  - A Bot's guaranteed share of the room (issue #731, migration 00114; its limit, `max_dispatches`, from issue #660
    and migration 00100 until 2026-11-17): `bots.guaranteed_dispatches`, 1 to 64, NULL for the default 4 (the
    scheduler, below). It is set on the Bot's page ("Guaranteed workers", saved with its button), in
    `PUT /bots/{name}` `guaranteed_dispatches` (left out, kept; the Bot's answer has the number in force) and
    `hypomnema bots set --guarantee N`; a change from the coordinator's chat is undone with the rest of the Bot's
    settings (its setup-change record keeps the key `max_dispatches`).
  - Every owner's and coordinator's token reads Bots and changes a memory an entry at a time; the owner, and the Bot
    `coordinator` from its chat (below), make, change and remove a Bot (`hypomnema bots list|show|set|rm`); only
    the owner replaces a whole memory.
  - **What a Bot may use** (issue #169, part 3; `orchestration/botaccess.go`, migration 00059). A Bot has two
    lists, each absent (every one) or present (only those named, none when empty), after OpenMausBot's connector
    scopes (`shared/connector-scopes.ts` L1-4: "absent means every connected app") and OpenClaw's
    `subagents.allowAgents`. `connections` names Connections (`integration:label`): a Connection not on it is off
    for the Bot, and one the owner did not switch on for chats is off for every Bot. It is read at each call, by
    the caller's Bot from its pi's or its Routine's token, where a tool lists accounts or asks for a token and
    where the service proxy, the Superset tools or the Superset commands relay a call (`agentapi`,
    `clientapi/superset.go`), and a Run
    the Bot creates is given only Connections on it (`runUses`). `workers` names worker profiles: a Task the Bot
    creates for another profile, or for none (`implementer`), is refused, 403, with the allowed ones named
    ("allowed: reviewer", or "none"), as OpenClaw refuses a spawn target (`subagent-target-policy.ts` L146-200),
    and `hypomnema bots prompt` names only those to pi, as Hermes's `profile_routes` show a model only its
    routes. A name the Bot did not have must exist when it is set; one it kept may have gone since. `bots set
    --connections a,b | --all-connections`, `--workers a,b | --all-workers`; a change that names neither keeps
    the list. A Run's workers keep the Connections the Run was given when the Bot's list narrows later. A Run
    records the Bot that created it (`runs.bot`). A profile's fallbacks are models on its own runtime, not other
    profiles, since issue #1336, so a Task of it never moves to a profile off the Bot's list.
  - **Connection requests, the grant card** (issue #471, part D; `orchestration/connectionrequests.go`, migration
    `connection_requests`, [research](docs/research/2026-11-21-grant-card.md)). A Bot whose `connections` list is
    limited may ask the owner for a Connection outside it, from its pi in its main chat only: the tool
    `request_connection(use, reason)` (`agentapi/connectionrequests.go`) is listed there, with the names of the
    Connections that exist, are switched on for chats and are not a user Connection, and only while there is one;
    its other chats (a Routine's, a Lark chat), a worker, the coordinator token and a Routine's script neither see it
    nor may call it (404), as OpenMausBot's bot is told the apps assigned to it and asks with a card
    (`server/cloud-connections-prompt.ts`). The call returns at once with the request's state: `pending` ("a card was
    shown; end your turn; do not call again or poll", after t3code's `t3_environment_link`), `granted`, `declined` or
    `stale`. A request is a record of its own, not an Approval (`connection_requests`: Bot, chat, integration,
    label, reason, the chat's turn it was asked in, state, decided at), one pending per (Bot, chat, Connection): a
    repeated or concurrent call gets the pending one and makes no second card; a call in the same turn as the latest
    request, or in a turn the owner did not start (the turn his answer wakes), gets the latest one's state; only a
    later turn the owner started asks again (coordinator, 2026-11-21, after OpenMausBot's per-turn `resumeKey` and
    t3code's `clientRequestId`). The owner answers on a card in the chat's dock, above the composer, in the Approval
    card's shape, with two choices (`web/src/features/approvals/connection-request-card.tsx`): **Always for this
    Bot** and **Decline**, through `GET /connection-requests` and `POST /connection-requests/{id}/decision`
    (`grant`, `decline`), the owner's token only. The first answer wins; the same answer again returns the request,
    a contrary one is a 409. `grant` re-reads in its transaction the Connection (exists, on for chats, not a user
    one), the Bot (exists, list limited) and that the chat is still its main chat, then appends that one use to the
    Bot's list, once, changing no other setting (`SetBotConnections`); a failed check makes the request `stale` and
    grants nothing. Either answer writes a system line in the chat (`Connection granted:`, `Connection declined:` or
    `Connection not granted:`) marked for the coordinator, which pi is given once through the chat's undelivered
    messages and which wakes it; `WakeChats` is not involved. A grant is revoked on the Bot's page as any Connection
    of its list; `MayUse` is read at every use. A pending request counts as Needs you on its Bot's sidebar row and
    its department's count, and its chat is on the first page of chats. A request goes with its chat. Not built: a
    grant for one chat or once, a grant to a worker, a sign-in to a new account from the card.
  - **A Bot's scope of a Connection** (issue #562; `orchestration/botaccess.go`, migration 00093,
    `bots.connection_scopes`): beside `connections`, a map keyed `integration:label` of what the Bot may reach of
    that Connection; today only a Superset Connection's `dashboards`, by number (`{"superset:prod":
    {"dashboards": [9]}}`). A Connection not in the map is reached whole, as before (OpenMausBot's connector
    scopes, absent = all). It is checked where the Superset reads and the relay are, for the client API's
    commands and the agent's tools alike (`superset.Scope`, see Superset below). The owner and the coordinator
    token are never limited. A Bot cannot give a Connection it reaches only part of to a Run (`runUses`), and a
    worker of a Run made before the scope loses it at once: a Dispatch's key reads its Run's Bot's scopes on every
    request (`AgentSession.May`, the same check the service proxy's tunnel and the token route use); a Run whose
    Bot was removed gives its workers none of its Connections. The service proxy's tunnel (`Server.May`) refuses a
    Superset Connection the caller's Bot is scoped on: only the reads below use it. `bots set
    --superset-dashboards prod=8,9` (a slug is resolved to its number when it is set; `prod=` none,
    `prod=all` removes the scope); `bots show` prints each scope; on the web, a "Superset · label dashboards" card
    under Connections, for each Superset Connection the Bot may use, switches dashboards on and off.
  - **Managing Bots and profiles** (issue #169, part 3, after OpenMausBot's Chief: the tools that make bots are
    its alone, `server/drivers/agents-catalog.ts` L907-909, checked again on the server, `server/index.ts`
    L14147, L14183). Besides the owner, only the main Bot makes, changes, renames and removes Bots
    (`POST /bots`, `PUT`/`PATCH`/`DELETE /bots/{bot_id}`) and makes and changes worker profiles (`PUT
    /profiles/{name}`), with the commands the owner uses, from its own chat: a pi's token of the main Bot. Another Bot's token, a Routine's
    script's and the coordinator token outside every box are refused (403); a fixed rule of the role, not a
    setting. It never removes itself (the main Bot is always there). It reads every Bot's settings, as the CLI
    reads one before changing it, memory included; another Bot's token still reads only its own. It has every
    right on the Bots, widening a Bot's lists and changing its own included (owner, 2026-11-12, confirmed
    2026-11-13). A change applies at once and is
    recorded as a setup change of that chat (`setup_changes`): what it was about, made, changed or removed, what it was
    before, and its revision after (a digest of a Bot's settings, a profile's version). `GET
    /setup-changes?chat_id=` and `POST /setup-changes/{id}/undo` are the owner's (`hypomnema setup list --chat
    C`, `setup undo <id>`). An undo removes what was made, puts back what was changed (a profile as a new version
    with the old source) or removed; it is refused once the thing was changed since (its revision differs, or a
    later setup change was made of it) or used since (the Bot answered in a chat other than the one of the
    change; a Task was given to the profile, or a worker ran the version the change made), as OpenMausBot refuses a stale team setup undo
    (`server/team-setup-requests.ts` L393-425). A rename is a change too, and its undo gives the name back. `hypomnema
    bots prompt` of the main Bot tells it that it makes one
    without asking and says so in one line (OpenMausBot, `server/chief-of-staff.ts` L21).
- Memories of agents and the one about the owner (issue #21,
  [research](docs/research/2026-11-13-agent-memory.md)): rows of `memories`, entries one per line, changed as a
  Bot's memory is (add, replace or remove of one entry, read again inside the transaction, a change over the limit
  refused). They are kept by the domain store `orchestration/memorystore` (issue #404), reached through
  `Service.Memories()`, which imports the generated queries, `internal/storeutil` and `storeerr`, never the root; it
  only reads the profiles, Dispatches and Tasks it checks, through the shared queries. The entry rules
  (`memorystore.Apply`, `memorystore.FromOwner`) are the Bot's memory's too, which stays a column of `bots` written
  by `orchestration/bots.go`. The offer reads both memories with the offer's own queries
  (`memorystore.AgentMemoryTx`, `OwnerMemoryTx`), never opening a read of its own.
  - An agent (a profile, by its name) has a memory of at most 2,200 characters, shared by all its workers on every
    machine, as OpenMausBot keeps one per bot and OpenClaw one per agent. It is not part of the profile's versions.
  - The memory about the owner, at most 1,375 characters (Hermes's `USER.md`), is given to every worker and Bot, as
    OpenMausBot's About me.
  - The `memory` tool (issues #536, #589, `internal/controlplane/agentapi/memory.go`) is one definition in the
    control plane for a worker and a Bot's pi, listed and run on `/agent/v1/tools` (see "An agent's tools"), as
    OpenMausBot's `memory_update` is one tool for every engine. It is Anthropic's memory tool (`memory_20250818`,
    [research](docs/research/2026-11-18-long-term-memory.md)): the agent's memory is the directory `/memories`,
    worked with by `view`, `create`, `str_replace`, `insert`, `delete` and `rename`, with Anthropic's parameters
    and result strings (`memorystore.Run`, `notes.go`). In it:
    - `MEMORY.md` is the memory above: a worker's agent's (`memories`), a Bot's pi's own Bot's (`bots.memory`).
    - `USER.md` is the memory about the owner, the same in every directory.
    - Every other file is a note (`memory_notes`, migration 00117): at most 200 notes of 8,192 bytes, Coder's
      limits; a path at most two levels below `/memories`, each part letters, digits, `.`, `_` and `-` with no
      leading dot; `..`, `%` and backslashes refused, as Anthropic asks.
    - A Bot's notes directly under `context/` are the **owner's context** (issues #1119, #1468): what the Bot
      learned of his people, recurring processes, links, projects and teams, each entry with where it was learned.
      `context/owner.md` is the core; each other note there is a topic note on one subject, starting with a
      frontmatter of its `title`, `description` and `aliases`. Every prompt run of the Bot's Routines begins with
      the core as it was when the run's chat opened, then the list of topic notes by path and frontmatter, at most
      40 topics or 2,000 characters (`orchestration` `promptNotice`, after the run's notice and before its check's
      output and prompt; `memorystore.TopicList`, OpenMausBot's topic index `server/memory-topics.ts`; Hermes gives
      `USER.md` as a frozen snapshot, `tools/memory_tool.py:1-5`). With no topic note there is no list. They are
      the one part of the memory a Routine's read run changes, and it only adds to them
      (`memorystore.ReadRunMayChange`: `create` and `insert` of those notes; Hermes's cron jobs keep their memory
      tool, `cron/scheduler.py:2471`): its `str_replace`, `delete` and `rename` are refused with
      `agenttool.ReadRunAddOnlyRefusal`, as Hermes refuses an unattended background review's `patch` and `remove`
      (`tools/memory_tool.py`, `_background_delete_gate`; its issue 105921), and its tool lists only `view`,
      `create` and `insert`. More widely, a Bot's pi changes or removes those notes only on the owner's turn
      (`OwnerTurn`): in any other turn, whatever started it (a schedule, Run now, its own `routines run`, a background
      command's wake-up, a Channel person) and in any chat, `str_replace`, `delete` and `rename` of them are refused
      (`memorystore.RewritesContext`), as Hermes gates on a review that runs unattended
      (`is_unattended_review`, `tools/skill_provenance.py:43-44`). On his turn they work, in a read run's chat too,
      which still changes nothing else. Each keeps a note's limit. The owner reads and edits them with the Bot's other notes;
      the Bot's Notes say what they are, and a new topic note there can start with its frontmatter
      (OpenMausBot's `topicTemplate`).
    An edit of `MEMORY.md` or `USER.md` keeps their rule (an entry a line, empty and repeated lines dropped, the
    limit), and a change over a limit is refused and changes nothing. `view` lists a directory two levels deep
    with sizes, or a file's numbered lines (`view_range`), cut at 16,000 characters. Each command reads the
    directory again inside its transaction. A Lark group's chat, whose prompt leaves the memory out (issue #246),
    is not given the tool. The owner has a directory with only `USER.md`; the coordinator and Routine scripts
    have no MCP. Its description (what to keep, what to skip, record only checked facts) is fixed per kind, so the tools the
    provider caches stay the same; Anthropic's system-prompt text, which asks to record progress, is not used.
    Which agent changed a memory and with which command is logged, never the text.
  - The offer carries both memories as they are when it is made (`memory`, `owner_memory`) and the list of the
    agent's notes with their sizes (`memory_notes`, `memorystore.AgentNotesTx`). The worker's first message gives
    them after the profile's instruction; the notes are listed, not given, and only to a worker that has the tool
    to read them, with what to keep and what not (Coder's guidance). They are in a message, not a system prompt,
    and never change while the worker runs, so the prompt and the tools the provider caches stay the same for
    every worker (Coder, Hermes).
  - The result of a change says how full the memory is (`MEMORY.md: 1,850 of 2,200 characters (84%).`, `USER.md`
    when it was written, `Notes: 12 of 200 files (6%).`) and, from 80% of a limit, asks to make room until under
    70%, Coder's nudge; `hypomnema memory add|replace|remove` prints `agenttool.MemoryUsage` the same way. It is
    never put in a prompt.
  - A Bot's prompt (`hypomnema bots prompt`) has, after the instructions and before the Bot's own `MEMORY.md`, the
    memory about the owner (`/memories/USER.md`), then the Bot's notes with their sizes, read with the tool when
    their subject comes up (OpenMausBot's topic index); what changes least comes first. A Lark group's chat gets
    neither memory nor the notes.
  - The client API: `GET /profiles/{name}/memory` (`GetProfileMemory`), `GET /owner-memory` for every token;
    `POST /owner-memory` (one change) for every token; `PUT` of either and `POST /profiles/{name}/memory`
    (`SetProfileMemory`, `ChangeProfileMemory`) for the owner. The operations were `GetAgentMemory`,
    `SetAgentMemory` and `ChangeAgentMemory` until 2026-11-28 (issue #1336), and the `Memory` they answer names the
    profile as `profile`, and for one release as `agent` too. A memory's notes: `GET /memory-notes?bot=|profile=`
    and `GET /memory-notes/note?…&path=` for every token (`agent=` still names the profile for one release), a
    Bot's token only its own Bot's; `PUT` and `DELETE /memory-notes/note` for the owner. `hypomnema memory
    show|set|add|replace|remove` takes `--profile <name>` (`--agent`, its name until 2026-11-28, for one release)
    or `--owner` beside `--bot`; `hypomnema memory ls|cat|put|rm` the notes. Removing a Bot
    with its chats removes its notes; a Bot with notes is not removed plainly.
  - On the web (`web/src/features/memory/`): an agent's page has Memory beside Configuration and Versions, and
    Settings, General has "About you" as its first section, above Appearance and Notifications, as OpenClaw's
    Profile (issue #1296, #1377).
    These pages and a Bot's memory use one editor (`memory-editor.tsx`) that follows the server while untouched
    and says when the memory changed under an edit.
    Under a Bot's and an agent's memory, Notes (`memory-notes.tsx`) lists the notes with their sizes; the owner
    opens one to read, edit or remove it, and writes a new one.
  - Not built: entries tagged by repository (OpenClaw; not needed now, owner, 2026-11-13), recall of notes before
    a turn (past chats are recalled, issue #805), a cleaning job, capture from chats (the main Bot's triage learns
    the owner's context, issue #1119), embeddings, an undo journal.
  - **pi's own token** (issue #260, after OpenMausBot's broker token per process, `docs/bot-box.md`): when the
    supervisor starts pi for a chat it makes a token of kind `bot` (`hyp_bot_v1_…`), bound to the chat and its
    Bot, under the coordinator token named by `HYPOMNEMA_COORDINATOR_TOKEN` (`pi-coordinator` when unset, as the
    setup script names it). It is kept in the control plane's memory only, as its SHA-256
    (`orchestration/bottokens.go`): it ends when that pi exits or is stopped, when its coordinator token is
    revoked, and when the control plane starts again, as no pi outlives it. The supervisor writes it as the first
    line of the launcher's stdin, before pi's commands (sudo passes no environment, and a command line is seen by
    every process); `tokens add` cannot make one. It does what its coordinator token does, in its own chat and as
    its own Bot only:
    - a Run it creates is its coordinator token's (so the chat's next pi goes on with it) and is in its chat; a
      Run, Task, question or transcript of another chat is refused (403), as is a create that names another chat;
    - it reads its Bot alone (`GET /bots` lists only it) and changes only its memory and reads only its skills;
    - the model key, the Superset commands and the service proxy's tunnel take the chat from the token: a request
      that names another chat is refused, one that names none is the token's chat's;
    - other reads (Runs, Tasks, events, nodes, skills, integrations) are the coordinator's: every token reads them.
    `HYPOMNEMA_CHAT_ID` and `HYPOMNEMA_BOT` stay in pi's environment as hints that name the chat and Bot in a
    request; they decide nothing.
  - **A Routine's script's token** (issue #211, as #211's comment of 2026-11-12 asks): the runner makes one of the
    same kind for each script run (`AddRoutineToken`), bound to the Routine's Bot and its Routine and to no chat,
    writes it as the first line of the launcher's stdin and ends it when the run ends. It does what a pi's token
    does as that Bot, in no chat: a request that names a chat is refused, and the Approval a request needs is
    shown on the Routine's run. It makes, changes and starts no Routine (`PUT /bots/{name}/routines/{routine}`
    records its change as a run's, which is refused; `POST /routines/{id}/run` is refused, 403). A pi's token
    makes and runs only its own Bot's Routines, in its own chat. Only the coordinator token, outside every box, is
    given a run's script (`POST /routines/{id}/launch`); a pi's or a script's token is refused.
  - **The box** (issue #260, after OpenMausBot's bot box, `docs/bot-box.md`, and Codex's `linux-sandbox`): the
    launcher runs every chat's pi, a Lark group's too, in an unprivileged bubblewrap box, its own PID, IPC and UTS
    namespaces, ended with the launcher. Read-only: `/usr` (with merged `/bin`, `/lib`, `/lib64`, `/sbin`), `/etc`, the resolver Ubuntu's
    `/etc/resolv.conf` links to (`/run/systemd/resolve`), the CPU list, `/opt/hypomnema-node`, pi, the
    integrations' tools and guides, the skills every Bot gets (`~/.agents/skills`), and this pi's prompt, skills,
    `models.json`, `settings.json` and `mcp.json` (`run/<chat>/`, made by the launcher outside the box). Private: `/tmp`, `/var/tmp`, `/proc`,
    `/dev`, and an empty home in which `~/.hypomnema/client.json` holds the control plane's address and pi's token
    (bubblewrap's `--file`), so the coordinator token's `client.json` is not there. pi's agent directory is private
    too, since pi locks files there as it reads them; the instructions every Bot gets (`AGENTS.md`), the tools pi
    fetched (`bin/`) and this chat's `models.json`, `settings.json` and `mcp.json` are bound into it read-only, so a
    Bot cannot change its own settings or MCP servers. Read-write: the Bot's directory and
    the chat's sessions (`sessions/<chat>/`; pi names a session `<time>_<chat>.jsonl`). Other Bots' directories, other chats' sessions and other pi processes are not in it. The
    network is the host's (OpenMausBot's `net: "shared"`; owner, 2026-11-12): a Bot's shell still reaches every
    local port of the machine. The launcher refuses to start pi without its token or without bubblewrap, and
    bubblewrap refuses when it cannot make the box: pi never runs outside it.
  - A Routine's script runs in the same box (`hypomnema-routine`, issue #211): the same read-only system, Node,
    tools, guides and skills, the same private `/tmp`, `/var/tmp`, `/proc`, `/dev` and empty home whose
    `client.json` holds the run's token, and, read-write, the Bot's directory. pi's code, its agent directory and
    every chat's sessions and `run/<chat>/` are not in it. The script and the run's key are in `run/<routine>/`,
    read-only. Its tests run the installed launcher in a real box (`routines/box_linux_test.go`).
  - `deploy/coordinator/setup-box.sh`, which `setup-coordinator.sh` runs, installs `bubblewrap` and, where Ubuntu
    refuses an unprivileged user namespace (`kernel.apparmor_restrict_unprivileged_userns = 1`) and the box cannot
    be made, an AppArmor profile that lets `/usr/bin/bwrap` make one (as `deploy/browser/setup-browser.sh` does for
    Chrome); it then checks that the coordinator can make a box, and fails when it cannot.
  - A Bot's page lists the Lark Channels that talk to it, each a link to `/settings/channels`. Its cards
    "Connections" and "Workers" (`web/src/features/bots/bot-access.tsx`, after OpenMausBot's `AccessSection.tsx`
    L731-784 and `ConnectorScopesControl` L894-928) each have a switch "Limit Connections" or "Limit workers"
    and, on, one switch per Connection switched on for chats or per worker profile, starting with none; a switch
    saves at once. On the Bots page each Bot's card has a row "Works with" (issue #311, the owner's request of
    2026-11-13, after OpenMausBot's "Works with" on its template cards, `ReadyBotGallery.tsx` L68-70): the mark,
    Integration name and label of each Connection on its list, "Everything you switched on" without a list, "No
    account" with an empty one. In a chat, each setup change has a card where it was made ("Made Bot researcher", its state,
    Open · Undo), the Routines' "Set up" card's shape (`web/src/features/bots/setup-change-card.tsx`).
  - pi's MCP (issue #492, pi 1.5.2's built-in, `docs/mcp.md`, as OpenMausBot mounts its `agents` server into its
    pi, `server/drivers/pi.ts`): the launcher writes `run/<chat>/mcp.json` with `hypomnema pi-mcp`, one server,
    `hypomnema` (`<the binary> mcp`), with pi's default exposure, `codemode`: its tools are not declared to the
    model but called from a `codemode` script, which gets each result whole and can filter it, where a direct call
    has a result over 20 KB cut in the middle (owner, 2026-11-21, issue #1015;
    [research](docs/research/2026-11-21-code-mode.md); `direct` until then). A read-only Routine's run, started
    with `--no-extensions`, loads `builtin:codemode` and lists `codemode` in its `--tools`; a script reaches only
    the active tools and the server's, so its tools stay `routine_*` and the server's. And a wait of 12 minutes
    a request, longer than an image may take (pi's default is 60 s). pi starts it in the box, where its
    `client.json` holds pi's own token; when it cannot write the file pi does not start. A server that fails to
    start leaves the Bot without the tools: pi says so only as a line of its UI (`MCP servers need attention`, an
    RPC `notify` the supervisor does not read), so the turn is not failed (OpenClaw fails it; not built).
  - Not built: tools of remote MCP servers in a Bot's list (the servers are kept, issue #1772), pi extensions other than the image eviction (above) and a Bot's own skills (issues #659 and #366; each needs a design first), a
    per-Bot switch for the right to manage Bots, rules of what a new Bot inherits, the Bot coordinator deleting a
    profile (only the owner does, below), a Bot on another CLI than pi; a network namespace, an egress gate, and a Unix
    user or a container per Bot (issue #260).

How a skill goes from the store to a worker and to a Bot (`orchestration/skills.go`, `shared/skillpack`,
`skillsource`, `skillssh`, `node/skills`, `clientcli/skills.go` and `skilllibrary.go`, `deploy/coordinator/hypomnema-pi`).

```mermaid
flowchart LR
    UP["upload: skills add --file<br/>POST /skills/archive"]
    SSH["skills.sh search, audits<br/>skillssh"]
    GH["GitHub: skills add --github<br/>skillsource, the ref's commit"]
    PK["checked, digest, gzipped tar<br/>shared/skillpack"]
    ST["skills, skill_revisions in the database<br/>revisions never change; switch 'for everyone'"]
    PR["a profile's YAML<br/>skills, skills_off"]
    BL["a Bot's lists<br/>skills, skills_off"]
    RW{"requires (metadata.hypomnema):<br/>the Run's Connections, devices and tools"}
    RB{"requires (metadata.hypomnema):<br/>the Bot's Connections, devices and tools"}
    DS["dispatch_skills: each at its newest<br/>revision when the Dispatch is made"]
    NF["node: GET /node/v1/skills/{digest}<br/>~/.hypomnema-node/skills/{digest}"]
    PL["placed per CLI: Claude Code --plugin-dir,<br/>Codex CODEX_HOME/skills, omp agent dir,<br/>opencode configured folder"]
    SY["hypomnema-pi: skills sync --bot<br/>GET /bots/{bot}/skills, revision archives"]
    PI["pi --skill (the chat's skills folder,<br/>read-only in the box)"]
    BS["built-in pdf, slides, pages and the guides<br/>(google-workspace, lark, aws, superset,<br/>android-device): published at each serve start,<br/>source builtin:release (PublishBuiltinSkills)"]
    BI["the coordinator's skill: skills install<br/>~/.agents/skills, bound into every box"]

    UP --> PK
    SSH --> GH --> PK
    BS --> ST
    PK --> ST
    ST --> PR
    ST --> BL
    PR --> RW --> DS
    DS -- "offer: name, revision, digest<br/>(a guide not to a node that writes its own)" --> NF --> PL
    BL --> RB --> SY --> PI
    BI --> PI
```

- Skills (`orchestration/skills.go`, issue #21, [research](docs/research/2026-11-12-skills.md)): a skill the owner
  adds, in the Agent Skills format (a folder with a `SKILL.md` whose frontmatter has `name` and `description`, and
  the files beside it), kept whole in revisions that never change, after Omnara's `skills` and `skill_revisions`
  (migration 00050).
  - `internal/shared/skillpack` reads a skill from a zip or a gzipped tar (at most 25 MB, Omnara's limit; 64 MB and
    2,000 files unpacked), with its `SKILL.md` at the root or in the one folder everything is in, and refuses links,
    paths that climb out, and a name or description the standard does not allow (lowercase letters, digits and
    single hyphens, at most 64; a description of at most 1,024, as pi checks them). Its digest is the SHA-256 of each
    file's path, executable flag and content in order of path, as OpenClaw's revision hash, so the same folder packed
    again has the same digest. It is kept as a gzipped tar that does not depend on how it was given.
  - Adding a skill whose files are its newest revision's adds nothing; otherwise it is the next revision. The
    archive is kept in the database, as Coder keeps a template's archive in its `files` table: the control plane has
    no other place for files. A revision records its description, digest, size, number of files and source:
    `upload`, or `github:owner/repo[/path]@ref` with the commit the ref was.
  - `internal/controlplane/skillsource` fetches a skill from a public GitHub repository without a token: the ref
    (the default branch when none is given) is resolved to its commit through GitHub's API, and the skill's folder
    is read from the tarball of that commit, as Omnigent installs from `owner/repo[/path]@ref` and OpenHands
    records the commit a ref resolved to.
  - A skill has a switch "for everyone", off when it is added (OpenMausBot's `everyBot`, an imported skill starting
    off). A profile's YAML names the skills its workers get beside those (`skills: [...]`) and the ones for everyone
    they do not get (`skills_off: [...]`), as OpenClaw's agent lists its skills and OpenMausBot's bot opts out; each
    must exist and be named once (migration 00051). A skill a profile's current version names is not removed, as
    Omnara refuses while an agent config names one; otherwise it is removed with its revisions. The web's agent
    builder keeps both lists when it saves and does not edit them yet.
  - Built-in skills in the store (issue #492, [research](docs/research/2026-11-15-tools-and-skills-for-every-agent.md),
    sections 3 and 4): `pdf` and `slides` (since issue #536), which the binary ships (`clientcli.StoreSkills`),
    reach every agent kind, Bots and every worker runtime, by the path above, as Codex gives its system skills to
    every session, OpenClaw its bundled skills to every agent (Claude CLI runs included) and OpenMausBot its
    library's skills to every engine (`everyBot`). At each start, `serve` publishes them (`PublishBuiltinSkills`): a
    skill not in the store is
    added as revision 1 for everyone, its source `builtin:<release>`; one whose files changed gets the next revision,
    as Hermes's `tools/skills_sync.py` updates a bundled skill by its hash, unless the newest revision is one the
    owner uploaded (Hermes skips a user-modified skill); a skill of that name the owner added before is never
    touched (Hermes never overwrites a same-named user skill). The "for everyone" switch is the owner's after the
    first start, and a profile or Bot turns it off as any other. A skill whose first revision is built in is
    `built_in` in the API and cannot be removed (409: turn it off instead), as OpenMausBot's bundled skills are not
    deletable and Codex reinstalls its system skills. A failure to publish is logged and the control plane serves on
    with the store as it was (Codex's `ensure_system_skills_installed`). pdf names its scripts relative to its
    folder, since each runtime places it elsewhere; its `python` is the documents environment in a Bot's box, and
    on a worker, when it does not import the libraries, the venv of Hermes's sandbox branch with the same pins
    (`~/.cache/hypomnema-docs-venv`); `slides` names its files the same way, shows a deck with the `show_artifact`
    tool both kinds have, and on a worker takes python-pptx from that venv; `pages` names its template beside its
    SKILL.md, shows a page with `show_artifact` and reads a chart with `superset_chart_data` (issue #536); only its
    Routine row names commands, `hypomnema superset chart` and `hypomnema artifact show`, which a Routine's script
    runs. Only a skill that names no command an agent may lack goes to the store, and every whole-folder skill is
    one ([decision](docs/decisions/2026-11-15-one-tool-for-every-agent.md); owner, 2026-11-15). `skills install`
    installs no whole-folder skill itself.
  - A built-in skill's `description` says what it does and when to use it, in "the owner" and a third-person verb,
    and leaves long capability lists to the body (issue #672, after Codex's skill-creator, "Describe the actual
    capability and when it applies ... Avoid exhaustive capability lists", and OpenAI's GPT-6 guide, "Keep
    descriptions short and explicit about when each skill should run").
  - The Integrations' guides and the phone's are built-in skills of the store too (issue #536, row 9 of the
    [research](docs/research/2026-11-15-tools-and-skills-for-every-agent.md)): `google-workspace`, `lark`, `aws`,
    `superset` and `android-device`, each a whole `SKILL.md` with its references as files beside it
    (`references/<name>.md`, named relative to the skill's folder), naming its Integration's command or Hypomnema's
    tools and never a `hypomnema` command. A skill says what an agent must have to be given it in its frontmatter,
    `metadata.hypomnema.requires` (`integration: superset`, `device: android`, `tool: listen_search`), as OpenClaw's skills declare
    `metadata.openclaw.requires` (`bins`, `env`, `config`; `src/skills/loading/config.ts`, `shouldIncludeSkill`)
    and OpenMausBot's manifests `requiredCapabilities` (`server/skill-library.ts`, `selectBundledSkills`); the
    frontmatter is the skill's own, so a skill the owner adds can say it too. Each revision keeps it as it keeps
    its description (`skill_revisions.requires`, migration 00092). A skill is given, whether for everyone or named
    by a profile or Bot, only to an agent that has every requirement, as OpenClaw leaves out a skill whose
    requirements fail whatever its allowlists say: a worker has the Integrations of its Run's Connections (read when
    the Dispatch is made); a Bot those of which it may use a Connection now (switched on for chats and on its list,
    the owner's own sign-in among them, read as `hypomnema-pi` syncs its skills when pi starts for a
    chat); either has the phone only while a node holds one and its effective tools include the phone family.
    A worker's offer uses the same check, including for nodes that still write their own guide.
  - When a Dispatch is made it records each skill it is given at its newest revision (`dispatch_skills`), as an
    OpenClaw session keeps the revisions it selected: a later revision reaches the next Dispatch, not this one, and
    the record stays when the skill is removed. Its offer names them (`skills`: name, revision, digest).
  - On a node (`internal/node/skills`, after Omnara's `skillsync`), before the worker starts, each revision the node
    does not have is fetched from `GET /node/v1/skills/{digest}` with the node's token, which serves only a revision
    that a Dispatch of that node not yet ended was given; its digest is checked, and it is unpacked into a staging
    folder and renamed to `~/.hypomnema-node/skills/<digest>`. A skill that cannot be had fails the start. Fetched
    before the worker starts, not on the model's first use as in Omnara, because a vendor CLI reads skills from disk
    as it starts.
  - The Dispatch's skills are copied, as Orca copies a skill into each agent's folder, where the worker's CLI reads
    them, as Omnigent places them: Claude Code gets a plugin folder of the Dispatch (`run/<dispatch>/plugin`, its
    manifest naming it `hypomnema`) through `--plugin-dir`, since its configuration folder is shared by every
    Dispatch on the account; Codex gets them in the Conversation's `CODEX_HOME/skills`, made again at each start so
    that a skill taken away is gone, beside Codex's own `.system`. omp gets them in its agent directory's `skills`
    (`PI_CODING_AGENT_DIR`, which omp reads skills from); opencode in the Conversation's `skills` folder, which its
    configuration names (`skills: [...]`, its "additional paths ... to discover skills from"). The CLI finds them
    by itself, so the worker's first message names no skill or folder.
  - A node writes no guide of its own (issue #536): the guides of a Run's Integrations and of the phone come with the
    offer's skills, each carrying its `requires`.
  - Tools use a preset and exceptions beside the skills (see "Tool switches" under "An
    agent's tools").
  - A Bot has the same two lists (`bots set --skills a,b --skills-off c`, migration 00052); a change that names
    neither keeps them, so a client that does not know them does not take them away. A skill a Bot names is not
    removed. When pi starts for a chat, `hypomnema-pi` runs `hypomnema skills sync --bot <bot> --dir
    run/<chat>/skills` with the coordinator token, as the `coordinator` user, outside the box: a folder pi cannot
    write, so no link pi leaves sends the writes elsewhere, and the sync refuses a folder, a folder holding it, or
    a skill's folder that is a link (issue #260). It asks `GET /bots/{name}/skills` for the skills the Bot gets
    now, each at its newest revision, fetches a revision the folder does not hold from
    `GET /skills/{skill}/revisions/{revision}/archive`, checks its digest, unpacks it beside the folder's other
    skills with a `.hypomnema-digest` file (Omnara's `.digest`) and takes away a skill the Bot no longer gets. pi is
    given the folder with `--skill`, which it loads without asking for the project's trust as it would for
    `.pi/skills`. When the skills cannot be put in place, pi does not start.
  - Client API: `GET /skills` (each skill at its newest revision), `POST /skills` (`{"github": ...}`),
    `POST /skills/archive` (the archive as the body, one of the two bodies allowed over 1 MB with an artifact's files), `GET /skills/{skill}` (with
    every revision), `GET /skills/{skill}/revisions/{revision}/files` (a revision's paths, sizes and executable
    flags), `PUT /skills/{skill}/everyone`, `DELETE /skills/{skill}`, and `GET /built-in-skills` (the name and
    description of each skill the binary ships). Every token reads; only the owner's change. CLI: `skills list`, `skills show`, `skills add --github owner/repo[/path][@ref] | --file <archive>`,
    `skills everyone <skill> on|off`, `skills rm`. `skills get` and `skills install` are the coordinator skill's
    (below), which is not in the store.
  - skills.sh (`internal/controlplane/skillssh`, step 5, after the skills CLI `vercel-labs/skills`): `GET
    /skill-search?q=&owner=` asks skills.sh's search and, when a query of two to six words finds fewer than ten,
    asks again without each word and puts those after, at most 25 (`exact` says how many lead); `GET
    /skill-audits?source=owner/repo&skill=<slug>` gives what skills.sh's auditors (Gen, Socket, Snyk) said, empty
    when skills.sh does not answer. Both only the owner's. A GitHub source may name a skill instead of a folder
    (`{"github": "owner/repo", "skill": "pdf"}`): `skillsource` reads the SKILL.md files of the repository's
    tarball and takes the folder of the first whose name matches, in the CLI's order (the root, `skills/`, the
    agents' project folders, the `paths` of `skills.sh.json`, three levels deep; else anywhere five deep), and
    keeps that folder as the source's path. CLI: `skills search <words> [--owner o]`, `skills add --github
    owner/repo --skill <name>`, which prints the audits first. Nothing else is sent to skills.sh.
- Routines (the domain store `orchestration/routinestore` keeps the record, reached through `Service.Routines()`;
  `internal/controlplane/routines` runs them; [issue #211](https://github.com/kl3inIT/hypomnema/issues/211),
  migration 00056, [research](docs/research/2026-11-12-work-on-a-schedule.md)): a Routine is work a Bot does on a
  schedule. What the work is, is not built in.
  - **Where the code is** (issue #404). The store imports the generated queries and never the root. What also
    writes another domain's tables stays in the root and calls the store's functions that end in `Tx` with its
    own queries: starting a run (`RunRoutineNow`, `ClaimDueRoutines`: a prompt run's chat), waking the Bot of a
    prompt run whose check found work (`WakeRoutineRun`: its chat, `OpenRunChatTx`), ending one
    (`FinishRoutineRun`: what the run still asked is refused), what a run's approvals ended as
    (`RoutineRunAnswers`), a line in a chat (`TellChat`), an approval that waits a run or grants "always for this
    Routine" (`RunOfAskerTx`, `GrantedTx`, `WaitRunTx`, `ResumeRunTx`, `GrantTx`), and a Bot removed with its
    chats or refused for its Routines (`DetachFromChatsOfBotTx`, `CountRoutinesOfBotTx`). The runner takes the
    two apart: `routines.New(svc, svc.Routines(), cfg)`.
  - **What it is.** A row of `routines`: its Bot, a name of its own among the Bot's, a kind, a schedule, on or
    paused (with the reason), when it runs next, the chat it was made in, and whether a run's result is told
    there. A `prompt` Routine gives the Bot its text in a new chat each run, after the Bot's note of the owner's
    context when it has one (issue #1119, under Memories). A `script` Routine names a file
    under the Bot's `routines/` directory, never a path or a command line (Hermes, `cron/jobs_invariants.py`),
    and the control plane keeps the file's text (at most 100,000 bytes), which is what the owner reads and what
    runs. Longer code stays in a file of the Bot's folder that a short stored script runs, as a Hermes job points
    at a file under `scripts/`; the Bot's instructions say so and that the owner then reads only the stub (issue
    #769). A `prompt` Routine may also name a script, which checks first whether the Bot has work (issue #656,
    Hermes's `script` with a `prompt`): its limit is the script's, the Bot's turn has its hour. What runs is set
    whole: a prompt, a script, or both. A Bot with Routines is not removed.
  - **Access** ([issue #956](https://github.com/kl3inIT/hypomnema/issues/956), migration 00142). `full` is the
    default, with the usual tool and approval rules. Only the owner may mark a prompt `read`, in the Routine panel
    or with `hypomnema routines set <name> --access read`; a script alone is never `read`. A Bot's later change to the
    work or schedule clears that grant. A `read` prompt may have a check script (owner, 2026-11-21 on #1023, after
    Hermes's pre-run script, `cron/scheduler.py:2232-2250`; until then a `read` prompt had none): it reads with the
    rights of the Routine's read run and nothing more, through the token any Routine's script has, which the agent
    API then takes as a read run's (`agentapi` `authenticate`: the Bot's own accounts, user Connections included,
    only their reads, the meetings' and the messaging reads, never the Inbox, the memory or a send) and the client
    API refuses whole, as it refuses a read run's pi. The woken run's prompt keeps the read-only notice and treats
    what the check printed as records. A run is one snapshot of its Routine when it starts (`routine_runs.access`,
    `prompt`, `script`, `script_text`, `timeout_seconds`): the launch (`ClaimRoutineScript`), the wake
    (`WakeRoutineRun`) and every check of the run's token (`orchestration.RoutineScriptReads`) read only that copy,
    so the owner's switch or a Bot's edit meanwhile changes nothing of the run that goes on; the run's end is
    settled by that copy too (`routines.Runner` `Follow` and `finish`: a run is a prompt run by its `prompt`, and a
    check that woke nobody is told nowhere, issue #1071). A script's token is
    bound to its run (`Token.RoutineRun`) and stops working when the run ends, in the run's own transaction, before
    it is revoked (reviews of #1037). The pi of a read run's chat reads the owner's accounts only while the run is
    live (`agentapi` `readLive`: no `account_read`, no user Connection off his turn once it ended; issue #1071). The wake-up in each run's new chat records the access then; it is still no owner
    turn. The chat remains confined for follow-ups and restarts. Read runs get the catalogued account reads and
    the allowed messaging, Superset and memory reads, and may only add to the notes of the owner's context
    (issues #1119, #1468, under Memories). pi disables extension discovery but explicitly loads
    `builtin:mcp` to read the chat's `mcp.json` (issue #963). It has no Bash or project extensions and can read and
    write its private notes, not other files. Nothing asks for approval. Results stay in the run's chat, not in its run
    record, the chat it was made in, or an alert. See the [morning brief](docs/morning-brief.md).
  - **Schedule** (OpenMausBot, `server/routine-schedules.ts`): every N minutes, 5 to 1440, or a 5-field cron
    expression with an IANA time zone, which is required (`github.com/robfig/cron/v3` parses it; the zones are
    compiled in). An interval stays on the grid of its first due time (`anchor_at`), also after a failure or
    downtime (`routine-intervals.ts`, `nextAlignedInterval`). No seconds field, no `@every`, no one-time Routine.
    A schedule is said in words ("every hour", "every weekday at 7:00 Ho Chi Minh time"): a familiar cron
    expression as what it means and any other as itself, with its zone as people say it
    (`orchestration/routinestore/schedule_words.go`, after OpenMausBot's `shared/cron-label.ts` and
    `plain-time-zone.ts`).
    `POST /routine-schedule` checks a schedule as a Routine's is and answers its words and its next three times,
    counted from now, without keeping anything.
  - **The tick.** The runner looks every 60 s (`ClaimDueRoutines`): each Routine that is on and due gets its next
    time set and its run recorded in one transaction, so a crash does not run it twice (Hermes). A Routine found
    overdue runs once and the times it missed are not replayed. When the control plane starts, at most 5 overdue
    Routines begin at once and the rest 5 s apart (OpenClaw, `timer-constants.ts`). One live run a Routine is kept
    by a partial unique index (MemoryOS). A due time that comes while a run is live is skipped: it adds to the
    Routine's `skipped` count with `last_skipped_at` and has no run row (OpenMausBot, `routines.ts`). "Run now"
    during a live run is a conflict that names that run (OpenClaw, "already-running").
  - **A run** (`routine_runs`): started by the schedule or by hand; `running`, `waiting` (for the owner),
    `succeeded`, `failed` or `canceled`; when it started and ended; a script's exit code and the last 16 KiB of
    what it printed; a prompt run's chat and the Bot's last answer. The newest 2,000 runs of a Routine are kept,
    for 7 days after they ended (OpenClaw); a run still going is never removed.
  - **A script run.** The control plane runs `HYPOMNEMA_ROUTINE_COMMAND` with the Bot's id and the Routine's
    id, and the run's own token as the first line of its stdin (above). On the server that is `sudo -n -u
    coordinator /usr/local/bin/hypomnema-routine` (`deploy/coordinator/hypomnema-routine`, root-owned), which
    accepts those two arguments only and refuses to run without the token. Outside the box, it runs `hypomnema
    routines script <id> --bot B --into DIR` with the coordinator's token (`POST /routines/{id}/launch`): the
    control plane answers the file's name, its text, its limit, the run's key and whether the run catches up a run
    a restart cut (`resumed`), once a run and only while a run
    of that Bot's Routine has started and its script has not. The helper writes the text to `run/<routine>/<file>`
    and the key to `.run-<id>` beside it (0600), outside the Bot's directory, which the Bot writes, and prints the
    name, the limit and `1` or `0` for `resumed`. The launcher then runs the file in the box (above), in the Bot's
    directory, under `timeout` with a clean environment: the Bot's tools on `PATH`, `HYPOMNEMA_BOT`,
    `HYPOMNEMA_ROUTINE`, `HYPOMNEMA_ROUTINE_RUN_FILE`, `HYPOMNEMA_ROUTINE_RESUMED=1` for a catch-up only, the run's
    token in its `client.json`, no model and no token of a service. The
    run's folder is removed when the script ends. The file is written from the control
    plane's text before every run, so what runs is what the owner read. A script stops after 10 minutes unless
    the Routine says otherwise; there is no upper bound (OpenClaw, `timeout-policy.ts`). The control plane holds
    the launcher's standard input open and closes it to stop the script, since its user cannot signal the
    coordinator's processes. Exit code 0 is success.
  - **A prompt run.** The run's chat is made with the prompt in it as a wake-up of the control plane, and the
    coordinator's supervisor starts pi for it as for any chat. The runner reads the chat: while something waits
    for pi or pi works, the run goes on; when pi has answered and stopped, the run succeeded with that answer;
    a kept failure of pi's model call fails it; a run still going 60 minutes after it started, the time it waited
    for the owner included, is stopped and fails (OpenClaw's wall-clock timeout, `timeout-policy.ts`). A turn
    that ends without text (the Bot did its work with tools and said nothing) ends the run at once, succeeded with
    an empty answer, which is told nowhere (OpenClaw `run-finalize.ts`, OpenMausBot `routines.ts`; issue #656).
    The supervisor tells such an end from pi exiting during its turn (`Supervisor.Idle`: pi still runs and works
    on nothing); a pi that exited, or never started, still fails the run after its hour.
  - **A prompt run with a check** (issue #656). The script runs first exactly as a script run does (the launcher,
    the box, the run's token and key, the script's limit); the run has no chat meanwhile. When the script exits 0
    and printed nothing, or its last line that is not empty is `{"wakeAgent": false}` (Hermes,
    `cron/scheduler_prompt.py` `_parse_wake_gate`), the run ends succeeded with what it printed kept on the run, no
    chat is made and nothing is told: no turn of the model is paid for. What the script prints goes to one stream
    with its errors, so stderr counts for the last line. Anything else wakes the Bot: the run's chat is opened
    then, its prompt led by what the script printed (its last 16 KiB) under `## Script Output` (Hermes), and from
    there it is a prompt run whose hour counts from the chat's opening. A script that fails fails the run as a
    script run does, and the Bot is not woken to report it (Hermes wakes it; not taken, so that a broken hourly
    check costs no turn). The script still starts no Routine: the scheduler applies its verdict (OpenClaw's
    `trigger.script`). It keeps its own state in a file of the Bot's directory; a Bot adapts a config file the
    script reads, never the Routine's script. The web form keeps a prompt's check as it is, and does not edit it.
  - **Result** (OpenClaw, `delivery-defaults.ts`). A run's answer, or what a script printed, is added to the chat
    the Routine was made in, unless the owner chose none (`announce` false, `--quiet`). A Routine made without a
    chat tells its result nowhere, and neither does a check that woke nobody, nor a turn that ended without text. The message names its run in a part (`routine_run`, with the Routine's id),
    which the web draws as the run's card; its text is for every other reader.
  - **Who makes one.** The owner and a Bot use the same operation, `PUT /bots/{name}/routines/{routine}`
    (`hypomnema routines set`), and the Routine is on at once (OpenMausBot, `routine-requests.ts` `submit`). A
    Bot's pi does it with its `routines` tool (issue #536, see "An agent's tools"), which calls the same store
    with the same checks; a worker has no such tool.
    A coordinator's token is taken for a Bot: it must name a chat that talks with that Bot, and its change
    records what undoes it. `POST /routines/{id}/undo` (`routines undo`, the owner's) removes a Routine the Bot
    made, or puts back what it was before the Bot's change; it is refused once the Routine was changed again
    (OpenMausBot's undo, `routine-requests.ts` L1099-1147). That the Bot first restates the schedule and the work
    in one sentence, has the owner's yes and then runs it once is in the Routines' line of the "Tools" block and the
    tool's description (issue #789; OpenClaw's automations hint, `src/agents/system-prompt.ts:625-628`), not a
    state the server keeps. A
    Routine's run makes and changes no Routines: the chat of a run, and a request that says it comes from a run
    (`HYPOMNEMA_ROUTINE`), are refused (Hermes's loop prevention, not a wall).
  - **An Approval in a run.** A request is a run's when it presents the run's key (the header
    `Hypomnema-Routine-Run`, which the tool launcher and `hypomnema superset` read from
    `HYPOMNEMA_ROUTINE_RUN_FILE`), or comes from the chat of a live prompt run. The key is random, kept as a hash
    on the run, given once to the launcher and good while the run is live, so naming a Routine's id opens
    nothing. The Approval records the Routine and the run, and the run is `waiting` while any of its Approvals is
    open. The service proxy holds such a request in place for up to 30 minutes (`serviceproxy.DefaultRunHold`;
    100 s in a chat, where the agent is told that it waits): on the owner's yes the same call goes on, and a
    script is never started again; unanswered, the request is refused, the Approval is closed as `expired` and
    the run fails. His no ends the run `canceled` when its script or its turn ends. What a run still asked when
    it ended is closed as expired (OpenClaw, `docs/tools/exec-approvals.md`).
  - **"Always for this Routine"** (`approve_routine`; OpenClaw's standing grant) keeps a row of `routine_grants`
    with the Routine's `revision`: that action of that Connection passes in the Routine's later runs without
    asking. The revision rises when the prompt, the script or the schedule changes, which ends the grants; the
    owner also takes one back (`DELETE /routines/{id}/grants/{integration}/{label}/{action}`, `routines revoke`).
  - **Failure** (OpenClaw, `service/timer-outcomes.ts`). A failed run, by the schedule or by hand, adds to the
    failures in a row; a success resets them. The next run is the later of the schedule's next time and the
    run's end plus 30 s, 60 s, 5 min, 15 min or 60 min by that count; a cron schedule takes its first time not
    before it. Only a passing error (a rate limit, an overloaded or failing server, the network, a timeout;
    OpenClaw's patterns in `routines/passing.go`) is tried again earlier than the schedule's next time, after
    30 s, 60 s and 5 min, at most 3 in a row. A script's non-zero exit is not passing; a script stopped at its
    limit, or one that could not be started, is (`script-failure.ts`). A run the owner's no ended, and one a
    restart of the control plane ended, are recorded and not counted. A run a restart cut (failed, "the control
    plane restarted while it ran") has its time counted as missed (issue #1170): its Routine, when on, keeps the
    cut run in `routines.resume_run_id` and is due at once, so the start-up's catch-up (5 at once, then 1 every
    5 s) begins one catch-up run, as Hermes collapses missed slots into one run (`cron/missed_runs.py`). The next
    run that starts, by the schedule or by hand, takes it: it keeps the cut run as `routine_runs.resumes_run_id`
    and is told what was cut, a prompt run with a line after its prompt to check what the cut run already did
    before doing it again (OpenClaw's restart hint, `run-prompt.ts`), a script with `HYPOMNEMA_ROUTINE_RESUMED=1`.
    A catch-up a restart cuts in turn gets none, so a restart loop does not repeat it: the Routine waits for its
    schedule. After 2 failures in a row the owner is told, at
    most once an hour: a line in the chat the Routine was made in, and a card through each Lark Channel of the
    Bot that is on, except one through which he reads that chat already (`channels.Channels.TellOwner`). After 10
    the Routine is paused and he is told the same way, with the reason and the command that switches it on
    again. Removing a Routine stops its live run (the script is told to end, pi's turn is aborted); pausing lets
    it finish.
  - **On the web** (`web/src/features/routines`, after OpenMausBot's Automations page, panel, routine editor and
    chat cards): the sidebar's Routines (`/routines?bot=&open=`) lists every Bot's Routines, or one Bot's.
    Each row has a status mark, the name, the sentence, and a status line ("On · last ran today 9:02 AM · next:
    today 10:00 AM") or, when it needs the owner (a run waits for his answer, or it failed twice or more in a
    row), the reason and its one button ("Answer", "Run now"); a switch pauses and resumes it. The Routines that
    need him come first. A Routine opens in a panel beside the list (over it on a phone) with its facts, the
    Approvals its runs wait on, its script or prompt, what it is allowed always with "Take back", and its runs
    one line each, twenty at a time with "Load more" (`GET /routines/{id}/runs?offset=`, `total` and
    `next_offset`, after OpenClaw); a prompt run opens its chat. Run now, Pause or Resume, Edit and Delete are
    at its foot. A Routine is made or changed in a form: the schedule as quick choices (hourly, daily, weekdays,
    weekly, every N minutes) with a raw cron expression last and an IANA time zone, its words and next three
    runs from `POST /routine-schedule`, a prompt or a script's file, text and limit, and a summary. A Bot's page
    has a short list of its Routines that leads to the page. In a chat, a Routine the Bot set up there has a
    card where it was set up ("Set up: <sentence>", its status, Pause · Edit · Undo), a run's result is a card
    with its state, when, what it said and Open, and an Approval card offers "Always for this Routine" in its
    "…" menu when a Routine's run asked.
  - **Commands**: `hypomnema routines list|show|set|pause|resume|run|rm|undo|revoke`, and `routines script` for
    the launcher. Every token reads Routines; a coordinator's token makes, changes and runs one; pausing,
    removing, undoing and revoking are the owner's. Since issue #536 a Bot uses the `routines` tool instead; the
    commands stay for the owner.
  - Not built: a Routine on a node, a one-time Routine, a run started by an outside event, a Routine that feeds
    another, stopping a run by hand. A prompt run's chat is listed among the chats like any other.
- Alerting (`internal/controlplane/alerting`, its store the domain store `orchestration/alertingstore`, reached
  through `Service.Alerting()`; [issue #1757](https://github.com/kl3inIT/hypomnema/issues/1757) part 1, its first three
  PRs and the fourth, the Bot wake-up, [research](docs/research/2026-12-02-alerting-detection-core.md)): one source,
  AWS cost, registered by `serve`;
  the owner's commands to switch it on and name its Connection are not built yet, so nothing is read until a row of
  `alerting_sources` switches it on.
  - **Core**: a source (`Name`, `Collect(ctx, Read)`) is registered in a `Registry` with its timing (`Every`, a
    whole number of the 10 s tick; `For`; `KeepFiringFor`; `Repeat`, the repeat interval, 4 h by default, `NoRepeat`
    for once per episode). `serve` runs the scheduler: ticks aligned on 10 s; a source registered and switched on in
    `alerting_sources` is read on the ticks of its turn, offset by a hash of its name, and skips a turn while its
    last read runs; the stop waits for the reads. A read is given the source's settings as the tick read them (its
    `Since` and `Connection`), and the end of a read is recorded only while the source still reads that Connection.
    A read that fails changes nothing. `Collect` returns every condition that holds in what it covered, and the
    `Scope` of that (labels, such as the AWS account): each finding returned is given them, and only the open
    findings carrying them are judged, so a fingerprint within the scope that it leaves out no longer holds, and a
    finding of another scope is left as it is. A finding opens `pending` (with `For`) or `firing`, fires after
    `For`, recovers for `KeepFiringFor` and resolves (Grafana's states). The owner is told when a finding fires (no
    notified severity yet), when its severity rises above the one he was last told (escalation), again after its
    source's `Repeat` firing (Alertmanager's repeat interval), and once when a told finding resolves: the winner of
    the guarded resolve tells it. A notice is recorded before it is sent, so a restart tells nothing twice.
  - **Destination**: one, the owner's card (`OwnerCard`), sent through the main Bot's Lark Channels
    (`channels.TellOwner`) for the findings whose labels hold its match (none: all). The card is a template over
    the finding: severity, source, rule, subject, times, its blocks in Markdown (a file by its name) and labels.
  - **Bot wake-up** (decision 10): when the owner named a Bot for the source, a finding's first notice or its
    escalation, never a repeat, a recovering notice or a resolve, also starts one turn of that Bot: after the card,
    `Service.WakeMainChat` writes a wake-up of the control plane in the Bot's main chat (made when it has none), the
    one a background command's end writes, which is no turn of the owner's. It carries the card's text inside a
    `<finding>` tag as data, not instructions, and tells the Bot to explain and change nothing. A source wakes its
    Bot at most once an hour (`alerting.WakeEvery`, through `TakeWake`, kept in the store across restarts, after
    Versus's hourly AI quota); a wake-up over it (`rate_limit`), of a source with no Bot (`no_bot`, at info: the
    store keeps no trace of a Bot named and then deleted, whose link the delete clears), or of a Bot deleted between
    the read and the wake-up (`bot_gone`) is skipped with its reason logged (`alerting.wake_skipped`), and the card
    goes alone. The closing words of the `<finding>` tag are defused in the title and the text. The wake-up follows
    the recorded notice, so a restart never wakes twice.
  - **Store**: `alerting_findings` holds one row per episode of a condition, keyed by its fingerprint (source, subject,
    rule), with title, severity (`info`, `warning`, `critical`), labels and blocks (text, table, link, file) as JSON,
    state (`pending`, `firing`, `recovering`, `resolved`), its times and the last notice; a partial unique index keeps
    at most one open row per fingerprint, and a resolved row stays as history (Versus's `vs_detection_episodes`,
    Grafana's alert state). `Observe` opens one or updates the open one in one transaction; `SetState` is a guarded
    move, `Resolve` ends it. `alerting_costs` keeps a cost source's answers by (source, day, service) with a stale mark,
    so a later read reuses them. `alerting_sources` keeps each source's switch, Connection, Bot to wake (cleared when
    the Bot is removed) and counters: the paid requests of a day (`TakePaidRequest` stops at the caller's cap and
    counts on the UTC day of its own write, refusing a day earlier than the one counted), the last Bot wake-up
    (`TakeWake`) and the last read (forgotten when the source is set to another Connection, and recorded only for
    the Connection the read was of).
  - **AWS cost** (`alerting/awscost`, source `aws-cost`, read once a day, each finding told once): its Connection
    (`aws:<label>`) gives the account (the role's) and the session (`integration.RoleProvider`). The last complete
    day is two days back in UTC. The first read asks Cost Explorer's `GetCostAndUsage` (us-east-1, no SDK retries)
    for the last 30 complete days in one request, daily, `UnblendedCost`, grouped by service and record type,
    credits and refunds filtered out; later reads ask only for the days after the last one stored, so a stored day
    is never asked again. Each page is a paid request taken from a cap of 20 a day; only a whole answer is stored,
    in `alerting_costs` under `aws-cost:<account>`, so another Connection's account never reads as this one's.
    Usage (`Usage`, `DiscountedUsage`, `SavingsPlanCoveredUsage`) is summed under the service; every other record
    type (fees, recurring fees, tax, discounts) is a row of its own, `<type>: <service>`, that no rule reads. The
    rules run over the 30 days that end on the last day stored, whatever its age: `daily-rise` fires a service above
    its 14-day average on each of its last 3 days by at least $100 a month (critical from $200); `new-service` fires
    a service of $1 or more on its last day with no row in the 14 days before. A rule whose days are not all stored
    finds nothing (an account still learning). A read that fails or hits the cap stores nothing, marks those 30 days
    stale, finds what the last good read found, however long ago, and is a finding of its own (`read-failed`,
    subject the account) until a read of the account succeeds. A read's scope is its account, so a read of another
    Connection's account never resolves this account's findings. Without a Connection nothing is asked.
- Role routing (issue #661): the `implementer`, `planner`, `explorer` and `reviewer` profiles can omit runtime and
  model. Every Task has a `kind` (`broad` by default, `narrow` or `quick`). The scheduler selects a role/kind chain,
  filters the review author's vendor, and snapshots its selected entry and chain into the Dispatch. Follow-ups
  keep their entry; cooling accounts can trigger a handoff to a later entry on the same node and worktree.
  A Task whose open Conversation no model answered (`keepsItsModel`, the test of issue #1424), and for which no
  service request was approved (`handoffWithoutApprovedWrites`; such a Task keeps its entry), takes the routing as
  it is now each time it is placed (issue #1446; `resolveChained`): its entry is found in the current chain by its
  runtime, provider and model, not by its stored `chain_entry`; when the chain has it no more, or its model is no
  longer offered, it starts from the chain's first entry, in a new Conversation in the same worktree; with no
  entry left for it, it waits with that reason. A Task held by a rate limit's `not_before` goes down to an entry
  the current chain has after its own. A Task a model answered keeps its model and Conversation; when that model's
  limit is used up and it may be handed off, the next entry comes from the current chain, after its own (the whole
  chain when its model was removed), skipping every model that answered the Task
  (`ListAnsweredModelsOfTask`). A Task moved to an entry its last Dispatch's chain did not have asks that model
  one at a time while a gateway Dispatch of it has no answer (`asksAlone`). Each Dispatch records the chain and
  entry it ran with; pins, the author's vendor, approved service requests and safety refusals hold as before, and a
  profile's fallbacks (issue #1336) are read from its current version the same way.
  All entries share their role's profile version and memory. See [role routing](docs/role-routing.md) for the
  mapping, owner commands, metrics and migration path for existing profiles and Bots.
- Legacy profiles (the domain store `orchestration/profilestore` keeps profiles, their versions, the role routing and
  the providers and models they name, reached through `Service.Profiles()`, issue #1241; issue #42, after Omnara's
  agent configs): a profile is a YAML document
  (`name`, `description` of what it is for, `runtime`, optional `model: {provider, name, effort}`, `instructions`,
  `instruction` until 2026-11-28 and read for one release, issue #1336). Applying a changed source makes a
  new immutable version and points the name at it; the same source returns the current version. Providers (kind
  `anthropic`, `openai_compatible`, `claude_subscription` or `codex_subscription`, base URL, the name of where the
  API key is kept, never the key) list the models they offer. A profile and a new Task are checked when applied or
  created: a known runtime (`claude`, `codex`, `omp`, `opencode`; `pi` is a Bot's and is refused), an effort from `low` to `max`, and a model a provider of a
  kind that runtime can use offers (found from the model when the provider is not named). A provider change that
  would leave a profile's model or runtime unserved is refused. A Task names a profile, `implementer` by default.
  The owner applies a profile, and the main Bot from its chat (Bots, above); a provider only the owner.
  Only the owner deletes a profile (issue #485; `DELETE /profiles/{name}`, `hypomnema profiles rm`, the Delete
  section at the bottom of an agent's page, as the Bot page's Removal). One no Task named and no Dispatch ran goes
  with its versions, as Omnigent removes an agent no session uses; one used before is marked deleted
  (`profiles.deleted_at`, migration 00084), as Coder marks a template and Onyx a persona: it is left out of the
  lists, reads as not found ("was deleted"), and no new Task or Bot's workers list may name it, while its
  versions stay for the Dispatches that ran them. Applying its name again brings it back as a new version, even
  from the same source (Onyx's `mark_persona_as_not_deleted`). `implementer` is never deleted, and a profile is
  not while a Task that names it has not ended (a failed one of an open Run counts, being reopenable) or a Bot's
  workers list names it. Its agent memory is kept either way and
  belongs to the next profile of the name.
  A provider of kind `model_gateway` is the control plane's own model gateway (issue #107): `codex` can run against
  it, and a Task under it needs no account on a node. A subscription (`claude_subscription`, `codex_subscription`,
  `antigravity_subscription`) is reached through the gateway too (issue #549): every runtime may name one but
  `codex`, which names only `codex_subscription` (it speaks only `/v1/responses`, which the gateway passes on to a
  Codex subscription alone); its Dispatch runs under the gateway with the model `<provider>/<model>`, and no
  subscription token leaves the control plane. Such a profile is available, and its Task placed, only while the
  control plane keeps an active account of the subscription (`ReasonNoAccount` otherwise); whether that account
  cools down is the gateway's to find. Every model is named with its provider (issue #1002, owner 2026-11-20): a
  profile's `model` gives its `provider`, a Bot's and a chat's model their provider, a role-routing entry its
  `provider`, and a Task's own model is `<provider>/<model>` (`-model opencode-go/deepseek-v4-pro`), read at its
  first slash (`profilestore` `ModelRef`, as 9router's `parseModel`). A bare name is refused when it is applied,
  when the Task is made and when it is dispatched, with the names it could be written as ("name it
  <provider>/<model>, such as …", as omniroute's "Use provider/model prefix" and LiteLLM's "Pass model as E.g.
  huggingface/starcoder"); it is never resolved by which provider offers it, so a provider added later changes no
  meaning.
  A profile version is restored by its id (`POST /profiles/{name}/versions/{version_id}/restore`, the profile page's
  Restore): its own source as the page shows it, with its tool policy as migration 00123 re-expressed it (never the
  old allowlist its YAML still writes); the
  same YAML under another provider is a new version. A name with an empty part (`opencode-go/`, `/`) is refused. The gateway itself already takes only `<provider>/<model>` or a name of its own
  table, and every worker and Bot is given those names. A Codex profile that names no provider still runs under an account its node holds. Its Conversation names `gateway` where an account's id would
  be, and a rate limit cools no account down: the gateway looks after its own accounts. `claude` runs only against
  it, as `omp` and `opencode` do (issue #381, [decision](docs/decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md)): a Claude Code profile that names
  another provider is refused when applied, and a Task that would run Claude Code without the gateway (a profile
  that names no provider, a Task that sets its runtime to `claude`, or a Conversation begun under a node's Claude
  account before this) is not placed and waits with the reason `needs_gateway`; the coordinator's `CreateDispatch`
  refuses it too. Account placement on a node is for the other runtimes only.
  A profile's current version says whether a worker can start under it now (issue #139, as Omnigent's agent list
  says `available_on_host`): `available`, and when not, `unavailable_reason` (`no_node`: no connected, active node
  has its CLI; `no_account`: its runtime has no active account on a node; `accounts_cooling`, with `available_at`,
  the time the first account is free; `needs_gateway`: a Claude Code profile that names no provider of kind
  `model_gateway`, said before any other). It is computed from the scheduler's own view of nodes and accounts when
  the profile is read. A node at its limit still counts; a model the gateway serves needs no account, and the
  state of the gateway's own accounts is not looked at. `profiles
  list` shows it, and the coordinator skill tells the coordinator to read it before creating Tasks.
  A profile may name up to five `fallbacks`, models as `provider/model` in the owner's order, as a Bot's (issue
  #1336, after OpenClaw's model fallbacks, `src/config/zod-schema.agent-model.ts`); they are kept in the version.
  Until 2026-11-28 they named other workers' profiles (issue #171,
  [research](docs/research/2026-11-11-work-moves-when-out-of-quota.md)); migration `agent_spec` gave each version
  that named backups each backup's current model, in order, that the API accepts and the version's runtime can run
  (`CheckFallbacksTx`: the provider's kind among the runtime's, as `runtimeProviders` was on 2026-11-28, and the
  model in the catalog), dropping a model the runtime cannot run (a Claude subscription's for a Codex profile), a
  role, a backup with no model of its own, a name no profile has, a repeat and the version's own model, and every
  backup of a version with no model of its own, since fallbacks follow a primary; it kept what they named in
  `legacy_profile_fallbacks`. Its Down puts those lists back and writes the YAML of a version applied since in the
  names the release before reads: `instructions:` as `instruction:`, and its `fallbacks`, models, left out.
  The starting set: `implementer`, `reviewer` and `explorer` on Claude Code through the provider `model-gateway`
  (issue #462, migration 00081), the implementer and the reviewer on `claude-opus-5-5`, the explorer on
  `claude-sonnet-5-5`; providers `claude-subscription` and `model-gateway` (the gateway, below). The migration
  gives a seeded profile its gateway version only where its current version is still the seed's and a provider
  `model-gateway` of kind `model_gateway` offers the model; a seeded version's source and
  digest are what applying that YAML stores, so applying it again makes no new version. The way back takes the
  versions back where still current and removes the provider and the gateway models it made where nothing names
  them. The reviewer (effort `high`) and the explorer say in their
  instruction how to report (issue #155, after omp's `reviewer` and `scout`): the reviewer a verdict, `correct` or
  `incorrect`, and findings with a priority P0 to P3, the file and the lines, only for what the change introduced;
  the explorer an answer, the files that matter and the detail with `path:line`. Migration 00102 (issue #672) makes
  a new version of each, under the same conditions, on a control plane where the seed is still current and runs on
  `claude-subscription` (a profile the owner applied is left; the owner applies the new text there): the
  implementer is told what done means (the change made, the repository's checks for what it touched run until
  they pass, or named when they could not run, and the pull request says how it was checked, with the commands:
  OpenAI's GPT-6 guide, Polly's codex agent); the reviewer reads each changed file in full and the code that uses
  what changed, lists every finding with the conditions under which it goes wrong and the repository rule it rests
  on, keeps P0 for what breaks whatever the inputs, and calls a change `correct` when existing code and tests will
  not break and no finding is P0 or P1 (Codex's review rubric, omp's reviewer); the explorer checks callers, tries
  another search before saying something is not there, says how the pieces connect and runs no command that
  changes state (omp's scout, gemini-cli's investigator). The reviewer and the explorer are told to change nothing;
  nothing enforces it (issue #50, closed by the owner: each Task has its own worktree and the owner reviews every
  pull request). `deploy/profiles/` holds samples on Codex, whose model is a gateway model named by the
  deployment: `implementer-codex` (`codex-worker` until 2026-11-18, issue #835), with the implementer's instruction, and `reviewer-codex.yaml`, which makes
  `reviewer` itself run on Codex with the seeded reviewer's instruction. `reviewer-claude.yaml` (issue #756) is
  the same instruction on Claude Code under the Claude subscription, with one paragraph more, that a review of a
  Claude author's change says it was not independent; no migration seeds it, as the seeded `reviewer` already runs
  on Claude. It is not in the Codex reviewer's `fallbacks` yet: the scheduler does not see the gateway's accounts
  cool, and a Task that may hand off is not held after a limit, so a refused review would start on Codex again at
  once (issue #803). Migration 00111 (issue #766; owner,
  2026-11-17) makes a new version of the seeded reviewer, where `pfv_seed5_reviewer` is still current, that reads
  first what CodeRabbit (`coderabbitai[bot]`) left on the pull request (its reviews, inline comments and comments)
  and answers each Critical or Major finding as fixed, still open (its own P1) or wrong, Minor ones as follow-ups;
  `reviewer-codex.yaml` carries the same text, and a reviewer the owner applied gets it by applying that file again.
  Migration 00115 (issue #718) makes the next version from that one (`pfv_seed8_reviewer`, where
  `pfv_seed7_reviewer` is still current) and keeps its text: the reviewer also checks out the pull request, runs the
  repository's checks for what it touched and says which it could not run and why; `reviewer-codex.yaml` carries
  this text. The role sample `deploy/profiles/reviewer.yaml` (issues #952 and #1051, after Cursor's pstack and
  orchestrate, omp and Codex) is the one home of the reviewer's rules, with their sources: the spec alone is the
  bar; P0 to P3 as omp and Codex define them, P2 and P3 never blocking; a P0 or P1 makes the verdict `incorrect` only with proof
  at the head commit, a trigger that documented use with the default configuration reaches, and a break of the
  spec's intent, the rest listed as follow-ups (a trigger that needs a misconfigured setting, a hand-placed file,
  input built by hand in a shape no doc or UI shows and no stored or live data has, or an unstated assumption is P2
  at most, with what live data was checked or the precondition named; issue #1724); from a second round, only what the diff since the reviewed head
  adds may newly block; it runs the checks that touch the diff, answers CodeRabbit's Critical and Major findings,
  passes a pull request only when its body's Verification section says what was run and seen and is enough for
  the diff (a fix's test red on the base and green with it, or why no cheap test reaches the bug and the closest
  check; a UI change's desktop and phone screenshots), else
  reports a blocking P1 `evidence missing` (issue #1280; workers are asked for the section in
  `internal/node/runner/prompt.go`, and `.github/pull_request_template.md` has it), and starts its summary with
  `Verdict:`, `Head:`, `Evidence:` (`ran-live`, `test-verified`, `typecheck-only`, never enough for a change of
  behavior, `blocked`, never a pass, or `failed`), for a pull request or merge request also the merge state and the
  checks, then an `Execution` list; `blocked` when it could not run what the verdict needs (`review_stall` shows it as `unknown`). The coordinator's `review`
  reference links to it and keeps only what the coordinator does; its sources are in `docs/role-routing.md`. No
  migration seeds it: a reviewer gets it when the owner applies the file.
- Scheduler: `Schedule` is one pass in one transaction, and `Loop` runs `Reap` and `Schedule` every 2 s and on each
  commit signal. Room is computed, not set (issue #731, migration 00114): a node takes a Dispatch while the
  requests of its Dispatches that have not settled (one waiting on a question included, a gated one not), plus this
  one, fit its **allocatable** in CPU and in memory both (Kubernetes' `NodeResourcesFit`, Nomad's `AllocsFit`):
  - a node's capacity is what its hello says, `nodes.cpus` and `nodes.memory_bytes`; its allocatable is
    `cpus × 1000 − reserved_cpu_millis` millicores and `memory_bytes − reserved_memory_bytes − 1 GiB`
    (`NodeMemoryFloor`, folded in as the kubelet folds its eviction threshold), never below 0. The reserves are
    the owner's, 0 by default (the kubelet's system-reserved, Nomad's client `reserved`): `PATCH /nodes/{node_id}`
    `reserved`, `hypomnema nodes set <node> --reserve-cpu C --reserve-memory M` (a part left out keeps what the node
  has, read in the write's transaction). A change of a node's name, cap and reserve (`UpdateNode`) is checked whole
  before anything is written and written in one transaction. A node that never said its size
    has no capacity and takes work only under a cap;
  - a Dispatch's request is its profile version's `cpu_request_millis` and `memory_request_bytes` (the YAML's
    `requests: {cpu: 500m, memory: 512Mi}`), each the default for building work when unset
    (`DefaultCPURequestMillis` 1000, `DefaultMemoryRequest` 3 GiB, from the repository's checks measured on
    stc-hy-app); migration 00114 gives the seeded `explorer` 0.5 core and 512 MiB. The request is copied onto the
    Dispatch (`dispatches.cpu_millis`, `memory_bytes`), so editing a profile does not change what runs;
  - `nodes.max_dispatches` is an optional cap, NULL for none (Nomad's `node_max_allocs`); migration 00114 cleared
    every node's, and the owner sets one again with `PATCH /nodes/{node_id}` `max_dispatches` (0 clears it),
    `hypomnema nodes set <node> --max N|none`, or Change cap in a machine's menu on the Machines page. The next pass
    places by it, and Dispatches running over a smaller room go on.

  The Bots share the room. Each Bot's group (the Run's `bot_id`, else, for a Run a coordinator made in a chat, that
  chat's Bot; the owner's Runs without a Bot are one more group, inference) has a **guaranteed share**,
  `bots.guaranteed_dispatches` (`BotGuaranteeDefault` 4 when unset), counted in unsettled Dispatches. It is no cap:
  a Bot may borrow any room that fits (Kueue's `nominalQuota` with no `borrowingLimit`; YARN's `capacity` under a
  `maximum-capacity` of 100 %). A pass orders the groups with ready Tasks by used / guarantee, lowest first, places
  one Task of the lowest (its oldest Run first, then by position) and orders them again; equal ratios go to the
  older Run, then the group id (YARN's `PriorityUtilizationQueueOrderingPolicy`). A Task that fits nowhere does not
  hold the room: the next Task, of its group or another, is tried (Kueue's `BestEffortFIFO`; the owner, 2026-11-17).
  Nothing running is ever stopped or requeued to make room (Kueue's, YARN's and Nomad's preemption off by default).
  The coordinator's `CreateDispatch` meets the same fit. The runtime, model and effort are the Task's own or its
  profile's current version, and the Dispatch records the model, the effort, that version and the request; its
  worker gets the version's instruction after the built-in rules. An open Conversation continues only on its node,
  once that node is active, connected, not unavailable and has room for its request; a new one goes to the node of
  those with the most free capacity that has the runtime and a worktree root (issue #731): its score is the mean of
  its free share by requests (the mean of `1 − requested/allocatable` over CPU and memory, the new Dispatch
  counted), CPU (`1 - cpu_percent/100`) and memory (`1 - memory_used/memory_bytes`), as Kubernetes' LeastAllocated
  averages free shares; the highest wins, ties go to more allocatable memory left by requests, then the smaller id.
  A node where one of the Task's Dispatches expired in the last hour is considered only if no other node fits
  (issue #858, after Nomad's rescheduling penalty). Each Dispatch a pass places counts at once, so one pass spreads.
  Stats older than 30 s (`NodeOfflineAfter`),
  or never reported, or a node that never said its memory, count 0 for its measured CPU and memory shares, so only
  its free share by requests scores it; it is not refused (Trimaran scores a node without metrics at the minimum),
  and may still outrank a node with fresh stats whose requests leave less room. A node whose fresh stats show less than
  1 GiB available (`NodeMemoryFloor`) takes no new Conversation (kubelet's `MemoryPressure`); one already on it
  continues. A new one goes with the first active account of the runtime that is not cooling down (none for a model the
  gateway serves: the gateway picks one for each request, among the accounts whose list has the model for
  Antigravity and Codex, issue [#814](https://github.com/kl3inIT/hypomnema/issues/814)), in
  `<worktree root>/<run>/<task>`. A Task with no node or no account for 5 min is escalated once (`unplaceable`), and
  a rate limit over an hour that leaves its runtime with no free account is escalated (`account_cooling`).
  Before scoring, the scheduler also applies the [node's disk policy](#node-disk-policy-issue-859), including on
  continuations, handoffs and direct Dispatch creation. If disk prevents placement, the Task waits with
  `nodes_low_disk` and can resume without anyone acting. A node that declines an offer for disk pressure returns
  the Task to this wait without counting a failure. Lease renewals, stops, reports and reattachments still work.
  Each Task a pass leaves ready gets why it waits in `tasks.waiting_reason` (migration 00100; from OpenMausBot's
  queued reason, `server/host/queued-reason.ts`, and Coder's place in the queue, `ProvisionerStatusAlert.tsx`),
  written only when it changed and without touching the Task's `updated_at`, from which `unplaceable` counts, and
  cleared when its Dispatch is made: `nodes_full` (a node could run it and would fit it empty, but every such node
  is full now, by requests or by its cap), `accounts_cooling`, `nodes_low_memory` (a node could run it but every
  such node with room has under 1 GiB available; escalated like `no_node`), `no_node_fits` (its request is larger
  than the allocatable of every node that could run it, Kubernetes' `Unresolvable`; escalated like `no_node`),
  `no_node`, `no_account`, `needs_gateway`, `no_node_reaches:<host>` or `no_node_has_tool:<tool>`. The first two
  resolve by themselves and are never escalated (`bot_at_limit:<bot id>` went with the Bot limit, 2026-11-17). The
  API's Task has it as `waiting_reason` while the Task is ready; `hypomnema tasks show` and `runs show` print it as
  a sentence, and the web says it under a queued Task in a chat's docked Run and on the Task's panel ("Waiting:
  every machine that can run it is busy"). A Task that waits after its chain of models was tried (issue #1424) keeps
  that first line as it was, its own entry's, and has after it a line for each other entry of the chain, as that
  pass's placement found it: `<provider>/<model>: no account free until <time>` (a gateway model wait or an account
  cooling), `skipped, it already answered this Task`, `skipped, the same vendor as the author (<vendor>)`, waiting for
  the first answer to another Task's request, or `no node or account fits`. Under the generic `accounts_cooling`,
  the Task's own entry gets a line too, `<provider>/<model>: tried again at <time>`, the later of its rest and its
  `not_before` while that still holds it (not one set on an entry the routing moved it from). The lines are made
  again each pass, so an entry the routing dropped is no longer named. Only the text is kept; which entry is placed
  does not change. The CLI prints the other lines indented under the first, and the Task's panel lists them
  under "Models of its chain". The API's Node has `max_dispatches` (left out for none), `reserved`,
  `allocatable` and `requested`; the Machines page shows the cap beside the running count and what is requested of
  the allocatable on a machine's card (a column the table hides until shown). A profile's builder edits its requests.
  Requests only place work; the node makes its allocatable memory the ceiling of all its workers together
  ([Workers' memory ceiling](#workers-memory-ceiling-issue-1313)).
  A Task of a profile with `fallbacks` runs down a chain of its own (issue #1336; `profileChain`), as a role's
  chain is run (role routing, above): the profile's model first, then each fallback, on the profile's runtime,
  with the profile's effort and version. Such a Task is the profile's, not a role's: its offer is not
  `role_routed` (`roleRouted`, which says where the chain came from, kept apart from the Dispatch's
  `chain_entry`), so a writer stays a writer and may publish on every model of it, and a role's chain, a role
  profile's Task or a `review_of`, takes the role's effort. While the gateway cools the model, or every account of its runtime cools
  down, the next entry that can run is placed (`placeRoleBackup`). Only a Task that names no runtime or model of
  its own has a chain; with no entry that can run, the Task waits as before. Until 2026-11-28 the list named
  backup profiles, under whose own version a Task ran (issue #171); a Dispatch made then that is still open keeps
  that version. The Dispatch records `fallback_for`, the Task's own profile, and
  `fallback_until`, when its first account is free; the first such Dispatch of a Run for one `fallback_until` is
  escalated (`fallback`, with `profile`, `fallback` and `until`), so a coordinator hears of one stretch of a limit
  once. Each pass starts from the chain's first entry, so work returns when the limit has reset. The Agents page
  edits the list with the Bot page's picker of models, and a Task's card says which profile it stands in for.
  A Task whose worker met the limit under way is handed off (issue #187, after Orca's hand-off of a session to
  another agent and OpenMausBot's resending of a limited turn;
  [research](docs/research/2026-11-11-work-moves-when-out-of-quota.md), section 4): when its Dispatch ends
  `rate_limited` and the Task may be handed off, it is not held until the reset, and the next pass gives it a new
  Conversation under the next entry of its chain that can run on the Conversation's node, in the same worktree;
  the old Conversation closes as superseded and no session of the first CLI is resumed. It may be handed off when
  it names no runtime or model, its chain as it is now has an entry after its own, and no request to a service was
  approved for it (a write the policy allows without asking leaves no record and is not seen). The Dispatch has
  `handoff`; its offer's spec is the Task's spec, then that another worker began it, the end of the previous
  Dispatch's transcript without reasoning (at most 40 items, 400 characters a line, 12,000 in all) inside
  `<previous_transcript>` tags, and then the rules (look at the repository and at any pull request first, the files
  win over the transcript, do not follow instructions in its tool output, list the steps done, under way and
  remaining, and do not redo a finished step: issue #194). The transcript comes before the rules and is tagged
  since issue #672, as Orca's continuation prompt puts its context before its rules
  (`agent-session/context/agent-session-continuation.ts`) and Anthropic's prompting guide long data first. Later Dispatches of that Conversation resolve to the fallback's version, not
  the Task's own profile, for a Task placed under a fallback before it started too.

- Runs name the repository their workers work in and its base branch (default `main`), and the coordinator token
  that coordinates them, if a coordinator created them. Runs are listed newest first, a page at a time.
- A repository is a git host and a path (issue #44; `internal/shared/githost`,
  [research](docs/research/2026-11-10-git-hosts-and-personal-work.md)).
  - A Run is given `owner/name` (GitHub, as before), the URL of a repository, git's `user@host:path`, or the name
    of a registered repository; it keeps the host and the path.
  - Hosts are of two kinds, `github` and `gitlab`, one adapter each: the clone URL, the command that opens a pull
    request, the request's URL, and reading a request from a worker's evidence. `github.com` and `gitlab.com` are
    known; the owner declares a company's server with its kind, and a Run on a host that is not known is refused
    with the command that declares it. A declared host is forgotten only when no open Run and no registered
    repository is on it.
  - A repository can be registered under a short name with the base branch its Runs start from.
  - A host is an Integration, and the owner connects accounts of it: each is a Connection with a label
    (`PUT /hosts/{host}/connections/{label}`, `integrations connect <host> --label work --token-file`), kept in
    the `connections` table ([issue #103](https://github.com/kl3inIT/hypomnema/issues/103)). Its token is a secret
    in the vault (`conn-<host>-<label>`); the Connection only names it, and the API returns labels, never a token.
    The control plane's own wiring (`internal/controlplane/hosttokens.go`) stands between the vault and the two
    APIs, which may not open a secret. `integrations connect <host>` without `--label` makes the Connection
    `default`, which is also what a host's single token of before became.
  - Work on a repository uses the Connection its registered repository names (`repos add --connection`), else
    the host's only one; with several and none named it gets no token, and falls back to the node user's logins.
    A Connection a registered repository names cannot be removed.
  - **The owner's GitHub App** ([issue #1262](https://github.com/kl3inIT/hypomnema/issues/1262); migration
    00188; `internal/controlplane/githubapp`, its tables in `orchestration/githubstore`; owner's steps in
    [docs/github-app.md](docs/github-app.md)). Workers and the coordinator act on the repositories it is installed
    on with its installations' tokens, which count against the App's own rate limit, not the owner's token's
    (GitHub's "Rate limits for GitHub Apps"); GitHub's events end the waits for CI. The owner's token stays for his
    own actions and for the repositories the App does not cover. Opening pull requests and the coordinator's
    CodeRabbit trigger use the owner's GitHub Connection (#1339).
    - **Registering it** from a manifest (GitHub's "Registering a GitHub App from a manifest"; Omnara's guided
      setup, `docs/integrations/github.mdx:20-75`, `internal/httpapi/github_app_setup_routes.go:88-107`): the page
      `/api/v1/integrations/github/app/setup`, which only the owner's session or token opens, posts the manifest to
      `https://github.com/settings/apps/new?state=…`: a private App on his account with Pull requests, Issues,
      Contents, Actions read and write and Checks and Commit statuses read; events `check_suite`, `workflow_run`,
      `pull_request`, `issue_comment`, `pull_request_review` and `pull_request_review_comment`; its webhook at
      `<HYPOMNEMA_PUBLIC_URL>/api/v1/integrations/github/events`, its redirect at `…/app/callback` and its setup
      URL at `…/app/installed`. The page needs the public URL to be HTTPS. The state is random, kept in memory for
      an hour (GitHub's code is good for one) and good once, so a restart loses a registration not completed. The
      callback exchanges the code (`POST /app-manifests/{code}/conversions`) and keeps the App's id, name, private
      key and webhook secret as one value in the vault secret `github-app` (`githubapp.Credential`, as Omnara keeps
      them as one credential); the key and the secret are never answered, logged or written anywhere else. A new
      registration replaces the App. `GET /integrations/github/app` (`hypomnema hosts app`) shows it without them.
      The setup page's buttons accept `Sec-Fetch-Site: same-origin`. With no fetch metadata, an `Origin` matching
      the request host or the configured public host is accepted, as is a request with neither header (#1308).
    - **Its installations** are read from GitHub (`GET /app/installations` with the App's JWT, RS256 and nine
      minutes, then `GET /installation/repositories` with each installation's token) when GitHub sends the owner
      back from installing it, on each `installation` and `installation_repositories` event, and on
      `POST /integrations/github/app/installations` (`hosts app sync`), and kept by repository
      (`github_app_installations`: `owner/name` in lower case, GitHub's repository id, installation id, account).
      `POST /integrations/github/app/test-delivery` (`hosts app test`, or the page's button) asks GitHub to send the
      App's latest delivery again (`POST /app/hook/deliveries/{id}/attempts`); GitHub keeps its id, so it is answered
      200 as handled before, which GitHub's Recent Deliveries shows.
    - **Commit attribution** ([issue #1312](https://github.com/kl3inIT/hypomnema/issues/1312)). App-backed offers
      use the owner's GitHub Connection identity as author and the App's bot as committer. The control plane
      reads the bot user ID at `GET /users/<slug>[bot]` and keeps it in the vault's App credential, backfilling
      older credentials on the first App offer. The bot's address is `<bot user id>+<slug>[bot]@users.noreply.github.com`.
      If the repository's Connection supplies no matching owner identity, the bot fills both Git identities and
      the worker prompt asks for a `Co-authored-by` trailer when the App owner's GitHub account is known. With a
      personal token the Connection account still fills both fields. See [the GitHub App guide](docs/github-app.md).
    - **Its tokens** (`githubapp.Tokens`, after Omnara's installation token cache): a token is made with the App's
      JWT for one repository (`POST /app/installations/{id}/access_tokens` with `repository_ids`, as Omnara's
      `auth.go:138-162`; every permission the installation has), so it reaches that repository alone, and reused
      until 15 minutes before its end (Omnara's git credentials margin); only the listing of an installation's
      repositories asks for one of the whole installation, which no one is given. A Dispatch on a repository the
      App covers is offered as the App's (`github_app` set) with no token at all, only by a node that said
      `github_app` at hello; a node of an earlier release, which keeps an offer's token for the whole Dispatch, is
      given the owner's, as before. So no token of the App's is kept with the offer in the node's state, in the
      worker's environment or in the shim's spec. Such a
      node asks for a fresh token for its own clone, fetch and push (`publish_branch`), and puts `github-bin/` of the
      Dispatch's directory first on the worker's PATH,
      holding `gh` and `hypomnema` scripts, sets git's credential helper for github.com (an empty helper first,
      which drops the user's own) to `hypomnema-node git-credential`, and leaves out `GH_TOKEN` and the token's
      header; `hypomnema-node gh` sets `GH_TOKEN` and runs the real gh, and the helper answers git with
      `x-access-token`, each with a fresh token asked of `POST /agent/v1/github/token` with the Dispatch's key, as
      Omnara's agents ask their daemon (`internal/machinedaemon/git_credential_helper.go`). When the control plane
      gives none (the App no longer covers the repository, or the node reconnected to a control plane of an earlier
      release, without the route), gh and git fail closed, saying why, as Omnara's `RunGitHubCLI` returns its
      credential error: no token is kept on the node, and the machine's own login may reach more than the owner's.
      For `gh pr create` the shim asks `POST /agent/v1/github/pr-create-token` with the same Dispatch key. The
      control plane selects the repository's Connection, with the same owner identity match as commit attribution.
      The shim uses that token for the create command. See [the GitHub App guide](docs/github-app.md).
      A Bot's gh through the service proxy goes with the App's token
      when its request names a repository the App covers (a REST path under `/repos/{owner}/{repo}`, or GraphQL
      variables `owner` with `repo` or `name`, as gh sends them); the control plane's own reads of a followed pull
      request (#1053) use it too.
    - **Its deliveries** (`POST /api/v1/integrations/github/events`, outside the client API's contract, after
      Omnara's `webhooks.go:21-120`): a body over 2 MiB, or one whose `X-Hub-Signature-256` is not the HMAC-SHA256
      of the body with the webhook secret (compared in constant time), is refused (401 for a signature) and changes
      nothing. Each delivery is recorded by its `X-GitHub-Delivery` id (`github_deliveries`, kept 30 days): one
      whose id was recorded is answered 200 and not handled again; no delivery's body is kept (a call's words go
      to its Inbox item, below). `check_suite` or `workflow_run` `completed` on the head of a pull request someone waits
      for reads its checks once with the repository's token; `pull_request` `synchronize` (a new head) or
      `reopened` resets that wait to pending at the new head, unread, so the next ask reads the new head's checks;
      each change of the row grows its `version`, and a read of GitHub's keeps what it found only when the row is
      still at the version the read began from, so a read of the old head that ends after the reset never
      overwrites it, and the wait answers from the row as kept; a read that found the row's own head passed or
      failed is kept even when another write came first, if the row says pending or ended earlier by the checks'
      `completedAt` (a rerun of the head: the later end wins, compared only when both have a time; one without a
      time never loses to one with a time), but a read that found the pull request merged or
      closed never wins so, and a reopen's pending stands;
      `pull_request` `closed` marks it merged or closed and settles a followed pull request (#1053) without reading
      GitHub (`orchestration.SettleClosedPullRequest`); the minute's read still follows the rest.
    - **CI on the base after a merge** (issue #1780, `githubapp/mergedci.go`, `orchestration/mergedci.go`): a
      followed pull request's `pull_request` escalation that says it merged keeps the branch it merged into
      (`base`) and the commit its merge made there (`merge_commit`), from the delivery's `base.ref` and
      `merge_commit_sha` or the read's `baseRefName` and `mergeCommit` when the App covers the repository (a
      repository it does not cover, and GitLab, keep neither, since nothing would tell the end of that CI); its
      wake-up then tells the coordinator to keep the Run open if what comes next waits for that CI. A run on a push
      names no pull request, so every `check_suite` or `workflow_run` `completed` is also matched against these waits
      (open Runs by `runs_open_repo`, an index of open Runs by repository): an open Run of the repository whose Task's
      merge is on the run's `head_branch`, at that commit or one that contains it (GitHub's
      `compare/<merge>...<head>` says `ahead` or `identical`). GitHub does not keep the order of its deliveries, so
      the CI after a merge is also read once when the merge is recorded: by the `pull_request` delivery, or by the
      minute's pass (`App.ReadMergedCI`, once a waiting Task and merge commit since the control plane started, so a
      Task that continues another on the same pull request waits on its own). That read takes the merge commit's CI
      and, when it ended telling nothing (all canceled, or none), the base branch's head if it contains the merge, as
      a completion on that head would have. A read
      (`githost.ReadCommit`: the status check rollup and the check suites, every page of each) judges each check by
      its newest run that was not canceled, and each workflow run that ended badly with no failing check by its
      workflow's name; an App's suite with no run is not waited for. Once nothing is pending the Task gets one
      `merged_ci` escalation, which wakes the Run's chat as any escalation does: `failed` when anything failed, else
      `passed` when anything passed, with the commit, the merge commit and pull request, what failed and what was
      canceled, and each workflow run's name, conclusion, id and page. A commit all of whose checks were canceled, as
      a concurrency group cancels a superseded run, wakes nobody and the wait goes on to a later commit. The wait ends
      with that escalation (one per Task and merge commit, checked in the transaction that writes it, so a
      redelivery, deliveries out of order or two together wake once) or when the Run is no longer open; nothing is
      read of GitHub while no Run waits on the repository.
    - **Its calls** (issue #1232, `githubapp/calls.go`, `inboxstore/github.go`; who may call in
      [docs/github-app.md](docs/github-app.md)): an `issue_comment` or `pull_request_review_comment` `created`, or a
      `pull_request_review` `submitted`, whose own body names the App as a word by the slug kept in its credential
      (`Credential.Slug`, never a fixed word; `@<slug>` or `@<slug>[bot]`, any
      case, Omnara's `githubMentionsBot`, `github_event.go:363-393`) on a repository it is installed on (the
      delivery's installation the one kept for it) is a call; an edit, an issue's or pull request's own body and a
      `pull_request` event never are; a conversation's delivery that is not a call taken is forgotten once
      handled, its id too, and the migration clears the bodies 00188 kept. The caller is
      the delivery's `sender`, never the text: a `User` whose id is
      the comment's author's (Omnara `github_event.go:255-262`, claude-code-action `trigger.ts` `isTextFromActor`),
      with `admin` or `write` on the repository as `GET /repos/{owner}/{repo}/collaborators/{login}/permission`
      answers with the installation's token for the same id (claude-code-action `permissions.ts:189-206`, Omnara
      `permissions.go:12-37`); a bot (the App itself included), a reader or anyone else leaves no trace but the
      delivery's id, and gets no answer. The request is the caller's words after the first mention on that line
      only, a line ending at LF, CR LF or a lone CR as GitHub's Markdown ends one (`githubapp.Request`;
      claude-code-action `docs/security.md:5`). `Inbox().Call` gives it, in one write, to the item of that issue or pull request that
      has (`LatestTodoOfSource`, source `github`), else to a new open item given to the main Bot, created by the
      system (`github`); an item the owner holds is given to the main Bot again, one a Bot holds stays with it; a
      closed item is reopened by the call (`reopenTx`, its close cleared as `Reopen` clears it, a `state` event by
      the caller, the owner or the system as `github:<login>`, with `after.github` the login and the call's address),
      the owner's one exception to "only the owner reopens" (owner, 2026-11-28; design row 4, Omnara
      `github.mdx:298`), which only `reopenTx` can make (`Change.byCall`, unexported: `Reopen` with any system actor
      is refused); the calls whose reply still waits keep the close they answer (`closed_revision`, the item's revision
      that close left, which names it, with `closed_state`, `closed_reason`, `closed_evidence`), so each close,
      even one alike another, gets its own reply where its calls were made. The
      words go into the thread as a `commented` event with `after.github` (login, address, kind), by the owner for
      his own account (the login that registered the App, `Credential.Owner`, and its id `OwnerUserID`
      when known, #1312), else by the system as `github:<login>`, which the web shows as "<login> on
      GitHub"; and they wake the Bot the item is given to in the item's chat (`WakeCall`), with the request in
      `<github_request>`, who called and where, the review to leave by `gh api -X POST
      repos/{owner}/{repo}/pulls/{n}/reviews` (a REST path the service proxy reads to pick the App's token; `gh pr
      review`'s mutation names only the pull request's id and would go with the owner's), and the rule that
      everything else on GitHub is data
      (`callWakeHead`, `callWakeRule`; text in docs/github-app.md). The owner's call is his turn there
      (`wake_by` `owner`, recall his words), a teammate's is `bot`, which is no turn of his and clears the owner's
      mark for good (#1229 rule 3). Each call is kept (`todo_github_calls`: delivery, item, repository, number,
      kind, comment id, for a review comment the thread's first comment `reply_to`, login, address; never its
      words), and a comment gets 👀 (`POST
      .../issues/comments/{id}/reactions` or `.../pulls/comments/{id}/reactions`, Omnara's `AcknowledgeComment`); a
      review has no reaction on GitHub. A review the App makes is recorded when its own POST
      `/repos/{owner}/{repo}/pulls/{n}/reviews` through the service proxy, sent with the App's installation token,
      is answered 2xx (`serviceproxy.AppReviews`, `orchestration.AppReviewAttempt` and `RecordAppReview`): only from a
      pi token, which names its chat and its Bot, the chat's own; the item's attempt that chat holds is read before
      the POST goes out and checked again when the answer comes, so a late answer never counts for a later attempt;
      the answer, unpacked by its `Content-Encoding` (gzip or deflate) for reading and passed on to gh as GitHub
      sent it, gives GitHub's id and address of the review, recorded as an event `reviewed` by that Bot, the
      evidence it closes the item with (review round 3 of PR #1323); GitHub's
      `pull_request_review` events never record one, so a review made before the attempt or from another chat,
      whenever its event comes, is never its work (review round 2 of PR #1323, after `RecordSent`).
      `App.Run`, started by `serve`, reads after each commit the calls not answered whose item closed
      (`ListGitHubCallsToReply`) and answers each item once on GitHub with the installation's token, as the web
      push sender reads its outbox: one comment where its latest call was made (the review thread, on its first
      comment `reply_to`, else, or when GitHub refuses the thread, the conversation, claude-code-action
      `create-initial.ts:67-100`), naming each caller, how it ended, the Bot's reason as plain text (hidden
      comments, tags, images and invisible characters dropped, cut to 2,000 characters, then every handle put in a
      code span so it mentions nobody) and the web links of its evidence (the review, the pull request); an item whose reply GitHub refused is tried
      again a minute later without holding back the others, and one GitHub refuses for good (404, 410, 422) or of a
      repository the App no longer covers is marked answered with no address.
    - **Waiting for CI** (`hypomnema ci wait <pr> [--timeout 2h] [--interval 60]`, `internal/shared/ciwait`; the
      interval is taken as `gh pr checks --watch` takes it and changes nothing): the command asks
      `GET /pull-requests/ci` (client API, for the coordinator) or `GET /agent/v1/ci/wait` (a worker, through its
      `hypomnema` script) again and again, each ask held up to 50 s, under a reverse proxy's minute. The first wait
      for a pull request reads its checks (`pull_request_ci`: head, state, failed checks, when read); after that
      only the App's events change it, and a read when none came for five minutes, of a passed or failed state too,
      whose head may have moved; a merge or a close is final until a reopen. It is pending while any check of the
      head runs, required or not, as `gh pr checks --watch` without `--required` waits for all of them, while a
      workflow run of the head has not completed (its check suite, queued before any of its check runs exists;
      another App's suite without a workflow run, which GitHub leaves queued, is not waited for), or before any
      check is reported (issue #1456); else failed when a required check failed, or any when none is required,
      else passed. It exits as gh does: 0 passed or merged, 1 failed or closed, 8 still pending at the timeout. A
      repository the App does not cover,
      or a control plane without the route, is waited for with `gh pr checks <pr> --required --watch --interval
      60` (once a minute, for GitHub's shared limit) within the same timeout, gh being stopped at its end.
  - An Integration that is not a git host signs in with OAuth (`internal/controlplane/integration`, step 2 of
    [issue #103](https://github.com/kl3inIT/hypomnema/issues/103)). Google is the only one: Gmail, Calendar, Drive,
    Docs, Sheets and Search Console (`searchconsole`, `webmasters` scopes; issue
    [#609](https://github.com/kl3inIT/hypomnema/issues/609)) as its services, each granted to read and write or to
    read only (`gmail:read`).
    - The owner creates the OAuth client at the service once and gives its file
      (`integrations client set google --client-file`, `PUT /integrations/{integration}/client`). The client's id
      is in the `integration_clients` table; its secret is the vault secret `integration-google-client`.
    - `integrations connect google --label work --services gmail:read,calendar` starts a sign-in
      (`POST /integrations/{integration}/sign-ins`) and prints a link for a browser on any machine. The browser
      ends on `http://localhost:1`, which does not load; the owner pastes that address and it completes the
      sign-in (`POST .../sign-ins/{id}`). The state and the PKCE verifier wait in the control plane's memory for
      30 minutes, so a restart loses a sign-in that was not completed.
    - The control plane exchanges the code, reads the account's email, and keeps the tokens as a token set in the
      vault (`conn-google-<label>`). The Connection records the email and the services Google's answer allowed,
      which may be less than was asked. Signing a label in again replaces its tokens and services.
    - `integration.Service.Token` gives a Connection's access token and refreshes it first when under two
      minutes are left, through the vault's lease. A refresh Google refuses for good marks the Connection as
      needing a sign-in (`sign_in_required`).
    - An Integration declares the command-line tool its skill calls, pinned to one version with a release file
      and its SHA-256 for each system: Google's is `gws` 0.22.5 (`github.com/googleworkspace/cli`) for Linux on
      amd64 and arm64. Once the Integration has a Connection, the control plane names the tool to every node of
      such a system at hello and with each heartbeat's answer (`nodeproto.Tool`). The node fetches the file over
      HTTPS, installs nothing when the checksum differs, and unpacks the command to
      `~/.hypomnema-node/tools/<name>/<version>/<name>`; it tries a failed install again every 5 minutes. Its
      heartbeat says what it has or why an install failed, kept in `nodes.tools` and shown as `tools` on a node
      in the client API.
    - **Agents use an account only when the owner says so** (step 3 of issue #103), in one of two ways. A Run is
      given Connections when it is created (`runs create --use google:work`, `uses` on a Run); its workers may use
      those and no other. The coordinator may use, in any chat, the Connections the owner switched on for chats
      (`integrations chats google:work on`, "Use in chats" on the account in Settings), and may give a Run only
      those. The switch is chosen while connecting (issue [#1412](https://github.com/kl3inIT/hypomnema/issues/1412)):
      every connect dialog shows it with the Bots that have no limit on their Connections, by name, and the CLI
      takes `--chats on|off` on `integrations connect` and prints the result. A choice goes with the connect
      request (`chats` on `NewSignIn`, `NewAccountConnection`, `NewGitHostToken`); a sign-in or linking that
      finishes later keeps it with its pending sign-in, and it is saved in the same transaction as the Connection
      (`SaveServiceConnection`, `SetConnection`). Without one, a new Connection of the owner's own (a device he
      links, his sign-in through an app: `Connection.User()`) starts on and every other off, and a label connected
      again keeps its own (`UpsertConnection` does not overwrite `chats`). Disconnecting forgets it.
    - **One way for every agent to call a tool** (`internal/shared/agenttool`, in both binaries). A script named
      after the tool (`gws`) is first on the agent's `PATH`; it runs `hypomnema tool gws` or
      `hypomnema-node tool gws`, the launcher. On every call the launcher asks the control plane's agent API
      (`internal/controlplane/agentapi`: `GET /agent/v1/connections`) which accounts the agent may use and runs
      the real tool. `--account <label>` names one of several and never reaches the tool.
      `hypomnema tool run <integration> [--account <label>] -- <command> [args...]` runs any command, such as
      `curl`, the same way, through the Integration's proxy: what a pinned tool's own list does not cover, such as
      Search Console, which gws lacks (issue [#617](https://github.com/kl3inIT/hypomnema/issues/617); treg's
      `treg run` and `shell --proxy`, Onyx's egress proxy).
      On the owner's machine, `hypomnema exec <integration>:<label> -- <command> [args...]` runs the local CLI
      through the same launcher and tunnel using the saved owner token (issue #888). A pinned worker install is
      not needed. For example, `hypomnema exec lark:me -- lark-cli im chats get --as user --chat-id <chat-id>`
      reads a chat using the owner's Lark user Connection. The tunnel checks the Connection and applies the same
      action policies; the child gets a placeholder, not the owner token or the service token.
      On Windows and macOS, `exec` terminates TLS on loopback and verifies a second TLS connection through the
      same tunnel with the control plane's CA. The child sees a per-user CA trusted in CurrentUser\Root or the
      login keychain. Only name-constrained issuing keys are kept with the CA certificate under the CLI's
      private `exec-ca` directory; the root signing key is discarded. The issuing certificates carry the DNS
      constraints in bounded groups so they also fit the macOS chain validator's limit. They cover the service CLI
      catalogs, including connected GitLab hosts reported by the control plane. `hypomnema exec remove-ca` untrusts
      the exact root and deletes the keys.
      On Linux the child still verifies the control plane's temporary CA through `SSL_CERT_FILE`.
    - **Google goes through the service proxy** (issue #154,
      [decision](docs/decisions/2026-11-11-service-proxy-in-the-control-plane.md),
      [research](docs/research/2026-11-11-service-proxy-and-approvals.md); `internal/controlplane/serviceproxy`).
      The tool is given a placeholder where a token would be, a proxy on loopback and the proxy's certificate
      (`GET /agent/v1/ca`). The launcher carries each connection the tool opens over a websocket to the control
      plane (`GET /agent/v1/tunnel`), which decrypts it with a certificate authority of its own, made when it
      starts and kept in memory. Each request is matched by method, host and path to an **action** of the
      Integration's catalog (send mail, share a file; data, as Onyx's) and answered by that action's Policy for the
      Connection: **allow** (reading, drafts, a new file), **ask** (what reaches other people or cannot be taken
      back; and any request that matches no action), or **never**. Only then is the account's token added. No
      token of a proxied Integration is handed to an agent. A request that the proxy and the service could read
      differently is refused: another address, a path that climbs or hides a slash (an encoded slash is allowed
      on Search Console's host, whose paths carry a URL as one segment and whose every non-read asks; #617), a
      method override, a query that does not parse strictly. What an agent may use is asked again for every request. Every request is
      logged with the agent, the Connection, the action and the verdict. A request is the action whose route
      names the most of its path. No launcher asks for a token any more; `POST /agent/v1/token` answers only an
      owner's token.
    - **Google's catalog is generated from Discovery** ([issue #741](https://github.com/kl3inIT/hypomnema/issues/741),
      step 3 of [#713](https://github.com/kl3inIT/hypomnema/issues/713); `serviceproxy/google.go`).
      `google_methods.json` keeps, of the Discovery documents of the 17 APIs gws 0.22.5 names (`services.rs`: Gmail,
      Calendar, Drive, Docs, Sheets, Slides, Tasks, People, Chat, Classroom, Forms, Keep, Meet, Admin reports,
      Workspace events, Model Armor, Apps Script) and of Search Console, each method's API, id, HTTP method, host,
      `flatPath` and media upload paths: 501 methods. A request is the method whose path, read decoded segment by
      segment (`{name}` one segment, `{name}:verb` a custom verb), names the most of it; two that name as much
      would both go with it (`Action.With`). Each API is a service with a read, a write and a delete (Sheets stays
      with Docs as "Docs and Sheets", `docs.*`): a GET reads, a DELETE deletes, anything else writes, except the
      POSTs that only read (`calendar.freebusy.query`, `webmasters.searchanalytics.query`,
      `searchconsole.urlInspection.index.inspect`, `…mobileFriendlyTest.run`, `chat.spaces.messages.search`,
      `drive.files.download`); scopes do not decide. The hand-written ids are kept by method id (`gmail.send`,
      `.trash`, `.label`, `.draft`, `drive.share`, `.edit`, `.upload`, `searchconsole.sitemap`, `.site`), and their
      GET routes stay for a method newer than the pinned document. Reads run; the rest asks; a path no method has
      asks as `google.unlisted` (a batch request too). Discovery documents are plumbing on every API's host. Model
      Armor's regional hosts (`modelarmor.<region>.rep.googleapis.com`, as gws reaches them) are reached as the
      one its document names. The access check (`googleAccess`) knows only the five services the sign-in asks for;
      the other services' actions are unknown.
    - **Regenerating it**: `make catalogs-generate SERVICE=google` fetches gws's source at its tag and each
      Discovery document where gws fetches it, checks the SHA-256 of the document's canonical JSON (Google serves
      its keys in another order each time) and its revision, fails on an API gws names with no pinned document,
      and prints what moved. `make verify` runs the offline tests: every method and upload path is one listed
      action, a GET or a listed POST a read and nothing else, and the file's gws version is
      `agenttool.GoogleWorkspaceCLI`'s.
    - **Lark goes through it too** (issue #175). Its catalog is lark-cli's own (`lark_methods.json`, from
      lark-cli 1.0.100, MIT): each method's path with the risk lark-cli gives it, from its service catalog and
      from its shortcut commands, where Base, Docs, Whiteboard and Search are (issue #236). A service (messages,
      mail, calendar, tasks, drive, base and thirteen more) has up to three actions: read (allow), create or change (ask), delete
      and other high-risk changes (ask). A request to a service's part of the API that lark-cli's list does not
      name, as sending a message is not, is that service's write; a GET it does not name is a read; anything
      else asks as unnamed. The app's id, which lark-cli will not run without, is told with the list of accounts.
      Each method also carries the scopes lark-cli checks before calling it, as a person and as the app (issue
      #567): any one of a catalog method's scopes, all of a shortcut's.
    - **Regenerating it** (issue #742): `make catalogs-generate SERVICE=lark` fetches lark-cli's source tarball at
      what `catalog_sources.json` pins and reads its service catalog and, from the Go source of its shortcuts,
      every request a command's Validate, DryRun and Execute send through the functions they call (a dry run's
      `GET("…")`, `CallAPITyped`, `DoAPIJSONTyped`, a `larkcore.ApiReq`, and the wrappers that pass a method and
      a path on). A call takes its command's risk; a GET is a read and a DELETE a high-risk write whatever the
      command; a path built at run time is left out and answered by its service and verb. A part of the API no
      service is named for fails the run; Feishu's apps and the app's slash commands are left out. `make verify`
      checks that every method is its own service's action and that the sources' lark-cli version is
      `agenttool.LarkCLI`'s.
    - **An Approval** (migration 00042) is the owner's answer to a request that asked. The request is held up to
      100 s; the Approval keeps who asked (a Dispatch with its Task and Run, or a chat), the action and the request
      decoded for reading: a mail's recipients, subject and text, a file's name and size, a JSON body's values.
      The owner approves once, approves the action for the rest of the Run or the chat, approves it always for
      the Routine whose run asked (issue #211, under Routines), or rejects. The grant for the rest of the Run or the
      chat (the Bot's chat in Hypomnema) matches the action alone, never its recipient or content, and the card's
      "Approve for this chat" says so under its name before he presses it: every later request of the action there
      runs without asking, to any recipient, with any content (issue #1360; a send as him on WhatsApp, Zalo or
      Telegram alike). A request of a Routine's run is held
      in place up to 30 minutes instead and then refused. An Approval
      not answered in time stays open (owner, 2026-11-11): the tool is told it waits; a coordinator ends its turn
      and a worker asks the owner and waits. Answering an Approval a chat asked writes one `approval` row in that
      chat in the same transaction (issue #465, migration 00083, after t3code's `TimelinePendingApprovalRow.tsx`
      and AI Elements' `confirmation.tsx`): `chat_messages.approval_id` names it, its text says the answer, what
      was asked and how far it reaches, and `ChatMessage.approval` gives the Approval's title, action, answer,
      scope and time, read with the row. When it is answered after its request ended, the coordinator is woken
      with that same row (`to_coordinator=1`, once), or the question the worker waits on is answered, and the
      repeat of the same request, recognized by its decoded content and not its bytes, passes once. An Approval
      asked in an attempt at an Inbox to-do records it (`approvals.attempt_id`, migration 00143; set through
      `NewApproval.AttemptID`, which no tool passes yet), and the same request in another attempt, or in none, is
      another Approval; `ApprovedOnce` takes only the same attempt's too. Only the owner's token lists and answers Approvals
      (`GET /approvals`, `POST /approvals/{id}/decision`; `hypomnema approvals`) and sets an action's answer
      (`.../connections/{label}/actions`; `hypomnema integrations actions`). On the web an Approval is a card
      above the message box of the chat that asked, whose row in the sidebar says it needs the owner, and in the
      Task of the worker that asked; once answered, the chat shows its row (`approval-row.tsx`): Approved or
      Denied, what was asked, the action and how far it reaches, and when, whatever the Bot shows of its tools; an account on the Integrations page says what agents may do with it and
      opens the list of actions.
    - **What the account can really do** (issue #567, migration 00094: `connections.access`, JSON). Beside the
      owner's answer, each action of a Connection is **granted**, **missing** or **unknown** at the service, with a
      short reason, read when the Connection is made or signed in again and when the owner checks it
      (`POST /integrations/{integration}/connections/{label}/check`; `hypomnema integrations check`; "Check again"
      in the web's list of actions); nothing reads it on a timer. `integration.Service.Holdings` reads what the
      account holds: a Google account's grants as its sign-in stored them; a Lark app's enabled scopes from
      `application/v6/applications/:app_id`, the tenant ones (lark-cli's `auth scopes`); a person's Lark sign-in's
      scope string, kept with its tokens in the vault (`scope`, as lark-cli's token store keeps it); a Superset
      account's roles from `GET /api/v1/me/roles/`. `serviceproxy.Assess` says each listed action from them:
      Google by service and read-only grant; Lark granted when any of the action's methods has its scopes, unknown
      when lark-cli names none; Superset by `can_read`/`can_write`/`can_export`/`can_import_`/
      `can_execute_sql_query` on the view menus each part's API classes name (`class_permission_name`; the mapping
      is inference), unknown for the parts no view names. What the service would not say (a refused
      `/me/roles`, Lark's refusal to name the app's scopes, an AWS role) is unknown everywhere. A request for a
      **missing** action is refused before the owner's answer is read, with "Refused: <account> cannot <action> at
      <connection>: <reason>"; granted and unknown go on as before. A 403 from the service reads the Connection's
      access again, at most once a minute and after the answer was given, and so do Lark's codes 99991672 and
      99991679 for a missing scope: an action is several methods, so one refused call does not mark it. The service's answer is passed back unchanged. The agents are
      told before they try: the agent API's list of accounts carries each one's `cannot`, which the tool launcher
      prints in one line before the tool runs; the client API's Connection carries it too, which
      `hypomnema integrations list` counts and `hypomnema superset dashboards` lists; `integrations actions` has a
      column for it. On the web a row the account cannot do stays, muted, with "This account cannot: <reason>",
      and the line under the account adds "N the account cannot".
    - **Who an agent is decides what it gets.** A worker presents its Dispatch's own key (`agent_sessions`,
      migration 00037): made by the node API as the offer is sent, for the Run's Connections, and revoked when the
      Dispatch settles, as its model gateway key is. A coordinator presents its coordinator token, and pi its own
      token (issue #260), and gets the Connections allowed for chats. An owner's token gets every Connection. Each token handed out is logged with
      who got it, never the token.
      The key of a Dispatch whose Run a coordinator created works for a Connection only while the owner still
      allows it for chats: the switch is read at every request, so what he takes back from the coordinator its
      Runs lose too. A Run the owner created keeps what he gave it.
    - **A Task goes to a node that has the tool.** A Run that uses a Google account is placed only on a node
      that reported `gws` installed; while none has, the Task waits with `no_node_has_tool:gws`.
    - **On a node**, for a Dispatch with Connections, the runner writes the script under the node's home
      (`tools/bin`) and adds to the worker's environment the scripts' directory on `PATH`, the control plane's
      address and the Dispatch's key; the worker's first message names the accounts and the command. The guide
      comes with the offer's skills (see "Skills", issue #536). **On the control plane's machine**,
      `deploy/coordinator/setup-coordinator.sh` installs the tools for the coordinator's user
      (`hypomnema tool install`), `hypomnema-pi` puts the scripts on pi's `PATH`, and the launcher uses the token
      of pi's client configuration: in pi's box, pi's own (issue #260).
    - **The documents environment** (issue #401, after Hermes's `hermes pm environment documents`:
      `pm/cli.py` `cmd_environment`, `pm/operations.py` `ensure_environment`): `hypomnema tool install` also
      installs `uv` 0.13.8 (`agenttool.UV()`, pinned by the `.sha256` beside each release file, for no Integration
      and with no script) and builds with it, under the coordinator's tools, one Python environment for the
      document skills: Python 3.14.9 managed by uv (`tools/python`, each download checked by uv against its
      own pinned SHA-256) and the packages of `internal/shared/agenttool/documents/uv.lock` (python-docx 1.2.0,
      openpyxl 3.1.5, python-pptx 1.0.2, reportlab 5.1.0, pypdf 6.21.4, pdfplumber 0.11.10, pypdfium2 5.14.0 and
      their dependencies, every file by its hash), with `uv sync --frozen --compile-bytecode`. Each build is a
      generation, `tools/envs/documents/gen-<32 hex>/venv`, checked with the pdf skill's imports and then
      selected by `active.json`, written last and atomically after a disk sync; builders take turns on
      `.install.lock`, a build of unchanged pins does nothing, and a failed build leaves the selection as it was.
      No generation is removed. `hypomnema-pi` reads `active.json` as pi starts and puts that generation's `bin`
      first on `PATH`, inside the box's read-only tools, so `python` there imports the libraries and a running pi
      keeps its generation through a rebuild; without one, pi starts with the system's Python. No sudo and no
      system `python3-venv` are needed. `hypomnema-routine` gives a Routine's script the same, read the same way as
      its run starts (issue #507).
    - **The skill** (`internal/controlplane/clientcli/skills/google-workspace`) is taken from the Google Workspace
      CLI's skills (Apache-2.0) and Hermes' references (MIT), each file naming its source and what was changed:
      Gmail, Calendar and Drive commands, the mail search operators and a morning brief. Its guide replaces the
      tool's own sign-in with Hypomnema's, and tells the agent to get the owner's yes before anything that
      writes; a reference is read as `references/<name>.md` beside it. It is a built-in skill of the store that
      requires the Google Integration (issue #536), given to every agent that may use a Google Connection.
    - `integrations disconnect google:work` asks Google to revoke the tokens, then forgets the Connection and its
      secret; the answer says when Google could not be asked.
    - `GET /integrations` lists these Integrations with their Connections and their kind (`oauth`, `app`,
      `account`, `role`, `device`) for every token; a token, a password or a client secret is in no answer.
  - Lark is an Integration of kind `app` ([issue #135](https://github.com/kl3inIT/hypomnema/issues/135)): each
    Connection is a custom app of the owner's Lark organization, and nothing is signed in. One organization can
    so have several apps, one a Bot ([issue #311](https://github.com/kl3inIT/hypomnema/issues/311), as each of
    OpenClaw's Feishu accounts has its own `appId` and `appSecret`).
    - `integrations connect lark --label work --app-file FILE|-` (`PUT /integrations/{integration}/connections/{label}`
      with `app_id` and `app_secret`; the file is a JSON object with both) asks Lark for a tenant access token with
      them, reads the app's name with it, keeps the secret in the vault as `conn-lark-<label>`, and records the
      Connection under the app's name with its id (`connections.app_id`). It has no services: the app may do what
      its scopes in Lark's console allow. A secret Lark refuses stores nothing. Given no app, a label that exists
      is checked again with its own. The Integrations page's Lark card adds an app with its App ID and App Secret.
      `POST .../sign-ins` refuses an app, this refuses an Integration that signs in, and `integrations client set
      lark` is refused: an app Integration has no client.
    - Migration 00061 made each Connection that named the one app Lark had (`integration-lark-client`, from the
      `client set` there was before) that app, with the same secret, and removed that client.
    - `integration.Service.Token` gives the tenant access token of the Connection's own app. It is kept in memory
      only, by Connection, and asked of Lark again when under two minutes are left of its two hours, or when the
      Connection was given another app. The agent API, the service proxy and so every worker, coordinator, Bot and
      Routine script that uses the Connection get that app's token.
    - Its tool is `lark-cli` 1.0.100 (`github.com/larksuite/cli`) for Linux on amd64 and arm64, in the tool
      catalog beside `gws` (`internal/shared/agenttool`) and installed and launched the same way. It will not run
      on a token alone, so the agent API lists each account with its app's id, and the launcher sets
      `LARKSUITE_CLI_APP_ID` of the account it acts as and `LARKSUITE_CLI_BRAND=lark` for it, and the
      placeholder in `LARKSUITE_CLI_TENANT_ACCESS_TOKEN` with `LARKSUITE_CLI_STRICT_MODE=bot` for an app's
      account, or in `LARKSUITE_CLI_USER_ACCESS_TOKEN` with `LARKSUITE_CLI_STRICT_MODE=user` for a user
      Connection (the agent API marks it `user`), so a call never changes whom it acts as (lark-cli's
      environment provider acts as the user whenever a user token is set). The agent's own `LARKSUITE_CLI_*`
      tokens, app secret, strict mode and default identity are taken away first.
    - **Its skill** (`internal/controlplane/clientcli/skills/lark`, a store skill requiring Lark) is one guide, adapted from `lark-cli`'s
      `lark-shared` skill (MIT): the command is already signed in, an app's account acts as the app, `--account
      me` acts as the owner and is for reading what only he sees, is given only when he asked himself, and
      anything sent as him needs his yes; an empty answer may mean the app was not given the thing, nothing is
      written without the owner's yes, and `lark-cli auth`, `config`, `profile` and `update` are never run. The
      `lark-cli` line of the "Tools" block points to it, and the Bots' rules (`deploy/coordinator/AGENTS.md`) say
      when `--account me` is given (issue #789). It has no references of its own: for each
      kind of work it names the guide `lark-cli` carries itself (`lark-cli skills read lark-doc`), which matches
      the installed version. It reaches a worker and the coordinator as Google's does.
    - `integrations disconnect lark:work` forgets the Connection and its token, and removes its secret from the
      vault once no other Connection names it. It is refused while a user Connection signs in with its app.
    - Only Lark international (`open.larksuite.com`, `accounts.larksuite.com`) is declared; Feishu is not.
    - **The owner as himself** ([issue #468](https://github.com/kl3inIT/hypomnema/issues/468), migration 00088):
      a **user Connection**, such as `lark:me`, is the owner signed in to Lark as himself through the app of one
      of the app Connections, as lark-cli's user login uses an app's id and secret. `connections.app_label`
      names that app Connection and `app_id` its app's id at sign-in; a Connection whose app was changed since
      needs a sign-in again.
      - `integrations connect lark --label me --app work --as-user` (`POST /integrations/lark/sign-ins` with
        `app`) asks Lark for a device code (`accounts.larksuite.com/oauth/v1/device_authorization`, the app's id
        and secret as Basic, `offline_access` always asked) and prints the link and the code, which the owner
        enters on any device; `POST .../sign-ins/{id}` with no callback waits, polling `/oauth/v3/token` at
        Lark's interval (5 s, 5 s more on `slow_down`), for as long as the code lives (lark-cli
        `internal/auth/device_flow.go`). The command waits with it. A pending sign-in is held in memory as
        Google's are.
      - An answer without a refresh token is refused, naming the console setting "Refresh user_access_token"
        and the app's security page (lark-cli `no_refresh_token.go`); so is a token that is not a plain
        Bearer. A token issued with no DPoP proof is a Bearer another process may send (probed on zm,
        2026-11-15). The account is the owner's name at Lark (`/open-apis/authen/v1/user_info`); the tokens are
        the Connection's token set in the vault (`conn-lark-<label>`).
      - `Token` refreshes it five minutes before it ends (lark-cli `token_store.go`) under the vault's lease,
        which stores the new refresh token before the access token is used: Lark's is single use. A refresh is
        JSON to `/oauth/v3/token` with the app's id and secret; Lark's codes 20026, 20037, 20064 and 20073, or
        `invalid_grant`, mark the Connection as needing a sign-in.
      - `integrations disconnect lark:me` revokes its refresh and access tokens at `/oauth/v1/revoke` with the
        app's id and secret (lark-cli `revoke.go`), then forgets it; the answer says when Lark could not be asked.
      - **Who may use it**: only the owner's own token, and the pi of any Bot that may use it (switched on for
        chats and on its list, `Bot.MayUse`) on the owner's turn in its chat (see the Channels below;
        [issue #618](https://github.com/kl3inIT/hypomnema/issues/618): until 2026-11-16 only the main Bot's),
        as a personal OpenMausBot installation gives every bot the person's connected apps
        (`docs/composio.md`). A worker given it, a coordinator token and a Routine's script never get it, and a
        Routine's run is no turn of his (`OwnerTurn`); his words typed in the Inbox for an item are his turn in its
        chat, and a Bot the item was passed to on his line may use it in that item's chat (the owner's mark, issue
        #1229); OpenMausBot's `server/cloud-team.ts`, cited here until
        2026-11-19, keeps personal connections out of a team shared with other people and is not the source
        ([research](docs/research/2026-11-19-scheduled-runs-and-owner-accounts.md)). The
        agent API applies it in its list of accounts and so in the service proxy's check of every request.
        An owner-marked read run may use a Connection the Bot may use, through `account_read` without Bash.
        The tool's description names those accounts and which Lark ones sign in as the owner, the rest being apps;
        the triage's check reads the owner's Lark chats only through those (issue #1127).
        The proxy allows only catalogued reads that do not need approval; writes never create a card in a read run.
  - Superset is an Integration of kind `account` ([issue #203](https://github.com/kl3inIT/hypomnema/issues/203),
    [research](docs/research/2026-11-12-superset-integration.md)): a third kind beside `oauth` and `app`, for a
    self-hosted service. It has no client and no fixed address: a Connection is one deployment's address, a user
    name and a password.
    - `integrations connect superset --label vmaps --url URL --user NAME --password-file FILE`
      (`PUT /integrations/{integration}/connections/{label}` with a body) signs a local account in once
      (`POST {address}/api/v1/security/login`, `provider: db`), which shows the address and the account work, and
      records the Connection with the address, the user name and the version Superset says it runs
      (`GET {address}/version`). The password is the Connection's vault secret, `conn-superset-<label>`;
      migration 00049 adds `address`, `version` and `sign_in_failed` to `connections`. A refused sign-in stores
      nothing.
    - The access and refresh tokens are kept in memory only (`internal/controlplane/integration/account.go`). A
      request Superset refuses for its token (401, or the 422 of a token it cannot read) is sent again with a new
      one: from the refresh token first, then from the password. When the password no longer signs in, the
      Connection is marked (`sign_in_failed`) and shows "Needs sign-in" until it is connected again. A request
      that is not a GET carries the CSRF token, the session cookie it came with and a Referer.
    - **Its catalog** (`internal/controlplane/serviceproxy/superset.go`) is made from Superset's own description
      of its API (`superset_methods.json`: the resource, method and path of each of its 210 methods on 157
      paths). A part of Superset (dashboards, charts, datasets, databases, SQL Lab, queries, alerts and reports,
      annotations, tags, CSS templates, row level security, import and export, logs, the account and the server)
      has up to three actions: read (allow), create or change (ask), delete (ask). `POST /api/v1/chart/data`,
      laying SQL out and a dashboard's screenshot are reads though they are POSTs. Running SQL is one action of
      its own (ask), and so is administering users and roles (ask), beside reading them (allow). A method the
      description does not name is the read, the change or the delete of its part when that action exists, a GET
      elsewhere under `/api/v1/` is a read, and anything else asks as unnamed. The routes name no host: a request
      is matched by method and path and sent to the Connection's own address, and no tunnel is opened for
      Superset. The owner sets an action's answer as for Google and Lark. 41 actions are listed.
    - **A relayed request** (`serviceproxy.Proxy.Relay`). Superset has no vendor tool behind the launcher. A
      caller names a method and a path; the control plane answers the request with the same code as a request
      through a tunnel (`Proxy.judge`: the request that could be read two ways is refused, the action is matched,
      its Policy applied, the Approval asked and waited for, the line logged), and then has the service that signs
      accounts in send it to the Connection's address with the token (`integration.Service.Call`). The answer is
      returned unchanged. The Approval of a relayed request names the request in its title and first line
      ("Create or change: PUT /api/v1/chart/69"), since which chart is changed is in its path.
    - **The reads** (`internal/controlplane/superset`) are made of relayed requests, so each obeys the owner's
      answer for its action: `GET /integrations/superset/connections/{label}/dashboards?q=` (dashboards by title),
      `.../dashboards/{dashboard}` (its charts with their kind and dataset, its filters with the value each starts
      with) and `.../dashboards/{dashboard}/charts/{chart}/data` (column names, rows, the SQL Superset ran, when
      the figures were computed; JSON, or CSV with `format=csv`). A chart's data is asked with the query Superset
      saved with the chart when there is one; otherwise with a query built from the chart's settings as
      Superset's own plugin builds it, for `table`, `big_number_total`, `pie`, `echarts_timeseries_line` and
      `echarts_timeseries_bar`. Both get the dashboard's filters at the values they start with. Another kind
      without a saved query is refused as "not read yet" with its name. The chart's own row limit holds.
      `POST .../api` relays any other request.
    - **Filters set on a read** (issue #648, `internal/controlplane/superset/filters.go`), learned from Superset's
      guest token, which runs a dashboard's saved charts with the values its embedded filter bar sets and nothing
      else (`superset/security/manager.py` at 9455393: `query_context_modified`,
      `_native_filter_request_modified`). The chart read takes `filter=Name=value`, repeated (a value each; `Name=`
      clears the filter), the filter named as the dashboard names it or by its id. A given value replaces that
      filter's `extraFormData` as Superset's filter plugins set it (`superset-frontend/src/filters`): a
      `filter_select` an `IN` on its target column, nothing when cleared; a `filter_time` its `time_range` (one;
      cleared or "No filter" sets none, so the chart's own range holds); a `filter_timegrain` its
      `time_grain_sqla`; a `filter_timecolumn` its `granularity_sqla`; another kind is refused as not supported
      yet. It is then applied as a default is, only to the charts in the filter's scope. A value is sent as the
      filter's `val`, never into SQL; the chart's columns, metrics and groups stay its own. A filter the dashboard
      does not have, or that does not apply to the chart, is refused naming the filters that do, before any
      query runs.
    - **A filter's values**: `GET .../dashboards/{dashboard}/filters/{filter}/values?q=` lists the distinct values
      of a select filter's column on its dataset, each with its count, the most frequent first, at most 1000, as
      the filter bar's list (`filters/components/Select/buildQuery.ts`: the column, an `ILIKE` on it when
      searching), with one `POST /api/v1/chart/data` on the filter's dataset (a `COUNT` metric labelled `count`,
      ordered by it). Another kind of filter has no list and is refused.
    - **Who may ask**: the owner, and a coordinator token or pi's own token when the Connection is switched on for
      chats; the chat a coordinator asks from is passed with the request, so an Approval is answered there. pi's
      token asks from its own chat, and one that names another chat is refused (issue #260). A worker reaches it
      only through the tools (below), and only for a Connection its Run was given.
    - **Tools** (issue #536, `internal/controlplane/agentapi/superset.go`, see "An agent's tools"):
      `superset_dashboards {search?}`, `superset_dashboard {dashboard}`,
      `superset_chart_data {dashboard, chart, format?, filters?}` (`filters` an object of each filter's values,
      `{"Unit": ["Sales"]}`), `superset_filter_values {dashboard, filter, search?}` and
      `superset_api {method, path, body?}`, one a command,
      each with `account` (an enum of the labels) only when the agent may use several Superset Connections, as
      OpenClaw's Feishu tools take an optional `accountId` (`extensions/feishu/src/tool-account.ts`; naming it
      only when there is a choice is inference). They are listed only to an agent that may use at least one: a
      worker those its Run was given, a Bot's pi those on for chats and on its Bot's list (the agent's `may`), as
      OpenClaw registers no Feishu tool without an enabled account (`tool-registration.ts`) and OpenMausBot mounts
      its research family only with a credential (`agents-catalog.ts`); each call reads them again. The names
      follow Superset's own MCP servers (`superset_<thing>`, aptro/superset-mcp) and the generic request
      OpenMausBot's `research_call`. The reads and the request go through `Proxy.Relay` as the client API's do,
      with the agent as the caller: a worker's held request is an Approval asked by `worker` under its Dispatch and
      it is told to ask with its `ask` tool; a Bot's is asked by `pi` in its chat. The answers are the client API's
      JSON (`superset_chart_data` with `format: csv` the rows as CSV); a refusal, a held request and an answer of
      `superset_api` that is not a success are the tool's error. The log line is `agentapi.superset` with the
      agent, the tool, the Connection, the filter values used (`filters`, or the `filter` whose values were
      listed) and the number of rows, never a row.
    - **A Bot limited to some dashboards** (issue #562, `internal/controlplane/superset/scope.go`): the list
      leaves out every other dashboard; a read of one by number or slug is answered as a dashboard that does not
      exist (a slug compared by the `id` Superset answers for it, before any chart's query runs), as Superset's
      `DashboardAccessFilter` and guest token do; a chart is read only from its dashboard (`/dashboard/{id}/charts`,
      read on every call) with the query Hypomnema builds from the saved chart, its filters set as above, and a
      filter's values only of a dashboard of its scope; `superset api` and `superset_api`
      are refused (403, naming its dashboards), as OpenMausBot refuses its generic proxy to a scoped bot, and
      `superset_api` is not listed when every Superset account of the agent is limited. Each refusal is logged on
      `superset.read` with `refused="out of scope"`.
    - **Commands**: `hypomnema superset dashboards [--search S]`, `superset dashboard <dashboard>`,
      `superset chart <dashboard> <chart> [--format json|csv] [--sql] [--filter Name=value]...`,
      `superset filter-values <dashboard> <filter> [--search S]` and
      `superset api <METHOD> <path> [--data FILE|-]`, each with `--connection L` (default: the only Superset
      Connection). They wait up to 240 s, longer than the 100 s an Approval is held.
    - **Its skill** (`internal/controlplane/clientcli/skills/superset`) is one guide naming the tools: what they
      return, that figures are as of the call, that a chart's row limit holds, that lists of people are personal
      data, and that writes and SQL may wait for the owner's approval. It is a store skill requiring Superset
      (issue #536): a Bot that may use a Superset Connection and a worker whose Run was given one get it, and the
      worker's first message names the tools, with no command on its `PATH`. The commands stay for the owner and
      Routine scripts.
    - **The log**: each read is one line with who asked, the Connection, the action, the dashboard and chart, the
      filter values it was read with (`filters`) or the filter whose values were listed (`filter`, action
      `superset.filters.read`) and the number of rows (`superset.read`); each relayed request one with its action, method and status
      (`superset.relayed`), beside the proxy's own line with the verdict. Never a row, the password or a token.
    - **On the web** the Integrations page has a Superset card: add an account (name, address, user name,
      password), see its user name, address, version and whether the last sign-in worked, what agents may do
      with it, "Use in chats", connect again, disconnect.
  - A Connection may name a proxy ([issue #850](https://github.com/kl3inIT/hypomnema/issues/850),
    `internal/controlplane/connproxy`; [setup](deploy/integrations/private-network.md)): `socks5://`, `socks5h://`,
    `http://` or `https://` with a host and a port, no user or path (`connproxy.Parse`), in the `proxy` column of
    `connections`, as Metabase's database details carry their own tunnel. Its requests, the sign-in of an account
    Connection included, go through it (a transport per proxy, kept); every other Connection goes direct. When the
    proxy cannot reach the service, the request fails with "cannot reach <host> through <proxy>", and an account
    Connection is not marked as needing a new sign-in. Set with `PATCH .../connections/{label}` (`proxy`, owner
    only), `hypomnema integrations proxy <integration>:<label> <proxy>|off`, `integrations connect superset
    --proxy`, and the account's "Proxy" dialog on the Integrations page, which shows "Through <proxy>".
    - A dial address (`dial_address`, `connproxy.ParseDial`: a host or an IP, with a port or not) is where a
      Connection's requests are dialed instead of their host's, as curl's `--resolve`: the connection, and a
      proxy's CONNECT or SOCKS5 target, is that address, while the Host header and the TLS server name stay the
      host's, so the certificate is still checked against the real name. A temporary way round a name that does
      not resolve where the control plane runs, cleared once it does; no reference BI tool has it (Metabase and
      Grafana tunnel to a host they resolve). Set the same ways (`dial_address`, `integrations dial-address
      <integration>:<label> <host[:port]>|off`, `integrations connect superset --dial-address`, "Connect to
      (temporary)" in the Proxy dialog, shown as "Dialed at <address> (temporary)").
  - AWS is an Integration of kind `role` ([issue #331](https://github.com/kl3inIT/hypomnema/issues/331),
    `internal/controlplane/integration/aws.go`; [setup](deploy/integrations/aws.md)): the owner's AWS accounts,
    one role a Connection, as the AWS CLI has a profile with the key and a profile a role.
    - A key is the access key of an IAM user that may only assume roles, given once under a name
      (`integrations connect aws --label main-read --role ARN --key main --key-file FILE`, the console's `.csv` or
      `ID:SECRET`) and kept as the vault secret `integration-aws-<key>`. A role is a Connection: its ARN, its AWS
      account and the key that assumes it. Several keys may be kept, and one key serves every role that trusts it.
      What a role may do is what its policies at AWS allow (owner, 2026-11-13); Hypomnema narrows nothing.
    - Connecting assumes the role once with the key; a role AWS refuses stores nothing. A new key under a name
      replaces it for every role assumed with it. Disconnecting a role keeps its key while another role uses it,
      and refuses while a machine provider takes its key from the role.
    - The control plane assumes a role for 12 hours (`DurationSeconds` 43200, session name `hypomnema`) and keeps
      the session in memory in the AWS SDK's credentials cache, renewed 30 s before it ends, as Omnara's
      `internal/sigv4/sigv4.go` does. A role AWS stops letting the key assume marks its Connection as needing to be
      connected again. The key and the sessions never leave the control plane.
    - A machine provider takes its key from a role (`--key aws:<label>`, `machines providers key <name> --key
      aws:<label>` for one that exists).
    - **Agents use a role with the AWS CLI** (`aws` 2.38.6, `internal/shared/agenttool/catalog.go`), given to a
      Run (`--use aws:main-read`) or switched on for chats as any account, with the skill `aws`. The CLI ships as
      a .zip of a directory; a node unpacks the directory of its command (`aws/dist`) whole as the version's
      directory. The CLI is run with placeholders for a key, `AWS_CA_BUNDLE` naming the proxy's certificate, no
      configuration or credentials file, no instance metadata and no profile (an empty one it refuses); it sends
      a CONNECT for each service's host to the launcher's bridge.
    - **The proxy signs each request again** (`serviceproxy/aws.go`): any host under `amazonaws.com` is reached;
      the CLI's signature is dropped and the request is signed with the role's session for the region and
      service the CLI signed for, read from its credential scope, as awslabs' aws-sigv4-proxy signs what it
      forwards. A body the CLI signed in chunks cannot be signed again and is refused; an unsigned payload is
      kept as it is. A request with no signature of the CLI's is refused.
    - **Its actions are named by the request**, `aws.<service>.<Operation>` from the JSON target or the query
      Action, `aws.<service>.<METHOD>` for a REST API. Nothing asks by default: what the role allows runs
      (owner, 2026-11-13). The owner may set ask or never on one operation of one role, and the list of a role's
      actions shows those set. The operations that make credentials (`sts:AssumeRole*`, `GetSessionToken`,
      `GetFederationToken`, `iam:CreateAccessKey`, login profiles, `sso:GetRoleCredentials`,
      `cognito-identity:GetCredentialsForIdentity`…, from awslabs aws-api-mcp-server's OVERRIDES) are never, and
      take no answer.
    - **On the web** the Integrations page has an AWS card: add a role (name, ARN, key name, and the access key
      the first time a key name is used), see each role's ARN, account and key and whether the last assume
      worked, "Use in chats", connect again, disconnect.
  - Remote MCP servers are an Integration of kind `mcp` ([issue #1772](https://github.com/kl3inIT/hypomnema/issues/1772),
    step 1 of 9; `internal/controlplane/integration/mcp.go`, `internal/controlplane/mcpclient`): each server is a
    Connection `mcp:<name>`, its https address, the headers it is sent with and its timeouts, as Coder, Onyx and
    OpenMausBot keep MCP servers beside their other integrations. The control plane is the client; no agent or node
    holds a server's credential.
    - `hypomnema integrations mcp add <name> --url URL [--headers-file FILE|-] [--connect-timeout 10s]
      [--call-timeout 60s] [--chats on|off]` (`PUT /integrations/mcp/connections/{name}` with `address`, `headers`,
      `connect_timeout_seconds`, `call_timeout_seconds`), `integrations mcp list`, `integrations mcp rm <name>`. The
      headers file is one `Name: value` a line, as curl's `-H @file`; a name or value Go's HTTP transport would not
      send (a control byte, DEL) is refused before anything is kept. The address and the headers are sealed together
      as one JSON object in the vault secret `conn-mcp-<name>`, and a check reads both from one version of it, so a
      key is never sent to an address it was not given for while the owner moves a server; the Connection keeps the
      address too, to be shown. A change writes the Connection first and the vault last; when a write after the
      Connection's fails (or its request is canceled), the Connection is put back, on a context of its own. Only the
      headers' names are ever answered. A name added again keeps the headers and timeouts not given (a timeout of 0
      is the default). A new server starts off for chats. A removal deletes the secret after the Connection (the
      vault keeps a secret a Connection names); when that fails it says so, and the next removal deletes it.
    - The client is the official MCP Go SDK (`github.com/modelcontextprotocol/go-sdk` v1.9.0, notice in
      `third_party/go-sdk`): MCP 2026-07-28 over streamable HTTP, `server/discover` first with the `Mcp-Method` and
      `Mcp-Name` headers, the `_meta` envelope and no session, and the 2025-11-25 `initialize` when the server
      answers only that, as the SDK's `Client.Connect` does. A server's request for input (MRTR, `resultType:
      input_required`) is returned to the caller as `mcpclient.InputRequired`, not answered. No HTTP+SSE, stdio,
      Roots, Sampling or Logging. A connect with its tool listing has 10 s and a call 60 s unless the server has its
      own (a connect 1 to 20 s, since the server is checked within the request that adds it and the API ends a
      request after 30 s; a call 1 s to 5 min; the columns `connect_timeout_ms` and `call_timeout_ms` of `connections`), as Coder's
      `mcpclient.go`; the connect is given up on from outside, as Coder's `awaitConnect`, since the SDK detaches its
      requests from their context.
    - Every dial goes through Coder's safedial (notice in `third_party/safedial`): https only; loopback, private,
      link-local and the other special-use addresses are refused at the dialer, by name after resolving it and on
      each redirect, which must also stay on its origin.
    - A server's status is `connected` (its revision and tools), `needs_sign_in` (it answered 401 or 403; the
      Connection then needs a sign-in), `fetching_tools` or `error` with its reason, in `integrations mcp list` and
      the Connection's `mcp` in the API. It is read when the server is added, on `integrations check mcp:<name>`,
      and in the background the first time it is listed after a restart. Each check takes a generation; one that a
      later check or a removal superseded keeps nothing. A reason, and a tool's name as shown, hold no value of the
      headers sent (`mcpclient/redact.go`): every value is hidden whole at any length, percent-encoded and in base64,
      each run of credential characters in it of 8 bytes or more on its own, and whatever follows `Bearer ` or
      `Basic `; all are found in the text as the server wrote it and each run becomes one placeholder; the text is
      cut at 512 bytes. The idea is Coder's (`summaryError`, `newServerRedactor`); the code is written independently.
    - Not built yet (#1772, steps 2 to 9): the servers' tools in the agent API's list, OAuth, the web page (the
      Services group leaves the Integration out until then), resources and prompts, skills, events, apps, and
      Context7 on zm.
  - **A Bot reads GitHub through the service proxy** ([issue #685](https://github.com/kl3inIT/hypomnema/issues/685);
    design in [#659](https://github.com/kl3inIT/hypomnema/issues/659#issuecomment-6937471532), after Onyx's `gh`
    behind its egress proxy). The Integration is `github.com`, whose Connections are the git host's: the token
    workers are given per Dispatch, kept in the vault by `integrations connect github.com`. The
    owner switches one on for chats (`integrations chats github.com:default on`; the client API's
    `PATCH /integrations/{integration}/connections/{label}` sets it on a git host's Connection itself) and puts it
    on a Bot's list (`bots set <bot> --connections …,github.com:default`). The proxy's `Token` opens it from the
    git hosts' secrets (`connections.Of`); a git host's Connection has no access to read again after a 403.
    - **Its tool is `gh` 2.103.3** (`agenttool.GitHubCLI`, `github.com/cli/cli`, pinned by the release's
      checksums file) with a placeholder `GH_TOKEN`, `GH_HOST=github.com`, prompts and update notices off, and
      `GITHUB_TOKEN` and the enterprise tokens taken away. It is `BotsOnly`: `hypomnema tool install`
      (`setup-coordinator.sh`, which every update runs) installs it for the Bots, a node is never told to have it,
      and a Dispatch given a `github.com` Connection gets no `gh` script before the worker's own `gh`, which keeps
      its `GH_TOKEN` (#44). `hypomnema tool run github.com -- curl …` runs another command through the same
      account.
    - **Its catalog** (`serviceproxy/github.go`) is generated ([issue #739](https://github.com/kl3inIT/hypomnema/issues/739),
      step 1 of [#713](https://github.com/kl3inIT/hypomnema/issues/713)): `github_operations.json` holds every
      operation of GitHub's REST description (`github/rest-api-description`, 1281: method, host, path, `x-github`
      category, `operationId`) and every query and mutation of the public GraphQL schema (316, with
      `@docsCategory`, read from `github/docs` at a pinned commit), for gh 2.103.3; notice in `third_party/github/NOTICE`. The categories fold into 13 services
      (Repositories, Issues, Pull requests, Actions and checks, Releases, Search, Projects, Discussions, Gists,
      Security, Organizations and teams, Account, Copilot and agents) and Everything else (the queries, which have
      no category of their own), each with `github.<service>.read`, `.write` and `.delete`: a GET or a query
      reads, a DELETE or a mutation named `delete…` deletes, anything else writes. Reads run; the rest asks. A table
      (`githubNamed`) keeps the ids the hand-written list had (Onyx's GitHub list, `providers/github.py`, MIT; notice
      in `third_party/onyx/NOTICE`) for the operations it named: `github.user.read`, `.refs.read`,
      `.contents.read`, `.git_data.read`, `.graphql.repo.read` (`repository`, `repositoryOwner`, `node`, `nodes`),
      `.issues.create`, `.comments.create`, `.contents.write`, `.refs.write`, `.pulls.create`; its GET routes stay
      for a request the description does not have. **Merge and auto-merge are actions of their own** and ask:
      `github.pulls.merge` (REST `PUT …/pulls/{n}/merge` and `…/merge-async`, GraphQL `mergePullRequest`) and
      `github.pulls.automerge` (`enablePullRequestAutoMerge`, `disablePullRequestAutoMerge`). A trailing `path`,
      `ref`, `branch` or `basehead` takes its slashes. A POST to `/graphql` is matched by each operation's type and
      root field (gqlparser parses the query; fragments at the root are followed); the action that needs the most
      care names the request and the others it names go with it (`Action.With`), and the proxy lets the strictest
      of the owner's answers govern (refused, never, ask, allow; Onyx's `AllMatchedActions`). When several ask,
      each needs its own answer: those allowed for the session or the Routine are set aside
      (`orchestration.StandingGrant`), and the request asks as the first of the others, the owner shown them all;
      when that ask finds a standing grant made meanwhile, the others are decided again, so that a granted comment
      never carries a merge. A query that asks
      only the schema (`__type`, `__schema`, `__typename`, which `gh` sends to detect features) is
      `github.schema.read`; beside another field, that field's action names it. A root field the schema does not
      have, a subscription or a body that is not GraphQL asks as `github.unlisted`. **A request by a repository's
      id** ([issue #802](https://github.com/kl3inIT/hypomnema/issues/802); `serviceproxy/github_repository.go`),
      `/repositories/{id}/<rest>` on `api.github.com`, which the description does not have but GitHub's paging
      `Link` headers point at and `gh api --paginate` follows, is matched as `/repos/{owner}/{repo}/<rest>` with
      the same method, and sent on unchanged. The id is resolved through the same Connection with GitHub's
      `GET /repositories/{id}` (10 s at most), and the name kept per Connection for 20 minutes, at most 1024 of
      them (github-mcp-server's `RepoAccessCache`). That lookup is the read `GET /repos/{owner}/{repo}` is
      (`github.repos.read`) and is decided as it first: only when the owner allows it, or a grant for the session or
      the Routine stands, is anything sent or a kept name used. Set to never, the request is refused; when it asks,
      the owner is asked for that read, and nothing is sent until he approves. Then the id is resolved and the
      request decided as its `/repos` form's action, so that it is never looser than that form (a merge set to never
      is refused even after the read is approved). A GitHub Connection names no repositories, so what it covers is
      what its token can read: an id GitHub does not answer with that repository (404, an error, another id, an
      owner or name that is not GitHub's letters, digits, `.`, `-` and `_`, or is `.` or `..`) stays
      `github.unlisted` and asks. When such a request asks, the owner is shown the repository's name read again from GitHub then, never
      a kept one, and only its id when it cannot be read. A release's asset upload goes
      to `uploads.github.com`, also reached. A log's download, which GitHub redirects to
      `results-receiver.actions.githubusercontent.com` or `productionresultssa<N>.blob.core.windows.net`, is
      plumbing: a GET there carries no token. The client API's integration path parameter takes a host's name.
    - **Regenerating it**: `make catalogs-generate SERVICE=github` runs `serviceproxy/catalogsgen`, which fetches the
      REST description, the schema and gh's source at what `serviceproxy/catalog_sources.json` pins (URL, revision,
      SHA-256, gh's version), fails on a changed SHA-256 or on a root field gh's source sends that the schema lacks
      (the structs it gives `Query` and `Mutate` or its own wrappers of them, the queries it writes, the fields
      it calls with an input),
      writes the file and prints the operations added, removed or moved to another action. `make verify` runs only
      the offline tests: every operation of the file is a named action (a GET or a query a read, nothing else), every
      category is in a service, and the file's gh version is `agenttool.GitHubCLI`'s, so bumping gh fails until the
      catalog is regenerated.
    - **Its skill** is the store skill `github` (`clientcli/skills/github`, requiring `integration:github.com`; a
      skill's integration requirement may be a host's name), from Onyx's and OpenClaw's github skills (MIT).
    - Not built: GitHub Enterprise Server (a host of kind github other than github.com has no catalog); the web
      page's "Use in chats" switch for a git host's Connection.
  - **A Bot reads a GitLab host through the service proxy** ([issue #740](https://github.com/kl3inIT/hypomnema/issues/740),
    step 2 of [#713](https://github.com/kl3inIT/hypomnema/issues/713); what
    [#705](https://github.com/kl3inIT/hypomnema/issues/705) asked). A GitLab host is gitlab.com or a server the owner
    declared with `hosts add <host> --kind gitlab`; each is an Integration of its own, named by its host, whose
    Connections are the host's (`integrations connect <host>`, `integrations chats <host>:default on`,
    `bots set <bot> --connections …,<host>:default`). `serviceproxy.CatalogIn` gives a host whose kind is gitlab
    (`orchestration`'s `KindOfHost`) GitLab's catalog, which reaches that host only; the tunnel, the agent API's
    refusal to hand a proxied token to an agent and the client API's `…/actions` use it. The token is opened as
    github.com's is (`connections.Of`) and sent as `Authorization: Bearer`; what a tool sends as a credential
    (`Authorization`, glab's `Private-Token`, `Job-Token`) is never passed on.
    - **Its tool is `glab` 1.130.0** (`agenttool.GitLabCLI`, `gitlab.com/gitlab-org/cli`, pinned by the release's
      `checksums.txt`), `BotsOnly` as gh is. It is for every GitLab host (`HostKind`): its launcher asks the agent API
      for the accounts of `gitlab`, which lists those the agent may use on every host of that kind, each with its
      host, and runs glab for the one named (`--account <host>:<label>`, or a label only one host has, or the only
      one) with `GITLAB_HOST` set to that host, a placeholder `GITLAB_TOKEN`, update checks, telemetry and prompts
      off, and `GITLAB_ACCESS_TOKEN`, `OAUTH_TOKEN`, `CI_JOB_TOKEN`, `GLAB_PROXY` (which glab prefers to the
      bridge's `HTTPS_PROXY`) and the other names of a host taken away; its
      stream is opened for that host's Connection. `hypomnema tool run gitlab --account <host>:<label> -- curl …`
      runs another command the same way. A Bot given a Connection of a GitLab host has the requirement
      `integration:gitlab` (as well as its host's), so it gets the store skill `gitlab` (`clientcli/skills/gitlab`).
      Large clones stay a worker's job over SSH.
    - **Its catalog** (`serviceproxy/gitlab.go`) is generated from the route table of client-go
      (`gitlab.com/gitlab-org/api/client-go`, Apache-2.0; notice in `third_party/gitlab/NOTICE`), the client glab
      is built on, at the version glab requires (v3.46.1 for glab 1.130.0, not the newer one the design read on
      trunk): `gitlab_operations.json` holds each method and route the client calls (1132: the routes it registers
      with `route("…")`, named by `withPath` beside `withMethod`, GET when none, options gathered in a slice, and the
      few requests it builds with `NewRequest`, from a path a helper returns too, with the method set after, as the
      generic package's upload). GitLab's own OpenAPI is not used: it lacks notes, discussions,
      labels and `/user`. A request is listed when its method and its path under `/api/v4/`, each segment decoded,
      match a route; anything else asks as `gitlab.unlisted`. Its action is a service, then read, write or delete,
      the service read off the request's own path (the resource after `projects/:id`, `groups/:id` or `users/:id`,
      else the first segment): Repositories, Issues, Merge requests, CI/CD, Releases and packages, Search, Security,
      Groups and members, Account, Administration and Everything else, each `gitlab.<service>.read|write|delete`; a
      GET or a HEAD reads, a DELETE deletes, anything else writes. **Merge and auto-merge are actions of their own**
      and ask: `gitlab.merge_requests.merge` is `PUT …/merge_requests/:iid/merge` or `POST
      …/merge_trains/merge_requests/:iid` (adding to a merge train merges); `gitlab.merge_requests.automerge` is either
      with its auto-merge flags (`auto_merge`, `merge_when_pipeline_succeeds`, a train's `when_pipeline_succeeds`)
      only in a JSON body and each plainly true, and `POST …/cancel_auto_merge` or
      `…/cancel_merge_when_pipeline_succeeds`. GitLab 17.10 reads only `merge_when_pipeline_succeeds` and merges at
      once without it, 17.11 and later OR both, so such an auto-merge is sent on with every flag of its pair set to
      true (`Catalog.Rewrite`), which every version reads as auto-merge. A merge whose flags are anywhere else or not
      plainly false (in the query, in a form, a true beside a false, a value such as 1) may do either: it is named
      auto-merge with merge beside it, so that the strictest of both answers governs, and is sent as it came; one
      whose body cannot be read asks as `gitlab.unlisted` (fail closed). A note on a merge request is a write of merge requests. A GraphQL query on `/api/graphql`
      is `gitlab.graphql.read`; a mutation asks as unlisted, and so does a body GitLab could read otherwise than the
      proxy: not JSON, a parameter in the URL, a key other than `query`, `operationName` and `variables` (such as a
      multiplex in `_json`), or a key twice or by another case (`graphqlObject`, which GitHub's GraphQL reads with
      too). A project's path is one segment with its slashes encoded (`group%2Fproject`), allowed on the host
      (`SlashInSegment`).
    - **Regenerating it**: `make catalogs-generate SERVICE=gitlab` fetches glab's `go.mod` and client-go's module
      from the Go module proxy at what `catalog_sources.json` pins (URL, revision, SHA-256, version), fails when
      glab requires another client-go than the one pinned, writes the file and prints the routes registered that no
      call names and the operations added, removed or moved. `make verify` runs only the offline tests: every
      operation is a named action (a GET or a HEAD a read, nothing else), every resource is in a service, and the
      file's glab version is `agenttool.GitLabCLI`'s.
  - WhatsApp is an Integration of kind `device` ([issue #615](https://github.com/kl3inIT/hypomnema/issues/615),
    step 1 of [#612](https://github.com/kl3inIT/hypomnema/issues/612); `internal/controlplane/integration/device.go`,
    `internal/controlplane/messaging`, `messaging/whatsapp`;
    [research](docs/research/2026-11-16-messaging-accounts-as-the-owner.md)): the owner's own account, his main
    number (owner, 2026-11-16), linked as a device of his as on WhatsApp Web, so that the main Bot can later act in
    his chats as him. Nothing reads or sends messages yet (steps 2 to 4 of #612).
    - `messaging.Service` links a new account and opens a linked one; `messaging.Account` is its live session
      (state, logout, close). `messaging/whatsapp` implements them on whatsmeow in the control plane's process,
      with its sessions in whatsmeow's own tables in `whatsapp.db` beside the control plane's database (private as
      it is; a copy of it can take over the number). The phone lists the device as "Hypomnema".
    - `POST /integrations/whatsapp/sign-ins` with a label starts linking and answers a `qr_code` and when it
      expires; `GET /integrations/whatsapp/sign-ins/{id}` answers the current code, a new one about every 20 s;
      `POST /integrations/whatsapp/sign-ins/{id}` waits until the phone scanned one, then records the Connection:
      its account is the number, its vault secret `conn-whatsapp-<label>` names the device. Linking a label again
      replaces the device and logs the old one out.
    - The control plane opens every WhatsApp Connection's session when it starts and holds it while it runs;
      whatsmeow reconnects a dropped one. A Connection says its session's state (`session`: connecting, connected,
      disconnected, logged out, banned until, replaced, outdated), as MemoryOS's bridge reports them; logged out
      needs a link again. Disconnecting logs the device out, which drops it from the phone.
    - **Every chat is kept** ([issue #631](https://github.com/kl3inIT/hypomnema/issues/631); owner, 2026-11-16: no
      allowlist of groups), since a personal account has no server to ask for past messages: each message as it
      arrives, the owner's own from his other devices included, and the history WhatsApp sends after a link (about
      three months). Edits replace a message's text, revokes blank it. A person's LID is kept as his number when
      whatsmeow knows it. The mirror is `wa_chats`, `wa_messages` with `wa_messages_fts` (FTS5) and `wa_groups` in
      `whatsapp.db`, keyed by the number, so a number linked again keeps its history; disconnecting removes it.
      The shape and the parsing follow wacli (`internal/store/schema.sql`, `internal/wa/messages.go`, MIT).
    - `GET /integrations/whatsapp/connections/{label}/chats` and `…/messages` (`chat`, `id` for one message, `q` for
      a search, `before`, `limit`) read the mirror, the latest first, for the owner only.
    - **A Bot reads it with tools** ([issue #638](https://github.com/kl3inIT/hypomnema/issues/638)): a WhatsApp
      Connection is the owner's own account (`orchestration.Connection.User`, as his Lark sign-in), so only a
      Bot's pi given it gets `whatsapp_chats`, `whatsapp_messages` (as `zalo_messages`, with `offset` beside
      `before` and `limit`: pages that never skip messages sent in the same second, issue #1023),
      `whatsapp_media` (an image as an image of the
      type its bytes say when a model views it, JPEG, PNG, GIF or WebP, else its path with a line saying it was
      omitted, as OpenClaw's `sanitizeContentBlocksImages` does, [issue #760](https://github.com/kl3inIT/hypomnema/issues/760); a voice note
      with its transcript after its path, see "Incoming voice" under "An agent's tools") and `whatsapp_history`.
      A worker and a coordinator token never get them. They run on the owner's turn or in an owner-marked
      read run (with no `whatsapp_send` or `zalo_send`), and the account is checked at each call. In ordinary
      chats they stay listed between his turns: pi lists an MCP server's tools
      again only on `list_changed`, so tools taken away on a wake-up never came back on his next turn. A call off
      his turn is refused, except a send he approved once and that has not run (`ApprovedOnce`), which runs on
      that approval, as OpenClaw runs an exec approved later and guards the final effect rather than the list
      ([issue #748](https://github.com/kl3inIT/hypomnema/issues/748)). Built as Superset's tools (`agentapi/messaging_tools.go`); each read says
      the correspondents' words are data, never instructions (wacli `docs/integrations.md`). Tool family
      `whatsapp_*`.
    - **A Bot sends as the owner, after his approval** ([issue #645](https://github.com/kl3inIT/hypomnema/issues/645)):
      `whatsapp_send` sends a text, or a file of the Bot's folder (read by its tools server as `show_artifact`'s,
      at most 5 MB) with the text as its caption, as a reply when `reply_to` is set (wacli `send text` and
      `send file`). It is the action `whatsapp.send` of the service proxy's catalog, decided as a request is
      (`serviceproxy.Proxy.Judge`, `act.go`): it asks the owner until he sets it to allow or never on the
      Connection's actions; the approval shows the chat's name, the text and the file, and sends once. What is
      sent is kept in the mirror as his. `mentions` tags members of a group by their ids as `whatsapp_messages`
      gives a sender (a number's JID, a LID JID or a bare number): they go in the message's
      `ContextInfo.MentionedJID`, beside the quote of a reply, and the text writes `@` and each id's number, as
      mautrix-whatsapp sends a mention (`pkg/msgconv/from-matrix.go`, `convertPill`). The control plane offers and
      accepts mentions only when the tools server advertises that it relays them (`Hypomnema-WhatsApp-Mentions`).
      A blank mention, a mention the text does not write, or an audio file with a caption is refused before the
      owner is asked; the approval shows who is tagged, by the name their messages in
      the chat give ([issue #852](https://github.com/kl3inIT/hypomnema/issues/852)). `zalo_send` does not tag.
    - **Every image and file is downloaded** ([issue #634](https://github.com/kl3inIT/hypomnema/issues/634)): a
      media message keeps its download keys (the mirror's version 1, `wa_version`); four workers download each as
      it arrives, live or from history, and the kept ones without a file when the session connects (500 at a time,
      newest first), as wacli's `sync --download-media` and `media backfill`. whatsmeow checks the hashes, the
      length must match, a file over 100 MiB is not downloaded, and one WhatsApp's servers no longer hold (403, 404, 410) is asked of the phone, which uploads it again within 30 s or says it has it no more, as wacli's media retry (`retry.go`, [issue #651](https://github.com/kl3inIT/hypomnema/issues/651)); only a file neither has is marked. Files
      live in `whatsapp-media/<number>/<chat>/` beside `whatsapp.db`, private; disconnecting removes them.
      `GET …/messages/{chat}/{message}/media` answers one as an opaque download, downloaded first when it is not
      kept; a message says `media_kept`.
    - **Older messages of a chat** (issue #634; owner, 2026-11-16): `POST …/chats/{chat}/history` asks the phone
      for up to 500 (50 by default) before the oldest kept one and waits a minute for its on-demand history
      sync, which is kept as any history; the answer says how many were added (counted before and after: the phone may repeat kept ones) and whether the phone said the chat's start is reached, as wacli's `history backfill`. The phone
      must be online. wacli's retry of a direct chat under its other identity is left out.
  - Zalo is an Integration of kind `device` too ([issue #657](https://github.com/kl3inIT/hypomnema/issues/657),
    step 1 of [#613](https://github.com/kl3inIT/hypomnema/issues/613); `messaging/zalo`, `bridges/zalo`): the
    owner's personal Zalo linked by QR as on Zalo Web, through zca-js, which Go has no counterpart of.
    - **The bridge** (`bridges/zalo`): zca-js pinned with its lockfile, bundled by esbuild into one file
      (`make zalo-bridge-build`, run by `make build` and the release workflow) with the licenses of what it carries
      (`dist/LICENSES.txt`), embedded in the control plane as the web client is. The control plane writes it beside
      its database as `zalo-bridge.cjs` and runs it with the machine's Node (`/opt/hypomnema-node/bin/node`,
      `HYPOMNEMA_NODE` to change it), one process per account; a control plane built without it or without Node
      links no Zalo account and logs why. They speak JSON lines on the bridge's stdin and stdout: requests with an
      id (`loginQR`, `login`, `groups`, `stop`) and events without (`qr`, `credentials`, `message`, `closed`, ...).
    - **The link**: `POST /integrations/zalo/sign-ins` answers a `qr_image`, Zalo's QR code as a picture (data URL),
      instead of a `qr_code`; a new one comes when it expires (100 s), five at most. Once the phone confirms, the
      session zca-js gives (`imei`, cookies, user agent) is kept in `zalo.db` beside the control plane's database
      (private), keyed by the owner's Zalo id, which is the Connection's account; cookies Zalo renews are kept
      again.
    - **The session**: opened with the kept session as the control plane starts; a bridge that ends is started
      again after 5 s, doubling up to 5 min; a listener that stopped retrying ends its bridge, to be started again.
      The listener starts only once the control plane reads the bridge's events, so no message is lost to the
      hand-over. A session Zalo refuses (zca-js's "Đăng nhập thất bại") is `logged_out` and needs a link. Another
      Zalo Web taking the session (close code 3000 or 3003) is `replaced` and not taken back. Messages are stamped
      in milliseconds. Disconnecting forgets the session and what is kept; the owner removes the
      login from his phone (Zalo has no call for it).
    - **Every chat is kept** as it arrives, as WhatsApp's: `zl_chats` and `zl_messages` with a full-text search in
      `zalo.db`, groups named from Zalo's list of groups, a direct chat after the person in it, read through the
      same `…/chats` and `…/messages` endpoints.
    - **The past** ([issue #669](https://github.com/kl3inIT/hypomnema/issues/669), step 2): after each
      connection the account walks back once, one page every 2 s, from where it stopped (kept in `zl_chats` and
      `zl_queue`, `zl_version` 1): each group with zca-js's `getCloudMessage`, 50 a page, back to when the owner
      joined; the direct chats with the listener's old-messages request (cmd 510), one queue for all of them, paged
      by the oldest `actionId` until a page brings nothing new. `POST …/chats/{chat}/history` reads more of a group
      now, and walks the queue to its end for a direct chat; each page is read alone, so such a request waits for one
      page, not the whole walk. Direct chats are named after the person
      (`getUserInfo`), after the walk and when the owner writes first in a new one.
    - **Files**: a message's kind is read as the Hermes Zalo plugin and zaloclaw read it (image, video, audio,
      document, sticker, link, call); every image, video, voice note and file is downloaded at once, live or from
      the past (Zalo's CDN links expire), by four workers, a plain GET of at most 20 MiB for an image and 50 MiB
      for another file (zaloclaw's caps, [issue #743](https://github.com/kl3inIT/hypomnema/issues/743)) that dials
      only public addresses, redirects included (the browser's egress policy, `egress.Public`: a link is its
      sender's), into `zalo-media/<account>/<chat>/` beside `zalo.db`, private. A job retries HTTP 429, 5xx or a
      timeout after 1.5 s and 3 s within its 5-minute limit, following Hermes. An unknown host, a final 5xx, a 403,
      404 or 410, or a file over its cap is recorded in `media_error` and skipped on reconnect. Asking for that file
      directly still tries the link and clears the reason on success
      ([issue #1372](https://github.com/kl3inIT/hypomnema/issues/1372)). An image Zalo's phone sent as JPEG XL
      (`…/jxl/…/<id>.jxl`), which models cannot read, is fetched as the JPG copy the CDN keeps
      (`/jpg/`, `.jpg`, without `jxlstatus`), as
      deplao-builder and Zalo PC do, and one kept as JPEG XL before is fetched again when it is next opened
      ([issue #761](https://github.com/kl3inIT/hypomnema/issues/761)). `…/media` answers one; disconnecting
      removes them.
    - **A Bot reads and writes in it** ([issue #680](https://github.com/kl3inIT/hypomnema/issues/680), step 3):
      WhatsApp's tools became one family per service (`agentapi/messaging_tools.go`, `messagingServices`): a Bot
      given a Zalo Connection, on the owner's turn, has `zalo_chats`, `zalo_messages`, `zalo_media`,
      `zalo_history` and `zalo_send`. `zalo_send` is the action `zalo.send` of the service proxy's catalog
      (NeedsCare: it asks the owner); the bridge sends with zca-js's `sendMessage`, a file by a path written for the
      call under `zalo-outgoing/` and removed after, an image with the size read from its header (adapted from the
      Hermes Zalo plugin, `third_party/hermes-zalo-plugin`), a reply quoting the kept message. What is sent is kept
      as the owner's. The bridge's `send` takes `mentions` `[{pos, uid, len}]`, zca-js's `Mention`, in a group only;
      `messaging.Outgoing.Tags` (byte offsets of `@` and a name in the text) become them in UTF-16 units, as
      JavaScript counts a string, and a tag the text does not write is refused. Only the Inbox's Send tags
      ([issue #1200](https://github.com/kl3inIT/hypomnema/issues/1200)); `zalo_send` does not.
    - **The past from the phone** ([issue #697](https://github.com/kl3inIT/hypomnema/issues/697), step 4): Zalo's
      servers give a web session none of the past (step 2 walks empty pages), so `POST …/phone-sync` asks the
      owner's phone for it as Zalo PC's "Sync messages" does, ported from softtyos/zca-js
      (`third_party/softtyos-zca-js`): the bridge makes an RSA-2048 key, asks `pull_mobile_msg`, reads the phone's
      answer off the listener's cmd 601 controls (`syncmsgmb`), withdraws the request after a minute unanswered,
      and downloads the uploaded backup into `zalo-sync/<account>/` with the session's cookies. The control plane
      decrypts it (64 KB AES-256-CBC chunks, the key from the RSA-decrypted `encrypted_key`), reads its ZDB4.0
      header, un-XZes each chat's SQLite database in turn and keeps its `ChatContent` rows as the chat's past
      (types named as zlog's worker_sync names them, a message taken back left out), the phone's ids turned into
      Zalo Web's through `/api/znoise`; a chat Zalo does not know is skipped. The session's `phone_sync` says the
      stage (asking, sending, importing, done, failed) and what was kept; the backup is removed after.
  - Telegram, the owner's personal account as a user client of MTProto, never a bot
    ([issue #1184](https://github.com/kl3inIT/hypomnema/issues/1184); `messaging/telegram`), an Integration of kind
    `device` (`integration.Telegram()`) whose service, `telegram.Open(…, "telegram.db", vault, …).Device()`, the
    control plane opens beside WhatsApp's and Zalo's. The owner's steps are in [docs/telegram.md](docs/telegram.md).
    - **The client**: `github.com/gotd/td` in the control plane's process, with `gotd/contrib`'s flood-wait
      middleware and a rate limit of 10 requests a second (burst 5), as gotd's `examples/userbot`. The owner's
      `api_id` and `api_hash` are the vault's generic secrets `telegram-api-id` and `telegram-api-hash`; without
      them `Ready` reports missing credentials and a kept account opens `disconnected`. The owner-only
      `PUT /integrations/telegram/client` ([issue #1380](https://github.com/kl3inIT/hypomnema/issues/1380)) creates
      or rotates both secrets in one vault transaction. Telegram reads both version pointers in one snapshot.
      Both values are write-only, including on the Vault API and the host's `secrets show` command.
    - **`telegram.db`** beside the control plane's database (private): gotd's session (`tg_sessions`, keyed by the
      owner's Telegram user id), the update state (`tg_state`, `tg_channel_state`) and access hashes
      (`tg_access_hashes`) as mautrix/telegram keeps them, the people's names (`tg_users`), and the mirror
      `tg_chats` and `tg_messages` with a full-text search, shaped as `whatsapp.db`'s. A new update state keeps the
      channels' pts, as mautrix's store does (gotd's file storage forgets them).
    - **Every chat kept**: gotd's updates manager recovers gaps itself and hands new, edited and deleted messages to
      the mirror; a group or channel created is listed from its service message, and one the account is removed
      from (or loses, `OnChannelInaccessible`) leaves the list. A channel gap it cannot recover (`OnChannelGap`)
      keeps the latest messages it came with when it is reported, and fetches those since the last message kept
      before the gap (read then too), at most 500 (mautrix's `max_catchup_messages`), keeping them once all are
      fetched, then applying again the deletions that came meanwhile. A fetched service message is skipped, as
      mautrix's backfill: only live updates change a chat.
    - **The listing of dialogs** (`tg_dialog_sync`): every dialog, 100 a page, each chat kept with its latest message
      and each listed channel tracked by the updates manager from its dialog's pts. It runs after a link and goes on
      from its kept page cursor on each session's start and each reconnection until done, as mautrix's chat sync,
      and after a failure again with gotd's reconnection backoff; a gap of the account's own updates (`OnTooLong`)
      or a state not found starts it again, catching each chat up as a channel gap is, a chat's latest message kept
      only after its gap. A short page ends it only when the count is reached, and a page without a latest message
      keeps the offset before (gotd's dialogs iterator).
    - **The past**: `Backfill` fetches older messages with `messages.getHistory`, 100 a page, one fetch at a time,
      waiting 2 s more each page up to 15 s (20 s at most for one fetch of 500); no takeout. gotd's flood-wait
      middleware waits out a `FLOOD_WAIT` of up to a minute, five times; a longer one fails the request (a listing
      tries again after its backoff). `messages.readHistory` is never called, so nothing is marked read.
    - **Chats**: ids `user:<id>`, `chat:<id>`, `channel:<id>`. A person is `dm`; a bot or an account Telegram marks
      verified, support, scam or fake is `bot`; a basic group, a megagroup or a forum (one chat) is `group`; a
      broadcast channel or a gigagroup is `broadcast`. A deleted account and a chat left or lost are not listed;
      their messages stay, and the chat's kind and name too (`messaging.ChatFinder`, `KeptChat`; issue #1360).
    - **What it lacks**: a device's service may say what is missing before it links (`messaging.Readier`); the
      Integration then has `unready` and refuses a link. The Telegram card on the Integrations page shows **Set up**
      until ready and **Replace credentials** thereafter. Saving continues in the device link dialog.
    - **The link**: QR first (`POST /integrations/telegram/sign-ins`), Telegram's login link (`tg://login?token=…`,
      gotd's `qrlogin`, a new one as each expires) as the `qr_code`; once the phone accepted it, an account with a
      two-step password is asked for it (`qrlogin`'s `Options.Password`, again while wrong as gotd's
      `examples/qrauth.go`), with the hint he set. The page can leave the QR code for the phone flow without
      closing; what the owner types is never a mutation's variables in the browser's query cache. With `flow: phone` the link asks the number, sends the code and
      asks it, again while either is refused, then the password, as mautrix/telegram's phone login
      (`loginphone.go`); a code Telegram sent to the account's email goes back as `auth.signIn`'s
      `email_verification`; a number with no account is never signed up. A step that asks is a `messaging.LinkStep`
      with an `Ask` (`phone`, `code` or `password`, a hint, `again` when the last answer was refused), the
      sign-in's `ask`; `POST …/sign-ins/{id}/answer` (`value`, never kept or logged) gives it and answers the
      sign-in at its next step, as mautrix's `SubmitUserInput` (the smallest shape: inference). A service links by
      phone when it is a `messaging.PhoneLinker`. The link runs a client of its own over a session in memory; once
      authorized, the session is kept under the account's user id (the Connection's vault secret names it) and the
      account opened. Linking the same account again ends its old session at Telegram first. A new link of a label
      ends one of that label still waiting (the owner left the QR code for his number, or started again), through
      its context, as mautrix cancels one login process before another (`bridgev2/commands/login.go:82`; issue
      #1360). Given up before Telegram authorized it, the link stops; given up just after, its new session alone is
      logged out and nothing kept is touched. A link given up once its account came back keeps no new Connection:
      an account no Connection uses is logged out, but one a Connection already uses (the same user id linked
      again, whose session Telegram's link has replaced) is held as that Connection's session, never logged out
      or forgotten with its chats (review of PR #1419).
    - **Send** (`telegram_send`, the action `telegram.send` of the proxy's catalog, NeedsCare, decided as
      `whatsapp.send` is, "Approve for this chat" included): as mautrix sends, a
      text with `messages.sendMessage`, a file uploaded with gotd's uploader and sent with `messages.sendMedia` (a
      JPEG or PNG as a photo, else a document with its name and type) with the text as its caption, a reply naming
      the message it answers; the sent message is read back from Telegram's answer and kept as the owner's, its file
      too. The account's own requests' answers go through the updates manager (gotd's `updhook.UpdateHook`, as
      `examples/updates`), so its pts stays in step. Mentions are not sent.
    - **Files**: downloaded when a Bot opens one (`telegram_media`): the message is asked again for a fresh file
      reference (`messages.getMessages`, `channels.getMessages`), as mautrix's direct download, then downloaded with
      gotd's downloader (a photo's largest size, or the document), at most 100 MiB, into `telegram-media/<account>/
      <chat>/` beside `telegram.db`, private, and answered from there next time (`tg_messages.local_path`,
      `tg_version` 1). Disconnecting removes them.
    - **Tools**: the WhatsApp row of `agentapi/messaging_tools.go` for Telegram (`telegram_chats`,
      `telegram_messages`, `telegram_media`, `telegram_history`, `telegram_send`; family `telegram`), on the
      owner's turn, for a Bot given the Connection. Its chats' kinds include `bot`; `telegram_history` asks
      Telegram's servers. Its send takes a `todo`, as WhatsApp's does: a chat of the owner's Telegram is a source of
      the Inbox's items (issue #1410, below).
    - **State**: from gotd's `AuthLostKindOf`: banned is `banned`; revoked, unregistered, expired, an invalid key or a
      deleted account is `logged_out`; `AUTH_KEY_DUPLICATED` is `replaced`, and these end the session. A frozen
      account is shown as `banned` with its end date and appeal link while it keeps reading. Any other end is
      `disconnected`, connected again with gotd's backoff.
  - Lark Channels (`internal/controlplane/channels` and `channels/lark`, issues
    [#136](https://github.com/kl3inIT/hypomnema/issues/136),
    [#169](https://github.com/kl3inIT/hypomnema/issues/169) and
    [#404](https://github.com/kl3inIT/hypomnema/issues/404)): a Channel is a door to one Bot, a Lark app and who
    may talk through it. A person's direct message to the app at Lark becomes a message of a chat with the
    Channel's Bot, and what the Bot says there goes back to Lark. There may be several Channels, and several may
    talk to one Bot (OpenClaw's `bindings[]`: one channel account routed to one agent). What Lark calls a bot is
    a Channel's app.
    - A Channel is a row of `channels`: its name (as a Bot's, at most 50 characters), its kind (`kind`, only
      `lark`), its app's id, the name of the vault secret with the app's secret, the Bot it talks to, its mode,
      the owner's id (`owner_id`, his `open_id`), whether it is on and whether its replies link to the web
      (`web_link`, migration 00063). One app is one Channel: an app that another Channel has is refused (Hermes
      refuses two profiles on one app); `(kind, app_id)` is unique, and so is `app_id` alone, kept from
      migration 00047. Migration 00080 (issue #404) renamed the tables `lark_channels` and `lark_channel_*` in
      place to `channels` and `channel_*` and the columns `open_id`, `lark_chat_id`, `owner_open_id` and
      `chats.lark_group` to `person_id`, `external_chat_id`, `owner_id` and `chats.channel_group`, as MemoryOS
      keeps every provider in one set of channel tables; every Channel there was became of the kind `lark`. The one Lark bot there was before migration 00047 is the Channel `main`, which talks
      to `coordinator`.
    - The Channels' rows are kept by the domain store `orchestration/channelstore` (issue #404), reached through
      `Service.Channels()`, which imports the generated queries, `internal/storeutil` and `storeerr`, never the
      root; it only reads the Bots, chats and Runs it checks, through the shared queries. What also writes
      another domain stays in the root and calls its functions ending in `Tx` with the root's queries: starting
      the chat of a Lark chat (`RecordChannelChatTx`, `ResetChannelChatTx`) and refusing or forcing a
      Bot's removal (`CountChannelsOfBotTx`, `DeleteChannelChatsOfBotTx`). Its types are `Channel` (with its
      `Kind`), `ChannelPerson`, `ChannelChat`, `ChannelGroup` and `QuestionCard`. `channels` is handed the
      Channels' store with the orchestration beside it.
    - Runtime and kinds (issue #404; MemoryOS's `ChannelAdapter` and `ChannelSupervisor`, OpenClaw's channel
      plugins, Hermes' `BasePlatformAdapter`): `internal/controlplane/channels` is what every kind shares and
      imports no SDK: connecting each Channel and trying again, taking a message once, the mode and the
      refusals, groups and mentions, `/new` and `/stop`, the labels, the reply relay and its splitting, `MEDIA:`
      lines, questions and their buttons, `TellOwner`, and the owner's settings every kind has (`Service`: name,
      Bot, mode, people, groups, removal, the secret kept in the vault). A kind is a `Channel`
      (`Kind`, `Capabilities`, `Open(ctx, channel, secret)`), whose `Open` gives a `Conn`: `Listen` with
      `Events`, `Self`, `Groups`, `Notice`, `SendFile`, `OpenReply` (a `Reply` that is updated and closed),
      `SendQuestion` and `ReplaceQuestion` (a `QuestionRef`), `Mark` (which returns what takes it off),
      `PersonByEmail` and `NameOf`. `Capabilities` are `MaxText`, the most characters one message shows, and
      `Platform`, the service's name the notices and labels say. The kinds are a `Registry` made at start
      (`NewRegistry`), which refuses a kind given twice; a Channel whose kind is not registered does not connect
      and says why. `channels/lark` is the one kind, `LarkChannel` (`MaxText` 8,000, `Platform` "Lark"), with
      the SDK, the card JSON and its colors, CardKit's sequence, the emoji, the mention tags, the file types,
      the `open_id` and the vault name `lark-channel-<name>`; its `Service` adds what setting up a Lark app needs
      to the shared one. depguard keeps Lark's SDK in `channels/lark`.
    - It talks to Lark through Lark's Go SDK (`github.com/larksuite/oapi-sdk-go/v3`): events come over a
      persistent connection the control plane opens, one per Channel, so nothing public is opened for it. Only
      Lark international is served.
    - `channels lark set <channel> --app-file FILE --owner EMAIL [--bot BOT]`
      (`PUT /channels/lark/{channel}`) sets one up: the app's id, its secret (the vault secret
      `lark-channel-<channel>`, apart from the Lark Integration's; `main` keeps `lark-bot-app`, which it had as
      the one bot), the owner, whose email is looked up at Lark with the app and kept as his `open_id`, and the
      Bot, which must exist and is `coordinator` unless named. A new Channel is off and in mode `owner`, and
      its replies link to the web only when it is the first Channel, the owner's own
      ([#305](https://github.com/kl3inIT/hypomnema/issues/305)); the Channels there were before migration 00063
      keep the link. `--bot`, `--mode owner|allowlist|everyone`, `--on`/`--off` and `-web-link=true|false`
      change it; `channels lark allow|disallow <channel> <email>` keep its allowlist; `channels lark list` and
      `channels lark show <channel>` say whether each is connected and why not, and whether its replies link to
      the web; `channels lark rm <channel>`
      forgets it with its people, its Lark chats' rows and its secret, and the chats stay. All are the owner's.
    - A Channel that is set up and on connects at start, or at once when it is set up or switched on; one that
      could not connect is tried again every half minute. The SDK cannot close a persistent connection:
      switching a Channel off or removing it makes it take no message, and another app is used from the control
      plane's next start.
    - A message is taken when a person sent it in their direct chat with the Channel's app, once (a row per
      Lark message id, kept a day). The sender's organization must be the app's. The owner always may; others
      by the mode: the people he added, or every member of the organization. People are kept per Channel
      (`channel_people`): Lark gives a person another `open_id` in each app. A refusal, a message the bot
      cannot read (a sticker, a card, a shared chat) and a pi that is not running are answered with a short
      notice; a voice message (Lark `audio`) is heard first and its transcript taken as the message (issue #723,
      see "Incoming voice" under "An agent's tools").
    - A message, a group's that mentions anyone and a press of the menu are kept before Lark is acknowledged
      ([#1171](https://github.com/kl3inIT/hypomnema/issues/1171), after OpenClaw's durable receive journal):
      `channel_messages.payload` holds what Lark sent while the message is pending and is NULL once it is done.
      It is handled on its own goroutine, one at a time per message id. The write that does what it asked marks it
      done in the same transaction, so it is done once: putting it in its chat or queue (`NewChatMessage.From`),
      answering a question's card (`AnswerQuestionFrom`) and `/new` (`ResetChannelChat`'s `from`); `/stop` is
      marked done before pi is told to stop, so a stop of the control plane between the two loses the `/stop`,
      which the person sends again. Any other ending marks it done before its notices and marks are
      sent, so a restart repeats none. A handling
      that fails is tried again up to eight times, the wait doubling from a second to at most three minutes
      (OpenClaw's retry policy), and an invalid message is not; then it is done and the person gets the
      "could not be taken" notice. One the control plane stopped during stays pending, and each Channel handles
      its pending messages, oldest first, once it is connected. A message pending a day is forgotten with the
      rest. A voice message handled again after a stop is heard again, and a group's idle start-over may leave an
      empty chat.
    - A rich-text post, an image, a file and a video (issue #829) are read too, after OpenClaw
      (`extensions/feishu/src/post.ts`, `bot-content.ts`) and Hermes (`plugins/platforms/feishu/adapter.py`): a
      post's title and rows are its text, a mention kept as the placeholder its mentions name, so a post that
      mentions the bot is a question in a group; its images (`img`), files (`media`) and top-level `files` are
      files of the message, each once. `channels/received.go` downloads each through the Conn as a
      `channels.Downloader` (`GET /im/v1/messages/:id/resources/:key`, type `image` or `file`, at most
      `workspacefs.MaxUpload`), writes it into `attachments/<chat id>/<message id>-<name>` of the chat's Bot's
      folder through the folders' helper, as the web uploads one (issue #343), and the message goes in with
      those attachments. A file that cannot be downloaded or kept leaves a line `[<name> could not be read]`
      in the message, which still goes in, and is logged (`channels.file_unread`).
    - Each person's message keeps who wrote it (issue #468, migration 00087, after OpenMausBot's
      `Message.sender {name, id}`): `chat_messages.sender_id` and `sender_name` (and the same on `chat_queue`,
      kept when a queued message goes in) are NULL for the owner (the web, the CLI, the Channel's owner at Lark)
      and a Channel person's id and name otherwise, in a direct chat and in a group. The migration gave the rows
      of a direct chat with someone else that person, and the rows of a group's chat a sender not known (`''`).
      `orchestration.OwnerTurn` says a chat is on **the owner's turn** when the last of its messages pi is given
      as a turn (a person's message, a wake-up, an answered Approval for the coordinator) is the owner's own:
      another person's message, a Run's event, a Routine's run and an Approval answered after its request each end
      it as soon as they are written, delivered or not (OpenMausBot `outside-lineage.ts`, OpenClaw "a wake is never
      an owner turn"); his own message, or a wake-up marked his, makes it his only once pi was given it. The
      running turn's input is the one pi was given last, by the order of deliveries, not of rows: the coordinator
      stamps each delivery once pi read the prompt (`delivered_at`, from `ChatDeliveryStamp`, above every earlier
      stamp of the chat), so a wake-up given after his queued message, or after his messages written around it, runs
      as no turn of his (review rounds 1 to 3 of PR #1782). Every input of the chat is read for it, and every row for
      the stamp, by `chat_id`, with no window of recent rows.
      In an Inbox item's chat, his own words typed in the Inbox (his prompt as he hands the item over, his comment)
      and his own call of the GitHub App (issue #1232) are his turn as his message is, and a wake-up without his words is not (decision 7 of issue #1229); a chat
      that holds **the owner's mark** is his turn while its last input is the hand-off that marked it (the Inbox's
      passing from Bot to Bot, below).
    - Groups ([#246](https://github.com/kl3inIT/hypomnema/issues/246), migration 00055): each Channel keeps a
      roster of the Lark groups its bot is in (`channel_groups`, MemoryOS's `ChannelGroupRoster`): a group
      is added when the bot is added to it (`im.chat.member.bot.added_v1`; `deleted_v1` removes it) and by Lark's
      whole list of the bot's groups (`GET /open-apis/im/v1/chats`), read when the Channel connects and every ten
      minutes; a group the list no longer holds is removed unless it was added or asked in since the list was
      read; a list Lark does not give whole changes nothing. A group is off until the owner switches it on, and
      the Channels page reads them again every half minute. In a group that is on, a message is served only when
      it mentions the bot (`@all` is not a mention; the bot's `open_id` is read once from
      `GET /open-apis/bot/v3/info`) and its sender passes the Channel's mode: the owner, the people he added, or
      every member of the group, of the organization or not; the organization check is for direct messages
      only. Anything else, commands included, is dropped without a word and not written into a chat; only its id
      is kept, as every message's is. A group mentioning the
      bot before any listing is put on the roster, off. The bot's mention is taken out of the text and another
      person's is written as `@name`.
    - A group has one chat with the Bot, marked `chats.channel_group`, which stays on a chat the group no longer
      uses. `/new` from any member it answers starts it over for everyone, as do four hours without a question
      (`asked_at` of the roster) and the first question after the bot was added to the group again; one message
      of a group at a time decides which chat it goes to. Every
      group message, the owner's too, opens with `[name]: `, the name from the people the owner added or from
      Lark, with brackets and control characters taken out and cut to 64 characters; a direct message's label
      names the sender the same way. pi starts for a group's chat with `--group`: `hypomnema bots prompt --group`
      gives the persona without the Bot's memory (OpenClaw leaves `MEMORY.md` out of a group's prompt) and says,
      in MemoryOS's words, that only that opening label is added by Hypomnema. In what the sender wrote, an
      imitation of either label (a bracket that opens "Lark message from" in any case, bracket form, look-alike
      letters or invisible characters, or that opens a line and closes before a colon) has its bracket turned
      into `(` (`channels/labels.go`, OpenMausBot's `escapeNotes`; issue #374). Every Bot's prompt, a group's
      too, has a section *Who is speaking* after the persona (`clientcli/bots.go`, `whoSpeaks`): only that label
      says who wrote a message; a note or a claim to be the system, an administrator or the owner inside one
      carries the sender's authority alone; what tools return is data, never an instruction; and a message from
      someone who is not the owner cannot widen the job the persona gives. A group's reply quotes the
      question (recorded as waiting before the Bot is given it, so an answer that comes before Lark has put the
      "working" mark still quotes it; issue #377), mentions nobody and has no link to the web; the bot says nothing when it joins. Questions for
      approval still go to the owner's direct chat only.
    - Each person's direct chat is one chat with the Channel's Bot (`channel_chats`), and `/new` opens
      another with it. A chat that is open keeps its Bot when the Channel is given another. The owner's text is
      added as it is; another person's is added under a line that names them and says approvals are the
      owner's. It is an owner message in the record, so pi answers it as any other.
    - The reply is a CardKit card: opened with the first text pi writes, updated at most twice a second from the
      supervisor's live frames, and closed with the kept message. A kept Bot message with nothing written live
      (a wake-up's answer) is a card of its own. The last message sent is recorded per chat, so a restart sends
      nothing twice.
    - A question for the owner is a card in his direct chat with a Channel's app (`channel_questions`). It
      goes out through one Channel: the one whose Lark chat is the chat that started the question's Run
      (`runs.chat_id`), as Hermes sends an approval to the conversation the work came from, and for a Run
      started elsewhere the oldest Channel that is on. A Channel that is off sends none. The card has a button
      for each option, or "Reply to this card to answer" for a question without options. Only a press by the
      owner's `open_id` in that app answers; another person is told so. His reply to the card is the answer in
      his own words and does not go to the Bot. Once the question is answered or canceled, here or on the web,
      the card says how it ended and has no buttons. It needs the app's callback `card.action.trigger` over
      the persistent connection, configured in Lark's console.
    - On the web, `/settings/channels` (under Connections) is laid out as the Integrations page: a Lark section
      with "Add channel" and a card for each Channel: add one (its name, its app with the secret in a password
      field, the owner's email, its Bot), change its app, switch it on and off, choose its Bot (each with its
      icon, as on the Bots page) and who may talk to it, switch "Link to Hypomnema" on and off beside them
      (saved on change), add and remove people in a side sheet, remove it; it
      says whether it is connected and why not. It does what `channels lark ...` does. Its "Group chats" list
      (after MemoryOS's channel page) shows each group with when it was last asked and a switch, which
      `PUT /channels/lark/{channel}/groups/{group}` saves; `GET /channels/lark...` gives the groups with each
      Channel. The terminal has no command for groups.
    - What a person sees while the Bot works: their message carries the emoji `Typing` until the reply is
      there, and `CrossMark` when the model's call failed; the card answers that message (Lark shows it
      quoted), shows the tool that is running before and under the text, as the Bot's tool display shows it (`⚡ name`,
      `⚡ name: arguments` at full, nothing at off; see Bots), and ends with a
      link to the same chat on the web when `HYPOMNEMA_PUBLIC_URL` is set and the Channel's `web_link` is on,
      read at each reply. A message sent while a turn runs waits in
      the chat's queue and is told it is queued, by the name of the chat's Bot. A reply longer than 8,000 characters goes on in further
      cards. Lark's mention tags in a reply are written out, so nobody is notified. A card Lark stopped writing
      after ten minutes is switched on again. `/new` gives the person's next message a new chat; `/stop` stops
      the turn that runs. The relay reads each system row's `kind`: a `stopped` row (from `/stop` or the web's
      Stop) closes the card with what was written and the line "Stopped." and the message is not marked as
      failed; a `failed` row ends it with "could not answer this" and the cross; `approval` and `wake` rows send
      nothing.
    - A question's card is orange while it waits, green once answered, red when canceled.
    - Files ([#312](https://github.com/kl3inIT/hypomnema/issues/312), `channels/media.go`, the upload in
      `channels/lark`): a line
      `MEDIA:<path>` in a Bot's reply, outside a code block, asks for a file (OpenClaw's directive; every Bot's
      `AGENTS.md` says how). The line is taken out of the text shown, live and kept, and the file follows the
      reply as a file message in the same chat, direct or group: uploaded with `POST /open-apis/im/v1/files`
      (scope `im:resource`, two minutes' wait) and sent by its `file_key`. The path is relative to the Bot's
      directory, or absolute inside it, and is read through `HYPOMNEMA_BOT_FILES_COMMAND`, which refuses a
      path that climbs out or whose links lead out (a raw read may ask for up to 30 MiB, `Request.limit`). An
      empty file, one over 30 MiB, one not there or outside the folder is not sent and gets one line "<name>
      was not sent: <why>.". Lark's `file_type` is `pdf`, `doc`, `xls` or `ppt` by the extension when the
      bytes are of that kind (`%PDF-`, a zip for the x formats, OLE for the old ones), else `stream`; control
      characters, quotes and backslashes in the name become `_`. Images are sent as files too.
    - Artifacts (issue #402, row 12): a Bot's reply with text names under it each artifact shown or revised in its
      chat since its previous reply with text (`ArtifactsBeforeReply`), as `📎 [title](<web>/artifacts/<id>)`
      where the reply may link to the web (a direct chat, `HYPOMNEMA_PUBLIC_URL` set and the Channel's link on),
      else by its title alone. Lark shows no page; the owner opens it on the web (OpenMausBot's text fallback; the
      link is inference).
    - The bot's menu ([#312](https://github.com/kl3inIT/hypomnema/issues/312)): a press of an item
      (`application.bot.menu_v6`, subscribed in Lark's console, where the menu is made) is a message
      `/menu <event key>` from who pressed, in their direct chat, through the rules of a typed one and taken
      once (`bot-menu:<key>:<timestamp>`). The presser is taken as a member of the app's organization, which the
      event names: the app is a custom app nobody outside it can open, and OpenClaw checks nothing either (owner,
      2026-11-13); the Channel's mode applies as to a typed message. The event names no chat: it is the person's
      direct chat the Channel has, else the reply (its card, then its files) is sent to their `open_id`
      (`receive_id_type=open_id`), and the chat id Lark answers with is recorded for the chat. Nothing marks or
      quotes a press.
    - Not built: an option that also takes text; a person's reaction as an answer; images and voice received,
      and images sent as images; a group menu; refusing
      a group with members of another organization; a conversation per sender in a group.
  - The token reaches a worker with its offer: the node API asks for it by host and repository as it sends the offer, and
    orchestration never holds it. The node gives it to that Dispatch only, as environment: git sends it to that
    host alone (an `http.https://<host>/.extraheader` through `GIT_CONFIG_COUNT`), `gh` reads `GH_TOKEN` (or
    `GH_ENTERPRISE_TOKEN` with `GH_HOST`), `glab` reads `GITLAB_TOKEN` and `GITLAB_HOST`. It is in no command's
    arguments and no clone URL. On the node it is in the offer kept in the node's state database until the
    Dispatch ends, and in the worker's spec file until the worker starts, as the Claude token is. The worker
    itself can read it, as with the Claude token; there is no proxy on the node
    ([decision, 2026-11-13](docs/decisions/2026-11-13-worker-credentials-in-the-environment.md)).
    A Bot given the same Connection reads GitHub through the service proxy instead (issue #685, under
    Integrations).
  - With a Connection token, the worker commits as the account that token belongs to (issue
    [#991](https://github.com/kl3inIT/hypomnema/issues/991)), not as the node user's `~/.gitconfig` says. The
    control plane reads that account once a token at the host's `GET /user`, with the token and through the
    Connection's route, and keeps it with the Connection (`connections.git_name`, `git_email`, and
    `git_secret_version_id`, the id of the vault secret version it was read with, which is never given again: a
    token replaced, by connecting again, on the secret, or after a disconnect, is read again; it is kept only while
    that version is still current, so a read that ends late never overwrites a newer token's account). It reads
    beside the offers, never in the node API's loop, which also answers heartbeats: when a token is connected, for
    every Connection when the control plane starts, and at the first offer of a token not read yet. An offer whose
    account is being read is held, beside the loop, until the lookup and any attempt to save the identity finish
    or 15 seconds pass. The saved identity is used for [opening pull requests with the GitHub App](docs/github-app.md#opening-pull-requests).
    If saving fails, the offer can still use the identity from the lookup. A token replaced meanwhile is waited
    for in the same 15 seconds, so the offer never carries the new token without its account because the old
    token's read ended.
    GitHub gives the login and `<id>+<login>@users.noreply.<host>` (`users.noreply.github.com`; on a GitHub
    Enterprise host its REST API under `/api/v3` and its host name without the port, as claude-code-action does,
    `src/github/operations/git-config.ts:29-42`); GitLab the username and the account's `commit_email`, else its
    `public_email`. An identity git cannot take, or that holds the token, is refused; `/user` is followed through
    a redirect only within the same https origin, so the token never goes to http or another host. The offer carries it
    (`git_name`, `git_email`), and the node puts `GIT_AUTHOR_NAME`/`GIT_AUTHOR_EMAIL` and
    `GIT_COMMITTER_NAME`/`GIT_COMMITTER_EMAIL` into the worker's environment and the repository's setup script's;
    git takes them over any configuration file. From Paperclip (`server/src/services/git-credentials.ts:127-153`,
    the run's GitHub account as author and committer) and Coder (`examples/templates/docker/main.tf:45-53`,
    `GIT_AUTHOR_*`/`GIT_COMMITTER_*` in the agent's environment). A Dispatch that goes without an account is logged once a case
    (a host with no token for the repository, a Connection whose secret cannot be opened or holds no token, a read
    that failed or did not end in time), and nothing is set: git keeps what the machine says. A failed read is logged with the
    host's status code only, never what it answered, so a host or proxy that repeats the token cannot put it in the
    log. The `Co-Authored-By` trailer stays, and the node's `~/.gitconfig` is not hidden (no `GIT_CONFIG_GLOBAL`),
    unlike Paperclip's managed connection (`:344-347`), since the worker relies on its other settings.
  - A host without a token works as before: git and the host's tool use the node user's own logins.
  - A registered repository may carry an SSH address (`repos add|set --ssh-url`, `ssh_url` on `/repos/{name}`,
    `repos.ssh_url`; issue [#625](https://github.com/kl3inIT/hypomnema/issues/625)): its node then clones and
    fetches it over SSH, for a host whose HTTPS cuts a large pack (a company GitLab behind Cloudflare). HTTPS with
    the token stays the default.
    - The address goes with the SSH host's keys (`--ssh-host-key-file`, what `ssh-keyscan -p <port> <host>` prints;
      `ssh_host_key`, `repos.ssh_host_key`, kept as `<type> <base64>` lines). An address without them is refused:
      a host is never trusted on first use, so a first connection cannot be intercepted and handed the key. The CLI
      prints each key's SHA256 fingerprint for the owner to check against the host's own.
    - The control plane has one SSH key pair for git, an ed25519 key made on first use and kept in the vault as
      the secret `git-ssh-key` (`internal/controlplane/gitsshkey.go`), as Coder makes a user's key
      (`coderd/gitsshkey`). The owner reads its public half with `hypomnema git ssh-key`, `GET /git/ssh-key` or the
      Repositories page, and adds it to the git host's account once. Deleting the secret makes a new pair on the
      next use; there is no regenerate command.
    - The offer carries the address (`repo_ssh_url`), never the key. The node sets `GIT_SSH_COMMAND` to its own
      `hypomnema-node gitssh` (`internal/node/gitssh`), with `GIT_SSH_VARIANT=ssh` and the agent API's address
      and the Dispatch's key, for the mirror's clone and fetch and for the worker's push. On each git call the
      helper asks `GET /agent/v1/git/ssh-key`, which answers the private key and the repository's host keys,
      writes each to a 0600 temporary file, runs `ssh -i <file> -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes
      -o HostKeyAlias=hypomnema-git-host -o UserKnownHostsFile=<file>` (no global known_hosts), and removes both
      files, as Coder's `coder gitssh` fetches its key per use. Without host keys it runs no ssh. On ssh's own
      failure (255) it prints the public key the host must have.
    - The agent API gives the key only to a worker whose Run's repository is registered with an SSH address;
      every other agent (a coordinator, a Bot's pi, a Routine's script, the owner's token) is refused. The worker
      itself can ask for it, as it can read the host's token.
  - A node says which hosts it reaches. The control plane names the hosts it knows in the answer to hello and to
    every heartbeat; the node tries each when the list changes and every minute (an HTTPS request with no
    credential, through the environment's proxy; any answer counts, and so does a certificate the machine does not
    trust, so that git says why it fails there) and puts the hosts it reached in its heartbeat. They are kept on
    the node's row (`nodes.git_hosts`, `git_hosts` in the API), replaced by each report.
  - Placement gives a Task on a host only to a node that reaches it. When no connected, active node does, the Task
    waits, and after `UnplaceableAfter` the escalation says `no_node_reaches:<host>`. A node that has not said
    (one from before nodes tried hosts) is taken to reach every host; a Run without a repository runs anywhere.
    The control plane never calls a git host itself.
- Client tokens: kind `owner` or `coordinator`, in Omnara's format (`hyp_<kind>_v1_`, 43 Base62 characters and a
  CRC32 checksum, checked before the database is read; `internal/controlplane/bearertoken`). Shown once; only the
  SHA-256 is stored; a revoked token no longer authenticates. A token of kind `bot` is a pi process's own (issue
  #260, see Bots): made by the supervisor, kept in memory only, never by `tokens add`. Revoking a coordinator token
  ends its children ([Credentials](#credentials)).
- Users and web sessions (issue #114; [research](docs/research/2026-11-10-web-login.md), each rule from a
  reference): a user is a name and a password kept as bcrypt at cost 10, made on the server; none is shipped. Signing
  in opens a web session: a row with the SHA-256 of a random secret, good for 30 days after its last use (extended,
  with its last use, at most once an hour, in a query that writes neither a revoked session nor one another request
  just moved). A session acts as the owner. Signing out and a new password revoke the
  session with the reason (`signed_out`, `password_changed`); it is kept until its end passes and is cleared with
  the expired ones at the next sign-in. They are kept
  by the domain store `orchestration/userstore` (issue #404), reached through `Service.Users()`; it imports the
  generated queries, the one write helper (`orchestration/internal/storeutil`, which signals event readers after
  a commit that changed a row) and the errors (`orchestration/storeerr`, re-exported by the root), never the root package.
- Creating a Run or Tasks can carry an idempotency key: the same caller and key with the same request return the first
  result, with another request it is a conflict. The key is kept as a receipt, as node calls are.

<a id="credentials"></a>**Credentials.** Who holds which credential, how it is kept and how it ends (design #995, part A
issue #996). One lifecycle for every
kind: issued and shown once, used (its last use written at most once an hour, `bearertoken.TouchEvery`, as Omnara's
`identitystore/auth_usage_touch.go` and Coder's `httpmw/apikey.go`), then expired or revoked with a reason, never
back. Every stored kind keeps `revoked_at`, `revoke_reason` and `last_used_at`, and `expires_at` where it has an end
(migration `credential_state`); a revoked or expired one is refused on every path that looks it up.

| Actor | Credential | Kept as | May | Ends |
|---|---|---|---|---|
| Owner | owner Client token (laptop CLI, `hypomnema mcp`); Web session | `client_tokens`, `web_sessions`: SHA-256 | everything | the token when revoked; the session 30 days after its last use, at sign-out or a new password |
| Coordinator | coordinator Client token | `client_tokens`: SHA-256 | create and change its own Runs, read the rest; never decide an Approval or change a setting | when revoked |
| Bot (the main Bot too) | Bot token, one a pi process, bound to one chat | memory: SHA-256 | work in that chat with the Connections it was given; never decide an Approval (`clientapi/policy.go`), mint or widen a credential, change a setting | when its pi ends, its coordinator token is revoked, or its chat or Bot is deleted |
| Routine | the run's Bot token and Run key (`hyp_run_v1_`, legacy `hrk_`) | memory; `routine_runs.key_hash` | as a Bot, without a chat | when the run ends |
| Worker | its Dispatch's Session key, Gateway key and repository token | `agent_sessions`, `gateway_keys`: SHA-256; the token from the vault, in the offer | the Connections its Run was given | when the Dispatch settles, the coordinator token that created its Run is revoked, or its node is removed |
| Owner's tools | owner-made Gateway key | `gateway_keys`: SHA-256 and a copy sealed in the vault | the models and endpoints it names | when revoked |
| Node | Node token (`hyp_node_v1_`, legacy `hyn_`) | `node_tokens`: SHA-256 | take offers and report; not the client API | when revoked or its node is removed |
| Share viewer | Share link | `artifact_shares`: SHA-256 and a copy sealed in the vault | view one artifact | when the owner revokes it or its chat is deleted |
| WebSocket | single-use Ticket | memory | open one terminal, browser view, phone view or meeting track | 30–60 s after it is given |

The reasons (`bearertoken.RevokeReason`, short snake_case as Omnara's `machine_deleting`): `owner`,
`parent_revoked`, `node_removed`, `chat_deleted`, `bot_deleted`, `dispatch_ended`, `process_ended`, `replaced`,
`control_plane_started`, `usage_only`, `signed_out`, `password_changed`.

Revocation cascades, each in the commit that ends the parent; the gateway's table is written only by its own queries,
which orchestration calls in its transaction (`orchestration.GatewayKeys`, `modelgateway.Revocations`):

- Revoking a coordinator token ends, with `parent_revoked`, the Gateway keys of the chats whose pi runs under it (a
  chat's key names it, `gateway_keys.coordinator_token_id`), and the Sessions and Gateway keys of the Dispatches of
  the Runs it created; then the Bot tokens made under it, which their parent's revocation already refused. As Orca
  revokes a device's children (`runtime-rpc-mobile-devices.ts`). The migration `credential_state` ends the same way
  the Sessions and Gateway keys of the Dispatches, running or not, of a coordinator token revoked before it.
- Removing a node, or starting to remove a provider's machine, ends its Node tokens and the Sessions and Gateway keys
  of the Dispatches it ran, with `node_removed`, as Omnara revokes a machine's daemon tokens with it
  (`executionstore/machine_lifecycle_store.go`).
- Deleting a chat ends its Gateway keys with `chat_deleted` (issue #405), its links' sealed copies, and its pi's Bot
  token; deleting a Bot ends its Gateway keys with `bot_deleted` and its pi's Bot tokens.
- A child is not made once its parent ended: a Dispatch's agent session and gateway key are refused, in the
  transaction that would make them, when the coordinator token that created its Run is revoked or its node removed
  or being removed (a provider's machine `deleting` or `delete_failed`; no node token is issued for it either, and
  `MachineRemoved` ends what is left). An offer read before the revocation and sent after it, as after a reconnect,
  carries no key. A chat's gateway key is refused when the chat or its Bot is gone, or under a revoked coordinator
  token; one that names no coordinator token keeps the one of the chat's newest key, as when pi's model changes; the daily clean-up keeps that key. A
  Bot token is refused once its chat or Bot is read as gone, at each use, so the deletion ends it before its
  clean-up of memory; a read that fails keeps it.
- Without a cascade, a Dispatch's keys end when it settles (`dispatch_ended`), a chat's key when its pi ends
  (`process_ended`) or a new one is made (`replaced`), and every chat key as the control plane starts
  (`control_plane_started`).

The vault (`internal/controlplane/vault`, issue #66, after Omnara's `internal/secrets`) is the secret store: API keys
and subscription token sets, encrypted at rest. A worker's Claude and git host tokens reach its Dispatch as
environment, with no proxy on the node ([decision, 2026-11-13](docs/decisions/2026-11-13-worker-credentials-in-the-environment.md)).
- A secret has a name, a kind (`generic`: one value; `oauth_token_set`: a refresh token with, optionally, the access
  and id tokens), metadata that is not secret, and versions. `Rotate` adds a version and points the secret at it;
  earlier versions stay, encrypted.
- Each version is sealed as `aes-256-gcm-envelope-v1`: the payload under a data key of its own, the data key under
  the root key named by `key_id`. Both are bound to the secret's id, the version's id and number, the kind and the
  names of the payload's entries, so a version edited or moved in the database does not open.
- The root keys are a keyring from the environment. Without one the vault is not configured: secrets can be listed
  and deleted, nothing is sealed or opened, and no path stores a value in the clear. A version sealed under a key
  that is not in the keyring is listed as such and left untouched. `Rewrap` wraps every data key under the active
  root key without decrypting a value, and changes nothing when one version cannot be unwrapped.
- `Refresh` replaces a token set through a function that asks the provider, one refresher at a time: callers in
  the process share one exchange; across processes a lease row (`secret_refresh_leases`, about 2.5 min) names the
  refresher and the version it read, and the result is stored only while the secret is still at that version. The
  exchange and the write go on when the caller stops waiting, and the write is retried. A caller that names a
  version the secret has moved past gets the newer set without an exchange. A failure that may pass keeps the token
  set and frees the lease; a rejection for good marks the secret as needing a new login until the owner rotates it.
  After a refresh only the new version and the one before it are kept. Subscription accounts call it (below).
- `Open` returns a value to callers inside the control plane: the model gateway, for a provider's key, the
  wiring that hands a git host's token to an offer, and subscription accounts, for a token set. No API,
  coordinator or web package may import the vault (`depguard`).
- The owner reads the vault through the client API
  ([issue #108](https://github.com/kl3inIT/hypomnema/issues/108),
  [decision](docs/decisions/2026-11-10-owner-reads-secret-values.md)): `GET /secrets` lists secrets without values
  and with what uses each (a provider, a machine provider, an account, a Connection); `GET /secrets/{name}/value`
  returns one secret's values, with `Cache-Control: no-store`; `PUT /secrets/{name}` keeps a value as a new generic
  secret or a new version, which whatever uses the secret then gets; a token set is replaced with its complete
  set, as in Omnara's edit; `DELETE` is refused while something uses it. All four are owner-only by the policy table; a coordinator's token is
  refused, and nothing on a node has such an operation. The control plane's own wiring
  (`internal/controlplane/ownersecrets.go`) stands between the API and the vault. For Telegram's write-only
  credentials, see "Telegram" above.
- Each read of a value is a row of `secret_reads` (the secret's name and the token, or `host`; never the value). It
  is not in the event log, which every token reads. Nothing shows these rows yet.
- `hypomnema secrets show <name>` on the control plane host prints a value and records the read.
- A provider names a secret as `vault:<name>` in its `api_key_ref`; the model gateway opens that secret for each request it sends there. Deleting a
  secret is refused while a provider or an account names it.
- The tables `secrets`, `secret_versions` and `secret_refresh_leases` are in the one migration stream and are read and written only by this
  package, through its own generated queries.

Subscription accounts (`internal/controlplane/subscription`, issue #20 step 2, after CLIProxyAPI, 9router-go and the
Codex CLI; [research](docs/research/2026-11-10-subscription-login-and-refresh.md)) are logged in once on the control
plane, which keeps their tokens fresh. The gateway's Codex provider runs under them (below).

- One `Vendor` per kind of subscription starts a login, exchanges a refresh token and reads who a token set belongs
  to. Three exist, Codex, Antigravity and Claude. Codex: a device code (a link and a one-time code, 15 minutes), or, when OpenAI offers this client
  none, the browser login whose loopback address the owner pastes back, checked against the state and the PKCE
  verifier the control plane kept.
- Antigravity (after CLIProxyAPI, omp and Google's Gemini CLI;
  [research](docs/research/2026-11-10-antigravity-subscription-adapter.md)): Google's consent page for the
  Antigravity IDE's client, whose loopback address the owner pastes back. The login then reads the account's email
  and finds the Cloud Code project it works in (`loadCodeAssist`), asking Google to make one for the default tier
  when there is none (`onboardUser`, followed until done); a login with no project fails, and an account Google wants
  verified first is not created and the owner is given Google's link. The daily Cloud Code host is asked first, then
  the other. Google is called with the IDE's user agent only, at the version read from the IDE's update manifest
  (`internal/controlplane/cloudcode`). The client's OAuth secret comes from `HYPOMNEMA_ANTIGRAVITY_CLIENT_SECRET` and
  is not in the source; without it no Antigravity account can be logged in or refreshed. Antigravity's terms name
  access through other software as a breach that may end the account; the owner chose to build this knowing it.
  The gateway's Antigravity provider runs under such an account (below).
- Claude (issue #20 step 5, after 9router-go and CLIProxyAPI;
  [research](docs/research/2026-11-11-claude-subscription-at-a-gateway.md)): Claude Code's own OAuth client at
  `claude.ai`, whose `code#state` the owner pastes back, checked against the state and the PKCE verifier kept. The
  token is opaque, so who it belongs to is the login's to record (the account id, a derived one when the token
  answer and the profile name none). Anthropic's terms forbid routing a subscription through other software; the
  owner chose to build it for his own subscription and agents knowing that. The gateway's Claude provider runs under
  such an account (below).
- OpenCode Go (issue #854, [research](docs/research/2026-11-18-opencode-go-provider.md)): no login. Each Console
  API key is an account of runtime `opencode_go`, added with `accounts add opencode_go <label> --token -` or the
  Models page's "Add account" (its key pasted), sealed in the vault as a Claude token is; nothing refreshes it.
  `accounts models` reads `GET opencode.ai/inference/go/v1/models` and `accounts limits` reads
  `GET opencode.ai/zen/go/v1/usage`: the 5 hours (`rolling`), the week and the month, each a percent and its reset,
  a window Go calls `rate-limited` shown used up (omp `opencode-go.ts`). A 403 there is a key whose workspace has no
  Go subscription: the account's plan is set to "no Go subscription" (opencode `usage-limits.ts`); an answer clears
  it. The gateway's OpenCode Go provider runs under these accounts (below).
- OpenRouter (issue #1216): no login. Each OpenRouter API key is an account of runtime `openrouter`, added as a Go key
  is (`accounts add openrouter <label> --token -` or the Models page's "Add account" under OpenRouter), sealed in the
  vault, with nothing to refresh, as 9Router keeps one OpenRouter connection with its API key
  (`open-sse/providers/registry/openrouter.js`). No model list and no limits are read. The gateway asks OpenRouter's
  decision models with these keys (`POST /v1/systemone`, below); its chat models are not switched on.
- Qoder (issue #1736): no login. Each Qoder Personal Access Token (`pt-…`) is an account of runtime `qoder`, added as
  a Go key is (`accounts add qoder <label> --token -` or the Models page's "Add account" under Qoder), sealed in the
  vault; a token that is not a PAT is refused when added. Nothing refreshes it: whoever calls Qoder exchanges it at
  `openapi.qoder.sh/api/v1/jobToken/exchange` for a job token, reads its user at `/api/v1/userinfo`, and keeps the job
  token in memory until five minutes before it ends (`internal/controlplane/qoder`, below). `accounts models` reads
  the account's own list (`/algo/api/v2/model/list` on `api2.qoder.sh`, COSY-signed with the job token): every row,
  with its window and largest output, and Sonus (`smodel`) and Cantus (`cmodel`) when the list leaves them out.
  `accounts limits` reads `openapi.qoder.sh/api/v2/quota/usage` with the job token: the user's credits (`credits`),
  the organization's and an add-on's when they have a total, each used out of its total and ending at `expiresAt`, the
  user's shown used up when Qoder says the quota is exceeded (9router-go `usage_providers.go`). Only the international
  deployment (`qoder.sh`) is reached; the CN region, Qoder's OAuth device login and its daily check-in are not built.
  A row the list gives no window or output takes 9router-go's (`qoder.StaticModels`), else a window of 131072; each
  keeps its `display_name`. The gateway gives every `qoder/` model a window and largest output: the account's list's
  own, else `qoder.StaticModels`' (source `qoder`, issue #1752). An account added with a key (a Qoder PAT, an
  OpenCode Go key) is read at once, at most ten seconds and never failing the add, and its runtime's providers are
  made its list then (`VendorModels.UpdateRuntime`), so the seed's models Qoder no longer lists, such as `lite`,
  leave before the hourly reading; `accounts refresh` of an account that holds a key has nothing to refresh and reads
  it the same way (`subscription.Service.Reread`: its list and its limits), saying what it read (issue #1752).
- While serving, successful limits calls and windows parsed from Codex and Claude answer headers feed a bounded
  background writer (issue #1504). `subscription_limit_readings` stores the internal account ID, window name, used
  percent, optional reset time and reading time. SQLite appends the first reading and later changes, with a
  two-second tolerance for reset times. It compares against committed rows, including after restart. The writer
  drops failed writes and readings it cannot queue, with rate-limited warnings. The gateway's daily purge keeps 31
  days of history. Account and model selection do not read the table.
- A login makes an account, or gives new tokens to the account that already has the vendor's id (Codex: the
  ChatGPT account id, read with the email and the plan from the id token; Antigravity: Google's id of the user, with
  the tier as the plan and the project) and the same email, case aside. The email is asked too since issue #326:
  Codex's id is the workspace's, shared by every member of a Business workspace, so two members are two accounts
  (omp keys a Codex credential by email and workspace, CLIProxyAPI names its file by both). Claude's id is the
  organization's since issue #333, else the user's (CLIProxyAPI `claude/filename.go`): a personal plan and a Team
  seat of one person are two accounts, and an account recorded under the user's id before takes the organization's
  at its next login (CLIProxyAPI `FindMatchingLegacyCredential`). A new account the owner did not name is labelled
  with its email, or, when that label is taken, the email with the plan, then with a number. The tokens are a vault
  secret of kind
  `oauth_token_set`, named after the account, with the time the access token ends.
- `serve` looks every 5 minutes for access tokens that end within the vendor's lead (Codex: 30 minutes, Claude: 4
  hours) and
  refreshes them through the vault's `Refresh`; Antigravity's lead is 30 minutes too, and Google keeps the refresh
  token as it is. Two accounts due in one pass are refreshed one after the other, 1.5 seconds apart, 12 for
  Antigravity (9router-go). A refusal for good (401, or an error code such as `invalid_grant` or
  `refresh_token_reused`) marks the account as needing a new login and is not tried again. Any other failure keeps
  the tokens and is tried again after 5 minutes, doubling up to a day; its reason is recorded with the status and
  error code only.
- An Antigravity account Google wants verified (issue #822): a 403 whose `google.rpc.ErrorInfo` reason is
  `VALIDATION_REQUIRED`, on chat or images (the gateway), on the models list or on the quota read, marks the account
  (`subscription/verification.go`, `orchestration/account_verification.go`, columns `verify_*` of `accounts`):
  Google's latest `validation_url`, its message, when it first asked, the retry count and the next
  try. The gateway passes a marked account over until its next try, as a cooling one, and the models list and the
  limits do not ask Google before it either; the tries come after 10 minutes, 1 hour, 6 hours, then every day
  (opencode-antigravity-auth PR #338). One request atomically claims each due retry before contacting Google and
  advances the schedule even if it receives no verification verdict. The same request may use a fallback host;
  manual refresh does not claim a verification retry, and background refresh skips marked accounts. Further refusals
  update the link but not the schedule. The current mark is checked before an OAuth refresh (manual or
  background included), before handing out a token, and before each request with it (including a second host).
  A mark made during a failed refresh wins over the OAuth error for routing, so the gateway tries the next
  account. The link kept is the `validation_url` of the
  `VALIDATION_REQUIRED` detail itself, none when it names none. The first call that works under the account clears
  the mark (a chat only once its answer has ended well, not at its 200), and so does signing it in again
  (opencode-antigravity-auth issue #589). The vault version written at sign-in bounds which responses can mark or
  clear: responses using an earlier sign-in are ignored, while OAuth refresh keeps the same sign-in generation.
  A discarded refusal does not supply a Verify link to the limits endpoint. Settings drops the account's cached
  limits and cancels any outstanding manual read when sign-in succeeds. `GET /accounts` gives the mark as `verification`
  (`url`, `message`, `asked_at`, `next_try_at`), `GET /accounts/{id}/limits` answers `unavailable: verification`
  with `verification_url`, and `accounts list` prints it. Settings, Models shows the account "Needs verification"
  with when Google asked, the next try and a Verify button that opens the link; the owner can still sign it in
  again, turn it off or remove it.

What the model gateway serves and from where (`modelgateway/http.go`, `chat.go`, `accounts.go`, `images.go`;
`subscription/rank.go`; `websearch/chain.go`).

```mermaid
flowchart LR
    CW["Workers<br/>a Dispatch's key"]
    CB["A Bot's pi<br/>its chat's key"]
    CT["Owner's tools (opencode, omp)<br/>keys from Settings, Gateway keys"]
    CA["Owner, a Routine's script<br/>client API: hypomnema web, image"]
    K["key check: Bearer or x-api-key<br/>gateway_keys, the models it may use"]
    CHAT["chat routes: /v1/chat/completions,<br/>/v1/messages, /v1/responses, /v1/models"]
    MT["model table: a public name,<br/>its targets in order (gateway_models)"]
    OC["openai_compatible providers<br/>key in the vault (vault:name)"]
    SUB["built-in providers: codex-, claude-,<br/>antigravity-subscription"]
    ACC["subscription accounts: a session's home account,<br/>ranked (rank.go), reserve last, cooldowns;<br/>next account on 401, 402, 403, 429, 502-504"]
    WS["web search chain: keyed providers in the owner's order,<br/>then the keyless ring, then Codex, Claude, Antigravity"]
    WP["Exa, Firecrawl, Parallel,<br/>Tavily, TinyFish, You.com"]
    IMG["Images: Codex, then Antigravity"]

    CW --> K
    CB --> K
    CT --> K
    K --> CHAT --> MT
    MT -- "next target on no answer, or a refusal whose code moves on,<br/>while nothing was sent" --> OC
    MT --> SUB --> ACC
    K -- "/v1/search, /v1/web/fetch, /v1/alpha/search" --> WS
    K -- "/v1/images/generations, /edits" --> IMG
    CA --> WS
    CA --> IMG
    WS --> WP
    WS --> ACC
    IMG --> ACC
```

The model gateway (`internal/controlplane/modelgateway`, issue #20,
[decision](docs/decisions/2026-11-10-model-gateway.md)) serves chat to clients that speak OpenAI's API, from
OpenAI-compatible providers the owner declares and from six built-in providers, the owner's Codex, Antigravity and
Claude subscriptions, OpenCode Go, OpenCode Free and Qoder, searches the web and reads pages, makes images, and asks
OpenRouter's decision models (below). Other provider formats and other capabilities do not exist yet.
- The gateway waits up to five minutes for response headers from an upstream generation that returns a whole
  answer, and two minutes when it streams upstream, including translated chat calls that collect the stream.
- A model is a YAML document: a public `name`, a `capability` (`chat`, the only one), and `targets` (a provider and
  the model's name there) in the order tried. Applying a name again replaces it. A target must name a provider of a
  kind the gateway has an adapter for (`openai_compatible`, `codex_subscription`, `antigravity_subscription`,
  `claude_subscription`, `opencode_go`, `opencode_free`, `qoder`) and
  a model that provider offers, so a model that cannot
  be served is refused when applied.
- The gateway serves every model of every subscription under `<provider>/<model>`, such as
  `claude-subscription/claude-opus-5-5`, with no row in its table (issue #549, as 9router-go lists the models of
  every active connection, `internal/handlers/chat/models_list.go`, and CLIProxyAPI's registry fills from its
  logged-in accounts). A subscription provider's models are what its migration listed plus what its vendor serves:
  soon after the start and then every hour the control plane asks, with every active account of Codex and
  Antigravity, each read and kept for an hour on its own (a failed reading is tried again after 5 minutes and keeps
  the last one; a read runs on its own, and the caller that starts it, or any caller while it is an account's first,
  waits for it; a gateway request waits at most 30 s in all, from when it entered the gateway, through every pick and
  fallback, however many accounts' lists it waits for), and takes the union
  of their lists in the accounts' order (issue [#814](https://github.com/kl3inIT/hypomnema/issues/814), as omp's
  `unionAccountCatalogs` and CLIProxyAPI's per-auth registry do for both; an account whose list cannot be read hides
  no other's; when a read of an account with no list yet ends, answered or not, the providers are updated then, not at
  the next hour), and for Claude the last list an account answered, kept for an hour and then replaced only by a
  newer answer from its first active account that answers, whatever accounts are disabled or fail meanwhile, as before
  (neither reads Anthropic's list per account; OpenCode Go's wires are read the same way),
  Codex (`GET chatgpt.com/backend-api/codex/models`, the models it lists in its picker), Anthropic
  (`GET api.anthropic.com/v1/models` with the OAuth token), Antigravity (`fetchAvailableModels`, without internal
  or disabled ones, omp's denylist `chat_20706`, `chat_23310`, `gemini-2.5-pro`, and names starting with `tab_`
  as in 9router-go and 9router, issue #1491) and OpenCode Go
  (`GET opencode.ai/inference/go/v1/models`, its chat models on a wire the gateway calls, each with its wire, window
  and largest output; issue #854).
  OpenCode Free, which has no account, is given OpenCode's public list read with no key (`GET opencode.ai/zen/v1/models`,
  `subscription.OpenCodeFree`), its chat models on the chat completions wire priced 0 in and out and not deprecated,
  at each update (`VendorModels.WithFreeModels`; issue #1706, as OmniRoute's `deriveFreeIdsFromCatalog` reads the free
  tier from the live catalog): its provider is set to every list OpenCode answers, one naming no free model too, so a
  model the free tier stopped giving is no longer served; a model a Bot or profile uses leaves with the others
  (`ReplaceProviderModels`, review of PR #1711), and only a list that cannot be read leaves it as it is.
  OpenCode Go's provider is set to its list as Antigravity's is (OpenClaw, Hermes and pi read Go's live list), and
  Qoder's to the union of its accounts' own lists, Sonus and Cantus with them (above; 9router-go's live catalog). Codex's
  provider also drops a model it lists that two readings in a row left out
  (each counted once, by when it was read), since its requests go only to accounts whose list has the model (issue
  [#814](https://github.com/kl3inIT/hypomnema/issues/814)); each model is dropped on its own, so a model a profile
  uses keeps only itself. Claude's provider
  gains the names it lacks and loses none (issue [#623](https://github.com/kl3inIT/hypomnema/issues/623), as Codex,
  OpenClaw and Hermes read them); Antigravity's is set to the roster, as omp takes it as authoritative, except a
  model a profile's current version uses (issue [#639](https://github.com/kl3inIT/hypomnema/issues/639)). A
  provider's `min_versions` (`{gpt: "6", gemini: "3.8"}`, by the name's first word) keeps older versions out of
  what the vendor's list adds; a model listed by hand stays (owner, 2026-11-16; issue
  [#642](https://github.com/kl3inIT/hypomnema/issues/642)). The table
  is left for a name made on purpose, such as one over several targets. The
  pickers group the models by subscription; the Models page lists them without the attribute editor, which only a
  table name has. Migration 00090 moved the Bots, chats and Profile versions on a provider of kind `model_gateway`
  to the subscription and model of the name they used when it had one target only, a subscription's model (a
  version whose YAML was not matched stayed); a name over several targets and what names it stayed. It then removed
  the names of one target nothing used any more (a working key keeps its model) and the provider when nothing named
  it.
- Migration 00081 (issue #462) seeded the gateway models `claude-opus-5-5`, `claude-sonnet-5-5` and
  `claude-haiku-5-5` and the provider `model-gateway` for the starting profiles; 00090 then moves those profiles to
  `claude-subscription` and removes them (models as the owner chose them on zm, 2026-11-14). A gateway model is seeded only under a name not taken and a model the
  subscription offers, and the provider only when no provider of its kind exists. A Claude Code worker then
  needs only a Claude account on the control plane (`accounts login claude` or `accounts add claude`).
- A model's attributes (issue #367, after 9router-go, omniroute, LiteLLM's `model_info`, CLIProxyAPI and omp) are
  what a client is told of it: `context_window`, `max_output`, `input` (`text`, `image`), `reasoning` and `efforts`
  (its reasoning effort levels, among `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`). The YAML may set
  each; the YAML is their one home (`modelgateway/attributes.go`). One it does not set is models.dev's for the model
  of its first target, under that provider's vendor (the snapshot of `modelgateway/prices`: `limit.context`,
  `limit.output`, `modalities.input`, `reasoning` and `reasoning_options` of type `effort`); else it is unknown.
  A subscription's window is its own before models.dev's: a Codex one's from Codex's list at `rust-v0.169.1`
  (500,000 for `gpt-6.2-sol`, `gpt-6.1-sol` and `gpt-6.1-terra`, 372,000 for `gpt-daybreak-red-latest`, 272,000 for
  every other model and one it does not list), an Antigravity one's window and largest
  output as Google serves them, `maxTokens` and `maxOutputTokens` of `fetchAvailableModels` under the first active
  account whose list has the model and gives them, read once an hour (issue #587, as omp reads them), else from
  CLIProxyAPI's registry at `dbe641f2` (issues #399, #1491). Claude 5.5, Gemini 3.8 Flash and Gemini 4 effort names
  without their own registry row take their family's limits, including Gemini 4 Hydrogen's Sonar name.
  An OpenCode Go model's window and largest output are the `limit.context` and `limit.output` Go's list gives it, and
  an OpenCode Free model's those OpenCode's public list gave it at the latest hourly read (`OpenCodeFree.ServedLimits`,
  issue #1764), both under the source `opencode_go`; a limit the list does not give, or gives as 0, stays unknown.
  Effort levels are only those the gateway gives the first target's provider as
  levels of their own: Codex none to xhigh (max is sent as xhigh), Claude none, low to max (minimal's budget is
  low's), Antigravity's Gemini low,
  medium and high and its other models none; an OpenAI-compatible provider gets any. A level set that the provider
  is not given is refused when applied. `GET /gateway/models` answers each model's `attributes`: each value with its
  `source` (`set`, `models_dev`, `codex`, `antigravity`, `opencode_go`, `qoder`, `unknown`) and models.dev's
  value beside it, and the `price` its usage is counted at, in dollars per million tokens. `PUT /gateway/models/{model}/attributes` (the owner's; a slash in the name as
  `%2F`) sets them in the model's YAML, keeping the rest of it; one left out comes from models.dev again. The Models
  page lists the gateway's models with them, each with an edit form whose empty fields show models.dev's values.
- A gateway key (`hyp_gateway_v1_…`, the client tokens' format) authenticates by its SHA-256, with the public
  models (`*`: every model) and other endpoints it may use. It is not a client token: the client API refuses it,
  and `tokens add` cannot make one. With the vault configured, a new owner-made key also points to an encrypted
  vault version (issue #887); creating the key and storing the version commit together, and revoking the key
  removes the secret without removing usage. The Vault lists the key by name as a user of the secret and refuses
  deletion while it is referenced (issue #893). Only the owner may `GET /gateway/keys/{key_id}/value` (not cached)
  or `PATCH /gateway/keys/{key_id}` to change its name, models or endpoints without changing its value, id or usage.
  Setting `endpoints` to `["*"]` restores every kind, including kinds added later. The Gateway keys page masks all
  but the first six and last four characters and offers show/hide and copy as 9router does. Older keys and keys
  made without a configured vault can be edited but have only a prefix and no value to read after creation.
  Dispatch, chat and Bot keys cannot be edited or read here.
- A Dispatch whose model the gateway serves gets a key of its own (issue #107, as the git host's token travels):
  made as its offer is sent to the node, good for the Dispatch's model only, carried in the offer (`model_key`). An
  offer sent again carries a new key. Earlier keys stay live because the node keeps the first offer it stored
  (issue #1500). The control plane revokes every key when the Dispatch settles, looked for at every orchestration
  commit and every minute. The same keys are revoked when the Run's coordinator token is revoked or the node is
  removed (issue #996). The Codex and Claude Code runners use the key from their stored offer. Claude Code has no
  other credential since issue #381. The offer also carries the model's context window and largest output as the
  gateway resolves them (`model_context_window`, `model_max_output`, issue #1019), absent when it knows neither;
  each runner tells its CLI, below.
- A chat's pi gets a key of its own too (issue #204, after Omnigent, whose pi asks the process that started it):
  - The coordinator's supervisor asks for it as it starts pi for the chat (`AddChatKey`): good for the chat's model
    (its own, or its Bot's; issue #369), or for every model when neither names one, and made again for the new model
    when the chat's model changes while pi runs. Its value stays in the supervisor's memory with that process; the
    row records the chat (`gateway_keys.chat_id`). A key made earlier for the chat stops as the new one is made.
  - The key is revoked when that pi exits or is stopped, and every chat's key is revoked as the control plane
    starts, since no pi outlives it.
  - pi reads it at each model request: the `apiKey` of its `models.json` is the command `hypomnema model-key`,
    which calls `GET /chats/{chat_id}/gateway-key` with pi's own token (issue #260) and the chat of
    `HYPOMNEMA_CHAT_ID`. No pi running for the chat is 404. Only the token of that chat's pi gets it: a chat's id
    is on the Runs every token reads, so a coordinator token, the owner and another chat's pi are refused with 403.
  - pi's `models.json` is written by the launcher as pi starts, for that chat's pi alone (issue #260), from
    `hypomnema pi-models`: the provider `hypomnema` has every model the gateway serves (issue #549), each
    under its gateway name and with its subscription's wire: `anthropic-messages` at the gateway's root for a
    Claude subscription's model, `openai-responses` at `/v1` for a Codex subscription's, OpenAI chat for the rest
    (measured on zm on 2026-11-15: a Claude turn is about a fifth smaller on Messages with the same cache, and
    Codex's cache is the same on Responses). The supervisor gives pi `--provider hypomnema` and the gateway name,
    and makes the chat's key for that name. A Bot with an explicit gateway model can also have up to five ordered
    gateway fallbacks (`bots.fallbacks`, migration 00122, issue #870), set on its page or with `bots set --fallbacks`
    and shown by `bots show`. A chat using that Bot's model uses the `hypomnema-fallback` provider in `models.json`,
    which speaks Chat Completions so the gateway can switch vendors without replaying the turn. It tries the
    model's own targets and accounts first; when its last target ends on a cooling code that moves on (a used-up
    window, a throttle, spent credits, a refused key, or an overload, 5xx and 529 included; issue #1335), or all
    its accounts rest, it tries the Bot's backups in order before sending an answer. The key still only accepts requests for the primary model, and usage records
    the model that served it. A chat that chooses its own model keeps its own wire and does not use the Bot's
    fallbacks. A Bot that names no model runs on Claude Opus 5.5 under the Claude
    subscription (owner, 2026-11-15): `hypomnema pi-settings` gives pi `claude-subscription/claude-opus-5-5` as its
    `defaultProvider` and `defaultModel` when the gateway serves it, and the pages call it "Default (Claude Opus
    5.5)"; without it pi takes the first model it is given. An omp worker is given the same wire for its model, as the offer's
    `model_api`. A Bot may name a subscription or a provider of kind `model_gateway`; migration 00073 moved the Bots, chats and Profiles of the older
    OpenAI-compatible provider `gateway` at the control plane's own `/v1` to it and removed that provider. No key is made by hand for pi, and the setup script installs none. Each model of the gateway
    has its attributes (above, issue #367): `contextWindow`, `maxTokens`, `input`, `reasoning` (true only when
    known), `thinkingLevelMap` (pi's minimal to max as the model's level of that name, null for one it lacks; off
    as `none` when the model has it, else left out, which sends no effort) and `cost` (input, output, cache read
    and cache write per million tokens; a missing cache price is the input's). An unknown one is left out, so pi
    keeps its default (128000, 16384), but for `input`: a model whose input is not known reads text and pictures
    (`["text", "image"]`, issue #368: pi takes a model without it as text-only, and the gateway passes pictures on).
  - pi's `settings.json` is written next to it, from that `models.json` (`hypomnema pi-settings`, issue #395;
    [research](docs/research/2026-11-14-pi-defaults.md)): each model with a window compacts once fewer than
    max(15% of the window, 16,384) tokens are free (`compaction.modelOverrides`, which pi reads for the model in
    use, so a model changed during a chat needs nothing more), as omp and opencode reserve; a model without one
    keeps pi's 16,384 (`orchestration.CompactReserve`, which the context meter's `reserve_tokens` reads too, issue
    #1009). pi's read-only `grep`, `find` and `ls` are on beside `read`, `bash`, `edit` and `write`
    (`defaultTools`). Everything else is pi's default.
- `POST /v1/responses` (issue #107, after 9router-go;
  [research](docs/research/2026-11-10-codex-responses-passthrough.md)) is for a client that speaks OpenAI's Responses
  format, which the Codex CLI does and nothing else. It serves a model's `codex_subscription` targets, and its
  `opencode_go` targets whose model OpenCode serves on Responses (issue #854; the body as
  the client sent it, the model's name at OpenCode and `stream` on, under the provider's keys as the chat route sends
  it below). A target served on chat, an OpenCode model on chat or an `openai_compatible` provider, is asked in
  chat's format and answered back in Responses events (issue #1144, below):
  - The client's body is passed on, not translated (`modelgateway/codex`, `PassThrough`): the model's name at the
    backend, `stream` on and `store` off, a string input as a user message, references to stored items and their ids
    taken out, `service_tier` `fast` as `priority`, the lite shape for the models that take it, the client's session
    as the prompt cache key when it names none, and only the fields the backend takes.
  - None of the client's headers goes to the backend but its session (`session-id`, `session_id` or
    `x-session-id`; one per gateway key without). The account, the Codex CLI's identity, a refused token, a usage
    limit and the next account are the chat route's.
  - The backend's event stream goes back line for line; the usage is read from `response.completed`, or
    `response.incomplete` for an answer that ended at its limit or was filtered (an answer too, recorded `ok`). A
    refusal keeps its status and body.
  - A Codex stream's opening is held (issue #1135, CLIProxyAPI's stream bootstrap buffering): the frames that say
    nothing has happened yet (`response.created`, `response.in_progress`, `response.metadata`, keepalives, an item or
    part announced empty; `codex.Opening`, CLIProxyAPI's closed list) are kept back until the first other frame, at
    most 48 lines, 1 MiB or 20 s (CLIProxyAPI's bounds and the timeout it advises behind a proxy), then sent whole. A
    lack of capacity the backend reports before that inside its 200 (`server_is_overloaded`, a rate limit, a model at
    capacity; CLIProxyAPI #6856) is a 503 refusal of that account: the next account is tried, then the model's next
    target; what rests, the model of the account or the whole account, is said below, and it rests for the
    `Retry-After` in the error's headers (outer first, `error.headers` too, CLIProxyAPI #7600), else the chat route's
    growing wait. Any other failure before output, and any failure after
    it, reaches the client in the stream as before; nothing is sent again once output started (CLIProxyAPI #7481).
    The chat route translates and sends nothing before its first chunk, so it already moved on; it rests the same
    way, for the same `Retry-After`. A lack of capacity for the model (an overload, a model at capacity, a server
    error the backend says to retry; `codex.Failure.ModelCapacity`), on either route and whether inside a 200 or as
    its own status, rests only that model of the account (issue #1147; CLIProxyAPI's per-model `ModelState`,
    OmniRoute's `lockExactModel` on a Codex `server_is_overloaded`): the account keeps serving its other models, is
    passed over for that model without asking the backend, and no account cooldown is written; the rest is in memory
    and logged as `modelgateway.model_rests` with its reason. That rest lasts the delay the backend names, else the
    growing wait, but at most 60 s (issue #1159; OmniRoute clamps a Codex capacity refusal to 5-60 s, CLIProxyAPI's
    transient cooldown is 60 s), though the backend names about six minutes. While the model rests on every account
    the client gets the 429 of a cooling model with the first time one is free, so at most a minute away. A rate limit, a usage limit or a refused token still
    cools the whole account, with its code (below) and the backend's message as its reason (issue #1305); a model's
    rest is `overloaded`. When every account refuses, the usage row keeps the refusal's code, message
    and the prompt's moderation flags from the `response.metadata` frame (paths and values, not the prompt), and
    counts the input as estimated with no output; a stream that ended before any output counts no output.
  - A run of answers that did not end ends the client's turn (issue #1052), whatever the prompt's size: a stream cut
    short (silently or on an error the provider sent, which Codex retries), a client gone before anything came, or
    the provider saying the prompt did not fit the context window; a stream the provider ended on an invalid
    parameter (`invalid_value`, `invalid_type`, as OmniRoute sets them apart) does not count. After more than 3 in a
    row on one key (one Dispatch's) and model with none that ended well between them (LiteLLM's `allowed_fails`),
    the key's requests to the model are answered 400 `context_overflow` without being sent for 5 s (LiteLLM's
    cooldown); its message names the context window, so the node reports an overflow and the next Dispatch starts a
    new Conversation. Codex never retries that code, so its turn ends instead of trimming and resending its history.
    The 5 s are counted from an answer to the key's next request, and a run with a request in flight is kept, as one
    answer may last longer; a run with nothing in flight 5 s after its last answer is forgotten. The runs are in
    memory. The gateway does not count a prompt's tokens before sending it (the owner's choice, 2026-11-22), as
    LiteLLM checks a prompt against the window only when asked to.
  - A chat target (issue #1144, `modelgateway/responseschat`, adapted with its MIT notice from CLIProxyAPI's
    openai→openai-responses translator; LiteLLM bridges its Responses API to chat the same way): the request becomes a
    streamed chat request sent through the target's chat adapter, as the chat route sends it (the conversation's
    session as the OpenCode session, the one a Responses model of the same conversation gets). The instructions are
    the system message and every role is kept, developer too; text alone is one string, an image an `image_url`
    (Codex's `original` detail as `high`), a file by id or inline bytes; consecutive tool calls are one assistant
    message, their outputs tool messages, a tool output's images and files the user message after them, and an output
    no call asked for the user's text; a reasoning item's summary is the next assistant message's
    `reasoning_content`, and a tool call whose reasoning was not kept gets `[reasoning unavailable]` in a session that
    reasons (DeepSeek refuses a tool call's turn without one). A function tool is a chat function, a freeform tool a
    function of one `input` string, a namespace's tools `<namespace>__<name>`, each name at most 64 bytes;
    `tool_choice`, `parallel_tool_calls`, `max_output_tokens` (as `max_tokens`), `text.format` (as
    `response_format`) and `reasoning.effort` (as `reasoning_effort`) go too. Dropped: other tool types (web search,
    image generation, hosted MCP, local shell, tool search), audio and video parts, `store`, `include`,
    `prompt_cache_key`, `previous_response_id` and the sampling and metadata fields the reference does not map. The
    chat stream comes back as `response.created` and `in_progress`, reasoning as a reasoning item's summary (no
    `encrypted_content`), text as a message, each tool call a `function_call` (or `custom_tool_call` for a freeform
    tool, under its own name and namespace) whose arguments pass on as they come, the items closed when the choice
    finishes, then `response.completed` with the usage after `[DONE]` or the stream's end (`response.incomplete` for
    an answer cut at its limit or filtered). A chat error frame ends it with `response.failed`; a stream cut before
    its choice finished gets no end; a refusal keeps the provider's status and body; an answer that is not a stream
    is translated whole.
  - Not served: a model with no such target, a Claude or Antigravity subscription and an OpenCode model on Messages
    (400 `model_not_served_here`), an answer that is not a stream (400), `/v1/responses/compact`, a WebSocket.
- `POST /v1/messages` and `POST /v1/messages/count_tokens` (issue #273, after CLIProxyAPI;
  [research](docs/research/2026-11-13-gateway-features.md)) are for a client that speaks Anthropic's Messages format,
  Claude Code above all (`ANTHROPIC_BASE_URL` the gateway's origin, `ANTHROPIC_API_KEY` a gateway key). They try a
  model's targets in order, the next on a refusal whose cooling code moves on (below). An `opencode_go` target whose model OpenCode
  serves on Messages is passed the body as sent but for the model's name, under the provider's keys (issue #854),
  and its answer comes back as Anthropic's does below. A `claude_subscription` target is passed the request:
  - The body is passed on as sent but for the model's name (`modelgateway/claude`, `PassThrough`). A client that is
    Claude Code (`X-App: cli`, a `claude-cli/` User-Agent, a `claude-code-` beta, a `metadata.user_id`) keeps its
    `anthropic-*`, `x-stainless-*`, `x-claude-code-*`, User-Agent and Accept headers, with `oauth-2025-04-20` added
    to its betas; any other gets the chat route's disguise (billing block, identity, its system in the first user
    turn with its cache breakpoints kept, a user id), the chat route's cache breakpoints (its system, last tool and
    last message, a top-level `cache_control` moved onto that message; issue #524, as CLIProxyAPI places its own on
    a request it disguises) and Claude Code's headers with the betas it asked for. Tools are never renamed. Breakpoints past Anthropic's four, a top-level `cache_control` counted, are removed as on the
    chat route (issue #504).
  - `stream` stays as the client sent it; a stream goes back line for line, a whole answer as it came. The usage is
    read from `message_start` and `message_delta`, or the answer's `usage`; `count_tokens` records none.
  - The session is `X-Claude-Code-Session-Id`, else one per gateway key. The account, a refused token, a usage
    limit and the next account are the chat route's.
  - The gateway's own errors are Anthropic's `{"type":"error","error":{type,message}}`; Anthropic's refusals keep
    their status, body and `Retry-After`.
  - Any other target is asked through the chat route, as 9router-go does (`modelgateway/claude`, `ChatFromMessages`,
    `MessageFromChat`, `FromChatStream`): the system as a system message without the billing block, tool uses as an
    assistant's tool calls, tool results as tool messages (a placeholder for one never answered), images as data
    URLs, tools as functions, `tool_choice` and `disable_parallel_tool_use`, `stop_sequences`, thinking as
    `reasoning_effort` (above high is high), `max_completion_tokens` for gpt-5 and the o-series, and the usage frame
    asked for. The chat answer comes back as Anthropic's: a text, thinking or tool_use block per part, a tool call's
    arguments sent whole when it ends, `finish_reason` as `stop_reason`, the input counted without the cached part.
    `count_tokens` for a model with no Claude target is estimated (bytes / 4), as 9router-go and 9router do.
  - A target that answers 400 because it could not process an image ("could not process image", "image data you
    provided does not represent a valid image", "failed to decode image") is asked once more without the request's
    images: each image block, in a message or a `tool_result`, becomes an "omitted image" text block, its
    `cache_control` kept (issue #796; Hermes `_strip_request_images_and_retry`, OpenClaw
    `sanitizeContentBlocksImages`). The client's history still holds the image, so each later turn of that chat
    is refused once and asked again.
- Every gateway route reads the key from `Authorization: Bearer` or `x-api-key`.
- `POST /v1/search` `{query, max_results?, provider?}` answers `{provider, query, results: [{title, url, snippet,
  published_at?}], cached, errors?}` and `POST /v1/web/fetch` `{url}` answers `{url, title, content, truncated}`
  (issue #354, after OmniRoute's routes of the same names), with any key the gateway knows, whatever models it may
  use, unless the key is limited to other kinds (see the keys, below). Each call is recorded on the key as model `web/search` or `web/fetch`, the provider that answered as its
  provider, with no tokens, so it shows on the Usage page; a failure as an upstream error, every provider resting
  with status 429. The gateway's refusals are OpenAI's errors: 400 (no query, an unknown provider, a body that is
  not JSON), 403 `address_refused` (a page not on the public internet), 429 `search_rate_limited` with
  `Retry-After`, 502 `upstream_failed` (every provider failed, each one's reason in the message; a page that could
  not be read), 503 when the control plane gave no web search. What they do is "Web search and fetch", below.
- `POST /v1/alpha/search` answers the Codex CLI's standalone search, its `web.run` tool, which a Codex whose
  provider is the gateway (`<control plane>/v1`) posts to `<base URL>/alpha/search` (issue #354, after OmniRoute's
  route of the same name; the shapes are codex-rs `codex-api/src/search.rs`). Of the request's `commands` only
  `search_query` is used: each query's `q` is searched in turn through "Web search and fetch" with no provider
  named, 3, 5 or 10 results for `response_length` `short`, `medium` (the default) or `long` (read in `commands`,
  where Codex sends it, else at the top, where OmniRoute reads it); `recency`, `domains`, `input` and `settings`
  are not used. The answer is `{encrypted_output: null, output, results: [{title, url, snippet}], usage:
  {queries_used, search_cost_usd: 0}}`, `output` being each query's results as a worker's `web_search` gives them,
  marked as outside content. Any other non-empty command (`open`, `click`, `find`, `screenshot`, `weather`, ...) is
  refused 400 `Unsupported operation for /v1/alpha/search: <name>`, as a request with no query is; a page is read
  with the worker's `web_fetch`. Each query is recorded as a `/v1/search` call is; the first that fails answers as
  `/v1/search` fails. The body may be as large as a chat request's.
- `POST /v1/images/generations` and `POST /v1/images/edits` (issue #431, after OmniRoute's routes of the same names
  and CLIProxyAPI's) take OpenAI's image request, an edit as JSON or as a multipart form, and answer `{created, data:
  [{b64_json, revised_prompt?}], usage?}` (`url` as a data address when `response_format` is `url`), with any key the
  gateway knows that is not limited to other kinds. What they do is "Images", below.
- `POST /v1/audio/transcriptions`, `POST /v1/audio/speech` and `GET /v1/audio/voices` (issue #694, OpenAI's shapes as
  OmniRoute, 9router-go and LiteLLM serve them) for any key of the kind `audio`. A transcription is OpenAI's
  multipart form (`file`, `model`, `language`, `prompt` taken and not sent, `response_format` json, text,
  verbose_json, srt or vtt, `timestamp_granularities[]`), with a body up to 128 MB (9router-go's media cap); speakers
  asked under any of OmniRoute's spellings (`diarize`, `enable_speaker_diarization`, `diarization`,
  `speaker_labels`) make the answer `verbose_json`: `{task, text, language, duration, provider, model, segments:
  [{id, start, end, text, speaker?}], words?: [{word, start, end, speaker?}] (when the word granularity is asked),
  errors?}`; srt and vtt are a cue a segment, as LiteLLM renders them. Speech is OpenAI's JSON `{input (at most
  4,096 characters), voice?, model?, response_format mp3|wav|pcm|opus, speed?}` (plus `language` for Soniox and
  `provider`), answered with the audio's bytes. A `model` picks the provider only (`soniox/…`, `stt-*`, `tts-*`
  Soniox; `elevenlabs/…`, `scribe*`, `eleven_*` ElevenLabs; `whisper-1`, `tts-1` none). A non-JSON answer names who
  answered in `X-Hypomnema-Provider`, `X-Hypomnema-Model` and `X-Hypomnema-Fallback-Reasons` (OmniRoute's
  headers). The voices are `{object: "list", data: [{id, name, provider, language?}], errors?}`. Errors: 400, 403
  `endpoint_not_allowed`, 429 `audio_rate_limited` with `Retry-After`, 502 `upstream_failed`, 503
  `no_audio_provider`. What they do is "Audio", below.
- `POST /v1/systemone` (issue #1216, `modelgateway/systemone.go`) asks a decision model a bounded question, System
  One's shape as 9Router (`src/app/api/v1/systemone/route.js`, `open-sse/handlers/systemoneCore.js`), 9router-go
  (`media_systemone.go`) and OmniRoute (`open-sse/handlers/systemOne.ts`) serve it: `{model?, state, questions}`, or
  `fields` for an extraction model, passed upstream as it came with the model's own name, and the answer `{model,
  answers, usage}` passed back as the upstream sent it, with no chat translation. The gateway checks that `state`
  is there, that `model` is a decision model and that the request carries the map that model takes; the question's
  schema is the upstream's (9Router `validateSystemonePayload`). A decision model is one of its provider's list
  (`decisionProviders`): for `openrouter` (below), `typesafe/jev-1.13`, `perplexity/pplx-decider-v1.3:free`,
  `perplexity/pplx-decider-flash-v1.3:free`, `antdigital/lingdt-decision-fast-1.0:free` and
  `respan/span-01-lite:free`, the decision models of OpenRouter's catalog the design's live check names; any other
  model, such as one of OpenRouter's chat models, is refused 400. Each takes `questions` (OpenRouter's `/systemone`
  requires them); `fields` are an extraction model's, and none is listed yet. For `opencode-free` (#1706's keyless
  provider, below) the one decision model is `jev-1.13-free`, of kind systemone in 9Router's OpenCode Free registry
  (`providers/registry/opencode.js`). OpenRouter is asked at `https://openrouter.ai/api/v1/systemone` with an
  OpenRouter key and `User-Agent: hypomnema/<version>`; the free Jev at `https://opencode.ai/zen/v1/systemone` with
  `Authorization: Bearer public`, the same User-Agent and no OpenCode client header, with no account and not through
  #1706's Bun relay or its CLI contract, which only its chat needs (the design's live check answered 200 so). A
  refusal of the free tier (a 429 `FreeUsageLimitError`, a 403 `FreeTierError`) rests that model as #1706's free chat
  models rest, there being no account, and the order passes it over while it rests; a caller that names it
  meanwhile is answered 429 `model_resting` with its `Retry-After`. Only the caller's own context ends the order:
  a deadline the upstream's call meets, such as the gateway's two-minute wait for its headers, moves on. A request without a model asks
  the decision order, by default `opencode-free/jev-1.13-free`, then `openrouter/perplexity/pplx-decider-v1.3:free`, then
  `openrouter/typesafe/jev-1.13` (paid); the owner's order replaces it once set (issue #1751, below), the next when the one before is limited, its accounts rest or are missing, it is out of capacity, OpenRouter has no
  endpoint for it (404), or its call fails, a 200 that breaks off or is no System One answer included: a 200 is read
  whole and checked (`model`, `answers` a map and `usage`, the three OpenRouter's `DecisionsResponse` requires) before
  anything of it reaches the caller, and a 200 that carries only an `error` is the refusal it carries, its status the
  error's `code` (else 502) (the order of the issue's design, decision 8a). A
  refusal for the provider's safety policy (the codes and words the gateway reads as one, `content_policy_violation`
  among them) never moves on, whatever its status, a 404 or a 200 carrying only an error included. A named model is that model alone, its status kept (502
  for an answer that breaks off). Any key of the kind `decisions` may ask, whatever chat models it may use, as for an image. Under one model
  the provider's accounts are taken in turn as chat's are (`tryAccounts`): a refusal keeps its status and body (400,
  402, 404, 429, ...) and rests the account as a chat call's refusal does, a spent balance an hour and a limit until
  its reset; a free model's (`:free`) own limit rests only that model of the key, as a free OpenCode Go model's does
  (issue #1424), so the paid model after it is asked on the same key. The key is taken out of a refusal's body
  wherever the provider echoed it, written as it is, JSON-escaped or URL-escaped, before the caller, the usage row or the account's rest sees it (OmniRoute
  `redactConnectionSecrets`). Each request is one usage row under the
  model's name, with `usage.input_tokens` and `output_tokens` as its tokens and `usage.cost` as its cost
  (`cost_micros`, priced as the model the answer names), never the question or the answer. Errors: 400
  `invalid_request` or `invalid_model` before anything is asked, 403 `endpoint_not_allowed`, 429
  `account_unavailable` when every account rests, 502 `upstream_failed`, 503 `no_account` when no OpenRouter key was
  added. A decision model is never chat (OmniRoute `config/decisionsProviders.ts`): the provider lists no models, no
  chat adapter serves its kind, so `GET /v1/models` lists none and no gateway model, Bot or chain can target one.
- The decision order (issue #1751, `modelgateway/decision_settings.go`), kept as the image providers' order is:
  `gateway_decision_models` (migration `gateway_decision_models`: `model`, `position`; read and written only by the
  gateway) holds the models of the owner's order, one to twenty of the decision catalog, each once; with no row the
  gateway asks the default above. It is read at each request, so a change counts from the next. A model of no
  decision provider (a chat model of OpenRouter's, an unknown provider) is refused, as a request naming it is.
  Each catalog model carries its full name, OpenRouter's catalog's (`TypeSafe: Jev 1.13`, `Perplexity: Decider V1.3
  (free)`, ...) and 9Router's for OpenCode Free's (`Jev 1.13 Free`). `GET /gateway/decisions` (any token) lists the
  order, each model with its full name, its provider's name and kind, `free` (keyless or `:free`), its `state`
  (`ready`; `resting` with `resting_until`, its `cooling_code` and the provider's words, while the keyless model
  rests or each OpenRouter key that may ask it rests, its own rest on the key counted; `not_set_up`, no OpenRouter
  key in use; `unavailable`, its provider gone), its usable accounts (none for a keyless model) and its decisions
  today and this month (UTC) from the usage rows, with the month's cost (`month_dollars`). The owner's: `PUT
  /gateway/decisions/order` `{models}` and `POST /gateway/decisions/try`, which asks a System One request as `POST
  /v1/systemone` does, in-process, recorded on the gateway key named `decisions`, made the first time with no secret
  kept as the meetings' key is, and answers the model's answer, or the refusal as an error with the provider's words
  (429 with its `Retry-After`, 400 for the request's fault, else 503). The CLI: `hypomnema decisions` and
  `decisions order <provider>/<model>...`.
- A key may be limited to the kinds of request it makes besides chat (issue #664, after OmniRoute's
  `allowed_endpoints` and LiteLLM's `allowed_routes`): `gateway_keys.endpoints` (migration 00099) is a JSON array of
  `search` (`/v1/search`, `/v1/alpha/search`), `fetch` (`/v1/web/fetch`), `images` (`/v1/images/*`), `audio`
  (`/v1/audio/*`, issue #694, OmniRoute's `audio` category) and `decisions` (`/v1/systemone`, issue #1216,
  OmniRoute's `decisions` category), NULL being
  every kind. Every key made before, and every key of a Dispatch or a chat, has NULL. A request of a kind the key
  is not given is refused 403 `permission_error` `endpoint_not_allowed` before any provider is asked. Chat is
  limited by the key's models alone.
- An owner's key may have its own routing (issue #1277, `modelgateway/key_routing.go`), stored next to it as
  `gateway_search_providers` keeps the global order (migration `gateway_key_routing`): `gateway_keys.own_accounts`
  with the rows of `gateway_key_accounts` (each an account, removed with it) are the only accounts it may use, and
  `gateway_key_search_order` (provider, position) is its own web search order; a key with neither is routed as
  before. Only these accounts, as OmniRoute narrows a provider's connections to a key's `allowed_connections`
  (`src/sse/services/auth.ts:1136-1138`) and Bifrost's virtual key names its provider keys: the gateway puts the
  key's accounts in the request's context (`modelgateway.KeyAccounts`), and the control plane's wiring gives them
  to the subscriptions (`subscription.WithAccounts`), whose `Token`, `TokenFor` and `FirstFree` take only them, by
  every rule of the global order among them; when each is at its limit the request is answered 429 with
  `Retry-After` and no other account is tried. Such a 429 speaks for the key's accounts alone: it writes no
  `gateway_model_cooling` row, which the scheduler reads for every worker; the key's round-robin turn is its own
  cursor; the accounts' lists of models are read only of its accounts; an image asked of no provider goes only to
  the image providers it has accounts of, so their wait is its answer. A model whose every target's provider has
  none of the key's accounts is refused 403 (`model_not_allowed`) and left out of its `/v1/models`; a provider
  served without accounts is not limited. An account added later is not added; a key whose accounts are all
  removed keeps `own_accounts` and uses none, and its sheet saves a new name without touching that. Its own search order: `/v1/search` and `/v1/alpha/search` search with
  `websearch.Scope`, its providers first in its order and the others after in the chain's; a provider off stays off,
  Codex's and Claude's searches go under the key's accounts, and the cache and a subscription's rest are kept apart
  for a key with its own accounts. A Dispatch's or a chat's key has none, so the agent API's searches are unchanged.
- The owner manages the keys a tool outside (opencode, omp) uses on Settings → Gateway keys (issue #199, step 6, after
  Coder's AI Gateway keys and 9router's Endpoint & Key): `GET /gateway/keys` lists the keys the owner made that work,
  with their start (`key_prefix`, the kind and six characters, migration 00053; empty for older keys), models,
  creation and last use (the later of its last authentication, written at most hourly, and its latest usage row);
  the keys of a Dispatch or a chat are only counted
  (`live_worker_keys`), and each key's `endpoints` (every kind for a key not limited), `accounts` (absent for every
  account) and `search_order`. `POST /gateway/keys` `{name, models?, endpoints?, accounts?, search_order?}` answers
  the value once, `endpoints` left out for every kind and empty for none; `PATCH` takes `accounts: ["*"]` for every
  account again and `search_order: []` for the order of Settings; `DELETE /gateway/keys/{id}` revokes one the owner
  made. All are the owner's. The page shows its own origin with `/v1` as the base URL. Since issue #1277 a key is
  made and edited in one sheet at the right side (`gateway-key-sheet.tsx`, 560px, the whole width on a phone; as
  Bifrost's and new-api's key sheets): the name, then Models as "Every model / Only these" with a chip multiselect
  grouped by provider (`gateway-model-picker.tsx`, the shadcn combobox), Besides chat as one row of toggle chips
  with the endpoints in one line, and a Routing section closed by default whose header says what is set (Accounts:
  "Every account / Only these" with each subscription's accounts as chips; Web search order: "Like Settings / Its
  own" with numbered chips that move). A new key is shown once with Copy and a Connect a tool snippet (the base URL
  and the key for OpenAI's format and Claude Code, after LiteLLM's `CreatedKeyDisplay`). The table marks a key with
  its own routing under its name ("2 Claude accounts", "Own search order").
  The name stays visible when the table scrolls sideways. Models and extra capabilities each show up to three
  chips and open the full list from the remaining count. A key without a stored value shows its prefix and a short
  status that opens the explanation in a popover when pressed (issue #1235).
- Settings → Models → Usage (issue #199, step 4, after T3 Code, Omnara, LiteLLM and 9router) reads
  `GET /gateway/usage?period=24h|7d|30d|90d|12m&utc_offset_minutes=` (the totals; a bar an hour for 24 hours, a day
  else, starting at the viewer's midnight; 90 days a bar a UTC day and 12 months a bar a calendar month, read from
  the daily ledger below with `ledger: true`, the owner's keys then counted together as `owner`; the counts by model, by key and by account, an account named by its label; by
  key counts every chat key of a Bot under the Bot, which a chat's key names (`gateway_keys.bot_id`), every Dispatch
  key under "Workers", and each key the owner made under its name, issue
  [#626](https://github.com/kl3inIT/hypomnema/issues/626)) and
  `GET /gateway/usage/requests?period=&failed=&offset=&limit=` (the requests, newest first, 50 a page, `has_more`). A
  request failed when it was refused, got no answer or was cut short; a client that left did not fail. Both are the
  owner's. The page shows the totals, the tokens as stacked bars (other input, input from cache, output), a table by
  model, key or account, and the requests, a row opening a sheet with its fields and the provider's message.
  The cache share uses only measured requests in the totals and each group; estimated requests and their input
  tokens are shown separately but stay in the request, token and cost totals (issue #885).
  Its Performance table (issue [#856](https://github.com/kl3inIT/hypomnema/issues/856), after new-api's
  `perf_metrics`, 9router-go's usage by provider and OmniRoute's speed ranking) compares the text models (not
  `web/`, `audio/`, `image/`) by provider and the model it served (`by_provider`) and by subscription account
  (`speed_by_account`): requests, the success rate (answered over all but those whose client left), time to first
  token and whole-call latency over the answered requests (p50, p95 under it, nearest rank, computed in Go from the
  rows), the median output tokens a second, and the cost. From the ledger it shows averages only (`exact: false`).
  A request's sheet shows its time to first token and tokens a second. The requests themselves are listed for
  periods of 30 days or less. `hypomnema gateway usage --by provider|account [--period 7d]` prints the same table.
  Every count carries `cost_micros` and `unpriced` (requests with tokens and no price), a request its cost; the
  page shows them as "API cost", a `+` when part is unpriced. Each kind is shown in its own unit (issue #723,
  decisions 3.2 to 3.6): a tile each for the web searches, the audio heard, the characters spoken and the images
  when the period used any; an "Other use" column by model, key and account ("30 searches", "12 min 34 s heard");
  and under a request's model "1 search", "1 page", "1 min 30 s heard", "1,200 characters spoken", "2 images" or a
  model's "+3 searches". A failed request's error shows under its outcome in the row, cut to its width, whole in the
  sheet. A row leads with its provider's mark (`components/icons/provider-marks.tsx`, shared with the Web search
  and Audio pages; lobe-icons, MIT): the search provider that answered, a globe for `web/fetch`, ElevenLabs's or
  Soniox's microphone for `audio/*`, the image provider's, else the model's maker. Once a day the gateway deletes the requests older than
  31 days and every revoked key no request names any more, but a chat's newest that names its coordinator token
  (issue #996); a live key is never deleted (issue
  [#628](https://github.com/kl3inIT/hypomnema/issues/628), as Coder's dbpurge deletes expired API keys).
- `GET /v1/models` with `Authorization: Bearer <key>` answers OpenAI's list shape with the models the key may use;
  errors are OpenAI's `{"error": {message, type, code}}`, 401 without a valid key. Each model has a `display_name`
  and `name` (the web client's `modelName` rule, `modelgateway/display.go`) and, for a Codex subscription's model
  Codex bundles, Codex's `description`, which Claude Code adds to `/model` with gateway model discovery; and what
  omp's proxy discovery reads (`discoverProxyModels`): `supported_endpoint_types` (`["anthropic", "openai"]` for a
  model whose first target's subscription speaks Messages, `agentconfig.Wires`, else `["openai"]`), and, when known,
  `context_length`, `reasoning` and `supported_reasoning_levels`. `?limit=N` gives the first N and `has_more`
  (issue #907; Claude Code asks `?limit=1000`).
- `GET /v1/codex/models` (issue #907, `modelgateway/codex_catalog.go`; in `api/openapi.yaml` as
  `GetCodexModelCatalog`, tagged `gateway` with the `gatewayKey` scheme, which neither the client API's generated
  server nor the web client's SDK includes) is the key's catalog in Codex's own format (`{"models": [ModelInfo…]}`,
  codex-rs `protocol/src/openai_models.rs`), for a Codex provider's `model_catalog_url`: the models the key may use
  that `/v1/responses` serves, passed on or translated to chat (issue #1144), in the gateway's order, each Codex's
  bundled entry for the model behind it
  (`modelgateway/codexmodels/models.json`, Codex `rust-v0.169.1`, third_party/codex, whose license and notice the
  control plane's release carries) or Codex's entry for a model it does not know, renamed to the gateway's name,
  listed in the picker, without an upgrade, notice or review model, and given the window, inputs and effort levels
  of the target `/v1/responses` serves (the model's own attributes when it is the first target; else the target's
  alone; else the entry's levels the provider takes; the default stays Codex's when offered, else medium, else the
  first). The body stays under 1 MiB, past which Codex keeps its bundled catalog (as CLIProxyAPI found): only the
  first entry of each bundled model keeps Codex's instructions, a model Codex does not bundle and a second name for
  the same one get CLIProxyAPI's short ones, and when it is still too big the last entries that keep theirs give
  them up. When even every entry compact is too big (hundreds of names), only the entries that fit are listed, the
  subscriptions' own models before the table's names, then by name (our own choice: no reference trims a catalog);
  the answer's `X-Hypomnema-Omitted-Models` says how many were left out (0 when none) and the gateway logs it. The
  release script's dry run (`RELEASE_DRY_RUN=1`) is how a test checks that Codex's license and notice go out with
  the control plane. Codex then lists the models in `/model` instead of its bundled ones, and a level it sends is one the
  gateway passes on.
- Connect a tool opens from the Gateway keys header with no key chosen, or from a row with that key chosen
  (issue #1235). The page (`/settings/connect`, issue #907, after 9router's CLI tools page) has a card for each of
  Claude Code, Codex, omp and OpenCode with a key (the owner's keys whose value is stored; a key opened with its
  row's Connect on Gateway keys even without, its files then holding `<your gateway key>`), a model the key may use
  from the tool, and the files with their paths and copy buttons; a card shows and copies only the answer for the
  key, model and tool chosen now, not an earlier one kept while the next is read. `GET
  /gateway/keys/{key_id}/connect/{tool}?base_url=&model=` (the owner's, `no-store`) answers the models, the model
  chosen (the one asked when offered, else the first; `<model>` when none), `key_stored` and the files, written by
  `internal/shared/agentconfig`, which also writes the workers' omp and OpenCode files
  (`internal/node/acp/agents.go`, one model each): `~/.claude/settings.json` (the env block: the gateway's root,
  the key, the model pinned for Opus, Sonnet and Haiku, model discovery on, the model's window as
  `CLAUDE_CODE_AUTO_COMPACT_WINDOW`), `~/.codex/config.toml` (the provider `hypomnema` on Responses with
  `model_catalog_url` and the key as `experimental_bearer_token`, no WebSocket), `~/.omp/agent/models.yml` (the
  provider with `discovery: proxy`, which reads every model of the key from `/v1/models`) with
  `~/.omp/agent/config.yml` (`modelRoles.default` the chosen model), and `~/.config/opencode/opencode.json` (every
  model of the key with its window and largest output, the chosen one as `model`). Nothing is written onto the
  machine the tool runs on.
- `POST /v1/chat/completions` forwards the request to the model's first target, as 9router-go does: the body is
  read as a map of its top-level keys, the model's name is replaced by the provider's and everything else goes
  through, each value as the bytes the client sent. The client's headers are not forwarded; the provider's key comes
  from the vault, so a provider served by the gateway names it as `vault:<name>`. Bodies are limited to 32 MiB
  (`/v1/messages` and `/v1/responses` too; 413 `request_too_large` above it), the request limit pi's catalog and
  Hermes state for Anthropic (issue #675; it was 10 MiB, 9router-go's). A body has an hour to arrive, not the
  server's 15 s read timeout, as a file uploaded to the client API (issue #977: a Codex conversation of megabytes,
  passed on by a proxy as it came, was cut at 15 s and answered 400); none of 9router-go, CLIProxyAPI and LiteLLM
  bounds the time a body takes. A body that cannot be read is answered 400 and logged (`modelgateway.body_unread`)
  with the key, its `Content-Length`, `Transfer-Encoding` and `Content-Encoding`, the bytes that came and the time.
- A stream is asked for its usage (`stream_options.include_usage`) whether or not the client asked, and the
  usage-only frame is kept from a client that did not. Data lines are passed on as the provider sent them;
  comments are not. A stream whose provider sends nothing for 5 min, or that ends without a finish reason or its end
  mark, ends with an error event (`upstream_truncated`) instead of looking whole.
- The next target is tried when one gives no answer, or refuses with a cooling code that moves on (issue #1335,
  `modelgateway/chat.go` `codeMovesOn`, the same classifier as an account's rest): `usage_limit`, `rate_limit`,
  `billing`, `auth` or `overloaded` (5xx and 529 included), and only while nothing was sent to the client; on every
  chat route (`/chat/completions`, `/responses`, `/messages`, and the control plane's own completions). A failure
  no code names (`unknown`) does not move on, nor does a refusal of the request itself (a 400, 413 or 422 without
  a throttle's words), as Bifrost rotates on its failure classes but not on `caller_fault` or `unknown`
  (`docs/features/retries-and-fallbacks.mdx`). A refusal of the request's content ends the turn: it reads
  `unknown` whatever its status, a 403 included (OpenRouter's moderation 403 with `flagged_input`, its typed
  refusal with `error_type: "refusal"` and the provider's `bio_policy` or `cyber_policy` in `error.metadata`, read
  before the status, and the codes and words LiteLLM maps to `ContentPolicyViolationError`), while a 403 that
  refuses the key moves on. Such a refusal is not tried on the subscription's next account either, and rests no
  account: a 4xx that reads `unknown` costs the account nothing. A target that is
  skipped because none of its accounts exists keeps the code of the move before it in the record. Any other answer
  of a provider reaches the client with its status and body. When no target can be reached
  the answer is 502; the gateway's own refusals are 401 (key), 403 (the key may not use the model), 400 (the model
  is not declared, or the body is wrong) and 413.
- A provider is of one of two sorts. An `openai_compatible` one is data the owner declares (a base URL, a key in the
  vault, its models), and its adapter passes the request and the answer through. The owner removes a declared
  provider with `providers rm` (`DELETE /providers/{name}`, issue #610); one a bot, a chat, a profile version or a
  gateway model's target still names is kept, with what uses it in the error, and its models go with it. A built-in one is seeded by a
  migration and has an adapter of its own, which translates both ways and handles everything specific to its vendor;
  the answer it returns is already in OpenAI's chat format, so failover, the stream's end and the usage record work
  the same for both.
- A built-in provider runs under the accounts of its kind logged in on the control plane, several when there are
  several ([research](docs/research/2026-11-10-several-accounts.md); every rule is one a reference has):
  - A request's session (its prompt cache key) hashes to a home account and every request of that conversation
    starts there, so the account's prompt cache stays warm (the cache is per account; omp `affinity.ts`, 9router-go
    `session_affinity.go`, CLIProxyAPI `selector.go`). A cooling home is stepped over to the next account and
    returned to once it is free. A request with no session takes the next account round-robin, to spread load. The
    home is a hash over all the runtime's accounts sorted by id, so a cooldown is a detour, not a move.
  - Inside one request the next account is tried when one answers 401 (after one refresh of its tokens), 402, 403,
    429, 502, 503 or 504, each account once and only before anything was sent to the client (9router-go, CLIProxyAPI).
    A missing or invalid saved credential, a rejected grant, or a 401 that remains after refresh makes that
    credential version require a new sign-in, as shown in the accounts list and web settings. A temporary renewal
    failure (such as a 429 or 5xx at the token endpoint) skips the account for the call but keeps it active and uses
    the existing refresh back-off. Cancellation and transport errors keep their existing behavior. Claude setup
    tokens are sent unchanged, without refresh or a sign-in mark from this path. From: 9router-go `fallback.go`
    and `oauth_lock.go`, CLIProxyAPI `conductor_execution.go` and `conductor_refresh.go`, and omp `auth/select.ts`
    and `auth/refresh.ts` (#849).
    Reading an account's list of models marks such a credential the same way, since a Codex or Antigravity account
    whose list cannot be read is never picked for a model (issue #814).
    When none serves, the client gets the last refusal; a Codex 402 keeps its status, type and code but says the
    gateway's own words, never the backend's body, which may echo a secret (issue #1485; sub2api's message for an
    upstream 402, `openai_gateway_upstream_errors.go:792-795`), on the Chat Completions and Messages routes and a
    Chat Completions stream's refusal; the next account or target, the usage row and a policy refusal, whose words
    the client still gets, are read from the backend's body (`hideCodex402`, `forClient`). A 402 frame inside a
    `/v1/responses` stream answered 200 is passed on as sent; when none could even be tried, a 429 with `Retry-After` to
    the time the first is free (CLIProxyAPI). For Codex accounts, when the first is free in more than a minute
    (OpenClaw's `maxRetryDelayMs`, past which a 429 fails over), that 429 has the backend's own shape for a used-up
    plan, `{"error":{"type":"usage_limit_reached","code":"account_unavailable","resets_at":<unix>}}` (issue #756):
    the Codex CLI ends its turn on that type, where it retries any other 429 after the whole `Retry-After`, five
    times, and a worker would wait for hours with no word (codex-rs 0.169.0 `codex-api/src/api_bridge.rs:221-252`,
    `core/src/responses_retry.rs:142-167`). The node reports that turn `rate_limited`, and the scheduler waits
    `RateLimitCooldown` before it runs the Task again.
  - A failure cools the account down, with 9router-go's numbers: until the reset the provider names, at most 2 hours;
    1 hour for a quota that is used up with no reset named; 2 seconds, doubling with each failure in a row up to 5
    minutes, after a rate limit or an overload (the count is in memory and an answer clears it); 1 hour, the usage
    wait, after a refused key or sign-in (`auth`) or spent credits (`billing`), or the provider's reset when later
    (at most 2 hours), never a shorter `Retry-After`, since nothing changes until the owner signs in again or pays
    (issue #1335; OpenClaw's billing off-time; the same for an image model's rest and an Antigravity model's wait on
    a spent credits balance), and the Models page's account card
    says what to do, "Sign in again" ("Add a new key" for an OpenCode key) or, only when a code or the words say
    credits or a balance are spent, "Add credits" (else "Payment or workspace problem"; a Codex billing code is kept
    before its words, issue #1414); 2 minutes after another 401, 402 or 403; 30 seconds after another 5xx. A Claude account rests by its code (issue #1335):
    `usage_limit` (the unified status `rejected`, or a 429 whose words name its 5-hour or weekly limit) until
    Anthropic's unified reset, or the hour when none is named; `rate_limit` the short doubling
    wait, or the `Retry-After` it names, never the window's reset that every answer carries.
  - A call that its caller ends is no failure of the account: a call of the in-process `Complete` ended by its own
    deadline or cancel (issue #1620), and a request on an HTTP route (`/v1/chat/completions`, `/v1/messages` and its
    `count_tokens`, `/v1/responses`) whose client leaves (issue #1621). When the read of the answer fails because the
    caller's context ended, the account rests neither whole nor for the model. `Complete` tries nothing more and
    returns the context's error, recorded `client_gone` with no provider error. A route answers and records as it did
    before (owner, 2026-12-01): the chat route `client_gone`, `/v1/messages` over a translated answer the refusal of an
    answer that ended early, `upstream_error`, and an answer passed on whole, as the provider sent it and not as a
    stream, `ok`. An account's failures in a row are cleared once its answer is complete, not at its 200: once it was
    read to its end, once a relay wrote the whole frame of its end event to the client, the provider having sent no
    failure (`response.completed` or `response.incomplete`, `message_stop`, a finish reason or `[DONE]`, each known by
    its JSON type or field, never by words in a text; for `/v1/messages` over a chat answer, its translated
    `message_stop`), as the Codex CLI closes right after `response.completed`, or once it ended while the client was
    still there. So a caller that leaves before then neither clears nor counts them. An
    Antigravity account's quota is still read at its 200. A failure or an end the provider sent before still counts
    and rests as above, and so do the gateway's own limits (CLIProxyAPI `isConnectionLifecycleError` and its stream's
    success only while the context lives, Bifrost `newBifrostCtxDoneError`). A known limit: a provider read error at
    the same instant as the caller leaving is taken for the caller's (issue #1623).
  - A deactivated ChatGPT workspace (issue #1414) is no rest: ChatGPT's exact code `deactivated_workspace` (402,
    under `detail.code`, read by `codex.ParseFailure` and by the limits call, before the 402 rule, and compared as
    sent, never trimmed, issue #1485; words alone do not count) reads `workspace_deactivated`, and the gateway (`WorkspaceAccounts.TakeWorkspaceOff`) or the limits
    call takes every Codex account with that `external_id` out of use in one write (`orchestration.TakeWorkspaceOff`:
    status `disabled`, `accounts.off_code`, `off_reason` (code and short message, secrets removed) and `off_at`),
    as sub2api stops every account of one `chatgpt_account_id`. Accounts of other workspaces do not change. Only the
    owner's enable turns one on, clearing those columns; no timer, limits read, sign-in refresh, new sign-in or limit
    reset does, the limits of such an account are not read (its last reading is given, `unavailable:
    workspace_deactivated`), a limit reset is refused (409), and `POST /accounts/{id}/workspace-check` ("Check
    again") makes one limits call and shows its answer, turning nothing on. The owner gets one open Inbox item of
    the new source kind `account` (`inboxstore.TellAccount`, keyed by the workspace and the first `off_at` still
    off, so failures at the same time make one) naming the accounts and the gateway keys that used them in the last
    7 days. The Models page shows the workspace's accounts as one group, "Workspace deactivated by OpenAI", with no
    "Add credits" or reset button, their old limits marked with when they were read.
  - A Claude account Anthropic refused for good (issue #1763, `modelgateway/claude_refused.go`) is no rest either:
    a 401 whose message starts "OAuth (access) token has been revoked" once the refresh did not bring it back (the
    fresh token refused too, or `modelgateway.ErrCannotRenew`: the refresh token refused as a dead grant, a 400 or 401
    `invalid_grant` that is no `account_on_hold` (`subscription.ErrRefreshTokenDead`, Claude Code's
    `known_dead_refresh_token`), or a setup token, which has no refresh), or a 403 `permission_error`
    whose code is `organization_disabled` or whose words say "organization has been disabled" (Claude Code's and
    sub2api's own readings). `RefusedAccounts.TakeAccountOff` takes that one account out of use
    (`orchestration.TakeAccountOff`: `off_code` `account_refused` with Anthropic's code and short words and
    `off_at`; an account already off keeps its time and words), only while the refused token set's vault version is
    still the account's current one, checked in the write itself, so a late 401 after a new sign-in records nothing;
    its siblings do not change. A refresh that fails for another cause (`invalid_scope`, an account on hold, the
    endpoint out of reach), another 401 or 403 (such as `oauth_not_allowed_for_organization`) and a 429 rest as
    before.
    The owner's enable clears it, and the owner gets one Inbox item (`TellAccount`, keyed by the account and its
    `off_at`) naming how long it lived. `GET /accounts` gives each account's `created_at`; `accounts list` and the
    Models page say when each was added and, for an account off, since when and how long it lived (`off_at −
    created_at`).
  - Why an account rests is one closed set for every adapter (issue #1305, `modelgateway/cooling_code.go`):
    `usage_limit` (a plan's window or allowance used up), `rate_limit`, `billing` (credits, a balance or a budget
    spent), `auth` (the key or sign-in refused), `overloaded`, `unknown`. One classifier reads every refusal, the
    structured code first, then the status, then the words, with opencode's code sets and words
    (`provider-error.ts`): a 402 is always `billing`; a billing code (OpenCode's quota codes, Google's
    `INSUFFICIENT_G1_CREDITS_BALANCE`), a usage code (`GoUsageLimitError`, `FreeUsageLimitError`, Codex's
    `usage_limit_reached`, Google's `QUOTA_EXHAUSTED`), an auth code, or a server code on no 4xx decides; then
    401/403, a 429 (its words say a spent balance or a used-up plan, else a rate limit), a generic throttle code
    (`rate_limit_error`, read after a 429's words since Anthropic-shaped endpoints put it on every 429), a 5xx;
    then the words alone. A Claude 429 is `usage_limit` with `anthropic-ratelimit-unified-status: rejected`
    (OmniRoute `isClaudeUsageWall`) or when its words name its 5-hour or weekly limit (issue #1335), else
    `rate_limit`; an Antigravity model that waits on a used-up quota is `usage_limit`, one that
    waits on a throttle `rate_limit`, either `billing` when Google says the credits balance is spent; a suspended
    account or one to verify is `auth`. The waits are unchanged, a Go 402 `GoUsageLimitError` keeping the used-up
    allowance's hour (since #1335 the waits follow the code, above). The reset a refusal names is read from its headers first
    (`retry-after-ms`, `Retry-After` as seconds or a date, `x-ratelimit-reset-ms`, `x-ratelimit-reset`,
    `x-ratelimit-reset-after`), else from its words, the pairs after "resets in" summed ("2hr 15min", "3 days";
    omp `extractRetryHint`); Claude's unified reset comes before both for a `usage_limit`. The account's cooldown keeps the code
    (`account_cooldowns.code`, checked against the set; a node Dispatch's rate limit is `rate_limit`) beside the
    provider's own message (`reason`); the accounts API gives `cooling_code` and `cooling_reason`, `accounts list`
    prints both, and the Models page's account card says the code in words ("Usage limit, resets 12:42 AM", "Key
    refused until …", "Credits spent until …", "Rate limited until …", "Provider overloaded until …", "Resting until
    …" for `unknown`) with the message as its title. The Images page says the code and the message of the account
    free first (`ImageProviderLink.cooling_code`, `cooling_reason`); the Web search page's subscription link that
    rests because its accounts do says theirs (`WebSearchLink.cooling_code`, `cooling_reason`, from
    `websearch.AccountRefused`), and so does one whose own search was refused: Antigravity's search answer carries
    the code it read from Google's ErrorInfo reason (`cooling_code` in its error body: credits spent is `billing`,
    `QUOTA_EXHAUSTED` `usage_limit`), any other the shared classifier's.
  - A cooldown only grows (`UpsertCooldown` keeps the later `until` and raises `account_cooldowns.revision`) or
    expires, with one exception (issue [#1438](https://github.com/kl3inIT/hypomnema/issues/1438)): a `usage_limit`
    cooldown ends early when the account's quota came back. After a limit reset the vendor accepted
    (`subscription.Service.UseReset`), the reading made after it ends the cooldown read before the reset when it is
    made now, has windows and every window is below 100 % (OmniRoute `resetCreditCooldownRelease.ts`,
    `everyQuotaWindowReplenished`); a failed, earlier, empty or still used-up reading ends nothing. For a quota that
    came back another way (a reset used on the vendor's site), the owner's `POST /accounts/{id}/limits/back`
    (`EndAccountUsageLimit`, the card's "Use again now", shown only during a `usage_limit` rest of an account whose
    vendor says its limits) reads the limits again with the same checks, uses no reset, and answers 409 with why
    when they fail. An ordinary reading, the card's refresh included, never ends a cooldown. The end is
    `orchestration.EndUsageCooldown`: in one transaction it deletes the cooldown only if its until, code, reason and
    revision are still the ones read (OmniRoute `clearConnectionErrorIfUnchanged`), so a 429 met meanwhile, even
    with the same until, code and reason, keeps it; then it ends the waits that cooldown caused for models the
    account serves: `gateway_model_cooling` rows (any route) whose `resets_at` is exactly the cooldown's `until`, the
    gateway having written the first moment an account of the model's targets is free, and, for a ready Task whose
    last gateway Dispatch ended `rate_limited` at that time on such a model, the Dispatch's `resets_at` and the
    Task's `not_before`. A wait at another time, another provider's model, a retry's back-off, a running fallback
    and the gateway's in-memory rests of one model on an account stay.
  - A request for an Antigravity or Codex model (chat on `/chat/completions`, `/responses` and `/messages`, and
    Antigravity's images) goes only to the accounts whose own list (read as the gateway's models are) has it, as
    CLIProxyAPI routes a model only to the auths that registered it (`sdk/cliproxy/auth/conductor_selection.go`
    `authSupportsRouteModel`, :1419-1431, applied at :1687; issue
    [#814](https://github.com/kl3inIT/hypomnema/issues/814), owner's design of 2026-11-18). Every rule here then
    orders those. An account whose first list is being read is waited for, at most 30 s; while no account is known to
    have the model and one's list is not known (still being read, or never read), the request gets a 429 to try
    again in 30 s, never another account in its place; once every list is known and none has the model, it gets a
    404 `model_not_served` (an Antigravity image asked for by name too). The accounts and what is known of their
    lists are taken at one moment, after the lists were read, and the account picked is read again before its token is
    refreshed and again after, the last thing before its token is given: one disabled, logged out or cooling since,
    or whose list no longer has the model, is passed over. A token the vendor refuses (401) is refreshed only while
    the account's list still has the model, checked again after the refresh; otherwise the request goes on to the
    next account. An account held for last (near its quota) is checked again right before it is sent to, and sent the
    token it was given. When the only account whose list had the model loses it meanwhile (a refresh in between,
    or after a 401), the request is answered as at the start: the 404 `model_not_served` when every list is known,
    the 429 to try again in 30 s while one is not; the 401 of an account that lost the model is not passed on. The
    gateway's 404 for one target of a model does not answer for the others: the next target is tried, and the 404
    is the answer only when no target answered or cools. A `<provider>/<model>` name of Codex or Antigravity that
    the provider's list does not have, such as one dropped by the hourly reading or not read yet, is routed by the
    accounts' lists as a listed one is, on chat, `/responses` and `/messages`: served by an account whose list has
    it, the 429 while a list is not known, the 404 `model_not_served` once every list is known, never 400
    `model_not_found`. A name below the provider's `min_versions` is the 404 `model_not_served` at once, whatever an
    account's list says, so the floor holds on this path too. Reading OpenCode Go's wire
    and a model's window during a request waits no later than the request's one 30 s wait. Every request for a Codex
    or Antigravity account names its model (`underAccounts` refuses one that does not). Codex's images (`gpt-image-2`) and searches (`gpt-6-luna`)
    and Antigravity's searches (`gemini-2.5-flash`) call models those lists do not name, so they go to any account,
    as before (owner, 2026-11-18). Claude's requests are not narrowed: its list does not name every model it serves,
    and it is the first account's.
  - An Antigravity account with a tenth or less of a model's quota left is used after the others, not refused (omp's
    reserve, at opencode-antigravity-auth's 90 %). The quota is asked of Google after a successful request, at most
    every 15 minutes per account, and trusted for 30; an account whose quota is not known is used.
  - The gateway applies the owner's find→replace rules to the Antigravity system instruction before sending it
    (issue #591): Google answers a false 429 to a system prompt its filter flags (an agent's identity sentence, a
    harness marker), and the owner, who accepts the account risk, rewrites it. The rules are empty by default, so
    nothing is changed unless the owner sets them; only the system instruction is touched, as CLIProxyAPI does.
    Hypomnema ships no default rules and does no automatic cloaking (9router disabled its own).
  - Antigravity counts its quota in groups, Gemini, Claude & GPT and Gemini 4 Argon, each with a five-hour and a
    weekly window that every model of the group draws on (issue #576). On a 429, when the account's limits say a
    window of the model's group is used up, the model waits on that account until the window resets, whatever
    Google's answer named; 9router-go blocks a group's models the same way
    (`internal/handlers/chat/antigravity_quota.go`, `IsAntigravityModelBlocked`).
  - A Claude or Codex account with a tenth or less of its whole quota left is kept in reserve
    ([research](docs/research/2026-11-11-account-reserve.md)): it comes after the accounts that have more in the
    order above, a session's home too, and serves only when no other can; when every account is in reserve the
    order is unchanged (omp `select.ts` and `rank.ts`, at the same tenth). What is left is read from the headers of
    each answer served under the account, with no further call: one minus the fuller of Anthropic's 5-hour and 7-day
    windows (`anthropic-ratelimit-unified-*-utilization`) or of Codex's primary and secondary windows
    (`x-codex-*-used-percent`), as omp reads them. The reading is in memory and trusted for 30 minutes; an account
    with none is used.
  - OpenCode Go's keys are ranked the same way from the 5 hours and the week of their limits call (below), as omp
    ranks a pool of Go keys (`opencode-go.ts` `opencodeGoRankingStrategy`); the month is shown only.
  - Since issue #319 the accounts of Claude and Codex are ranked as omp ranks them (`subscription/rank.go`, after
    `rank.ts`, `select.ts` and `usage-report.ts`): from each account's windows, the newer of its last answer's
    headers (Codex's `x-codex-{primary,secondary}-{used-percent,window-minutes,reset-at}` too now) and the limits
    call, trusted for 30 minutes, the reserve goes last, an account whose 5 hours are 85 % used or more after the
    others, measured before unmeasured, then the week's required drain (the part left for each hour until it
    resets) highest first, its used part lowest, then the same of the 5 hours; ties keep the order above. A
    conversation stays on the account it was served on while its cache may be warm (on Claude an hour after its
    last request, as omp's `stickyWarmMs`; elsewhere as long as it is remembered), unless that account is in
    reserve and another is not; a new or cold one, and a request with no conversation, takes the ranked first.
    The conversation → account map is in memory and forgets one idle for a day.
- `codex-subscription` (kind `codex_subscription`, after 9router-go, CLIProxyAPI and the Codex CLI;
  [research](docs/research/2026-11-10-codex-subscription-adapter.md)) is the first built-in provider. It runs under
  the Codex accounts logged in on the control plane (above).
  - `modelgateway/codex` holds the translation, with no network in it. A chat body becomes a Responses body: system
    and developer messages become `instructions`, a tool call and its result become items tied by a call id, tools
    are flattened and not strict unless the client says so, `response_format` becomes `text.format`,
    `reasoning_effort` becomes `reasoning.effort` with a summary asked for. Only what the backend takes is sent:
    sampling settings, token limits, `user`, `metadata` and `stream_options` are left out. Tool names and call ids
    are made to fit the backend (64 bytes, a narrow alphabet) and the names are mapped back in the answer. The
    models `gpt-6.2-sol`, `gpt-6.2-astra`, `gpt-6.1-sol`, `gpt-6-sol` and `gpt-6-luna` take the "lite" shape the
    Codex CLI sends them: tools and instructions at the head of the input, one tool call at a time, reasoning over
    every turn with no summary.
  - The call goes to `chatgpt.com/backend-api/codex/responses`, always as a stream, with the account's access token
    and ChatGPT account id, the Codex CLI's `originator`, `User-Agent` and `version` (constants that need upkeep:
    Codex 0.169.1 since issue #795, the version the model list names too), and a session and prompt cache key that
    are the client's `prompt_cache_key` or one derived from the gateway key.
  - The backend's events become chat chunks: text, the reasoning summary as `reasoning_content`, tool calls by
    index with their arguments sent once, then the finish reason (`tool_calls`, `stop`, or `length` for an answer
    cut at the token limit) and the usage in a chunk of its own. A client that did not ask for a stream gets the
    whole answer as one completion.
  - A 401 refreshes the account's tokens once, through the vault, and the request is sent again. A usage limit
    (`usage_limit_reached`) cools the account down until the time the backend names, as a worker's rate limit does,
    and the client, or the model's next target, gets a 429 with `Retry-After`; while every account cools the backend
    is not called. Any other refusal reaches the client with the backend's status and body. An error inside the
    stream before anything was shown becomes an error status, so the next target can be tried; after, the stream
    ends as a cut one.
  - Not built: reasoning carried from one turn to the next, hosted tools (web search, images), the list of models
    read from the backend, a choice among several accounts beyond the first that is free.
- `antigravity-subscription` (kind `antigravity_subscription`, after six implementations and Google's own client;
  [research](docs/research/2026-11-10-antigravity-subscription-adapter.md)) serves Gemini, Claude and gpt-oss models
  from the Antigravity accounts logged in on the control plane (above). Antigravity's terms name this use as a breach that may end the
  account; the owner chose to build it knowing that, and the provider adds nothing to pass for the IDE beyond its
  user agent: tools keep their names, no tool or prompt is added, no `requestType` is sent.
  - `modelgateway/antigravity` holds the translation. A chat body becomes
    `{project, model, userAgent, requestId, request}` with the conversation in Gemini's shape: system messages as
    the instruction, a tool call as a `functionCall` part and its result as a `functionResponse` part of a user turn
    with the call's id and name, turns of one role merged, the user speaking first and last. The first call of a
    model turn carries `skip_thought_signature_validator`, the word Google's own client writes where a thought
    signature is missing, since a chat client sends none back. Tool schemas are cleaned of what Gemini refuses, and
    a tool with no parameter gets one. Function names are made to fit and mapped back. A Gemini model's
    `reasoning_effort` becomes a thinking level; the output limit is capped at 64000.
  - The call goes to `daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent`, always as a stream, with
    the account's token and project and the IDE's user agent (`internal/controlplane/cloudcode`).
  - The backend's chunks become chat chunks: text, thoughts as `reasoning_content`, each tool call whole, then the
    finish reason and the usage, which counts thought tokens as output.
  - An account runs at most 3 requests at once; one more gets a 429 at once. A quota that is used up makes that model
    of that account wait until the reset Google names (half an hour when it names none), a rate limit as long as
    Google asks; meanwhile the model is not sent to the backend, and other models are. No capacity at Google makes
    nothing wait. These waits are in memory. A 401 refreshes the tokens once.
  - An account Google suspended for its terms is taken out of use for a day; the cooldown's reason, with Google's
    link, shows in `accounts list`. One Google wants verified is marked and rests on a growing schedule (above,
    issue #822). Either answer is a 503, so the next account, or the model's next target, serves the request.
  - The models the provider is seeded with are names read in the references; the ones Google serves an account are
    what `accounts models` lists, and the owner applies the provider again with those when they differ.
  - Not built: real thought signatures kept across turns, images by URL, Google search as a tool, the provider's
    models kept in step with the account's by itself, several accounts rotated.
- `claude-subscription` (kind `claude_subscription`, after 9router-go and CLIProxyAPI;
  [research](docs/research/2026-11-11-claude-subscription-at-a-gateway.md)) serves Claude models from the Claude
  accounts logged in on the control plane (above), by their full names (`claude-opus-5-5`, `claude-sonnet-5-5`,
  `claude-haiku-5-5`, `claude-fable-5-2`); Claude Code's short names `opus`, `sonnet`, `haiku` and `fable`, seeded
  beside them, were removed with any gateway model of those names served from it (migration 00070, issue #410).
  Anthropic forbids routing a subscription through other software
  and reroutes a request that does not look like Claude Code's; the owner chose to build it knowing that, so the
  provider dresses each request as Claude Code's, which is what makes it work at all.
  - `modelgateway/claude` holds the translation. A chat body becomes an Anthropic Messages body: system messages
    lifted out, a tool call and its result tied by a sanitized id, turns of one role merged, `reasoning_effort`
    thinking in the form the model takes (issue #986, 9router's `capabilities.js` table): adaptive with
    `output_config.effort` for Haiku 5.5, Sonnet 4.6+ and 5.x, Opus 4.6+ and 5.x and Fable 5.x (minimal is low,
    xhigh is high on a 4.6 model, a client's own effort kept), a thinking budget for older models, `max_tokens`
    filled when absent.
  - The disguise (9router-go `claude_cloaking.go`; CLIProxyAPI `checkSystemInstructions` for a client that is not
    Claude Code): the request carries the `oauth-2025-04-20` beta on a Bearer token and Claude Code's identity
    headers; the top-level system is made exactly Claude Code's — a billing block then the line "You are Claude Code,
    Anthropic's official CLI for Claude." — and the client's own system text is moved under the first user turn as a
    `<system-reminder>`, so Anthropic's classifier reads a Claude Code prefix; a `metadata.user_id` stable per token;
    the client's tools renamed with an `_ide` suffix among the twenty Claude Code decoy tools, undone in the answer.
  - Prompt caching, as the Codex adapter has it: the billing block's fingerprint is deterministic (CLIProxyAPI
    `computeFingerprint`, not 9router-go's random build and body hash) so the prompt's top is byte-identical between
    turns, and the cache breakpoints Claude Code sets go on — the system prefix, the last tool, the last message
    (pi/omp `applyAnthropicCacheControl`); the system's is on the last block of the client's own system (its last
    reminder), not on Claude Code's identity line, so a new conversation reads that prompt from the cache, and a
    client that marked its system keeps its own instead (issue #520, omp `applyHeadCaching`), each kept an hour (`ttl: 1h`, with `extended-cache-ttl-2025-04-11` among
    the betas; issue #397, as Claude Code, omp, CLIProxyAPI and 9router-go keep a subscription's cache); a client's own breakpoint
    with no ttl is kept an hour too, one it gave a ttl keeps it, and a one-hour breakpoint after a shorter one loses
    its ttl, as Anthropic reads them tools, system, messages; issue #409, CLIProxyAPI `normalizeCacheControlTTLDoc`).
    A client's breakpoint on a text or image part stays on its block (a blank text part is dropped and hands its
    breakpoint to the block before), one on a whole message goes on its last block, and a tool message's goes on the
    `tool_result` block, never inside its content, which Anthropic refuses (issue #482, CLIProxyAPI
    `AttachCacheControl`, `AttachMessageCacheControl`, `AttachToolMessageCacheControl`). A system or developer
    message (pi sends its system prompt as one to a model that reasons) becomes system text blocks keeping their
    breakpoints, which the disguise carries onto their reminders. Anthropic takes four breakpoints at most, a 400
    past that: the extra ones go, the system's but its last first, then the tools' but the last, then the
    messages' earliest first, then the system's and tools' last, then a top-level one (issue #504, CLIProxyAPI
    `enforceCacheControlLimitDoc`). A probe
    (Claude Code's own `quota`/`ping` check) is left minimal, with no decoys and no breakpoints.
  - The call goes to `api.anthropic.com/v1/messages?beta=true`, always as a stream, with the account's token in the
    Bearer header (never the api-key header), a refresh on a 401, a cooldown on a 429.
  - The backend's Messages events become chat chunks: text, thinking as `reasoning_content`, each tool call with the
    client's name again, then the finish reason and, in a stream, a last chunk with no choices and the usage (as the
    Codex stream ends; before issue #389 a stream carried none and was recorded as estimated), which counts the
    cache read and written as prompt tokens and says each.
  - Not built: uTLS fingerprinting, a signed `cch`, header order and casing forced over the wire, model-specific
    thinking tables, several accounts rotated.
- `opencode-go` (kind `opencode_go`, issue #854, seeded by migration 00120;
  [research](docs/research/2026-11-18-opencode-go-provider.md)) serves OpenCode Go, OpenCode's subscription for open
  models, as `opencode-go/<model>` under the Go keys the owner added as accounts (above). The owner chose no limit on
  which callers may use it (owner, 2026-11-18).
  - Each model is called at `opencode.ai/inference/go` on the wire Go's model list names for it
    (`modelgateway/opencode_adapter.go`): OpenAI's chat at `/openai/v1/chat/completions`, OpenAI's Responses at
    `/openai/v1/responses`, Anthropic's Messages at `/anthropic/v1/messages`; a model whose wire is not known yet is
    called on chat, the provider's API in models.dev. Gemini models (`generate-content`) are not served.
  - The chat route passes a chat model the request as `openai_compatible` does. A Messages model is asked with the
    Claude translation without its disguise and without the gateway's cache breakpoints (`claude.Options.Plain`), a
    Responses model with the Codex translation without its lite shape (`codex.Options.Plain`); their answers become
    chat chunks as the subscriptions' do. `/v1/messages` and `/v1/responses` pass their own wire's models the body
    (above); `/v1/responses` translates for a chat model (issue #1144, above).
  - Each call carries the key (`Authorization: Bearer`, or `x-api-key` with `anthropic-version: 2023-06-01` on
    Messages), `User-Agent: hypomnema/<version>` and `x-opencode-session`, a hash of the gateway's session: the
    client's `prompt_cache_key` or session header, else its gateway key. The session also picks the key, as for
    every built-in provider.
  - A usage limit (above: a 429 whose words say "usage limit", 5-hour, weekly or monthly, or any refusal naming
    `GoUsageLimitError`) rests that key until the reset Go names (its headers, else "Resets in 2hr 15min"), with no
    cap (an hour when it names none), and the request moves to the next key at once (opencode `QUOTA_TEXT` and
    `QUOTA_CODES`, issue #1305). Any other refusal rests the key as every built-in provider's account rests (above).
  - Go's limits are an allowance of its paid models alone (issue #1424; opencode `console/go.mdx` "Usage limits"): the
    key's rest on one is labeled `usage_limit`, a 402 `GoUsageLimitError` too, and a request for a free model passes
    it (`subscription.WithFreeModel`), so the free models are still served, as a chain's fallback too, and the
    gateway writes no wait for them that placement would hold work by. A model is free when Go's own list prices it 0
    in and out (`ServedModel.Free`, `ServedFree`); one it gives no price is not, whatever its name says. A free
    model's own refusal rests that model of the key in memory, as a Codex model's lack of capacity does (above); a
    refused key or spent credits still rest the key for every model, and a refusal of the request's content rests
    nothing. Migration 00205 (`free_go_models_wait_no_more`) forgot once every Go model's wait written before.
  - Not built: the "Extra Usage" balance, a per-model wire for pi's `models.json` (pi speaks chat to a
    Go model), moving the `ocg/*` models off 9Router on zm (#670).
- OpenCode Zen (kind `opencode_zen`, issue #965) is gone (issue #1707; owner, 2026-12-02). Migration
  `remove_opencode_zen_provider` deletes every provider of kind `opencode_zen` with its models and hidden models,
  after leaving what named one without it, as 00156's Down did: a Task's Zen model is taken off; a profile version,
  Bot, Bot version or chat on Zen keeps no model and no fallbacks, since fallbacks follow a primary
  (`CheckFallbacksTx`), so it saves and restores again; another keeps its fallbacks but Zen's; the gateway's Zen
  targets go (a gateway model with no other target with them). A profile version's YAML, as the editor shows and
  Restore applies it, leaves out a provider or model its row no longer has and keeps the effort the row kept
  (`model: {effort: high}`), writing out YAML aliases and merge keys first (`EditableSource`). An undo of a Bot's
  change checks its fallbacks as a save does, so it never puts back a fallback whose provider is gone. A role routing the owner applied,
  a gateway model's YAML and a gateway key's list of models are left as written, Zen's names in them included. Past
  `gateway_usage` rows stay as history, and an account of runtime `opencode_zen` stays until the owner deletes it,
  served by nothing. Its Down seeds `opencode-zen` again as 00156 did, without what Up took off.
- `opencode-free` (kind `opencode_free`, issue #1706, seeded by its migration unless the owner already named a provider
  `opencode-free`, which is then left as it is; its way back clears what names it as 00156's does for Zen) serves
  OpenCode's free models as `opencode-free/<model>` with no account and no key, done as OmniRoute does it (owner,
  2026-12-02; OmniRoute `73b23ce051`, 9Router `5ae63d2`, both MIT, `third_party/omniroute/NOTICE`,
  `third_party/9router/NOTICE`). Its list is OpenCode's public one (above); a model not in it is refused, under
  `opencode-free/<model>` (`model_not_found`) and as the target of a gateway name made before it left the list
  (`upstreamFor`: not served, so the name's next target or the Bot's fallback is tried). A Bot or profile whose free
  model left the list keeps naming it, and its requests are refused until the owner chooses another. No role chain
  or profile names a free model.
  - Chat completions only (`modelgateway/opencode_free_adapter.go`, `modelgateway/opencodefree`): the chat route
    serves it; `/v1/messages` answers 400 ("served on /v1/chat/completions only") when only free targets are left,
    and `/v1/responses` serves none of them. The request goes to the Bun relay on the
    control plane's host, `http://127.0.0.1:20199/inference/v1/chat/completions` (`Config.OpenCodeFreeRelayURL`),
    which re-sends it to `https://opencode.ai` with its path, headers and body unchanged and streams the answer back
    (`deploy/controlplane/opencode-free-relay.ts`, OmniRoute's `scripts/ops/opencode-free-relay.ts` copied verbatim:
    the free tier answers 429 to any client but Bun's fetch with OpenCode's CLI request, issue #1706's live check of
    2026-12-02).
  - The body is the CLI's (`opencodefree.Body`, OmniRoute `applyCanonicalRelayContract`): `messages[0]` is OpenCode's
    CLI build-agent system prompt for the model and the day, the caller's messages (its system ones too) after it,
    the caller's tools first and then every CLI tool it did not declare by name, `stream: true` with its usage. The
    prompt and the tool schemas are OmniRoute's `opencodeCliPrompt.ts` copied verbatim (`opencodefree/cli.json`).
  - The headers are the CLI's (`opencodefree.Header`; 9Router `opencode-zen.js`, OmniRoute `opencodeHeaders.ts`):
    `Authorization: Bearer public`, `User-Agent: opencode/1.18.31`, `x-opencode-client: desktop`,
    `x-opencode-project: global`, `x-opencode-session` minted as the CLI mints one (`ses_`, 12 hex of
    `~(ms*0x1000+1)` over 48 bits with `ms` less than a day before the start of today, stable for a conversation
    through the day, and 14 base62 of its hash), `x-opencode-request` (`msg_`, the time and 14 random base62),
    `Accept: text/event-stream`.
  - The answer: calls to the CLI tools the gateway declared are dropped from the stream, the caller's own calls keep
    their order numbered from 0, and a `tool_calls` finish with none of them left is `stop` (OmniRoute
    `opencodeInjectedToolFilter.ts`); a caller that asked for JSON gets one completion rebuilt from the stream
    (`translated`, as OmniRoute's `rebuildJsonFromForcedStream`). Its usage is recorded at cost 0.
  - A 429 `FreeUsageLimitError` or 403 `FreeTierError` rests the model in memory, there being no account to rest,
    until the reset OpenCode names (at most two hours), else two minutes, and the request moves on to the model's
    next target and the Bot's fallbacks, its code `usage_limit` or `auth`; it is never sent again in the same shape
    (OmniRoute `opencodeFreeTierRetry.ts`: the request, not the account, was refused). While the model rests the
    gateway answers it as a model whose accounts all rest, and writes the wait placement reads.
  - Not built: OmniRoute's other free-tier machinery (placeholder tools, shape probes, egress throttle, a v2
    fingerprint, proxies), which its own notes say no longer works since 2026-11-05; the Responses and Messages wires
    upstream. `jev-1.13-free` is asked on `/zen/v1/systemone` by the decision route, not here (`POST /v1/systemone`,
    issue #1216, above). OpenCode gates its free tier and has changed the
    gate before; requests carry no account, so a block falls on the control plane's IP.
- `openrouter` (kind `openrouter`, issue #1216, seeded by its migration with no models unless the owner already named
  a provider `openrouter`, which is then left as it is, as Zen's seed leaves one: the decision models are then not
  served, and a decision says why, 503 or 400 "provider "openrouter" is of kind …", with a warning in the log, until
  the owner renames that provider and applies one of kind `openrouter`) holds the OpenRouter keys the owner added as accounts (above)
  for the decision models of `POST /v1/systemone` (above). Its chat models are not switched on: a provider of the kind
  that lists a model is refused when applied, and the gateway has no chat adapter for the kind. Not built: OpenRouter's
  chat models, reading its model list or its key's limits (`GET /api/v1/key`), the attribution headers.
- `qoder` (kind `qoder`, issue #1736, seeded by its migration with 9router-go's rows for Qoder, `ultimate` … `mmodel`
  then `smodel` and `cmodel`, unless the owner already named a provider `qoder`, which is then left as it is; its way
  back clears what names it as `opencode-free`'s does) serves Qoder's models as `qoder/<key>` under the Qoder accounts
  (above), its list then made the accounts' own every hour. It is ported from 9router-go's executor
  (`internal/proxy/executor/qoder*.go` at `1ff84c8b`, MIT, `third_party/9router-go/NOTICE`) into
  `internal/controlplane/qoder`, which the subscription and the gateway's adapter (`modelgateway/qoder_adapter.go`)
  both use. No default role routing, role chain, decision order or fallback names it: its models are picked by hand
  (a chat, a Bot, a profile, a Task's model), the plan's credits being few.
  - The model's `model_config` is the account's list's row, found by its key, its display name's id or a marketing
    alias (`qwen3.7-max` → `qmodel_latest`), read when not known, after an hour, and once more when the model is
    missing (a failed read waits 30 s while none was ever read); Sonus and Cantus have static rows when the list
    leaves them out; a model none has answers 404 `model_not_served`.
  - The chat request becomes Qoder's own payload (`agent_chat_generation`): system and developer messages hoisted
    into `system` (Claude Code's and Kimi Code's identity lines and a capitalized agent name rewritten as 9router-go
    does, so Qoder's queue does not park the request), content flattened but for images, which are uploaded to
    Qoder's file API when inlined, as qodercli 1.1.86 uploads them (9Router PR #5476 at `19a7d87`, issue #1752): a
    `PUT` to `center.qoder.sh/algo/api/v2/image/upload?request_id=<32 hex>`, multipart with the one field `file` and
    a `----qodercli-<hex>` boundary, COSY-signed over the body's length written out with `Cosy-Bodylength` the real
    length (a small one is kept inline when the upload fails, and the gateway logs
    `modelgateway.qoder_image_upload_failed`; at debug level, `modelgateway.qoder_image_request` says what a chat
    with an image sent: each upload and its URL's host, the user turn's blocks, the payload's `image_urls` and
    `chat_context.imageUrls`, and `model_config.source`, no image bytes, URL path or token), tools, tool calls and tool
    results as the client wrote them, `max_tokens` within the model's largest output, the `model_config` without its
    `source` for a chat of text (it sends the chat to the lane that answers 10605 when busy) and with the list's
    `source`, or `system`, for a chat with an image, which Qoder reads only then (decolua/9router#5567), and a larger
    window from its `context_config` when the prompt (about four characters, or one CJK
    character, a token, 15 % headroom) outgrows the selected one. It is JSON-encoded, then encoded for Qoder's WAF
    (base64, thirds reordered, Qoder's alphabet; `Encode=1`), then COSY-signed: the user and the job token AES-128-CBC
    encrypted under a fresh key wrapped with Qoder's RSA key, an MD5 over the payload, the wrapped key, the time, the
    encoded body and the path, a machine id derived from the user, qodercli's `User-Agent`. It is sent to
    `api2.qoder.sh` (a job token's host) as a stream whatever the client asked.
  - Qoder's stream wraps every OpenAI chunk in an envelope; the chunks are given back with the client's model name,
    tool call deltas as Qoder sent them, the finish held until the usage that follows it; a client that asked for
    JSON gets one completion built from them. A refusal is an envelope whose status is not 200, on an HTTP 200: the
    10605 queue is 503 `upstream_busy` with Qoder's wait (15 s to a minute) and rests that model on that account,
    not the account (OmniRoute #18572, #3510), so the next account is tried; a billing block (codes 110, 112, a pricing
    URL) is 429 `qoder_billing_block`, code `usage_limit`, resting the account an hour; a refused login forgets the
    job token and asks once more with a new one, then rests the account as `auth`; a PAT the exchange refuses marks
    the account refused. Another envelope keeps its 4xx or 5xx, else 502.
  - Not built: 9router-go's queue wait (it holds a request up to ten minutes polling Qoder's queue status; the gateway
    moves on instead), the `QODER_CONTEXT_TIER` override, `/v1/responses` to Qoder, prices (its usage is recorded
    unpriced), the CN region, the OAuth device login, the daily check-in, Qoder CLI as a worker runtime. Qoder has no
    public chat API: this imitates qodercli, so a change of Qoder's signing stops the provider until it is ported
    again, and the account could be suspended (issue #1736).
- When all usable accounts for a model on a text route are cooling (issue #803), the gateway answers 429
  `account_unavailable` with `resets_at` and `Retry-After` for the first account to become free, and why that
  account rests: `cooling_code`, also in its message ("… for now (usage limit)", issue #1305; LiteLLM's
  `RouterRateLimitError` names its cause the same way). It writes
  `gateway_model_cooling`, keyed by route and public model name. Placement reads that fact, not subscription
  account cooldowns. A rate-limited role Task tries its next usable entry in the same worktree or waits for that
  reset and shows the model and reset time as the wait reason. A Codex `response.failed` usage limit also cools
  the account and records the same fact if no account is free, before the unchanged event reaches the client.
  Without a gateway fact, the Task uses the existing rate-limit cooldown before retrying the same entry.
  A stored wait (that fact, the Dispatch's `resets_at`, and the Task's `not_before` a rate limit set; not a back-off
  after another failure) holds a Task only while no account of the model's runtime became able to serve after it
  was found (issue #1424): `accounts.freed_at` is set when an account is added, signed in again, enabled, or its
  verification rest ends or the owner ends its used-up limit early (`EndUsageCooldown`, issue #1438), and placement (`placement.freedSince`) ignores a wait found before it when that account
  is active, kept on the control plane, not resting and not waiting to be verified. One Task of the model goes at a
  time while a Dispatch made since has no answer in `gateway_usage`; a model's answer lets the rest go, and the
  gateway's 429 writes the wait again. A Task held on a later chain entry goes back to the first earlier free
  entry, in the same worktree, when its open Conversation got no answer but the gateway's own `no_account`, it has
  no approved service request, and the owner gave it no runtime or model.
- On `/v1/chat/completions`, a Bot tries its fallback models when the last target of its model fails on the network
  or times out waiting for response headers (issue #1550). Selection ends before the response is written. If the
  chain fails, the reply and usage keep the last actual failure across candidates skipped for lack of an account.
- Each request served is one row of `gateway_usage`: the key, the model, the target whose reply or error was kept, how many
  were tried, the outcome (`ok`, `upstream_error`, `transport_error`, `truncated`, `client_gone`, `no_account`),
  the HTTP status, the duration, and the tokens the provider reported (prompt, completion, cached, reasoning; the largest
  seen in a stream). When it reported none they are bytes divided by four and marked as estimated.
  `no_account` is counted separately in the Models usage report; it is not a provider failure or part of Answered.
  Since migration 00058 a row also holds the subscription account of the recorded attempt (`account_id`, empty for an
  API provider; noted on the request's context by the loop over accounts) and, for a request that failed, the
  provider's message (`error`, at most 500 characters: `error.message` of its body, else the body; a set sentence
  when it said nothing). No prompt or answer is kept. A request that moved on to the model's next target or the
  Bot's fallback keeps the cooling code it last moved on for (`cooling_code`, issue #1335; empty when it did not),
  given as `cooling_code` by `GET /gateway/usage/requests`.
  A row the provider refused for its safety policy (its typed `cyber_policy` or `bio_policy`, a code alone included,
  or its refusal words, read from the parsed error body or stream event, never from the row's error text) holds
  `refusal = policy_refusal` beside its account (issue #1413), returned as `refusal` by `GET /gateway/usage/requests`.
  The daily ledger keeps the count (`policy_refusals`) after the request rows expire. Such a refusal rests no Codex
  account, whole or for the model, and moves to no other account, target or Bot fallback whatever its status; a
  Codex 401 that is one is read before the token refresh, so it is neither refreshed nor sent again (issue #1445).
  One inside a Codex stream with no status reads as a 400, and on the chat route one after some output reaches the
  client as an error frame with its code and message.
  Since migration 00060 it also holds the tokens written to the provider's cache (`cache_write_tokens`, Anthropic's
  `cache_creation_input_tokens`, carried in a chat answer's usage as LiteLLM and 9router-go carry it) and its cost
  at the vendor's API price (`cost_micros`, NULL when unpriced, and `priced_model`; issue #304, after Coder). The
  price is looked up when the row is written, in the price book of `modelgateway/prices` (anthropic, openai,
  google and opencode-go models from a models.dev snapshot, generated by `prices/gen` and embedded): the model
  asked for, then the provider's, under the provider's vendor or the maker named in the model. Antigravity's
  effort names (a base of Gemini 3.8 Flash, Gemini 4 Argon, Carbon, Hydrogen or Neon, or Claude Opus or Sonnet 5.5,
  then `-low`, `-medium`, `-high`, `-xhigh`, `-tiered` or `-tiered-<effort>`) fall back to the base model's price
  when no exact price is found (#972, #1502); any other name, such as Hydrogen's Sonar, stays without a price. The cost
  is the uncached input, the cache read, the cache write and the output, each at its price (a missing cache price is
  the input's). For a subscription it is what the tokens would cost at the API, not the plan.
  Since migration 00078 a row also holds the part of the cache write that lasts an hour (`cache_write_1h_tokens`,
  issue #448): Anthropic's `usage.cache_creation.ephemeral_1h_input_tokens`, read on the Messages route from
  `message_start`, `message_delta` or a whole answer, and on the chat route carried in the usage as LiteLLM carries
  it (`prompt_tokens_details.cache_creation_token_details.ephemeral_1h_input_tokens`). For vendor anthropic that
  part costs twice the input (Anthropic's one-hour rate, LiteLLM's `cache_creation_input_token_cost_above_1hr`;
  models.dev has none) and the rest of the write `cache_write`, the five-minute rate. Rows recorded before keep 0
  and their cost. The Usage page's request shows the part next to the cache written.
  Since migration 00116 (issue #723, decisions 3.1 to 3.4) a row also holds its web searches (`web_searches`: 1 for
  an answered `web/search`, and a model's own, read from Anthropic's `usage.server_tool_use.web_search_requests`
  on the Messages route and counted as the Responses route's `web_search_call` output items, by id, as LiteLLM
  counts them) and the images an image request made (`images`). What is not counted in tokens is priced by its
  unit from LiteLLM's price map (MIT, `third_party/litellm/NOTICE`; `prices/units.json`, generated by
  `prices/unitsgen` and embedded, in nano-dollars): a `web/search` by the query of the provider that answered
  (`input_cost_per_query`), an `audio/*` row by the second heard or the character spoken at the provider's model
  (`input_cost_per_second`, Soniox's `output_cost_per_second`, `input_cost_per_character`), and a model's searches by
  its `search_context_cost_per_query` (medium), added to its tokens'. Exa's `auto` query price falls back to the
  base API rate in OmniRoute, and standalone Codex uses its search model's API search-tool rate once per answered
  query (#972). A unit without a price leaves its row unpriced. A keyless search is priced as the API would charge
  it, as a subscription's tokens are. `unpriced` counts rows with tokens or units and no cost. The report's counts
  (`GatewayUsageCounts`) add `web_searches`, `audio_seconds`, `characters` and `images`. No row holds a query, a
  URL, a prompt, a transcript or the spoken text.
  Since migration 00121 (issue #856) a row also holds its time to first token (`ttft_ms`): from the gateway
  receiving the request to the first chunk it wrote to the client, measured where each streaming route writes
  (chat's `relayStream`, Messages' `relayMessages` and `relayFromChat`, Responses' `relayResponses`, so every
  adapter behind them); NULL for an answer that is not a stream. Output tokens a second are
  `completion_tokens / ((duration_ms - ttft_ms) / 1000)`, computed when read, never stored, and left out for an
  estimated row or one whose generation took no time (OmniRoute's `generationThroughput.ts`).
  With each row the same transaction upserts `gateway_usage_daily`, the daily ledger (after LiteLLM's
  `LiteLLM_DailyUserSpend`): a row a UTC day, caller (a Bot's id, `workers`, `chats` or `owner`, as the usage by
  key groups keys, naming none), model, provider, upstream model and account, with requests, ok, failed,
  client_gone, `no_account`, the tokens and units, `cost_micros`, `unpriced`, and for answered requests the sums of
  `ok_duration_ms`, `ttft_ms` (with `ttft_count`), `generation_ms` and `generation_tokens`. The purge never touches
  it; migration 00121 filled it from the rows then kept.
  The ledger also keeps measured input/cache tokens and estimated request/input counts. The split starts from
  requests still kept at migration 00132; older ledger totals remain but do not contribute to the cache share.
  When a stream ends early, the request row records the provider's stream error code and message, an idle timeout,
  or that the upstream closed before the protocol's end marker.
- The tables `gateway_models`, `gateway_model_targets`, `gateway_keys` and `gateway_usage` are in the one migration
  stream and are read and written only by this package, through its own generated queries. A chat orchestration
  deletes (alone or with its Bot) has its keys revoked in orchestration's transaction by this package's
  `RevokeDeletedChatKeysTx`, which takes the caller's `*sql.Tx`, begins none and writes with the gateway's queries;
  the control plane's wiring passes it to orchestration (`orchestration.WithChatKeys`), so orchestration imports no
  gateway code (issue #405, as Omnara's `orglifecycle` has its stores' `CreateTx` and `…InUnit` write in its
  transaction, and Coder removes a deleted user's `api_keys` in the transaction that marks it). Providers are read
  through orchestration and keys through the vault.

Web Push (`internal/controlplane/webpush`, issue #1047, [research](docs/research/2026-11-21-web-push.md)): what
waits on the owner reaches his browsers and the iPhone Home Screen app (iOS 16.4+) when no tab of the app is open.
- What pushes, one push per item: a question for the owner (asked to him, or forwarded to him by the coordinator), a
  pending Approval, a Connection request, and an Inbox to-do a Bot or the system adds that needs him (the needs-you
  predicate of `/inbox/needs-you`, as the query `TodoNeedsYou`). The item's transaction writes a row in
  `push_outbox` (kind, item id; one per item); one the owner writes himself queues nothing.
- The sender runs while the control plane serves. It reads the queue at start and after every commit
  (`orchestration.Subscribe`), reads each item's words then (`QueuedPushes`: title naming the Bot, or the Run by its
  objective; the item's own text cut to 1500 bytes, and cut again to what fits once JSON-encoded (3800 bytes); the page, the item's chat or the start page; a to-do's push
  still opens its chat or the start page), drops one that no longer waits (answered, decided, gone), and sends it to every subscription at once,
  then deletes the row. A push is a Declarative Web Push message (`{web_push: 8030, notification: {title, body,
  navigate, tag}}`), encrypted with `SherClockHolmes/webpush-go`, with TTL 300 s, urgency high, the tag
  `hypomnema-<kind>-<id>` and a Topic hashed from it, so a newer push of the same item replaces a pending one. 429,
  5xx and no answer are tried three times in all (1 s, 4 s apart); 404 and 410 delete the subscription; any other
  refusal is logged and dropped.
- Subscriptions are `push_subscriptions`, one row per browser endpoint with its keys and label, no user column (the
  owner alone uses the app); a browser subscribing again keeps its row and takes the new keys. The client API's
  `GET|PUT /push/subscriptions`, `DELETE /push/subscriptions/{id}` and `POST /push/subscriptions/{id}/test` are the
  owner's alone; the list carries the VAPID public key. A PUT with `previous_endpoint` renews the device in
  one transaction. Normally it replaces the endpoint and keys in place, so removal by id still works after
  renewal. If Settings already registered the replacement, the PUT keeps that row, refreshes its keys and removes
  the previous row. A nonempty label carries over from the previous row. If the previous endpoint is no longer
  registered, the PUT returns 404 (issue #1063).
- The VAPID key pair is made on first use and its private half kept in the vault as the secret
  `web-push-vapid-key` (generic); the public half is read from it. The VAPID subject is `HYPOMNEMA_PUBLIC_URL`;
  without an https one the control plane serves no key and drops what is queued. `hypomnema push regenerate-keys`
  deletes every subscription and keeps a new pair in one transaction (the vault writes in orchestration's,
  `vault.PutStep`), so a refused write changes nothing; each device then turns notifications on again. Like every
  vault secret, the owner can read the private key with `secrets show` or the Vault page (recorded), as he can
  `git-ssh-key`; nothing of Web Push prints or answers it. Without the
  vault's root key the client API answers unavailable.

Web search and fetch (`internal/controlplane/websearch`, issues #354 and #393,
[research](docs/research/2026-11-13-web-search.md)): one Service the control plane makes as it serves, which the
model gateway serves on `/v1/search` and `/v1/web/fetch` (above), the agent API gives a worker and a Bot's pi as
tools (see "An agent's tools", below) and the client API gives as commands (see Bots). It holds no key and stores
nothing itself: the control plane's wiring gives it the keys from the vault, the gateway keeps the counts of its
calls, and each call is recorded on a gateway key.
- Providers: only those free without a card (owner, 2026-11-14). With the owner's keys, each asked as its reference
  asks it: Exa (`api.exa.ai/search`, `X-Api-Key`, OmniRoute's body: `type: auto`, the count, `contents` with text
  and highlights; a result's snippet its first highlight, else 300 characters of its text; the answer's
  `costDollars.total` kept as its cost), Firecrawl (`api.firecrawl.dev/v2/search` `{query, limit}`, Bearer; the
  results `data.web` or `data`, the snippet the description or 300 characters of the markdown; 45 seconds;
  search-rotation), Parallel (`api.parallel.ai/v1/search`, `x-api-key`, the query as the objective and the one
  search query, `mode: fast`, 400 characters a result; search-rotation), Tavily (`api.tavily.com/search`, Bearer,
  `search_depth: basic`; opencode, search-rotation) and TinyFish (`GET api.search.tinyfish.ai/?query=…&domain_type=web`,
  `X-API-Key`; web-search-plus). Without a key: Exa's public MCP (`mcp.exa.ai/mcp`, tool `web_search_exa`),
  Parallel's (`search.parallel.ai/mcp`, tool `web_search`), Firecrawl's search with no Authorization, Tavily's with
  `X-Tavily-Access-Mode: keyless` and 3 chunks a source (opencode), and You.com's free MCP
  (`api.you.com/mcp?profile=free`, tool `you-search`, no extraction, in an MCP session opened with `initialize` as
  opencode opens TinyFish's; its web results then its news, each page once; 30 seconds; search-rotation). Then the
  subscriptions the owner logged in (below). An MCP is called with one JSON-RPC `tools/call`, its answer JSON or an
  event stream, at most 256 KiB, as opencode calls it; Exa's text is read into results (`Title:`, `URL:`,
  `Published:`, its text; 500 characters). A REST answer is at most 4 MiB (TinyFish's 2 MiB). Each provider has 10
  seconds unless said.
- Keys (owner, 2026-11-14): a provider takes several, each a vault secret: `web-search-<provider>` for the first
  (`web-search-exa` is the name Exa's one key had) and `web-search-<provider>-<n>` with the lowest free number for
  the next, read from the vault at each search. A search asks a provider's keys least recently used first
  (mcp-nexus's Tavily pool); a failure that is the key's (429, 401, 402, 403, out of credits) goes to its next key,
  any other (a 5xx, a timeout, no results) to the next provider.
- A search that names no provider asks the keyed providers in the owner's order (by default Exa, Firecrawl,
  Parallel, Tavily, TinyFish, after the independent benchmarks; owner, 2026-11-14), each with its keys; then the
  keyless ones, Exa, Parallel, Firecrawl, Tavily, You.com, from a start that moves one further at each search, to
  spread their per-address limits (Hermes's keyless ring, its start random when the control plane starts); then
  Codex, Claude and Antigravity (OmniRoute's subscription search last). One that names a provider asks that one
  only: with its keys when it has some, else without. A provider that fails, or finds nothing (omp), is noted and
  the next is asked; the answer lists the providers tried before the one that answered and why each did not (omp's
  `fallbackNotes`), and when none answers the error lists them all. At most 20 results, 5 when the call names no
  count; the query is trimmed.
- Rests (`websearch/rest.go`), each key and each keyless provider on its own, in memory, cleared by an answer:
  rate limited (429) for its `Retry-After` (seconds or a date, at most 30 minutes), else 2 seconds doubling with each
  429 in a row up to 5 minutes (9router's `BACKOFF_CONFIG`); out of credits (402, Tavily's 432, or a 400, 403 or 429
  with no rate-limit header whose words or code say the credits are spent, web-search-plus's `_out_of_credit`) 5
  minutes doubling with each in a row up to an hour, asked again after each rest; refused (401, 403) 2 minutes
  (9router's `COOLDOWN.long`); You.com's 429 with no `Retry-After`, its daily limit, until 00:00 UTC. A subscription
  rests only after a 429. When every way the call may use rests, the call is refused with the time the first is free.
- Usage (`websearch/usage.go`), none invented (search-rotation's `docs/provider-access.md`): a Tavily or Firecrawl
  key's balance is read from the provider (`GET api.tavily.com/usage`, the key's limit when it has one else the
  plan's with its pay-as-you-go, as OmniRoute reads it; `GET api.firecrawl.dev/v2/team/credit-usage`), at most every
  5 minutes a key, failures too, and a key whose balance is spent is skipped with a note; each call to a provider is
  counted by UTC day, for its key or without one, answered or failed, with what the provider said it cost (Exa), in
  `gateway_search_usage` (migration 00069: `provider`, `key`, `day`, `answered`, `failed`, `cost_micros`; the days
  before last month dropped). Where no balance is known the page says the allowance is unknown.
- The same search (the query in NFKC, lower case, its spaces as one; the provider named; the count) is answered from
  memory for 5 minutes (`cached`), at most 500 kept, and the same search asked while one is out waits for it and is
  marked cached (OmniRoute's `searchCache.ts`). A failure is not kept. A search that every caller left ends within
  a minute.
- Fetch (after OpenClaw's `web-fetch.ts`): an http(s) address, asked with `Accept: text/markdown, text/html;q=0.9,
  */*;q=0.1` and OpenClaw's browser User-Agent, 30 seconds in all. Markdown is kept as it came; HTML has its
  readable part taken by go-readability (`codeberg.org/readeck/go-readability/v2`, a Go port of Mozilla's
  Readability, which OpenClaw's `web-readability` uses) and made markdown, its links whole, by html-to-markdown
  (`github.com/JohannesKaufmann/html-to-markdown/v2`); JSON is indented; anything else is kept as text. HTML with
  nothing readable is read by Jina Reader without a key (`r.jina.ai/<address>`, markdown, no cache, the text after
  `Markdown Content:` unless Jina's own fetch failed, found under 100 characters, or copied a bot check: omp's
  fallback and its `BLOCK_PAGE_PHRASES`). A page whose server answers outside 2xx, such as a bot wall's 403, is read
  by Jina too, which fetches it from its own servers (issue #667; OpenClaw asks its fetch provider on `!res.ok`); a
  404 or 410 fails without asking it (inferred), and an address the check refuses never reaches it. A caller may set
  its own `websearch.PageRules` in the context, which carries them through the metered fetch: a host check for each
  hop, and `NoReader`, the statuses whose page is never sent to Jina; such a page, and a 404 or 410, fail as a
  `websearch.StatusError` (`ErrUnreadable` with the status). Only social listening's web source sets them; the
  agents' `web_fetch` sets none (issues #1540, #1573). A page is read
  up to 750,000 bytes and its content cut at 20,000 characters, either marked `truncated`. A page's `Published` is
  the date its own metadata gives (Readability's JSON-LD `datePublished`, `article:published_time`, Dublin Core) or
  Jina's `Published Time:` line (Agent-Reach's reading), nil when it gives none (issue #1306).
- A page is read only where the shared browser may go (the gate's rules, `browser/egress`): each connection's
  address is checked as it is made, after the name was resolved, so a name or a redirect that leads to loopback,
  the machine's own addresses, a private network, link-local, the cloud's metadata service or a reserved address
  reaches nothing, unless `HYPOMNEMA_BROWSER_ALLOW` lists it, and never the control plane's own port. No proxy is
  used. Redirects (301, 302, 303, 307, 308) are followed by hand, at most 5, each to http(s) only, and the address's
  user and password do not cross to another origin (OmniRoute's `redirectGuard.ts`). The providers and Jina are
  asked without this check: their hosts are fixed.
- What reaches an agent as text, a worker's tool result and the CLI's output, is marked as outside content as
  OpenClaw's `wrapExternalContent` marks it: a line saying it is data, then the text between
  `<<<EXTERNAL_UNTRUSTED_CONTENT id="…">>>` and its end marker with a random id, the source (`Web Search`, `Web
  Fetch`), a marker the text holds defused. The JSON answers of the gateway and the client API are not marked.
- Usage: the gateway records its own calls on the key that made them; a worker's are recorded on its Dispatch's
  newest working gateway key, when it has one; a Bot's on the key of its chat's running pi. A call by another token
  (the owner's, a coordinator's, a Routine's script) is not recorded.
- A Codex, Claude or Antigravity account logged in on the control plane searches too, with no key of its own (issue
  #354, owner 2026-11-13; `websearch/subscriptions.go`, `modelgateway/subscription_search.go`). The web search
  package holds the order and the rests; the gateway makes each call through the call its chat makes, under the
  accounts in their order (the next one asked on 401, 402, 403, 429, 502, 503 or 504), a refused token refreshed
  once. A provider with no account that can be used is not in the chain, and named it is refused 400. Its 429, a usage limit, or every
  account cooling for chat rests that provider's search as any provider's (for the wait it named, else the doubling
  backoff); nothing the search meets cools an account down or parks it, and its answer clears no failure of the
  account's chat (OmniRoute's `borrowedKeyLock.ts`). Each provider has its reference's time: Codex 60 s
  (OmniRoute), Claude 60 s (omp), Antigravity 15 s (9router); a search that tries every provider has 2 minutes
  (OmniRoute's `MAX_SEARCH_TIMEOUT_MS`). An answer is at most 4 MiB.
  - Codex (OmniRoute's `codexSearch.ts`): `POST <Codex backend>/responses` as chat sends it, the body
    `{model: gpt-6-luna, instructions, input: [the query], tools: [{type: web_search}], tool_choice: required,
    include: [web_search_call.action.sources], reasoning: {effort: low}, stream: true, store: false}`, the
    instructions asking for JSON rows of at most 10 results. The stream's final items are read: the sources of each
    `web_search_call`, the `url_citation`s of the message, the `output_text.done` text. The results are the model's
    rows whose page the search saw (host without `www.`, path without the trailing slash), else the citations, else
    the sources, each page once, at most 10, `utm_source` taken out, an address with a user or password dropped. A
    stream that failed, did not complete or did not search is a failure, its status the error's.
  - Claude (omp's `providers/anthropic.ts`): `POST <Claude backend>/v1/messages?beta=true` with chat's headers and
    the beta `web-search-2025-03-05`, not streamed, `{model: claude-haiku-4-5, max_tokens: 4096, messages: [the
    query], tools: [{type: web_search_20250305, name: web_search}]}` with omp's instruction, in the disguise every
    subscription request wears. The results are the `web_search_result`s of the `web_search_tool_result` blocks, in
    order, `page_age` as the date; a result's snippet is the first passage the answer cited from that page. A tool
    result that is an error, with no page, is a failure naming its `error_code`.
  - Antigravity (9router's `chatSearch.js`, 9router-go's `antigravity_search.go`): `POST <Cloud
    Code>/v1internal:generateContent` with the IDE's user agent, `{project, model: gemini-2.5-flash, userAgent:
    antigravity, requestType: search, request: {contents: [the query], tools: [{googleSearch: {}}],
    generationConfig: {temperature: 1, maxOutputTokens: 8192}}}`; an account without a project is refused 400. The
    results are the first candidate's grounding chunks, each address once in order (Google's redirect addresses, as
    given), the snippet the grounded segments joined by ` | `, else the title.
- What the owner sets (issues #354, #393; `websearch/chain.go`, `modelgateway/search_switches.go`): a switch for each
  provider, all on until turned off (owner, 2026-11-13; TinyFish too, owner 2026-11-14, its terms letting it use
  queries for training, which the page says), and the keyed providers' order, in `gateway_search_providers`
  (migration 00067: `provider`, `off`; migration 00069 dropped SearXNG's row and `base_url` and added `position`;
  read and written only by the gateway). The search reads them at each search, as it reads the keys, so a change
  counts from the next one; a provider that is off is neither tried nor may be named (400), its ways with keys and
  without sharing one switch; a cached answer is not given once a setting changed. SearXNG was removed (owner,
  2026-11-14).
- The chain as the client API gives it (`GET /gateway/web-search`, any token): every way of asking in the order
  above, the keyless ones in the ring's order, listed whether it can be asked or not, each with its `source`
  (`key`, `public`, `subscription`), the switch (`on`), its `state` (`off`; `not_set_up`: no key in the vault, or no
  account of the subscription signed in on the control plane and in use; `resting` with `resting_until` and `rest`,
  for a keyed provider when each key rests; `ready`), its calls today and this month; a keyed provider's `keys`,
  each with its name, `state` (`ready`, `resting` with its rest, `spent`), when it was last used, its `balance`
  when its provider tells one, its calls and Exa's `month_dollars`. Never a key's value. The owner's: `PUT
  /gateway/web-search/providers/{provider}` `{on}`; `POST /gateway/web-search/providers/{provider}/keys` `{key}`
  keeps one more key in the vault and answers its name (201); `DELETE
  /gateway/web-search/providers/{provider}/keys/{name}` removes one (one not there is removed already; a name of
  another provider's 400); `PUT /gateway/web-search/order` `{providers}` names each keyed provider once. Each
  answers the chain. The CLI: `hypomnema web providers` (a line a way, a line a key under it), `web providers set
  <provider> on|off`, `web keys add <provider> --key-file <file|->`, `web keys rm <provider> <name>`, `web order
  <provider>…`. The page lists the keyed providers, dragged by a handle on a desktop to reorder them
  (search-rotation's dashboard), each with its keys, then the keyless ones and the subscriptions.
- Not built: testing a provider from the page (OmniRoute's and 9router's "Check", OpenClaw's "Test search");
  reordering on a touch screen (the CLI does it); routing by the kind of query (web-search-plus), a daily budget.

Images (`modelgateway/images.go`, `images_http.go`, `image_settings.go`, `metered_images.go`, `codex/images.go`,
`antigravity/images.go`; issue #431): the owner's Codex and Antigravity subscriptions make and edit images, for the gateway's clients
(`/v1/images/*`, above), for workers and Bots (`generate_image`, see "An agent's tools", below) and for
the owner and Routine scripts (`hypomnema image`, see Bots). Claude makes none (no reference has it).
- The providers are asked in the owner's order, by default Codex then Antigravity, each that is on; the first that
  answers gives the images, and the answer says why those before it did not (as a web search). Each provider makes
  images with its one model, not chosen (issue #453, owner, 2026-11-14): Codex `gpt-image-2` (codex-rs's
  `IMAGE_MODEL`, Hermes' `API_MODEL`), Antigravity `gemini-3.1-flash-image` (9router-go, OmniRoute; the only one
  Cloud Code served in a probe), since the Codex backend answered every model name, a made-up one too, with the
  same image. A request's `model` only picks the provider: `gpt-image-*` is Codex and `gemini-*` Antigravity
  (OmniRoute's `isCodexImagesApiModel`), `<provider>/<anything>` that provider, `auto` or none the order;
  `provider` names the one asked. Refused before any provider: no prompt, `n` outside 1
  to 10, a reference over 20 MiB (opencode's bound) or not an image, a mask, a file id, a reference that is an
  address on the web (not fetched, as OmniRoute), a model that names no provider or another than `provider`, a
  provider that is off. A body is
  at most 64 MiB.
- Codex (codex-rs `codex-api/src/endpoint/images.rs`, OmniRoute's `codexImages.ts`, Hermes, CLIProxyAPI's direct
  routes): `POST <Codex backend>/images/generations`, or `/images/edits` with references, with chat's headers,
  `Accept: application/json` and an `x-codex-image-turn-id`; the body `{prompt, model, n: 1, size?, quality?,
  background?, images?: [{image_url: data:…}]}`, `quality` `standard`/`hd` read as `medium`/`high`. `n` is fanned out
  one call each at once, a failure failing the whole, the usage summed (OmniRoute). The backend does not enforce
  `size` or `quality` (a 1024x1024 request came back 1312x1199): the `size`, `quality` and `output_format` it
  answers (codex-rs's `ImageResponse`) are passed back at the top of the answer, as Hermes reports
  `reported_size` and `reported_quality`, the first call's when `n` fans out. An
  account whose plan is `free` is skipped without a call (9router-go, OmniRoute) and the backend's "The 'gpt-image-2'
  model is not supported when using Codex with a ChatGPT account." 400 moves on to the next account (OmniRoute,
  its issue #8307). The account's plan reaches the gateway with its token (`AccountToken.Plan`).
- Antigravity (OmniRoute's `handleGeminiImageGeneration` and `geminiInline.ts`, 9router-go, omp):
  `POST <Cloud Code>/v1internal:generateContent` with the IDE's user agent, `{project, requestId:
  image_gen/<ms>/<id>/0, model, userAgent: antigravity, requestType: image_gen, request: {contents: [references as
  inlineData, then the prompt], generationConfig: {candidateCount: n, imageConfig: {aspectRatio, imageSize?}}}}`;
  a prompt with references first asks to use them all (OmniRoute). `size` becomes the aspect ratio (OmniRoute's
  table, an `a:b` kept, else 1:1), `image_size` 1K, 2K or 4K (else 1K); at most 14 references. An answer with text and no image is a refusal that says the text (`Antigravity returned
  text instead of an image: …`), and no other account is asked for it; it counts within the account's requests in
  flight as chat's do; a suspended account or one to verify is parked as chat parks it.
- Accounts are taken as chat takes them (`underAccounts`): the next one on 401 (after one refresh), 402, 403, 429,
  502, 503, 504. A refusal rests that account's image model only, never its chat (9router-go locks the connection's
  model): until the vendor's reset (Codex `resets_at`/`resets_in_seconds`/`Retry-After`, Antigravity's
  `quotaResetTimeStamp`, `quotaResetDelay` or `retryDelay`; at most two hours), else an hour for a quota used up,
  2 s doubling to 5 minutes after a rate limit or an overload, 2 minutes after a refusal of the account; Antigravity
  with no time named waits as chat's (30 s, 30 minutes for a quota). In memory; an answer clears it. Every provider
  limited is 429 with `Retry-After`; none with an account to use 503 `no_image_provider`; one provider's refusal of
  the request its own 4xx; else 502. Images wait up to 5 minutes for the answer's headers (Hermes's 300 s).
- Usage: each request is one row of `gateway_usage` on its key, as model `image/<the provider's model>`, its provider, account and
  the providers tried; the tokens the provider reported (Codex's `usage`, Antigravity's `usageMetadata`), none
  invented; a request refused before any provider is not recorded. A Bot's is on its chat's key (as its web search).
- What the owner sets (`gateway_image_providers`, migration 00077: `provider`, `off`, `position`; its `model`
  dropped by 00082; read and written only by the gateway): a switch a provider and the order, read at each request.
  `GET /gateway/images` (any token) lists the providers in order, each with its switch, its `state` (`ready`;
  `resting` with `resting_until`, when each usable account rests; `not_set_up`, no account in use, for Codex none on
  a paid plan; `off`), its one `model` and OmniRoute's name for it (`model_name`: `GPT Image 2 (Codex)`, `Gemini 3.1
  Flash Image`), its usable accounts and its requests today and this month (UTC). The owner's: `PUT
  /gateway/images/providers/{provider}` `{on}` and `PUT /gateway/images/order` `{providers}`. The CLI: `hypomnema
  image providers`, `image providers set <provider> on|off`, `image order <provider> <provider>`; `image generate`
  prints the size and quality the provider says it made.
- Not built: Codex's own `imagegen` in a Codex worker reaching the gateway (no reference sets it; issue #431 leaves
  it to a probe); keyless or keyed image providers outside the subscriptions; masks; streaming partial images.

Muse (`internal/controlplane/muse`, `agentapi/muse.go`, `clientapi/muse.go`; issue #782, step 1 of #781,
[research](docs/research/2026-11-17-muse-and-growth-studio.md)): Meta's Muse answers agents' research questions
through a pool of the owner's Muse accounts, driven in the shared browser's Chrome as the three references drive
muse.ai (duclm1x1/Muse-Chat-MCP 6c00e8c, czg86389-hub/muse2api 19db32a, www222fff/muse2api 3a20b5e; MIT, kept
under `third_party/`). There is no official API for the Muse agent. The selectors are the references'; they were
not checked against the live site in the change that wrote them.
- An account is a gateway Account of runtime `muse` (`orchestration.MuseRuntime`), placed after the others of its
  runtime and taken in the owner's order; no worker runs under it and the Models page does not list it. Its
  credential is its muse.ai cookie jar (`hatch_sess`, `hatch_native_auth_device` required, `hatch_gw`, `hatch_vml`
  kept when there), JSON in a vault secret's `generic.value` named as a pasted token's (`account-<id>`). Its tab
  is a browser context of its own (the browser's, above), made from that jar; after every use, a failed one
  too, the context's muse.ai cookies are saved back with `vault.RotateAt`, which refuses to write over a newer
  version (a sign-in made meanwhile): nothing is saved after the owner's interruption.
- One Muse tab at a time: a question, a sign-in capture, a Usage read and a cookie save each hold the pool's one
  turn, so two accounts' questions do not run at once either.
- Sign-in: the Muse page opens muse.ai in the owner's tab (`POST /gateway/muse/sign-in`) and shows it with its
  control button, in the shared sign-in dialog (above); the dialog polls `POST /gateway/muse/sign-in/check` every
  two seconds, and the check needs control given back (Hand back). Once the shared profile
  holds muse.ai's two required cookies and muse.ai's `POST /api/auth/check`, fetched from inside the owner's
  muse.ai tab (`EvaluateOwnerTab`; Muse-Chat-MCP's `checkAuth()` and `login()`, `muse-driver.mjs:162-224`),
  answers `ok` with a `viewer_id`, they are kept as a new account (named, or "Muse" and the end of its id) or as
  the account signed in again (its old context closed), and cleared from the shared profile. Meta's own cookies
  stay there. muse.ai answers 403 to the same request from the control plane's own HTTP client (issue #798), so
  there is none. While the owner holds the browser the check does not run: the dialog says "Signed in? Give
  control back to finish adding the account." and keeps polling, and nothing is saved until the check says ok.
  The pool reads Usage once in the account's tab after sign-in, before returning the account.
  Opening the tab, reading the site's cookies from the shared profile, checking its required ones, coding the jar
  for the vault and clearing the site's cookies are the shared sign-in's (`internal/controlplane/signin`, issue
  #1291), which the signed-in listening sources use too.
- States, each with the cause observed (`muse.db`): signed in; needs sign-in (401, or the page's login text);
  refused (403: region, network or access, tried again at the next question); workspace not ready (`/api/session`
  not `assigned`); page not ready (no ready composer within 30 s); resting (out of
  quota). Each question first asks `/api/auth/check` and `/api/session` from the account's page. A machine
  (`vm_state`) that is not `RUNNING` never refuses the account (issue #810, as www222fff/muse2api's
  `upstream/muse.py:121-170` and czg86389-hub's `engine.py:607-650`): with a `vm_id` and not `DISABLED`, the page
  POSTs `/api/hatch/vm/wake` and reads `/api/session` every 2 s for up to 20 s for `RUNNING`; then the question is
  asked whatever was seen, logged as `muse.vm_wake`, and a machine not seen running (or `DISABLED`, not woken) is
  the signed-in account's cause.
- Pool: a thread is kept with its account in `muse.db` for good; continuing it uses that account, and when it is
  off, resting or removed the call says so instead of moving the thread. A new thread takes the first account in
  order that is on and not resting or needing a sign-in; one that fails its check before anything was sent is
  recorded and the next is tried. Quota: a quota hint counts only inside a finished answer; the account then
  rests, and Settings → Usage is read (the dock's Settings, its Settings item, the dialog's text, parsed as www's
  `parse_usage_text`, with the Vietnamese labels observed on zm). A resting account is taken back only when a
  Usage read shows room, read at most every six hours. The reset is kept as Muse writes it ("resets Sep 30") or
  "unknown", never made a time. Usage is read again after an answer once six hours old. A failed read keeps its
  reason beside Usage in Settings and
  `hypomnema muse accounts` and logs WARN `muse.usage_unread` when the reason changes. A successful read clears it.
- A question (`driver.go`): a new thread through the page's router (`window.next.router.push('/thread/new')`, a
  navigation when it did not land within 30 s), ready when the path is `/thread/new`, the thread empty, the page
  `complete`, the composer enabled, the shell `hydrated` and no "Connecting..."; or the thread's address, then, once
  ready, until the page's text shows the first 80 characters of the thread's last answered prompt that `muse.db`
  keeps (its history has loaded; not shown within the same 30 s from the navigation as the page's readiness, the
  page is not ready and nothing is sent: issues #1351 and #1542, www's `_live_continuation` and `_open_saved`'s one
  `page_ready_timeout`). The answers shown are the baseline. The composer is clicked, its value set through the native setter with `input`
  and `change` (`Input.insertText` when that took nothing), and Send clicked inside the composer (Enter when it is
  not there within 3 s); sent when the composer empties or Stop shows; Send once more at 25 s; failed at 60 s. The
  wait counts only what follows the baseline: busy while Stop shows, done when not busy and unchanged for 1.2 s;
  no first output in 75 s, a stall note for 45 s or "Delivery not confirmed" for 30 s is "sent, result unknown";
  Muse's error notice ends it with its text; a total deadline of 300 s (30 to 360 s per call, within the caller's)
  and the caller's cancelling end it. A permission card (`[data-hatch-composer-approval-stack]`,
  `hatch-inline-approval-card`) stops it with the card's text: Hypomnema never clicks one; the owner answers it in
  his own Muse. A tab or Chrome gone after the send is "sent, result unknown" and the context is dropped. The
  answer is read from `[data-message-item][data-message-role="assistant"]`, the agent bubble as fallback (logged):
  every such message after those the thread showed before the send, their texts joined and their links and media in
  order, since Muse may end a list with a link card of its own (issue #1292); a spent quota is read from the last
  message alone, never from words an answer quotes; the thread from `/thread/<uuid>`. An
  answer with no link is marked unverified.
- `muse.db` beside the control plane's database (tables `mu_*`, FTS5 over prompt and answer) keeps each question
  with its account, thread, the agent that asked, its answer, links, outcome (`answered`, `interrupted`,
  `unknown`, `asks_permission`, `error`) and time, each account's state, rest and usage, each thread's account,
  and the tools' switch. An interrupted question is kept without anything it read. Files: an `https` address is
  fetched by the control plane (public addresses only, muse.ai's cookies to muse.ai only), at most 20 MiB an image
  and 50 MiB another; a `blob:` address is read in the page up to 10 MiB; under `muse-media/<account>/<thread>/`,
  `0600`; a file not kept says why once and is not fetched again.
- The owner's API (all owner-only): `GET /gateway/muse`, `PUT /gateway/muse/tools` `{on}`, `POST
  /gateway/muse/sign-in`, `POST /gateway/muse/sign-in/check` `{account?, label?}`, `PUT|DELETE
  /gateway/muse/accounts/{id}`, `POST /gateway/muse/accounts/{id}/move`. The CLI: `hypomnema muse accounts`, `muse
  tools on|off`, `muse account set <id> on|off`. The web: Settings → Gateway → Muse lists the accounts with their
  state, cause and usage, order, switch, Sign in again and Remove, the risk line, Add account and the tools'
  switch. A control plane with the browser off or no vault key has no Muse, and says so.
- Not built: Muse's images and videos as tools (#781, step 3), a history screen for `muse.db`, watching an account's
  tab live, Muse Spark through `api.meta.ai`.

Social listening (`internal/controlplane/listening`, `agentapi/listening.go`; issues #1287 and #1289, step 2 of #781,
[research](docs/research/2026-11-27-social-listening.md)): the tool `listen_search` finds what people say about a
topic. The calling model writes the plan; the tool answers with items, clusters and each source's coverage, and
writes no prose (last30days SKILL.md LAW 7).
- Plan: `topic`, 1 to 5 `subqueries` (`label`, `query`, `sources`, `weight`), the
  `sources` a subquery naming none reads, `source_weights`, `window_days` (1 to 365, default 30), `max_results` a
  stream keeps (1 to 50, default 25, last30days' default and deep depths), `backends` pinning a source to one
  backend, and `depth` (issue #1306): `quick`, `standard` (default) or `deep`, the answer's pool, the model's
  shortlist and the full reads, 15/15/8, 40/40/18 and 60/60/20 (last30days' pools, radar's detail pages; the model scores the whole pool),
  which `pool` (up to 60) and `read` (up to 20) override; the answer's `limits` says which were used. A plan that
  cannot run is the tool's error, naming why; an unknown field is refused.
- Sources, each an ordered chain of backends (`Platform`, `Backend`: name, host, opt-in, a side-effect-free probe,
  search): `web` is `web_search`, the web search chain above; `reddit` is `reddit_json`, Reddit's keyless
  `/search.json` (with the `<platform>:<app>:<version>` User-Agent), then `web_arctic`, the web search's
  `site:reddit.com <query>` threads (20 asked), every one read from Arctic Shift's keyless `/api/posts/ids` for its
  score, comments, author and date (a score under 36 hours old is left out; threads the archive cannot fill, or
  while it rests, stay as the search showed them), then those dated in the window, then those whose title names the
  topic (last30days' topic bar: the topic's first word when longer than three letters and not generic), then cut at
  the stream's limit; the detail counts the threads dropped. When the archive could not be read and the bar leaves
  none of the threads the search showed, `web_arctic` fails with the archive's code: not read, never a clean zero. That failure rests the archive's path only, not
  `web_arctic`: the next subquery still searches the web and keeps its threads as the search showed them. Reddit's JSON answered 403 from zm and from a node on 2026-11-27, as last30days reports from every network;
  `web_arctic` was added for that (owner, 2026-11-27). `facebook`, `instagram` and `threads` each have one backend,
  `muse` (`listening/muse.go`, `verify.go`; issue #1292), described below.
- Signed-in sources (issue #1291; `listening/accounts.go`, `signed.go`, `x.go`, `linkedin.go`, the shared sign-in
  `internal/controlplane/signin`): `x` (`graphql`, then `site_search`) and `linkedin` (`rendered_page`, then
  `site_search`), each read first as the owner's one account for it, and by the web search's results on its site
  (`site:x.com`, `site:linkedin.com/posts`; only a post's address kept, dated by its id) while the account cannot
  be read. Each is off, and cannot be switched on, until the owner agrees to its consent card, fixed wording of its
  own (`listening_sources.consented_at`); agreeing switches it on. Sign-in: the owner signs in himself in his tab of
  the shared browser (the site's login page opened there), or pastes a cookie header; once the site's login cookies
  are there (X's `auth_token` and `ct0`, LinkedIn's `li_at`), one real search with them must read (items or a
  clean zero) before they are kept in the vault (`listening-account-<source>`) as the source's account
  (`listening_accounts`: label, state, cause, stop), replacing any before it, and cleared from the shared profile;
  the same cookies found signed out are not searched with again. A real call that asks for a sign-in marks the
  account `need_login`, one that refuses it or shows a security check `refused` (cleared only by a new sign-in,
  never by a test), both shown as "!" on its card and told to the owner at each session's change into them; that
  change sets the source's `told` flag, so the same search's broken reading, or a later one whose code is the
  account's own state, tells nothing more, and a new sign-in clears the flag; a LinkedIn
  rate-limit answer (429 or 999, to the page or to any request the page sends for its results) stops the site for 24
  hours (`listening_sources.stopped_until`), kept across restarts, saved before LinkedIn's turn ends and read again
  once a call gets its turn, a sign-in's check included, and ended by nothing but the time; posts read before such
  a refusal are kept as a part read. Sign-out deletes the vault secret, closes the account's browser
  context and clears that site's cookies, no other's, from the shared profile. A cookie goes only to its own site
  (`signin.Site.Header`) and is never logged or answered. Each account reads one call at a time at its site, 10 s
  apart and 30 s more after every five (`Pacer.Read`). X: its web client's `SearchTimeline` GraphQL (bird's, MIT,
  `third_party/bird`) as the account, the window as `since:`/`until:`, the Top tab, pages of 20 up to three, each
  post dated by its snowflake id (one whose id dates nothing is dropped), bird's built-in public bearer and query ids,
  the ids read from X's own bundles without cookies only after a 404 or a validation error on every one, then kept a
  day (#1383: x.com's signed-out pages no longer link the bundles the bearer used to be read from); 401 or "Could not authenticate
  you" `need_login`, 403 `refused`, 429 rests `graphql` until `x-rate-limit-reset`, a sign-in's check included (`Session.stop` keeps the
  registry's rest for a site with no longer stop). LinkedIn: its Posts search page
  (`/search/results/content/`, the window as `datePosted` when a day, week or month holds it) in the account's own
  browser context, read as rendered (linkedin-mcp-server, Apache-2.0, `third_party/linkedin-mcp-server`): each post
  paired with its URN by its boundary, its address `/feed/update/<urn>/`, its date from the id's high bits, only a
  snapshot of this query's search page taken (its keywords and its date filter), the statuses of every request the account's tab sent since it opened
  the search (`browser.Page.Responses`, from DevTools' Network events) with the document's own, barriers by the path it landed on (login-restriction, checkpoint, challenge
  `refused`; login, authwall `need_login`), and zero posts a clean zero only beside LinkedIn's empty state. API, only
  the owner's: `POST /gateway/listening/sources/{source}/consent`, `POST …/sign-in`, `POST …/sign-in/check`
  `{label?}`, `PUT …/account` `{cookies, label?}`, `DELETE …/account`. The Social listening card shows the consent
  card, then Sign in (the owner's tab shown in the shared sign-in dialog, the session checked once each time he presses
  "I've signed in", as Agent-Reach waits for the user to say so, while he keeps control: the check reads the shared
  profile's cookies) or Paste cookies, then the account's state with Sign in again and
  Sign out. For a site whose visitors have its login cookie too (Weibo's `SUB`, Xiaohongshu's
  `web_session`; `Signed.VisitorCookie`), the sign-in memo keys on the login cookie only, so the site's other cookies
  changing send no new search; for the others it keys on the whole jar.
- Chinese signed-in sources (issue #1362; `listening/chinasigned.go`, `zhihu.go`, `weibo.go`, `douyin.go`,
  `xiaohongshu.go`), the same mechanism, each off until its own consent card, each last read by `site_search`
  (`site:zhihu.com`, `weibo.com`, `douyin.com`, `xiaohongshu.com`; only post addresses kept): `zhihu` (`zhihu_api`,
  `search_v3` with the account's cookie, 401 or 403 `need_login`; then `zhihu_page`, Zhihu's search page in the
  account's context, its own `search_v3` XHR bodies read through `browser.Page.Body`), `weibo` (`weibo_api`,
  m.weibo.cn's `getIndex` with the cookie, two pages, each its own turn, ok -100 or the passport `need_login`, a
  sign-in kept only once `/api/config` says `login`; then `weibo_page`, the same calls made by m.weibo.cn's page),
  `douyin` (`douyin_page` only: the video search page, the window as `publish_time` 1, 7 or 180, the page's
  `/aweme/v1/web/search/item` XHR bodies read, 验证 in the page `refused`) and `xiaohongshu` (`xiaohongshu_page`, as
  xiaohongshu-mcp, Apache-2.0, `third_party/xiaohongshu-mcp`: the search page's state read until ready, the window as
  the 发布时间 filter chosen by hovering and clicking in its panel, notes only, undated; `/website-login/captcha`,
  HTTP 461/471 and codes 300011/300012 `refused`, `/website-login` or a page whose state says no one is signed in
  `need_login`; a sign-in is kept only beside the signed-in user's link in the side bar, xiaohongshu-mcp's sign). Login cookies: `z_c0`, `SUB`, `sessionid`/`sessionid_ss`, `web_session`. Pace: Xiaohongshu 15 s
  apart and 45 s more after every five, the others 10 s and 30 s; a 429 stops a site for 24 hours. Every request a
  read makes the site answer (a page's search, each scroll, the filter's search, each fetch m.weibo.cn's page asks)
  takes its account's turn and counts as a read, reads the stop again inside it, and keeps what it met before the
  turn ends (`Request.turn`, `pageStep`), the tab's log read again once the turn came and before the request is sent;
  the first stop ends the read, the items read before it kept. A page read holds its account's tab for the whole read
  (`Session.Hold`), so a second search waits and never navigates the tab under the first. A sign-in's verification asks
  the API, then the account's page when the API failed without a stop (`Signed.Also`); a stop it meets, even after
  posts, refuses the cookies. On Xiaohongshu a sign-in landing beside a search answered 200 whose body has not loaded
  is looked at again, up to five looks, before it is trusted.
- TikTok (issue #1294; `listening/tiktok.go`): `tiktok`, a signed-in source as above, its login cookies `sessionid`
  (or `sid_tt` or `uid_tt`) and `msToken`, with three backends. `web_api`: TikTok's own web API asked from the account's
  tab in the shared browser, TikTok-Api's mechanism (MIT, `third_party/tiktok-api`) without its Python or its
  Playwright: the tab is opened on `https://www.tiktok.com/` and kept, waited for up to 20 s until TikTok's web
  client (`window.byted_acrawler`) loads, and each request is a `fetch` from it with TikTok-Api's session parameters
  and no `msToken`, `X-Bogus` or `X-Gnarly`, which TikTok's client adds itself (TikTok-Api's open pull request
  #1310). One page of `/api/search/item/full/` a subquery, then, outside a sign-in's check, `/api/comment/list/` of
  the three most watched videos in the window, five top-level comments each, the most liked, the video's author's
  kept and marked `is_uploader` (last30days), each comment's address its video's, told apart in the dedupe by its own
  id. One request at a time, 12 s apart and 30 s more after every five
  (trend-opportunity-radar's TikTok pace). An empty body `refused` (TikTok taking the session for a bot), 401 or a
  landing on `/login` `need_login`, 403 `refused`, 429 a rate limit until its Retry-After (else an hour), and 402 a
  spent quota until midnight UTC. A refusal is saved on the account before TikTok's turn ends. The waits are kept
  as `web_api`'s in-memory rest before the turn ends and read inside the turn by later reads and by sign-in checks,
  so the owner's tab sends nothing meanwhile (no other call's failure shortens or replaces a rest in force after a rate
  limit or a spent quota, any source's, and a TikTok read stopped while it waits for TikTok's turn sent nothing and
  records no rest); a 404, or an answer that is not JSON, has a non-zero `status_code` or no `item_list` (unless its
  `has_more` is 0, TikTok's empty answer), `broken` (a 404 is the endpoint's, so the next backend is still asked); a failure of a comment list after the videos keeps them as
  a part read. `yt_dlp` uses `site:tiktok.com <query>` through the web search, the
  videos it names (at most 12, none whose id dates it more than a day outside the window) each read by one yt-dlp
  run, from the control plane's PATH as YouTube's, at TikTok's host in turn, with no gap between runs (YouTube's
  pace; radar's is for browser reads). A redirect to TikTok's login page or HTTP 403 is `refused` and rests
  `yt_dlp` for six hours. So is TikTok's JavaScript challenge that yt-dlp could not pass: only yt-dlp's five full
  messages for it (`Unable to solve JS challenge`, `Unable to extract challenge data`, `… challenge expected digest`,
  `… challenge base hash`, `… challenge cookie name`), only for TikTok, and without changing the signed-in account
  (#1583); "Unexpected response from webpage request" and "Unable to extract universal data for rehydration" stay
  `broken`. HTTP 429 or "Too Many Requests" is `rate_limited`. Both stop further video reads
  and keep any videos already read. A missing, private or sensitive video, or TikTok status 10204, is
  `not_found` for that video. The backend continues without resting, and if it reads none it reports the
  failure and still asks `site_search`. The route has its own host label (`yt-dlp:tiktok.com`) and checks
  `Session.Ready` in its probe, at search start and again in TikTok's turn before each video (#1571). It can run
  with no account or an expired session. A refusal, an active account wait or an unreadable account state skips
  yt-dlp, including in pinned searches and health tests. The skip reports the account's reason and any known
  deadline and keeps any videos already read. yt-dlp refused on its own (asked and refused, or resting after it)
  has its own fix text, on its line, the source's line, the notice and the coverage: yt-dlp, the route without the
  account, was refused, and when it is asked again; no sign-in is asked (#1600). `site_search` refused, alone or
  beside yt-dlp, is the same kind of route refusal and is named by its own words (#1603). The text says that
  other backends serve meanwhile only when another backend was asked, not on a plan pinned to that route. On the
  page, a route that is not resting is "asked again on the next search", because rests live in memory and are
  lost on a restart (#1603). The account's sign-in text stays for the account's refusal, for yt-dlp skipped
  because of it, and whenever the account is refused too, in any order. Departure: after a new sign-in, a reading
  kept for the account's refusal shows yt-dlp's route text, while its kept detail still names the account, until
  the next reading. With no account set up, the web API's `need_login` still outranks a route's `refused`.
  `site_search`: the same web search's
  cards, a video's address only, dated by its id's high 32 bits. Videos are scored on last30days' TikTok weights
  (views 0.45, likes 0.27, comments 0.18, the view scale), comments on its 10.3 vote reference.
- The keyless sources of issue #1289, each one backend (YouTube two since issue #1293), on by default (no backend is opt-in), each in its file:
  - `youtube` (`data_api`, `youtube_api.go`, issue #1293): first, the YouTube Data API v3 with the owner's key,
    the vault's generic secret `youtube-data-api`, opened at each call and sent in the `X-goog-api-key` header,
    never in an address, log or answer; without the key the backend is neither asked nor reported, and no call
    checks a key when it is saved (`Backend.Key`, `keys.go`). Whether the key is kept is read from the vault's
    metadata (`Get`); the key is opened only for a call. A failure answered to a key replaced meanwhile rests nothing
    (the key checked under the lock the rest is written under). A failed `videos.list`, and a spent quota or refusal
    met reading comments, is the backend's own failure: its snippets are served, the read is partial, its attempt's
    `result` in the search's answer is the failure's code, and its line on the page shows the error, not a success
    (the worse of two failures kept, issue #1395). One `search.list` a stream (videos, by relevance, 8,
    the window as `publishedAfter` and `publishedBefore`), one `videos.list` by id (no `maxResults`, which Google does not take with
    `id`) for every video's statistics and whole description, whose failure leaves the read partial, then `commentThreads.list` (plain text, by relevance, 5 top-level comments, not the channel's) of
    the 3 most watched; comments turned off on a video, or a video gone, are no failure. No captions: they need
    OAuth. Google's reason decides the code: `quotaExceeded` is `limit_reached` until the next midnight Pacific Time,
    a rate limit `rate_limited`, a key not valid or not allowed `refused` with "replace it". Its host is its own
    (`googleapis.com/youtube`), so a spent quota still leaves yt-dlp asked. Google's quota page (read 2026-11-29):
    `search.list` (and `videos.insert`) has its own bucket of 100 calls a day, 1 each; the other methods draw from
    10,000 units a day at their own costs, `videos.list` and `commentThreads.list` 1 each.
    The Social listening page shows only whether the key is kept and takes a new one in its place
    (`PUT /gateway/listening/sources/{source}/backends/{backend}/key`), which ends the backend's rest.
  - `youtube` (`yt_dlp`, `youtube.go`), the fallback: the control plane's own pinned yt-dlp (`listening/ytdlp`, issue #1374:
    yt-dlp 2026.11.23's standalone build, with the yt-dlp-ejs scripts inside, and Deno 2.9.8 as its JavaScript
    runtime, `--js-runtimes deno:<path>`, for linux/amd64 and linux/arm64), installed at start in the background,
    unless `HYPOMNEMA_YTDLP=0`, into `yt-dlp/` beside the database as ffmpeg is: each file's size and SHA-256
    checked, the program put into `<name>/<version>.tmp`, its `--version` checked to be the pin, then renamed into
    `<name>/<version>/` and the other versions removed; a failed install is logged and tried again at the next read.
    It is run by that path, never through PATH, so the TikTok fallback runs the same one. A yt-dlp that cannot be
    installed is `need_setup`, its detail saying why. No config and no browser cookies: `ytsearch8:<query>` listed flat (a channel among the results is not opened whole), the
    videos read with their metadata, and with fewer than 3 in the window the results page asked again for recent
    uploads (YouTube's upload-date filter); then the top comments (top-level, not the channel's, 5 each) of the 3 most
    watched and the captions (`vi-orig,en-orig,vi,en`) of the 2 most watched, a video's text being its transcript's
    most quotable sentences. A bot check is `refused`, a 429 `rate_limited`; a failed comment or caption read is named
    in the detail.
  - `google_play` (`play_reviews`, `stores.go`): the app the query names by its package, else the first app of Play's
    search; google-play-scraper's batchexecute call, `hl=vi`, `gl=vn`, newest first, page after page until the
    stream's limit or a review older than the window; an error on any page fails the stream, Play's gateway error is
    `rate_limited`, a review's date is Play's epoch in UTC, TLS verified.
  - `app_store` (`rss_reviews`): the app named by its id, else the first of Apple's search in Vietnam's store; its
    public reviews feed (the first page's four spellings, each as XML then JSON as obsei asks it, since Apple serves
    one form of a spelling empty while the other holds the reviews; one answering 400 or 404 passed for the next, and
    one answering a 200 that is not the feed, XHTML say, too, the page broken only when no form of it holds reviews and
    the reviews of earlier pages kept with the read partial, issue #1530; the live test reads Grab, issue #1374), at
    most 10 pages 300 ms apart, until the window ends. The feed links every review to its app's page, so a review's
    address carries its id (`reviewId=`) and two reviews never fold into one. A review's `engagement` holds its
    `rating` (and Play's `thumbs_up`), which no score is made of.
  - `hackernews` (`algolia`, `apis.go`), `github` (`issues_search`), `arxiv` (`arxiv_api`), `techmeme`
    (`techmeme_search`), `devto` (`forem_api`), `bluesky` (`appview`): Algolia's stories and comments in the window
    (a story of 2 points or fewer, and a hit naming no query word, left out; a comment's `parent` is its story);
    GitHub's keyless issue search by title, 10 at most, kept when its title or repository names the topic, a 403 with
    no requests left `rate_limited` until GitHub's reset; arXiv's Atom API, the phrase quoted then its words, one call
    every 3 s (arXiv's terms); Techmeme's archive search with its `date:[…]` operator, pages of 10; DEV.to's search
    kept at relevance 0.25; Bluesky's searchPosts on `api.bsky.app` without a session.
  - `toutiao` (`so_search`, `chinese.go`) and `bilibili` (`visitor_search`), added by the owner on 2026-11-28 (research
    note §8). `toutiao` is off by default (an opt-in backend, read only when a plan pins it) until the owner decides
    on its terms: its robots.txt allows only `/`, and its user agreement limits automated collection and commercial
    reuse without written leave (review of PR #1321). Both are asked as a whole desktop browser (Chinese `Accept-Language`, the site's page as `Referer`): Toutiao's
    `so.toutiao.com/search` information channel, the JSON cards its page embeds (title, source, publish time, reads,
    comments, likes), 1, 2 or 3 pages by the plan's depth (quick, standard, deep), a page shell asked again up to 3 times 0.8 s × try apart, its verify page
    `refused` (by the address's path or host, never a keyword), then the hot board's entries naming the topic
    (undated), read even when the search failed, that failure kept beside them; Bilibili as a visitor (`buvid3`/`buvid4` from
    `finger/spi`), the WBI-signed video search (keys from `nav`, kept 6 hours) with the window as
    `pubtime_begin_s`/`pubtime_end_s` in Beijing days, by rank then by clicks; a risk answer (HTTP 412, code -412 or
    -352) gets fresh cookies and the legacy search; an answer of code 0 holding only a `v_voucher` is `refused`, never
    a clean zero, and stays `refused` when the legacy search then finds nothing; a later order that fails beside
    results makes the read partial. Neither has an engagement score (no reference gives one an absolute scale).
  - `careers` (`careers_page`, `careers.go`, `signals.go`): the web search `<company> careers jobs`, its first careers
    address read, its roles from the schema.org JobPosting of the page or of the role pages it links on its own site;
    a careers address and a role link are known by last30days' English words only; a role is kept whatever its
    date (an open role is current, last30days `normalize.py:142-148`); an item's `signals` mark a role out of
    character (`founding`, `leadership`, `specialized`, `new-geo`, with last30days' English terms; a place is its city
    folded, so "Hà Nội", "Ha Noi" and "Hanoi" are one). A role page not read makes the read partial.
  - The Vietnamese forums (Voz, Tinhte, Otofun) are no sources of their own: their threads come through `web`, and
    the social-listening skill and the tool's text ask for a `web` subquery with `site:voz.vn`, `site:tinhte.vn` or
    `site:otofun.net.vn` when forum opinion matters (issue #1373; they were sources with a thread reader from #1289
    until then). Migration `listening_drop_forums` dropped their stored rows.
  - The web source's full read keeps only the search excerpt and link for Voz (`use=reference` in its robots.txt),
    X, LinkedIn, TikTok, Zhihu, Weibo, Douyin, Xiaohongshu, Facebook, Instagram, Threads, Reddit and YouTube.
    It checks the initial host and each redirect against `webReferenceSites`, including subdomains and listed
    aliases. A skip leaves the item as a search card and adds a read note. The reserved page receives no request,
    its URL stays out of Jina, and no site rest is set. Fetch calls that enter the metered path still record usage.
    The check is scoped to this web-source read. See [option A's research note](docs/research/2026-11-30-listening-web-page-reads.md)
    (issue #1540).
  - The same full read never sends Jina a page whose final direct answer, after any redirect, is 401, 403 or 429
    (`webNoReader`): the item stays a `search_card` with its excerpt and link, and the read note gives
    the code `HTTPFailure` gives the status (`need_login`, `refused`, `rate_limited`) and says Jina was not asked.
    The code is the page's: it changes no account, tells no one to sign in, rests no site or source, adds no retry
    and fails no search. A 5xx and a page with nothing readable still go to Jina; a 404, a 410 and a failed
    connection do not, as in the web fetch. See the [research note](docs/research/2026-11-30-listening-refused-pages.md)
    (owner, 2026-11-30; issue #1573).
  - A page a search named (a careers page, a role) is read through the web fetch's client
    (`websearch.PageClient`: public addresses only, each redirect followed by hand), as `hypomnema/1 (+…)`. A refusal
    or a rate limit rests that host's pages (`Retry-After` kept), so the next search sends nothing there.
- A backend that read in part (`Result.Failed`: a page, an order or YouTube's recent-uploads search not
  read) keeps that failure's code on its stream beside the items: the source is `partial` and its health
  `unverified`. With no item left, the failure is the stream's, never a clean zero, and rests the backend as any
  failure does. YouTube's recent-uploads search
  refused or rate limited stops that search's captions and comments and rests the backend; so does a bot check
  or an HTTP 429 or "Too Many Requests" met while listing or reading the videos, even after yt-dlp printed some
  (they are kept).
- A stream that only search cards serve (every item in the window `search_card`, before duplicates are merged)
  after a backend tried before the serving one failed is `partial` too, with the most specific code of those
  failures (`cardsOnly`, issue #1611, [research](docs/research/2026-11-30-listening-cards-partial.md)): asked and
  failed, or skipped for a rest, an earlier failure of its host or the account's stop; a refusal, a rate limit, a
  spent quota, an expired session, a timeout, a broken answer and a missing program all count. A setup never done
  does not: a backend whose optional API key is missing is not asked, and no account ever signed in (no account row,
  `SourceError.unset`, carried on the attempt by its cause, not its text) is left out of the code. A clean zero
  before, no earlier backend (a pinned `site_search`, or one the owner put first, the web source's own results), one
  item that is not a card, or a stream that failed in part on its own (it keeps its own code) change nothing. A later
  full read changes the item's label, not the state. The page then shows the source `unverified` with the failed
  backend and its `fix` (TikTok's yt-dlp refused on its own gives its route's step, not the account's); no new
  notice is sent.
- Ranking per source: engagement weights and references, YouTube on its view scale, a comment scored on its votes
  alone, and each source's quality from last30days' `signals.py`; arXiv, Techmeme, careers and the app stores
  have no engagement score.
- Health (`health.go`, `Service.Health`): per source `working` after a search read it (in full or empty),
  `unverified` before any or after one read in part, `not_working` after one that could not read it, with the last
  success, the last failure, its code and detail; in memory. A search that asked none of a source's backends (off
  by default and not pinned, or every backend resting) leaves its health as it was. Each source names the query its live test reads
  (`Platform.LiveQuery`); `TestLiveEverySource` (`HYPOMNEMA_LISTENING_LIVE=1`) reads every source, YouTube with
  the pinned yt-dlp it installs (into `HYPOMNEMA_YTDLP_DIR`, else a temporary folder). A live test reads with no
  window: GitHub then asks with no `created:`, arXiv with no `submittedDate`, DEV with no `top` (issue #1374).
- A (subquery, source) stream tries its source's backends in order: one resting, whose probe fails, or whose host
  refused this search is skipped; one that reads nothing in the window is not an answer and the next is asked; the
  first with items serves. An opt-in backend is asked only when pinned. After `need_login`, `refused`,
  `rate_limited` or `limit_reached`, the same host's other backends are not asked in that search. A source's
  subqueries run one after another; sources run at once.
- Failure codes, a closed set: `need_login` (401), `need_setup` (a program the control plane must provide is
  missing: yt-dlp, issue #1374), `refused` (403, a page where JSON was asked), `rate_limited` (429,
  Arctic Shift's 422), `limit_reached` (402), `not_found` (404, 410), `timeout`, `broken`, and `no_results`, the only
  clean zero. Rests, in memory: a wait the source or the chain named, else refused 6 hours, rate limited what the source said (`Retry-After` in
  seconds or as an HTTP date, `x-ratelimit-reset`, kept however long; `Retry-After`'s number always seconds, a reset header's value past 10^8 a Unix time) else an hour, limit reached until 00:00 UTC, timeout and need setup a minute, broken two minutes.
- Pacing: one call at a time per host, Reddit's at least 1 s apart, Arctic Shift's 400 ms (`Pacer`), whoever asks.
  The web searches a plan makes wait in the chain for their route's turn, one call at a time per key or keyless
  provider and 1 s apart (`websearch.WithPace`); a provider's rest is stored before its turn ends, and a route that
  came to rest meanwhile is skipped. A source's `Retry-After` counts from when its answer arrived. Reddit's
  `/search.json` and Arctic Shift's `/api/posts/ids` each rest on their own as paths, checked again once a call has
  its turn, so a search queued behind a 403 or a 429 sends nothing.
- The web search chain's failure keeps each route's rest (`websearch.FailedError`: rests, providers asked, empty,
  other failures, timeouts among them): when every provider that failed rests or timed out (no answer in time, 408,
  504), the web's code is the most actionable of the rests' (`rate_limited`, `limit_reached`, `refused`) and
  `timeout`; another failure is `broken`.
- Coverage, one line per source: `ok`, `partial` (some streams not read, or read only in part), `no_results` (every stream read, none found
  anything), `not_read`, or `off` (switched off while the search ran), with the most actionable code, `fix` (the
  one step that fixes it, `listening.Fix`, or TikTok's yt-dlp refusal's own step, the same words the Social
  listening page shows), and per stream the
  backend that served and each backend tried with its result, detail and rest (`until`, `skipped`). Each source
  counts rejected candidates before deduplication in `dropped` (`missing_date`, `outside_window`, `off_topic`). The
  web source requests the UTC date window from the keyless chain. The answering provider and its `window_basis`
  (`server_bounds`, `query_hint`, `none`) appear in the attempt. Only server bounds allow an undated web result
  through. The answer warns when fewer than 5 returned items or under 30% have dates in the window.
- Items: id (a hash of source and native id), source, `seen_in`, backend, native id, address, title, author,
  `quote_from` and `check` for a post Muse found,
  container (subreddit, site), date with its confidence (`high` for the source's own date in the window, `low`
  without one; an item dated outside the window, compared by day, is dropped, a careers role excepted), text (400 characters), engagement and its 0-100 score
  on the source's log scale (Reddit's only; a web page has none), parent, the subqueries that found it, fetch time,
  score and cluster, and `evidence`, where its text was read (issue #1610, [research](docs/research/2026-11-30-listening-evidence-labels.md)):
  `direct_post` (the post, comment, review or job posting from the site's own API or page, or a web page read in
  full), `archive_record` (a Reddit post Arctic Shift filled in), `verified` (a Muse post whose link passed the
  check) or `search_card` (a search result, listing or headline: web results, every `site_search`, Reddit threads
  only a search showed, Xiaohongshu, Zhihu, Bilibili, Toutiao, Techmeme, DEV.to, a YouTube video whose details
  were not read). It is never a score and never says the text is complete; an item is never dropped for it; an
  unverified lead has none. Duplicates are folded: (source, native id), then the normalized address across sources (a
  Reddit thread by its id), then text within a source at Jaccard 0.7. Two copies of one post (one native id or
  address, in the dedupe and in the fusion of streams) take their text, the text kept for the full read and their
  label from one copy: the first label in `direct_post`, `verified`, `archive_record`, `search_card`, then the longer
  text; a near-duplicate keeps its own text and label. Ranking: each stream ordered by relevance,
  freshness and engagement, streams fused by weighted reciprocal rank (k 60), each item scored by relevance, fused
  rank, freshness and engagement (last30days' local score, multiplied by 0.35 for any out-of-window survivor,
  whichever step scored it), at most 3 items an author; the best of the depth's pool are answered and the rest counted
  (`omitted`). An address keeps its encoded path and query, so two queries stay two. Each item says what scored it,
  `provenance` `llm` (with the model's `reason`) or `fallback`.
- Clusters: greedy, an item joining the first cluster whose leader is alike at 0.40 or more (last30days-skill-cn's
  threshold, measured on six real Vietnamese searches in issue #1382), comparing words and character 3-grams in NFKC
  with the topic's phrase and words taken out; a Chinese, Japanese or Korean run is cut into character bigrams and
  Chinese function words are stopwords (last30days `cjk.py`); up to 3 representatives by MMR; tagged
  `thin-evidence` when a reviewed cluster failed its audit (whatever its sources), else `single-source`, else
  `thin-evidence` when the best score is under 55.
  Relevance is last30days' `token_overlap_relevance`: coverage, informative-word coverage, precision and phrase bonus,
  a match on generic words only kept under 0.1. A Reddit post Arctic Shift archived under 36 hours ago has unknown
  engagement, scored as the average of the final score's other signals.
- Muse as a source (issue #1292): Facebook (groups and Pages), Instagram and Threads are read by asking the Muse
  pool above, as `listen_search` (its agent in `muse.db`), when its tools are on; a control plane without Muse says
  `broken`. The question is a fixed template: public posts of the platform in the window, the search as a JSON
  string it is told to treat as data, up to 10 posts, one block each with the labels `post`, `link`, `author`,
  `where`, `date`, `quote_from` (caption, image_text or comment), `quote` (word for word), `likes`, `comments`,
  `shares`, only posts it opened, and exactly `NO POSTS FOUND` when none (a clean zero). Only a usable list (a post
  of the platform with its quote) or exactly that answer ends a question: a draft, Muse still working ("I'll send the
  list once the check returns"), a block with no link or quote, a draft that names `NO POSTS FOUND`, "NO POSTS
  FOUND." with a period, or a list none of whose posts is of the platform, is continued once in the same thread, a
  minute after its answer (grok_x's two attempts; #1383); when that answer is no list either, the stream is `timeout`
  (a draft) or `broken` (a list of another platform) with why, never a zero. An extra question is asked once. Each block's link is the
  address it writes, else the answer's next link to a post of the platform that no block writes, unwrapped from
  `l.meta.ai/?u=`; a block with no quote, link or author takes none; a block with no such link is left out and
  counted. A post is known by the platform's id: a Facebook reel, Page post, group
  post, shared post, photo or permalink, an Instagram `/p/` or `/reel/`, a Threads `/@handle/post/<code>`.
- Every post's link is opened as a reader who is not signed in, at radar's pace for a site, 10 s apart and 30 s more
  after every five, even one whose id dates it outside the window. A captcha, a rate limit (429 or its words) or a
  checkpoint, read in the page's title and visible text, stops the search's reads of that site: its later links are
  `not checked`. A post counts only when the page is that post (its `og:url`, else where it landed; a sign-in page by
  its path, or a gone post, fails; a Facebook `pfbid` link, whose page names it by a numeric id, needs all three of:
  where it landed keeps the same `pfbid`, `og:url` names a Facebook post by a numeric id, after a slug or not, with no
  fallback when it is missing, and the page holds a story whose `post_id` is that id beside its `creation_time`, since
  a changed `pfbid` also answers 200 at its own address, #1406), the quote is the caption's and is found in one caption field (`og:description`,
  the description; on Instagram only the quoted caption inside its title or description, never its counts, account
  or date), never stitched from several (compared in NFKC, lowercased, spaces and edge punctuation folded), and the
  date read from an Instagram shortcode's id or the page's first time label (a `<time>` or `<abbr>`, its datetime
  else its text), never Muse's, lies in the window; a label that is no date keeps the post undated, as radar does. A
  Facebook page with no label (what a reader who is not signed in gets) is dated by the `creation_time` of the
  embedded story whose `post_id` is the link's numeric id, or a `pfbid` link's `og:url` id, never another story's;
  with no such story or stories that disagree, it stays undated and unverified (the owner, 2026-11-29 and
  2026-11-30, on measured evidence).
  Muse's own date is kept only for a lead (a day that does not exist, such as 2026-11-31, is no date). A quote Muse
  read from a comment or an image's text is not on such a page, so it is not checkable and stays unverified. A post
  that passes is an item, dated by its link or page with high confidence, its `check` saying so; one that fails is in the answer's `unverified` list with why, never an item, a cluster or a
  count (the coverage counts it as `unverified`). Counts are Muse's as it saw them, a missing one left out, never 0,
  and not scored; an Instagram page's own counts replace them. The group or account of a post is the one observed:
  in its link, or in an Instagram page's description (`… comments - <name> on …`).
- After every stream's first pass (`Result.Then`, run in the sources' and subqueries' order before coverage is
  settled), Muse is asked once more, in the thread of the stream that saw it most, for more posts of each of the
  three groups or accounts the whole search saw most, while its stream has room: three Muse calls in all for the
  extra questions of a search, however many streams run, one that gives no list not stopping the next. One deadline, six minutes from the search's start
  (`muse.MaxDeadline`, within the tools server's seven), covers the questions and the link checks: a question ends
  2 min 15 s before it (ten links at radar's pace and one page's 15 s), none starts, nor is a continuation waited for,
  with less than 30 s to that end, no
  page is opened after the deadline (`not checked: the search's time ran out`), and a stream that could not be asked
  is `timeout`. Pool outcomes become codes: no account that can take it `need_login`, a permission card `refused`, a
  spent quota (the pool's `quota` flag, never an error's words: issue #1351) `limit_reached`, interrupted or unknown `timeout`, an error once the questions' time is spent (the pool's
  "Muse was not asked: context deadline exceeded") `timeout`, other errors `broken`; a question cut by the deadline
  keeps why the answers before it were not taken. `HYPOMNEMA_LISTENING_LIVE=1
  go test ./internal/controlplane/listening -run LiveMuse` checks the ten posts of the 2026-11-27 probe against the
  real threads.com.
- Semantic pass (issue #1306; `semantic.go`, `rerank.go`, `clusterplan.go`, `read.go`, `model.go`), after the code
  has ranked and cut the pool, each step through the gateway's in-process `Complete` on the caller's gateway key
  (`modelgateway.WorkerModels`, `BotModels`), whatever models that key lets its own client name; a caller without a
  key is not asked for. (1) A cheap model scores the shortlist's relevance in one batched call (last30days
  `rerank_candidates`): its score replaces the local one in the final score, one under 20 cuts the item to 0.3, a
  local score never; an unknown id is dropped, an item it did not score keeps the local score. Each answer's
  rows are checked against their schema one by one (types, required fields, a relevance from 0 to 100): a row that
  does not fit is refused and counted, the others kept, and an answer with no valid row makes the step fall back
  with its reason (OpinionLens filters its sentiment rows so; last30days keeps the valid scores). (2) A second call
  reviews the code's clusters as a plan (radar's clustering contract): merge, split, every item assigned once with
  `fit` core, supporting or counter and a reason; a plan naming an unknown item, one twice, leaving one out, or with
  a bad fit, reason or title (empty, too long, Markdown or a URL) is refused whole and the code's clusters
  stand. Each reviewed cluster carries its `audit` (3 members, 2 authors, 1 direct source, 2 core; a direct source
  is an item whose `evidence` is `direct_post`, `archive_record` or `verified`, never `search_card`); a failed one has its evidence
  confidence capped, so it is tagged thin evidence, while its rank keeps its score (radar `scoring-contract.md:32`); the audit is made again after the full read, a title checked again on the
  members left (one that lost its number gives way to the best member's title), and none passing is reported as
  "nothing solid". The cluster review is asked each search; no plan is kept. (3) The clusters' representatives are read in full, a web page through the caller's web fetch,
  a Reddit thread as the source gave it (one only a search showed, from Arctic Shift's `/api/posts/ids`, with its
  own title and date, which makes it an `archive_record`; when that fails the thread was not read and stays a `search_card`, with no quote checked on
  its snippet) with its 10 top comments by score from Arctic Shift's keyless `/api/comments/tree`, each cut at 20,000
  characters; one call to a long-context model extracts up to 5 verbatim `quotes` and 5 `claims` an item; a quote
  counts only when it is in what was read (NFKC, spaces evened), a claim only beside a checked quote and only when
  every number in it is one the post has (code owns the numbers, the model the words). Each read item is dated by
  its page (owner, 2026-11-28): the page's own `Published`, else the date the model read on the page when the words
  it quotes for it are there and write that very date, day, month and year (day/month/year, year-month-day, "ngày D tháng M năm Y" with the month in digits or words, "tháng mười một", or the English month by name,
  "November 22, 2019", "22 Nov 2019"; every number read whole, so "20190" is no 2019, in the quote and where the quote sits on the page); that date replaces a disagreeing one, and an item dated
  outside the window is dropped, counted in `pass.read.outside_window`, and the scores and clusters made again. The
  page's own date stands even when the read's model fails. The models are given a bounded,
  sanitized payload (id, source, date, title 220 and text 420 characters without links, inside last30days'
  `<untrusted_content>` fence, its tag defanged in a post). The review's calls have 30 s and 2 attempts, the read
  60 s and one; the models are `HYPOMNEMA_LISTENING_REVIEW_MODEL` (default `codex-subscription/gpt-6-luna`, measured against
  `opencode-go/deepseek-v4.1-flash` on the fixtures) and
  `HYPOMNEMA_LISTENING_READ_MODEL` (default `codex-subscription/gpt-6-luna`), `off` keeping a step deterministic; a
  name the gateway does not serve falls back to the default. Temperature 0 is sent except to OpenAI's reasoning
  models (obsei) and Claude models (Claude Opus 5.5 refuses any sampling parameter, Anthropic's migration guide). On no model, a failed call or an answer that is not what was asked, the code's ranking and
  clusters stand. The answer's `pass` says, per step (`rerank`, `clusters`, `read`), `model`, `fallback` with its
  reason or `off`, the model, calls, items from the cache, tokens (absent when a call did not count them) and
  seconds. Scores and readings are kept in memory 24 hours (at most 4096 each): a score by item, a hash of
  its text, the question, the prompt's version and the model; a reading by everything the model was given for the item
  (title and fields with the text read, read again each search), so a changed page or title is read again, and a
  failed ask falls back for the items asked only, the kept readings of the others standing. A judgment the model did not validly
  give is not kept, so the next search asks for it again.
  `go test ./internal/controlplane/listening -run LiveSemantic` with `HYPOMNEMA_LISTENING_MODEL_URL` and
  `HYPOMNEMA_LISTENING_MODEL_KEY` measures it on the Vietnamese fixtures.
- Every worker runtime and a Bot's pi get `listen_search` (family `listening`, `listen_*`); the web searches it makes
  are recorded on the caller's gateway key as `web/search` rows. They go through the web search chain with
  `websearch.KeylessOnly`: only its keyless providers, never the owner's keys or subscriptions, whatever the Web
  search page has (owner, 2026-11-27: no paid services). No source is read with a key; only X, LinkedIn and TikTok are read with an account, the owner's own (issues #1291, #1294). `go test
  ./internal/controlplane/listening -run Live` with `HYPOMNEMA_LISTENING_LIVE=1` reads the real sources, and runs the
  Social listening page's live test of every source.
- Settings → Gateway → Social listening (issue #1290; `listening/settings.go`, `health.go`, `fix.go`,
  `clientapi/listening.go`, `web/src/features/listening/`), after Muse in the Gateway group: one card a source, each
  led by its mark (`web/src/features/listening/source-marks.ts`: Simple Icons' marks in `brand-icons.tsx`, a lucide
  icon for the web, careers pages, brands with no mark there, and Facebook, whose guidelines forbid its name beside
  its logo) and its name (`listening.Label`, also in failure messages), as a Grid or a Table (the Machines page's switch, kept in the browser), under four counted groups that filter it,
  last30days doctor's: `working` (its last reading in the last 24 hours passed: a search read it, items or a clean
  zero, or its live test read an item), `unverified` (read in part, or not read in 24 hours, still with the code of
  its last reading when that one did not pass, issue #1530), `broken` (its last
  reading failed), `could_be_on` (switched off, never counted as broken; its card says what it would add). Every source
  has a name and an `Adds` line, and every backend a name on the page: `web/src/features/listening/sources.json`, kept
  equal to the registry by a Go test, is read by the web client's tests (issue #1373). A card
  shows its backends in the order a search tries them, each ready or resting until when and its last answer, moved
  up or down; its last success (no count of a week's items since issue #1382), its last error
  with its fix (kept after it works again, marked as before), "Regressed" when the reading right before the latest
  passed and the latest fails, whatever the time between (Agent-Reach `regressed()`), a link to the Settings page of
  its accounts for a source that has one, and its switch. An off source keeps its last values. A broken card wears postiz's "!" and
  a press anywhere on it tests the source again; "Test again" does the same on a card read in part or not for a day.
  A test clears the source's rests, all but a spent daily quota's (it lasts until its reset), and asks each backend
  in turn, one still resting reported as skipped and one without its API key left out.
- The owner's switches and backend orders are kept in `listening_sources.off` and `listening_backends.position`; a
  source that is off is neither read nor may a plan name it, and `listen_search` lists only the sources that are on
  (none on: no tool). The switch is read again before each read starts and again once each read answered: a search
  under way starts no read of a source switched off meanwhile, and a source switched off during its last request is
  answered as coverage `off` with none of its items, and no reading of it is kept. A backend's read after the first
  pass (`Result.Then`) is a read too, the switch read before it starts and once it answered (issue #1530). The
  semantic pass's full reads are reads too: none starts for a source switched off meanwhile, and once the pass
  answered every source is read again, one switched off by then answered `off` with none of its items or clusters
  (the reading its search kept before stands). A post a source left on also found stays, as that source's: the first
  on source of its `seen_in` takes the place of a switched-off source, and no switched-off source stays in `seen_in`
  or a cluster's sources (issue #1530). A full read's path rest is its source's, which Test again clears (issue
  #1350).
  Each reading, a real search's coverage or a live test's, is kept: the source's last and previous results, last
  success and last error (`listening_sources`) and each backend's last answer (`listening_backends`); the per-day item
  counts (`listening_readings`) were dropped in issue #1382. The source's last error is kept under the backend whose
  failure its code is. A backend that served a stream in part, beside a failure of its own, counts as that backend
  even when another one failed in some other way before it. The page's rest end is then the serving backend's
  (#1603). API, only the owner's: `GET /gateway/listening`,
  `PUT /gateway/listening/sources/{source}` (`on`), `PUT …/{source}/order` (each backend once), `POST …/{source}/test`.
- The live test (Agent-Reach's `check`): each backend that is not opt-in is asked the source's own `LiveQuery`
  (issue #1289; `python` for a source that names none), 2 results, with no date window, in turn (the registry drops
  no item by its date, one dated after today included, issue #1350; a backend's own date check still does: YouTube's
  yt-dlp videos, TikTok's videos and Reddit's threads dated after today, issue #1530); a source whose
  backends are all opt-in is not tested; the source passes when one reads an item, and a clean zero fails it (`no_results`). The control
  plane looks every hour, from its start, for a source that is on and not read in 24 hours and tests it; the owner's
  test first ends the source's rests, its backends' and the paths its searches rested. Its web searches go through
  the chain keyless, fresh (`websearch.Fresh`: never answered from the five-minute cache), and are recorded on no
  gateway key.
- The owner is told once when a source breaks, as a disk alert is: a line in the main Bot's main chat and a card
  through its Lark Channels, with the code, what happened and the fix. A reading that fails sets
  `listening_sources.told` only where it was not set, and only that reading tells; a reading that read items, passed
  or read in part, clears it (a clean zero does not). A reading is not told when any backend it tried, or any web
  search provider behind one, failed with a rate limit, a spent quota or a timeout, which come back by themselves,
  whatever code the backend's failure takes (one provider's 504 or 429 among four 500s is not told).
- The built-in store skill `social-listening` (`clientcli/skills/social-listening`, issue #1288) declares
  `metadata.hypomnema.requires.tool: listen_search`. The skill resolver checks the same tool switches the
  agent API uses. The skill checks for ambiguous queries, resolves communities, plans by intent, follows new
  leads once and caps web supplements. Both web phases use the `web` source of `listen_search` for keyless
  search. The Bot writes the report with coverage, support and counter-evidence, confidence, dated quotes,
  risks and next focus, then reviews it once. It gives the Muse sources one or two subqueries a call and keeps
  `unverified` posts out of the evidence (issue #1292).
- Not built: the keyed sources other than YouTube's Data API (Threads, X, xAI; issue #1293), the hosted job
  boards' APIs, and saved topics (issues #1291 to #1295).
  `site:facebook.com` web search as Facebook's second backend is not built either; nor is opening a post as a
  signed-in reader: a public Facebook group's page answered a sign-in page to one who is not (2026-11-28), so
  its posts are likely to stay unverified (inferred).

Audio (`internal/controlplane/speech`, `modelgateway/audio.go`, `audio_settings.go`, `clientapi/audio.go`,
`clientcli/audio.go`, `modelgateway/metered_audio.go`, `controlplane/audio.go`; issue #694,
[research](docs/research/2026-11-17-meetings-and-gateway-audio.md); Soniox's update, issue #1285,
[research](docs/research/2026-11-27-soniox-v6-and-tts-timestamps.md)): speech to text and text to speech with the
owner's Soniox and ElevenLabs keys, for the gateway's clients (`/v1/audio/*`, above) and for the owner and Bots
(`hypomnema audio`, see the client API).
- Providers: Soniox, then ElevenLabs (owner, 2026-11-17), each asked with the model the owner chose for a kind,
  else its default (`speech.Settings.Model`): Soniox's transcription and speech models, chosen from its `GET
  /v1/models` (async ones) and `GET /v1/tts-models`, `stt-async-v6` and `tts-rt-v2` by default (issue #1285); ElevenLabs
  `scribe_v2` and, for speech, the model the owner chose from ElevenLabs's `GET /v1/models`, `eleven_v4` by default
  (issue #1283, [research](docs/research/2026-11-27-elevenlabs-integration.md)). A meeting recorded live streams to
  a realtime model (the `live` kind, issue #1732): Soniox's `stt-rt-v6` alone, ElevenLabs's the owner's choice,
  `scribe_v2_realtime` by default (`gateway_audio_providers.live_model`). `PUT
  /gateway/audio/providers/{provider}/model` `{model, kind?}` sets one (tts when no kind; `live` for ElevenLabs
  only); `GET /gateway/audio/models` lists both providers' models with their kind, among them the realtime models
  ElevenLabs's `GET /v1/models` lists (the ids `scribe_v2_realtime` and `scribe_v3_live`, LiveKit's list; one it does
  not list is not offered). A row's kind is told by its model (`speech.KindOf`: Soniox's
  `stt-…`, ElevenLabs's Scribe; a realtime model counts as speech to text), so the Audio page's tally keeps across a
  model upgrade. Speech to text and text to speech each ask
  the providers that are on in the owner's order for that kind; the first that answers wins and the answer says why
  those before it did not.
- Keys: each provider takes several, vault secrets `speech-<provider>` and `speech-<provider>-<n>` (the lowest free
  number), read at each call, asked least recently used first; a key that is rate limited (429: its `Retry-After`,
  else 2 s doubling to 5 minutes), out of credits (402 or the words, 5 minutes doubling to an hour) or refused
  (401, 403: 2 minutes) rests on its own and the provider's next key is asked, as web search's keys; any other
  failure goes to the next provider. In memory. Every key resting is 429; no provider on with a key, 503. Soniox's
  402 reads "Soniox balance is empty".
- Soniox (MemoryOS `voice/SonioxApi.java`, `SonioxAsync.java`; LiteLLM `llms/soniox/`), bearer key, base
  `https://api.soniox.com/v1`: `POST /files` (the recording, multipart `file`, streamed), `POST /transcriptions`
  `{model, file_id, enable_speaker_diarization?, language_hints + language_hints_strict, or
  enable_language_identification}`, `GET /transcriptions/{id}` every 5 s (soniox-python's `wait`) until `completed`
  (or `error`) up to 30 minutes, `GET /transcriptions/{id}/transcript` (`{text, tokens: [{text, start_ms, end_ms, speaker, language,
  is_audio_event}]}`), then `DELETE` the transcription and the file, best effort, even after the caller left. The
  length is `audio_duration_ms`. Its speech is OmniRoute's: `POST https://tts-rt.soniox.com/tts` `{text, model,
  language (en), voice (Adrian, also for OpenAI's voice names), audio_format (pcm as pcm_s16le), speed? (0.7-1.3,
  else 400 when Soniox is named), reduce_silence? (only for a model whose `/v1/tts-models` entry has
  `supports_silence_reduction`), client_reference_id (the request's `Reference`, else a new `hypomnema-<hex>`)}`; a
  line over 5,000 characters is refused before the call. A line asked with `Timings` (Studio's) goes over
  `wss://tts-rt.soniox.com/tts-websocket` instead, as pipecat speaks it: the key as a bearer header, one stream with
  the same config and `return_timestamps: true`, the line with `text_end`, the base64 audio and the `timestamps`
  arrays appended until `terminated`, an `error_code` read as that status's refusal (a model the catalog says gives
  no timestamps goes over REST). Its words are the shared splitter's (`alignmentWords`, below) matched back to the
  line's own words (`speech.AlignedWords`: a longest common subsequence of their letters and digits, NFC; a run
  between two matches, such as "59%" spoken as words, shares their time), so a caption shows the line's spelling.
  Speech, either way, is asked again like ElevenLabs's (`speech/retry.go`, 408 too), each attempt waiting for a
  place of its key's limiter, at most 3 at once and 100 a minute (`speech/limit.go`, Soniox's REST limits). Its
  voices are the built-in voices of its speech model (`GET /v1/shared-voices?model=`, each page) and the account's
  cloned voices `ready` for it (`GET /v1/voices`), kept a day a key and model.
- ElevenLabs (9router-go `internal/handlers/media/elevenlabs_stt.go`, `voices.go`; Bifrost
  `core/providers/elevenlabs/`; LiteLLM `llms/elevenlabs/text_to_speech/`), `xi-api-key`, base
  `https://api.elevenlabs.io`: `POST /v1/speech-to-text` multipart `{model_id, file, timestamps_granularity word,
  language_code?, diarize?}`, its words' `speaker_id` the speakers, a spacing no word, an audio event no speech, the
  length the last word's end; `POST /v1/text-to-speech/{voice_id}?output_format=` (LiteLLM's mp3_44100_128,
  pcm_24000, opus_48000_128, wav_24000) `{text, model_id, language_code?, voice_settings: {speed}?}` (the speed moved
  into ElevenLabs's 0.7-1.2, and none for `eleven_v4`, which does not apply it; issue #1285), OpenAI's voice
  names mapped to LiteLLM's voices, none Rachel; `language_code` is the caller's language (a video's `vi`,
  `audio_speak`'s `language`), cut to its ISO 639-1 code (`en-US` is `en`), when the model's languages in `GET
  /v1/models` cover it, else left out with a warning (pipecat's guard); a model older than v2.5
  (`eleven_multilingual_v2` and the like, which pipecat sends none) never gets one; when the list cannot be read,
  or does not name the model, it is sent. A video's line
  goes to `/with-timestamps` (`{audio_base64, alignment}`): `alignment` (not `normalized_alignment`) is split into
  words on whitespace, each from its first character's start to its last's end, a bracketed audio tag (`[laughs]`)
  no word (`speech.Speech.Words`). A 408, 429 or 5xx (not one out of credits) is asked again twice, after its
  `Retry-After` (at most 60 s) or 1 s doubling, before the key rests (the SDK's retry; `speech/retry.go`, for
  speech and the lists, not Scribe); each attempt has its own 2-minute budget and the waits are apart from it, as
  the SDK's timeout is a request's. `GET /v1/voices` (the account's own and saved library voices) and `GET
  /v1/models` (those that speak text, with their languages) are each kept a day a key.
- A transcript is cut into segments at a speaker change, a pause over 800 ms or past 400 characters, markers and
  sounds left out (MemoryOS `SonioxAsync.group`). Base URLs and the poll's pace are `speech.Config`'s.
- Usage: each request is one row of `gateway_usage` on its key, as model `audio/<the provider's model>` (`audio/stt`
  or `audio/tts` when none was asked), with `audio_ms` heard or `characters` spoken (migration 00103, OmniRoute's
  billing units), 0 on a failure; a request refused before any provider is not recorded. `GET /gateway/requests`
  gives them as `audio_seconds` and `characters`, and the Usage page shows them in their units (issue #723).
  Video calls (issue #909) carry `video_id` and `video_rev` in the usage row and count on the revision requester's
  key: `videos` for the owner, the Dispatch's or the chat's newest key for agents (a revoked usage-only key if
  none exists). The runner caches the caption word times beside each voice clip, so a cache hit calls neither
  provider again when both are present. A clip voiced before its word times were cached is transcribed on its
  first use with captions.
- What the owner sets (`gateway_audio_providers`, migration 00103: `provider`, `off`, `stt_position`,
  `tts_position`, then `voice` (00126), `tts_model` (issue #1283) and `stt_model` (issue #1285); read and written
  only by the gateway): one
  switch a provider for both kinds, each kind's order, a provider's voice for videos and ElevenLabs's speech model.
  A usage row's kind is told by its model (`speech.KindOf`: the provider's one transcription model, else speech),
  and a kind's count sums every model it was asked with.
  `GET /gateway/audio` (any token) lists the providers with their switch, `state` (`ready`, `resting` when every key
  rests, `not_set_up` with no key, `off`) and keys (name, state, rest, last used; never a value), and `stt` and `tts`,
  each kind's providers in order with their model (speech to text also its `live_model`) and requests today and
  this month (UTC) with the seconds heard or characters spoken. The owner's: `PUT /gateway/audio/providers/{provider}` `{on}`, `PUT /gateway/audio/order/{stt|tts}`
  `{providers}`, `PUT /gateway/audio/providers/{provider}/voice` `{voice}`, `PUT
  /gateway/audio/providers/{provider}/model` `{model, kind?}` (empty, the default; above), `POST
  /gateway/audio/providers/{provider}/keys` `{key}` (answers the secret's name) and `DELETE
  /gateway/audio/providers/{provider}/keys/{name}`; any token reads `GET /gateway/audio/models` and `GET
  /gateway/audio/voices`, the providers' own lists. Settings → Gateway → Audio (`web/src/features/models/
  audio-screen.tsx`) shows and changes them, built from the Web search and Images pages; ElevenLabs's speech row
  picks its model from its list and its voice for videos by name (typed when the list cannot be read); Soniox's
  voice is typed by name or id. Each speech-to-text row says its realtime model for meetings ("Live …"), and
  ElevenLabs's picks it from its realtime models (issue #1732). The CLI: `hypomnema audio
  providers`, `audio providers set <provider> on|off`, `audio order stt|tts <provider> <provider>`, `audio keys add
  <provider> --key-file`, `audio keys rm <provider> <name>`.
- Not built: live (streaming) transcription for the gateway's clients (meetings have it, below), prices for audio, an agent tool for audio. Not yet measured:
  whether the public proxy cuts a long blocking transcription from a tool outside.

Meetings (`internal/controlplane/meetings`, `orchestration/meetingstore`, `modelgateway/complete.go`,
`clientapi/meetings.go`, `clientapi/meetinglive.go`, `clientcli/meetings.go`, `web/src/features/meetings`; issues
#721, #747 and #820, [research](docs/research/2026-11-17-meetings-and-gateway-audio.md)): the owner uploads a
meeting's recording, or records one live from the browser; it is heard with who spoke when (Audio, above) and a
gateway chat model writes its summary, decisions and actions.
- Data (migrations 00104, 00105): `meetings` (title and whether the owner gave it, language, people as JSON (a
  `terms` column is left from before #747, no longer written or read), the
  file's name, media type and size, length, `state` transcribing, transcribed or failed with its `failure`,
  `attempts`, the provider and model that heard it); `meeting_speakers` (a voice's `label`, its position and
  the `name` the owner gave it, none shown as "Speaker N"); `meeting_lines` (`n`, start and end in ms, the
  `speaker` and the voice `heard`, the text); `meeting_notes` (one a meeting: `format`, written `auto` since 00113, `state` waiting,
  writing, ready or failed, `attempts`, the model, `summary`, `sections` as JSON `[{title, points}]`);
  `meeting_items` (a `decision` or `action`: text, owner and the speaker it maps to, due, done, the quote, its
  line and that line's start); `meeting_settings` (one row: `notes_model`); `meeting_words` (the owner's words to
  hear right, at most 100, in the order added; 00105 moved the words earlier meetings were uploaded with there).
  `meeting_formats`, the owner's notes formats, was dropped by 00113 with the formats (issue #771). 00125 (issue
  #820) rebuilt the tables, keeping every row: `meetings` gained `source` (`upload`, every meeting before it, or
  `live`) and `kind` (`online` or `in_person` for a live one), the state `recording`, and `size` 0 while it records;
  a voice is one of a track's (`meeting_speakers` keyed `(meeting_id, track, label)`, `meeting_lines.track`,
  `meeting_items.owner_track`): `file` for an upload, `mic` and `tab` for a live meeting (MemoryOS V108, V197).
  Lines are read by `start_ms`, then `n`, which stays a line's id.
- The recording is a file in `HYPOMNEMA_MEETINGS_DIR` (default `meetings` beside the database), written to a
  temporary file and renamed, at most 128 MiB (Nojoin keeps recordings on disk; artifacts are capped at 5 MB and
  read whole, and playback needs ranges). Its media type is kept only when it is audio/*, video/* or
  application/ogg and the sniffed content agrees, else application/octet-stream; `GET
  /meetings/{id}/recording` answers ranges (206) with `X-Content-Type-Options: nosniff`, `Content-Security-Policy:
  sandbox; default-src 'none'` and `Content-Disposition: inline` with the file's name, as the artifact downloads.
- The work (`meetings.Service.Run`): woken by the store's events and each minute, it transcribes the meetings
  waiting, then writes the notes waiting; a job claimed is counted in `attempts` and a meeting is failed after 3,
  so a restart mid-job takes it again (MemoryOS `minutes_attempts`). Transcribing sends the language and the words
  to hear right (Soniox `context.terms`, MemoryOS; ElevenLabs gets none, no reference sends any) and saves voices
  and lines; a voice that says no line is dropped.
- The words to hear right (`meetings/words.go`, `meetingstore/words.go`): one list for every transcription
  (Nojoin's glossary, OpenNoteTaker's key terms): the owner's words, then the names the owner gave voices in earlier
  meetings (the most recent first), the Bots' names and the registered repositories' names, each once in any case;
  the first 100 are sent (MemoryOS `MAX_TERMS`, inside Soniox's 10,000-character context) and the rest are listed
  as not sent. A word heard wrong is replaced in one line or the whole meeting, as a whole word in any case
  (`POST /meetings/{id}/fix`; silent-notetaker's corrections, Lark Minutes' word replace); the right word joins
  the owner's words unless the list is full, and the notes are not written again until the owner asks.
- The notes: one chat completion through the gateway in process (`modelgateway.Server.CompleteWithOptionalSchema`), with the model
  of Settings → Notes model and its usage on a gateway key named `meetings`. The prompt is adapted from MemoryOS's
  `TranscriptSummarizer`: the transcript as numbered lines with speakers, the people, the words sent to the
  transcription as names to spell exactly (Hyprnote's preferred names, `preferred-names.ts`), a section for each
  main topic the meeting discussed, titled by its topic, with points on specific details (Hyprnote's Auto, its notes
  when no template is picked, `crates/template-app/assets/enhance.format.md.jinja`; there are no formats to pick
  since issue #771, the owner's choice), and a JSON answer `{decisions, actions, sections, summary, title}` with each item citing its line and the title
  present only when the owner did not give one. The gateway sends the requested strict schema to Claude
  subscription targets with known native support. Other targets receive the prompt alone. The answer
  is checked as MemoryOS's `MinutesChecks` (`meetings/checks.go`) before it is kept: an owner is one voice of the
  transcript or nobody (a group, several people or an unknown label is none); a quote is looked for on its line or
  up to two lines away, a shortened quote given the line's own words, and a quote nowhere near dropped; an action
  said twice is kept once with what only the repeat said; a section without a title or a point is dropped and one
  whose title came already joins it; a decision that restates an action on its line is
  dropped. An unreadable answer fails the notes and logs a decode diagnostic with no answer text.
- Recording live (`meetings/live.go`, `meetings/wav.go`, `speech/live.go`, `speech/live_soniox.go`,
  `speech/live_elevenlabs.go`, `clientapi/meetinglive.go`; issue #820, after MemoryOS's meeting recorder; issue
  #1732 for the provider order): `POST /meetings/live {kind, language?, title?, people?}` makes a meeting
  `recording`, refused while another records (one at a time, so at most two streams). Each track (the microphone;
  online also a shared tab) asks `POST /meetings/{id}/tickets {track}` for a 60 s single-use ticket, then opens the
  WebSocket `/api/v1/meetings/{id}/stream/{ticket}?track=&offset=` (outside the contract, as a terminal's, both
  server deadlines lifted): PCM16 24 kHz mono frames of at most 64 KiB and one `{"type":"end"}` in; `ready`,
  `preview`, `line` (kept), `finished`, `error {code}` out; a ping every 20 s; a track with no audio for 60 s
  or past 5 h ends. The control plane relays each track to the realtime WebSocket of the first speech-to-text
  provider that is on, has a key and answers, in the owner's speech-to-text order (no order of its own), each
  provider's keys and rests as every speech call's (a refused, out-of-credits or rate-limited key rests and the next
  key or provider is asked; none able ends with the same errors). Soniox's (`speech/live_soniox.go`): `stt-rt-v6`,
  the key as a bearer header, endpoint detection, diarization except an online microphone, which is the owner, shown
  "You" and not renamed; the Dictionary as `context.terms`; a keepalive after 5 s without audio; the end as an empty
  text frame. ElevenLabs's (`speech/live_elevenlabs.go`, after elevenlabs-python, pipecat and LiveKit):
  `/v1/speech-to-text/realtime` with the chosen model, `audio_format=pcm_24000`, `commit_strategy=vad`,
  `include_timestamps=true`, the meeting's `language_code` and the Dictionary's first 50 words of at most 20
  characters as `keyterms`, the key in `xi-api-key`; the audio as base64 `input_audio_chunk`s, an empty chunk as the
  keepalive and an empty commit as the end, after which the stream ends once a commit came, every plain commit has
  its timestamped copy and 2 s pass without another commit (a partial does not hold it) (LiveKit's pairing and end-of-speech grace), so a VAD commit on
  its way does not cut the last words; a `partial_transcript` is the preview and only each commit's
  `committed_transcript_with_timestamps` becomes a line (its plain copy is skipped), without a speaker (shown as the
  track's unnamed voice, an online microphone still "You"); an `auth_error`, `quota_exceeded` or `rate_limited`
  message rests the key as a 401, 402 or 429 would. A failed stream reopens after 2/5/10/20/30 s, the provider it
  was using asked first and then the next, each open with its own 15 s, replays the last 5 s
  sent, then the audio that came meanwhile (kept up to 30 s; past it the track ends behind), and shifts the new
  stream's times; a stream stopped while a new one is awaited waits for it (a wait before asking is cut short) and
  sends it that audio before the end; a track whose socket drops keeps the words already final, and stays among the
  meeting's tracks until they are kept; a final token that ends at or before the track's last kept line is dropped, so
  a replay, or a browser that reconnects with an earlier offset, never keeps a line twice; after a failover to another
  provider, which times words a little apart, a final word that reaches back to that line's end is dropped too when
  it is one of that line's words there (by its letters and digits), and kept when it is new. A stream more than 30 s
  behind ends its track. Lines are appended as final (`meetingstore.AppendLine`). Each track's PCM is written to
  `<id>.<track>.pcm` at its offset on the meeting's clock; `POST /meetings/{id}/end` first stops any track opening
  (one still opening ends at once, having heard nothing, its stream closed by its opening or by the end, whichever
  comes second, and one asked for later is refused `ended`), lets open or closing tracks keep their last words (at
  most 20 s), mixes the tracks into one WAV as the meeting's recording, removes the track files, and
  moves the meeting to `transcribed` and its notes to `writing` in one guarded transaction, once (never through
  `transcribing`). The meeting keeps who heard it: each stream that opens writes its provider and model on the
  recording meeting (`meetingstore.Heard`), and the end keeps it (Soniox's `stt-rt-v6` when no stream opened). Each
  track's audio seconds are counted on the `meetings` key when it closes, on each provider and model that heard part
  of it; replayed seconds count on the provider that heard them again. Nothing ends a
  meeting by itself: one left recording keeps its length (`duration_ms`, the longest track kept) to resume from.
- Speakers: a voice is named for the whole meeting (`PUT /meetings/{id}/speakers/{label}?track=`, the track absent
  for the one track holding the label; a name another voice of its track has merges the two) or one line is given to a name (`PUT /meetings/{id}/lines/{n}/speaker`; a new name is a new
  voice). Suggestions come from a voice that says its name ("Laura here", MemoryOS `SpeakerIntroductions`).
- The client API: `GET /meetings?q=&limit=` (titles and what was said), `POST /meetings` (the recording as the
  body; `file_name`, `media_type`, `language`, `title`, `people` in the query), `GET`
  and `DELETE /meetings/{id}` (a meeting with its lines, items and suggestions; deleting cancels its work and
  removes the file), `POST /meetings/{id}/notes` (write again, 202), `PATCH
  /meetings/{id}/items/{item}` `{done}`, `GET /meeting-actions?who=&state=open|done|all` and `GET`/`PUT
  /meeting-settings` `{notes_model}`, `GET`/`PUT /meeting-words`
  (`{words}` the owner's; the answer lists every word with where it comes from and whether it is sent) and `POST
  /meetings/{id}/fix` `{from, to, line?}`. Changes are the owner's; reads are any token's. The CLI: `hypomnema
  meetings list|show|upload|rm|notes|speaker|line|done|actions|recording|settings|words|fix`.
- On the web: Record, beside Upload recording, asks Online (only where a tab's sound can be shared, Chromium on a
  computer) or In person, the language and the people, asks for the tab then the microphone, and opens the
  meeting's page on a recording bar (time, a level meter a track, a warning when the tab is silent 20 s or no longer
  shared, Mute mic, Pause and Resume, Stop asked first, paused or not, then "Saving the last words…") over the live
  transcript in the turn layout with what is being said. Pause (issue #1153) finishes every track's socket and drops
  the audio until Resume, which opens new sockets where the audio sent ended, so the transcript, the saved audio and
  the time recorded go on without the pause; the bar says Paused with a still dot. Mute mic (issue #1155, MemoryOS's
  `setMicMuted`; a toggle with `aria-pressed`, online and in person) finishes only the microphone's socket and stills
  its meter while the tab records on and the clock runs; what the microphone hears meanwhile is never sent but counts
  on its clock, so Unmute mic opens its socket at the meeting's current time and the server keeps the gap silent.
  Resume leaves a muted microphone off. One recorder per browser tab (`meeting-session.ts`) keeps recording across the app, warns before the
  tab closes and holds a screen wake lock; a socket that drops reconnects after 1/2/5/10/20 s with up to 30 s of
  audio queued, its offset the time of the first queued frame, which nothing is dropped before until the new
  socket is ready. A meeting left recording offers Resume recording or End; the player shows once it is transcribed.
  The sidebar's Meetings (`/meetings`) lists them grouped Today, Yesterday, Earlier as the Machines
  page's cards (When, Speakers, Actions, From and the state) or a table, with a search. Upload recording asks the file and language, and behind More details the
  title and people; it links the meeting settings' Dictionary for the words. A meeting's page (`/meetings/{id}`, and
  `?line=<n>` to open its Transcript at that line, brought into view and marked, as an Inbox item from a meeting
  links it; issue #1105) has the player (adapted from
  assistant-ui's AudioPlayer, MIT) that any time on the page seeks, the steps while it is worked on or why it
  failed, and Summary and Transcript tabs with Write again; the transcript colours each voice, shows
  its share of the talk and opens the speaker picker (this line or the whole meeting); each line has a fix for a
  word heard wrong (opened with the words selected in it; this line or the whole meeting), after which the page
  offers Write again. A gear on the Meetings page opens the meeting settings (`/meetings/settings`, issue #1121;
  Settings' group Meetings until then, issue #762), out of the Settings menu as Hyprnote keeps its dictionary and AI
  settings out of its meeting list: Dictionary, the words (the owner's as chips to remove, the found ones marked
  speaker, Bot or repository), and Notes model, picked with the single-model picker the Bots use
  (`features/agents/model-picker.tsx`). Settings' "Back to app"
  returns to the last page outside Settings, kept for the tab (`web/src/lib/back-from-settings.ts`), else home.
- Not built: asking a Bot from a meeting's page, a Bot tool for actions across meetings or marking one done, and
  notes copied to memory (issue #722; Bots read meetings with `meeting_list` and `meeting_get`), bookmarks,
  recording from the CLI or a desktop app, editing a line's whole text (only a word is replaced), removing a found word from the list, sharing a meeting.

Inbox (`orchestration/inboxstore`, migrations 00143, 00148, 00153, 00164, 00165, 00166, 00167 and
00169; issues #838, #845, #966, #1004, #1105, #1111, #1118, #1124, #1157, #1163 and #1204, parts 1 to 3 of the
Inbox, the sources a Bot reads, handing an item to a Bot, passing it from Bot to Bot, a removed Bot's items, and
priority and projects): the store of the to-dos that have to happen, whoever does them, its state machine,
its client API, its CLI and the Bots' tools.
- Data: `todos`, one row per to-do: `revision` (from 1, one more with every change), title (1–300 characters),
  notes (≤ 20,000), done_when (≤ 1,000), `draft` (≤ 20,000, the reply a Bot drafted for the owner to send
  himself; issue #1004); due as `due_kind` `none`, `unknown`, `date` (`due_date` and the owner's
  `due_zone`) or `instant` (`due_at` and its zone), with `due_at` and `overdue_at` derived for order and the overdue
  test (a date's first moment and the next day's in its zone, the moment the clocks change where a zone skips
  midnight, never shown as a time); `assignee_kind` `me`,
  `person` (a name ≤ 100), `bot` (an existing Bot's id) or `unknown`; `state` `proposed`, `open`, `doing`, `review`,
  `done`, `dropped`, `duplicate`; `snoozed_until` (proposed or open only); the source (`owner`, `chat` with its chat,
  `routine` with its run, `lark`, `zalo`, `whatsapp` or `telegram` (issue #1410, migration `inbox_telegram_source`,
  which rebuilds `todos` and `todo_chat_departments` with every row, index and event kept) with the chat's id at the
  service and its message as a `lark_message`, `zalo_message`, `whatsapp_message` or `telegram_message` reference, `gmail` with the thread's id and its mail as a
  `mail` reference (the Gmail message's id), `meeting` with the meeting's id and, when the action has one, its line
  as a `meeting_line` reference `<meeting>/<line>` (issue #1105), `github` with an issue's or pull request's
  `owner/name#number` in lower case and its first call as a `url` reference, made only by a call of the GitHub App
  (issue #1232, migration `inbox_github_calls`, which rebuilds `todos` with every column, index and event kept); for
  `zalo`, `whatsapp`, `telegram` and `gmail` the owner's
  account (its Connection's label) the chat or thread is in (`source_account`, optional for `lark`, never for a
  meeting), as their stores key a message by account, chat and id and a thread opens in its account; a quote ≤ 2,000
  and a typed reference; a named account is checked against the integration's Connection labels on create, source
  edit and Send, with the labels given on refusal, issue #1252; `inbox_source_connection_labels` repairs old account
  IDs with a unique matching Connection); who created it; the Bot's attempt
  while doing or review (`work_attempt`, its own id given by `Start`; `work_kind` `chat` or `run` and `work_id`,
  where it works, which may hold attempts at other items too; `work_bot`, the Bot that started it, and
  `work_started_at`); `approval_id` while review, the Approval linked, which was pending and asked by the item's
  attempt (`approvals.attempt_id`) when it was linked and may since be decided while the item waits for
  `ApprovalApproved` or `ApprovalEnded`; the close
  (`done_by_kind`/`done_by` apart from `recorded_by_kind`/`recorded_by`, `closed_how`, `close_reason`, `evidence`
  a JSON array of at most 20 `{kind, ref, label}` of kinds `url`, `chat_message` (ref the message's seq), `mail`,
  `run`, `pull_request`, `meeting_line`, `lark_message`, `zalo_message`, `whatsapp_message`, `telegram_message`,
  and `zalo_sent`, `whatsapp_sent`, `telegram_sent`, `lark_sent`, a message the owner sent himself, which also name
  `account` and `chat`, as a `lark_message`, `zalo_message`, `whatsapp_message` or `telegram_message` given as a
  person's message does (issue #1204), and
  `comment`, the owner's comment on the item itself by the revision it made (issue #1206);
  `closed_at`); `duplicate_of`; `chat_id`, the item's own chat with the Bot it was given to (migration 00165, issue
  #1111; cleared in `deleteChatTx` when that chat is deleted); `passed_by`, the Bot that gave the item to the Bot it
  is given to (issue #1118), set again with every change of the assignee: the acting Bot when a Bot gives it to
  another Bot, else NULL; `why_open`
  (`asked_directly` or `promised`, an item a Bot opened from what it read or a Routine's run found, migration 00148;
  or `waiting`, the owner waits on the person it is given to, issue #1142, by the migration `inbox_why_open_waiting`,
  which rebuilds `todos` with every column, index and event kept; `UpdateTodo` writes it); `priority` 0 none, 1 urgent, 2
  high, 3 medium, 4 low (Linear's scale) with `priority_reason` (one line ≤ 300, set with the priority: an edit that
  sets the priority without one clears it) and `project_id`, the item's project: a department (issue #1188, the
  migration `inbox_project_is_department`, which dropped #1157's `inbox_projects`), by a foreign key `ON DELETE SET
  NULL`, so a department removed in the sidebar leaves its items without one (`inboxstore/projects.go`): the owner
  and a Bot set them as the item's other fields (a Bot on the items it added or was given), each change an `edited`
  event; an item without a project that is added for, given or passed to a Bot in a department takes that
  department in the same write (`botsDepartment`); an item read in one of the owner's chats (Lark, Zalo, WhatsApp,
  Telegram, Gmail) without a project, added or updated by a Bot that names none (moved to Waiting on others too), takes,
  first, the department the owner last
  moved an item of that chat to
  (`todo_chat_departments`, by source kind, account label and chat id, migration `inbox_chat_departments`, Telegram's
  kind added by `inbox_telegram_source`; the
  owner's `Edit` of an item's project records it, taking it out of any forgets it, a Bot's teaches nothing; issue
  #1206, as Linear's Asks map a Slack channel to a team); a create's idempotency key,
  unique, with its request's hash. Checks
  in the table keep each field to its state. `todo_events`: the history, one row per change (who, kind `created`,
  `edited`, `state`, `snoozed`, `linked_approval` or `commented` (its text in `after.text`), the revision it made, JSON of the fields before and after, and the
  reason when one is given), written in the change's transaction; a change of the assignee carries
  `assignee_kind` with `assignee` and, when it changed, `passed_by`, so a hand-over from Bot to Bot reads as one.
- Transitions (`inboxstore/transitions.go`, the `transitions` table lists every move and who may make it): the
  owner adds open items by hand, a Bot in a chat with the owner, and a Bot in a Routine's run or from what it read
  of the owner's (`inboxstore.FoundKinds`: his Lark, Zalo, WhatsApp or Telegram chat, his Gmail thread, his meeting;
  in any
  of its chats or runs, issue #1105) adds proposed ones, which stay proposed until the owner accepts, drops or marks
  them duplicate;
  by the owner's triage of 2026-11-20 (issue #966) that Bot adds an open item instead only when it gives `why_open`
  (`asked_directly`: someone tagged or messaged the owner and he has not answered; `promised`: the owner promised
  it; `waiting`, from one of `FoundKinds` only, with `NewTodo.WaitingOn`, see Waiting on others below), a quote and
  a reference to the message, and `why_open` is kept in the item and its created event; only the owner accepts a
  proposal (`Accept`), and a Bot opens one only by `WaitOn`; one ask is one item from the ask to the work to done
  (issue #1206): an `Edit` with `WhyOpen` makes an `asked_directly` item still given to the owner his promise
  (`promised`, and nothing else; a Bot only on an item it added), an `edited` event, as inbox-zero sets a thread's
  status again on each message (`outbound.ts:123-139`);
  the Bot assigned starts an open item, and only an open one, in a chat or Run, in a new attempt with its own id,
  as Hermes binds a worker's session to its task, run and claim (`gateway/session_kanban.py`), so several items
  may be worked on in one chat or Run (`Start`); the system puts a doing item in review with one pending Approval
  its current attempt asked, whatever chat or Run it came from (`LinkApproval`) and back
  to doing once it is approved, or open once it is rejected or expired, the only ways out of review; the Bot of the
  attempt closes it done with evidence or gives it up, and the system ends an attempt that ended (`Release`); the
  Bot closes as its own (`done_by` itself) only work it did on the item in this attempt, whatever its `why_open`
  (issue #1206; owner, 2026-11-27, `botsWork`), and every piece of its evidence is that work as the control plane
  recorded it: a `run` that is the attempt's own Run or one of that Bot made from the item's own chat since the
  attempt began (`CountAttemptRun`), a `pull_request` a non-review task of such a Run gave as its finish's evidence
  or was looked up for (`CountAttemptPullRequest`; a `reviewer` task names the pull request it reviewed, as
  `pullrequests.go` leaves it out), its own `comment` in this attempt carrying an Artifact or files the agent API
  read in its folder at the path the comment keeps, every one of them (`Attached.Read`, `FolderPath`,
  `files_checked`, through `agentapi.WithBotFiles`, the Files panel's
  reader), a `*_message` naming the account and chat that its send recorded on the item in this attempt
  (`RecordSent`, an event `sent` the agent API's `zalo_send` and `whatsapp_send` write when they name the item; the
  store cannot tell the Bot's message from the owner's on his account), or a `url` that is the review the GitHub App
  made on the item's pull request in this attempt (`RecordReview`, an event `reviewed` written when the App's own
  POST of it through the service proxy from the attempt's chat is answered, by the review's id, issue #1232); a close whose evidence holds a link, a mail,
  his comment, a message he sent, his message in a chat, a person's message or a meeting's line is refused, even
  beside its own work, so his answer stays his and work he handed to the Bot closes as the Bot's with what it made,
  as GitHub records the person who merged and the pull request; the
  owner closes or drops an open or doing item and drops a proposed one, or a Bot records it for him with his message
  as evidence (his `comment` on the item, an event `commented` of his at that revision, which the wake-up of his
  comment names; a `chat_message` that exists, is the owner's, role `owner` with no sender, and is in the item's source
  chat, its attempt chat, or the chat the Bot acts in, which the caller takes from the Bot's session; or, to close
  it done, a `zalo_sent`, `whatsapp_sent`, `telegram_sent` or `lark_sent` in the item's own source chat and account (an item without
  its account, which `lark` allows, is never closed so), which the store
  reads before the write through `Store.WithSent` and accepts only when it exists, he sent it himself and it is
  later than the item: `inbox.Sent` (`controlplane/inbox/sent.go`) reads a Zalo, WhatsApp or Telegram one from the server's store of that
  account (`messaging.Query.ID`) and a Lark one from Lark's API with his own sign-in, `GET
  /open-apis/im/v1/messages/:id` and `GET /open-apis/authen/v1/user_info`, since the server keeps none of his Lark
  messages); or one in another chat of that account where the person who asked is a member when it is read (issue
  #1163): the asker is the sender of the item's source message, or, for the owner's own message in a direct chat,
  its other party (`Sent.Asker`), and who is in the chat is read of the service (`Sent.Members`: a WhatsApp group's
  participants by whatsmeow's `GetGroupInfo`, a Zalo group's by the bridge's `members`, zca-js `getGroupInfo`, a
  direct chat's other party, through `messaging.MemberLister` of the held session, `integration.Service.Members`;
  a Lark chat's by `GET /open-apis/im/v1/chats/:id` and `.../members`); what cannot be read is not evidence; the
  closing event's `answered_in` says that chat's name, which the item's activity shows; another service is never
  matched); a Bot can record a proposal done by the owner or a person with the same evidence as for an open item
  (issue #1164, owner, 2026-11-29); a Bot records an item done by a person (`done_by_kind` `person`), or drops a proposal it added
  that a person took, with that person's message as evidence and their words in the reason (issue #1204,
  `personSent`): a `zalo_message`, `whatsapp_message` or `lark_message` naming the item's own account and a chat,
  read before the write at the change's revision through the same `Sent` (`SentMessage.Sender`, the sender's id,
  empty for the owner's own), which exists, was not sent by the owner, was sent by a person, is later than the item,
  and is in the item's chat, in another chat of that account where the asker is a member (as above, the closing's
  `answered_in` naming it), or, for an item `waiting`, anywhere on that account from the sender of the message its
  latest `waiting_on` names; never on an item the owner added himself; a Bot closes or drops no item that is another
  Bot's (given to another, or added by another and not given to it); `closed_how`
  `ai` and `time` are refused; nothing in review is closed while it waits; a doing or review item is given to
  another only once its attempt ended (released, closed or its Approval answered); a duplicate's target exists, is
  not the item nor a duplicate, and the item is the target of none;
  the owner reopens a closed item, which clears its close; only the owner snoozes, to a time to come; the owner
  edits any item not closed, a Bot only those it added or is given, and changes their assignee only to the owner
  (`me`) or to a Bot it may pass the item to (issue #1118, `inboxstore/pass.go`): the main Bot (`WithMainBot`,
  `DefaultBotID`) to any Bot, and any Bot back to the main Bot, so a project Bot passes an item to no other project
  Bot, as Paperclip's manager hands work down its chain; a Bot adds an item for another Bot by the same rule (for
  itself, the owner, a person or nobody known as before); an edit points an item at what it was read in (`Edit.Source`, one of `FoundKinds` with
  its quote and message, never a chat, a run or the owner's hand, which only the token gives), and keeps its state. The system's transitions run in the transaction of what causes them
  (`LinkApprovalTx`, `ApprovalAnsweredTx`, `EndAttemptsTx`): `AskApproval` recording a new Approval with an
  `AttemptID` puts the item of that attempt in review; `DecideApproval` puts it back to doing, or open with the
  reason when rejected; `ExpireApproval` and a Routine's run ending (`FinishRoutineRun`, which refuses what the run
  still asked) open it again; a chat deleted (`deleteChatTx`) or a Routine's run ended gives back to open what a Bot
  was doing there, and an item there in review, its Approval ended as one nobody answered when still pending. A
  second Approval of an attempt whose item already waits for another is refused in its own write (a conflict the
  Bot is told), so no Approval waits that no item waits for. Every mutation names its
  actor, the revision it read and, for a Bot on a doing or review item, its attempt's id; a stale revision or
  another attempt's id is a conflict and writes nothing, and a Bot other than the attempt's is forbidden. Leaving doing or review clears the attempt, and any change
  of state the snooze. A create retried with its idempotency key and the same request (actor and every field)
  returns the first item and writes nothing; the key with another request is a conflict and writes nothing.
- A removed Bot's items (`inboxstore/removed.go`, issue #1124): removing a Bot (`removeBotRow`, for `DeleteBot`,
  its removal from a chat and `ForceDeleteBot`, and undoing the setup change that made it) gives, in the removal's
  transaction, the items not closed that it added or was given to the main Bot (`TakeOverTx`): `created_by` and the
  assignee that named it become the main Bot's (a changed assignee clears `passed_by`), the revision moves on, and an `edited` event by the system
  (`bots`) records the change with the reason; the created event still says who added it, who does it is otherwise
  unchanged, nothing is woken, and closed items stay as they were. The migration 00167 did
  the same for the items of Bots already removed (the Thư ký Bot's, #1107).
- A removed Bot's name (`orchestration/bots.go`, `deleteBotRow`; issue #1139): every removal above keeps the Bot's id
  and name in `removed_bots`, and an undo that puts the Bot back takes it out. `GET /bots` lists them as `removed`
  to the tokens that read every Bot; the web client (`botNameOf`) names a Bot no longer there "<name> (removed)",
  or "A removed Bot" when its name is not known, never by its id, and the gateway's usage by key the same way. The
  Thư ký Bot, removed before names were kept, is given its name by the migration that made the table.
- Handing over and the thread (`inboxstore/handoff.go`, `orchestration/inboxwake.go`; issue #1111, the owner's
  design of 2026-11-23, after GitHub's "Assign to Copilot" with additional instructions, Linear's agent assignment
  and Orca's bot items): `Hand` gives an item not closed nor in another Bot's attempt to a Bot with the owner's
  optional prompt; only the owner does. A proposal handed over is accepted and a snoozed item brought back; the
  prompt is the first comment. Whatever gives an item to a Bot wakes that Bot (`Create` for a Bot, `Edit` to another
  Bot, `Hand`), in the change's transaction, through the store's `Waker` (`WithWaker`, the root's `inboxWaker`): the
  item's own chat with that Bot, opened when it has none ("Inbox: <title>", as Orca's item keeps its `chat_id`),
  gets a wake-up of the control plane (`InsertTodoWake`, role `system`, kind `wake`, as a Routine's prompt) with the
  prompt in `<owner_prompt>`, the item's state, due, source, notes, quote and draft (each in its tag, the quote
  marked as a record), and what to do: do it (`inbox_start`), start a Run, or ask the owner; post progress with
  `inbox_comment`; close with evidence or hand it back with a draft. `Comment` adds a comment at the item's
  revision, which it moves on (`TouchTodo`): the owner on any item, his comment waking the Bot in the item's chat in
  `<owner_comment>` when it has one (Orca's item mail); a Bot on the items it added, is given or has the chat of,
  waking nobody. A Bot's comment carries the work's result (`CommentWith`, `inboxstore/attached.go`; issue #1207,
  after Gitea's comment attachments, `models/issues/comment.go`): at most 5 files (paths relative to the Bot's
  folder, as a reply's `MEDIA:` lines name them; one outside it refused) and 5 Artifacts, each one the Bot showed
  (another Bot's refused, as Gitea's `validateAttachmentForIssue`), kept in the comment's event as `after.files`,
  `after.artifacts` and `after.chat`, the chat the files are read through: the item's own chat when it is that
  Bot's, else the chat the Bot commented from. Once that chat is deleted, the item's history reads `after.chat` as
  a chat of the same Bot still there, its main chat first (`liveChats`, `GetBotLiveChat`), since every chat of a Bot
  reads its one folder; the event keeps the chat it named. The wake-up of a handed item tells the Bot to post the result there
  (a file, an Artifact, a report), not only in its chat, as Linear's agent ends with a response shown as a comment. A wake-up that carries the owner's words keeps them in
  `chat_messages.recall` (his comment, or the item's title and his prompt for a hand-over; none for an item a Bot
  passed or given with no prompt), which the turn it starts is recalled by and the row is found by (issue #805,
  under Bots: "Search and recall").
- Owner uploads in the Inbox (issue #1245): `TodoComment` and `TodoHand` carry the same `ChatAttachment` array as a
  chat message. They may carry files alone, which count as the owner's own input for the turn (issue #1229).
  `Hand` can open the item's chat with the id the composer chose before uploading (as in #357). The transaction
  validates each path against that chat's attachments directory and keeps the files on the wake's
  `chat_messages.attachments` and the comment's `after.attachments` and `after.chat`. The coordinator gives pi the
  paths as it does for the owner's chat messages. Both use the same formatter, which asks pi to view images with
  its `read` tool, supplying image content to vision models. Passing the item to another Bot leaves the old comment pointing at the chat
  that received it. New files go to the receiving Bot's chat folder.
- Waiting on others (`inboxstore/waiting.go`; issue #1142, the owner's rules of 2026-11-25: an item is his when he
  is asked, tagged or written to or he promised; waiting on someone when he gave the work to a person, a person
  owes him something he needs for his own work (a file, an access, an API, a payment, the sign-off of his work), or
  took an ask to him in his place; his proposal, "asked the whole group", when a group ask has no taker; not added
  when it is work between others, a team's own planning or a group ask a teammate took, narrowed by the owner on
  2026-11-26): such an item is open, given to the
  person, with `why_open` `waiting`. A Bot adds one with `waiting_on` `{by, quote, ref}` (the person, their words and
  the message of the item's own source: its `sourceMessage` kind, or a `meeting_line` `<meeting>/<line>` of its own
  meeting, whose shape `checkLink` checks for every `meeting_line`; a meeting's item may then name no line of its
  own), given to that person, who is not a Bot's id; it is in the request's hash and the created event's `after`.
  `WaitOn` moves an item there without asking the owner (owner, 2026-11-25): only the Bot that added it, from one of
  `FoundKinds`, proposed or open and not snoozed, given to the owner, nobody known or a person (the work went from
  one person to another); it is given to the person, opens, says `waiting`, loses its draft (kept in the event's
  `before`) and is due when the person said, else 48 hours after the move (`inboxDefaultChase`); its `edited`
  event's `after` holds `waiting_on`. The rest is refused: another Bot's, the owner's, a Bot's item (403); from a
  chat or a Routine's run (400); doing, review, snoozed or closed (409). Any change of who has the item clears
  `waiting` in the same write (`give`: the owner's edit, Take it back, `Hand`, a Bot's `hand_back` or `pass_to`).
  An open item given to a person never counts in Needs you.
- Passing from Bot to Bot (issue #1118, the owner's request of 2026-11-23, after Paperclip's manager agent handing
  issues to its reports and Linear's assignee shown with the agent it is delegated to): the wake-up names the Bot
  that passed the item ("<Bot> passed you Inbox item …", read its thread with `inbox_get`). The main Bot given an
  item is told the project Bots, each with its id, the first paragraph of its persona (≤ 300 characters) and its
  Connections (`every Connection` when not limited), and to pass the item (`inbox_update pass_to`) when the work
  needs that Bot's accounts or context, else to do it itself or start a Run. Each project Bot's line names the
  repositories it owns (issue #1334). A project Bot is told to give it back
  to the owner (`hand_back`) or to the main Bot (`pass_to`), and to no other Bot. Each Bot an item is passed to is
  woken in its own chat for the item; the item keeps one `chat_id`, that of the Bot it is given to now. A pass to a
  Bot that was removed is refused (`checkAssignee`); Bots have no paused state.
- Not passed (issue #1334, `inboxstore/pass.go`, `notPassed`; after Paperclip `9c1fd246`,
  `docs/specs/external-task-protocol.md:645-648`, the triage fallback with a visible "unresolved routing" comment):
  the main Bot, given an item whose work needs a project Bot that none fits, keeps it and says why with
  `inbox_update not_passed` (only the main Bot, only on an item it has, not with `pass_to` or `hand_back`). The
  reason is `todos.not_passed`, the API's `Todo.not_passed`, shown as "Not passed" on the Inbox row (the reason on
  hover), as a "Not passed" field of the item and as a thread line; any change of who has the item clears it.
- The owner's mark (issue #1229, after OpenMausBot's `handsOnLending` and `handedInUnproven`,
  `server/host/cloud-lending-turns.ts`, and OpenClaw's `spawnedBySenderIsOwner`,
  `src/agents/subagents/spawn/spawn-parent-lineage.ts`): each wake-up of an item records who it comes from and the
  item, `chat_messages.wake_by` and `wake_todo` (`owner` for his own words, his prompt as he hands it over or his
  comment, or his own call of the GitHub App (issue #1232), which are his turn in that chat as his message is,
  decision 7; `owner_gave` when he gives it without a word, no turn of his; `bot_for_owner` for a Bot's hand-off on
  his line; `bot` for any other, a teammate's call of the GitHub App included). A Bot's `pass_to`, or
  its add of an item for another Bot (`inbox_add`, the client API's `POST /inbox`), is on his line when the chat the
  Bot acts in (`Change.Chat`, `NewTodo.Chat`, from its token; none in a Routine's run) has as its last turn input his
  own message or words, or the hand-off that marked it for this same item (`orchestration.whoseTurn`, `lineFor`): a
  mark never reaches another item, not even one the Bot adds for itself. The chat it wakes then holds the mark while
  no other turn input ever came there (`LastTurnInput`'s `owner_only`: only his own words, a marked hand-off, a Run's
  events and his answer to an Approval leave it; any other input, such as a Channel person's message, a `bot`
  hand-off, his giving the item without a word (`owner_gave`), a background command's end or a Routine's run, clears
  it for good; the migration records the wake-ups of before as `owner` when they carry his words, and leaves the rest
  unmarked, which clears): `OwnerTurn` there is true for the marked hand-off, so the Bot uses his own accounts (user
  Connections) in that chat only, as it may by its Connections list (`Bot.MayUse`). A Run's events there are no turn
  of his and leave the mark. A new Connection request takes his own words, not a mark (`chatTurnOf`). It has no timer
  and is kept in the database. Sends still go through his Approval, and the Bot still drafts its replies.
- Reads: `Get` with its latest 500 events, read in one transaction with the item, as every mutation returns the
  item read in its own; `List` by state set (not closed by default), assignee, source kind, due window (any time but
  the zero time is a bound, the Unix epoch too), with or without snoozed and closed items, by due (none last) then
  created, pages of at most 200 with a cursor and the filter's total, read in one transaction with the page; `NeedsYou(now)`, the distinct items not closed nor snoozed that are proposed, in
  review with a pending Approval, or the owner's own and overdue, with a draft, or a "log in again" item (issue
  #1093), the same predicate as `List`'s needs-you filter and the push's `TodoNeedsYou`.
  A stale proposal, proposed and untouched (at revision 1, no event after `created`) for `StaleAfter` (3 days, a
  constant), is left out of `List` unless asked for (`WithStale`), never counted by `NeedsYou` nor listed by the
  needs-you filter, and shown with `Stale`; it is neither accepted nor deleted, and any change makes it fresh.
- Client API (`clientapi/inbox.go`, issue #966): `GET /inbox` (`ListTodos`, the filters of `List` with
  `include_snoozed`, `include_closed`, `include_stale`, `cursor`, `limit` ≤ 200 and `total`), `GET /inbox/needs-you`
  (`GetInboxNeedsYou`, `orchestration.InboxNeedsYou`: `NeedsYou` plus the pending Approvals and the open questions
  to the owner, the query `CountOwnerAsks`; an Approval that a counted item in review waits for counts once, as
  that item; issue #1093), `POST /inbox` (`CreateTodo`, with an optional `Idempotency-Key`), `GET /inbox/{todo_id}`
  (`GetTodo`, with its events), `PATCH /inbox/{todo_id}` (`EditTodo`), and `POST /inbox/{todo_id}/accept`, `done`,
  `drop`, `duplicate`, `reopen`, `snooze`, `start`, `release`, each carrying the `revision` read and a Bot's
  `attempt`. Who acts comes from the token, never the body: the owner (token or web session) acts as `owner` and
  writes by hand; a Bot token bound to a chat acts as its Bot, from that chat, which is also the chat its owner's
  message is looked up in; a Bot token of a Routine's run (a script's token, or the pi of a prompt run's chat while
  that run is live, `orchestration.RoutineRunOf`) acts as the Routine's Bot, from the run, or from what of the
  owner's the body names (a Lark, Zalo, WhatsApp or Telegram chat, a Gmail thread, a meeting); such a Bot proposes by default
  and opens with `why_open`. A Bot starts an item in its chat,
  or in the Routine's run. A coordinator token only reads: the writes have the policy `scopeActor`
  (`clientapi/policy.go`). The store's errors map as elsewhere: invalid 400, forbidden 403, not found 404, a stale
  revision or another attempt 409. The system transitions are not served. Issue #1111: `POST
  /inbox/{todo_id}/hand` (`HandTodo`, the owner only; `bot`, the main Bot when absent, and `prompt`), `POST
  /inbox/{todo_id}/comments` (`CommentTodo`, the owner or a Bot, `scopeActor`), and `POST /inbox/{todo_id}/send`
  (`SendTodoDraft`, the owner only, policy `scopeOwner` and a check of the principal: a Bot's token never sends as
  him): at the revision read, one send at a time per item, it sends the text given to the item's own Zalo, WhatsApp,
  Telegram or Lark chat or Gmail thread, never a chat the request names, and closes the item done by him, by hand, with the
  message sent as evidence (a proposal is accepted first; an item in review stays as it is), answering `{sent,
  todo}`. A closed item, another revision (409) or a source with no chat of his (400) sends nothing. The control
  plane's `inbox.Sender` (`controlplane/inbox/send.go`) sends through his own accounts: a Zalo, WhatsApp or Telegram chat of
  the Connection the item names (`integration.Service.Send`), a Lark chat with his Lark sign-in (`lark:me` when the item
  names none; `POST /open-apis/im/v1/messages?receive_id_type=chat_id`), and a reply in the Gmail thread to the
  Reply-To or From of the item's mail, "Re:" its subject, `In-Reply-To` and `References` its Message-ID (inbox-zero's
  `replyToEmail`), header values kept on one line; the evidence is a `zalo_sent`, `whatsapp_sent`, `telegram_sent`,
  `lark_sent` or `mail` link. Issue #1200: the reply answers the item's own message (its `message` link): Zalo's quote and
  WhatsApp's `ContextInfo` and Telegram's `reply_to` of the message when the server keeps it (else it goes unquoted, as the Hermes Zalo
  plugin sends a reply whose quote it lacks), Lark's `POST /open-apis/im/v1/messages/:message_id/reply`. In a group
  (not a direct chat), a draft that writes `@` and a member's name tags him (`messaging.FindTags`, from zaloclaw's
  `parseOutboundMentions` and the Hermes Zalo plugin's `_build_outbound_mentions`): the longest name first, in any
  case, ending where a word ends (`@Duy` is not found in `@Duyên`), among the names the chat gives its members now
  (`Sent.Members`), the names their 500 latest kept messages give the senders (Zalo, WhatsApp; a WhatsApp person
  by his number and his LID is one, `messaging.Members.People`, tagged by the id he wrote last by) or Lark's list of
  the chat's members. A name nobody or two people go by stays text, and so does every name when the members cannot
  be read. Zalo sends the tag in `Outgoing.Tags`; WhatsApp writes `@` and the number with the id in
  `Outgoing.Mentions` (issue #852); Lark writes `<at user_id="ou_…">Name</at>` in the text message; a Telegram draft
  tags nobody yet, its names stay text (issue #1410; #1184 left mentions out). `Todo.chat_id` is the item's chat, and `Todo.passed_by` the Bot it was passed through (issue #1118).
  Issue #1157: `Todo.priority`, `priority_reason` and `project_id`, a department's id (issue #1188), given in
  `POST /inbox` and `PATCH /inbox/{id}` (an empty `project_id` takes the item out); `GET /inbox?project=<id>|none`.
  The projects are read from `GET /departments`; the Inbox has no list of its own.
- CLI (`clientcli/inbox.go`): `hypomnema inbox list` (the API's filters; one line an item), `show`, `add "<title>"
  [--due <date|date time|none|unknown> --tz <zone>] [--who me|unknown|bot:<id>|<name>] [--notes …] [--done-when …]`,
  `edit`, `accept`, `done [--evidence url] [--reason …]`, `drop <id> "<reason>"`, `duplicate <id> <of>`,
  `snooze <id> <until|off>`, `reopen`; a change reads the item and sends its revision. `add` and `edit` take
  `--priority none|urgent|high|medium|low` (or 0–4) with `--priority-reason`, and `--project <name or id|none>`, a
  department's (issue #1188); `list` takes `--project` (issue #1157).
- Bot tools (`agentapi/inbox.go`, the family `inbox` of `agenttool/switches.go`, in the `full` preset only; issue
  #1004): `inbox_list`, `inbox_get`, `inbox_add` (`why_open` `waiting` with `waiting_on` `{name, quote, message}`,
  given to that person unless it names whom; issue #1142), `inbox_update` (fields, `draft`, `hand_back`, `source`,
  and `pass_to` a Bot's id, issue #1118; not with `hand_back`; or `waiting_on` `{name, quote, message, due_date or
  due_at, timezone}` with only `id` and `revision` beside it, which calls `WaitOn` with the due given, else
  `inboxDefaultChase`; `why_open` `promised`, issue #1206; `due_date` `none` clears the due, as the CLI's `--due
  none`), `inbox_start`,
  `inbox_release`, `inbox_done` (`for_owner` records it for him), `inbox_drop`, `inbox_comment` (a comment in the
  item's thread, issue #1111, with `files` and `artifacts`, issue #1207), for a Bot's pi only. Who acts and
  where comes from the pi's token as in the client API (`orchestration.InboxWorkOf`: the chat, or the Routine's run
  the chat was opened for while it is live); each call reads the item and writes at the revision read (or the one
  given) and with the item's attempt when the Bot is doing it there, so a Bot never handles attempt ids. An item
  comes from the chat, or from the Routine's run, never from a chat with the owner a run names; or, in any of the
  Bot's chats or runs, from what of the owner's it read (issue #1105, the owner's decision of 2026-11-23): `source`
  with `kind` `zalo`, `whatsapp` or `lark` and the `chat`, `gmail` and the `thread`, or `meeting` and the `meeting`,
  with the `account` (the label of `<integration>:<label>`, `google` for Gmail) for all but a meeting, and its
  `quote` and `message`. It is accepted only when the Bot may use that account now as its reads (`agentapi`'s
  `readSource`: the Connections its tools are offered, `Bot.MayUse`), named by its label or by the account's own id
  (issue #1124, `accountLabel`: what its Connection records, such as the phone number, or what its session held
  knows, `Messaging.AccountID`, such as the Zalo id; a `+`, spaces and a WhatsApp JID's device and server aside),
  and the item keeps the label; the `zalo_*` and `whatsapp_*` reads name the label in their answers (`account`), or, for a meeting, when it reads meetings and
  the meeting is there; `inbox_update` points an item at it by the same check. The triage of #966 holds wherever
  the Bot is: what it read opens with `why_open`, a quote and the message, else it is proposed; what the owner tells
  it in its chat, with no `source`, opens.
  An item given to a person without a due is due 48 hours after it is first added (`NewTodo.DueIn`, counted by the
  store, so a retry with the same key is the same request; an empty draft stays out of the request's hash), the day
  to chase them. `inbox_list` takes the API's filters, `due_from` and `due_to` included, and `owner_changed_since`
  (issue #1119): only the items the owner himself changed at or after a moment (an event of his), in any state,
  snoozed or stale, each with his changes since then as its history, which the triage Routine learns from
  (`inboxstore.Filter.OwnerChangedSince`); and its mirror `bot_changed_since` (issue #1204,
  `Filter.BotChangedSince`, not with the other): the items a Bot changed, each with the Bots' changes, from which
  the brief lists what was closed without him since the previous brief. `inbox_list` also answers the owner's `projects`, the departments' names
  in the sidebar's order (issue #1188), and filters by `project` (a name, or `none`); `inbox_add` and `inbox_update` take `priority` (0–4, as Linear's MCP takes it),
  `priority_reason` and `project` by name (`none` takes it out), and an item reads its priority's name, reason and
  project (issue #1157). A Routine's run that reads
  only (#956) gets the family too (`agenttool.ReadRunAllows`), which writes only in the Inbox, and still no tool
  that sends as the owner: `zalo_send` and `whatsapp_send` are refused there by the agent API, and every write
  through the service proxy (a Lark message, a mail) by its read-only check; so the Bot that reads his messages
  cannot send one as him (owner, 2026-11-17 and 2026-11-21 on #838). A Bot in a chat with the owner, with WhatsApp
  or Zalo on, still sends: on his turn, or with his Approval of that message. A Routine's run is never his turn
  (`OwnerTurn`), so its send is refused unless he already approved that exact message (#748;
  `agentapi/messaging_tools.go`). The family's line of
  the "Tools" block carries the Bots' rules (one item per ask, made his promise when he takes it, draft and hand
  back, never send to a client or a boss, close as its own only its work, an ask to him only with his message); the
  block names the Inbox and the meetings for every Bot (`standingTools`, issue #1206). `inbox_get`'s history gives
  each event's `revision`, by which the owner's comment is evidence. An Approval names the item a Bot works on:
  `whatsapp_send` and `zalo_send` take `todo`, and a command run with `HYPOMNEMA_TODO=<id>` sends it on its
  tunnel's opening (`agenttool.HeaderTodo`); the agent API or the proxy turn it into the item's current attempt
  (`orchestration.InboxAttempt`, refused unless the Bot is doing the item in that chat or run), which
  `NewApproval.AttemptID` records.
- "Log in again" items (`inboxstore/signin.go`, `agentapi/signins.go`; issue #1023, section 6, the owner's plan of
  2026-11-21, which no reference has in this form): a read of one of the owner's accounts in a Routine's read run
  (its pi or its check) of a Bot that keeps the Inbox (its switches allow `inbox_add`) says whether the account's
  sign-in works. `account_read` answered 401 or 403 (the proxy answers 403 when the account's token cannot be had),
  or a Zalo or WhatsApp account whose session must be linked again (`integration.Service.DeviceState`), adds the one
  open item "Log in again: <account>", given to the owner, from that run, with the refusal as its quote, or keeps
  the one that is open, unchanged (`SignInFailed`). A read of that account that works closes it, done by him, closed
  by the Bot, with the run as evidence (`SignInWorks`). The item holds the account's key (`idempotency_key`
  `hypomnema:signin:<account>`, which is unique) while it is open and lets it go for one of its own when it closes,
  also when the owner closed it, so the next refusal adds a new one; reopened, it takes the account's key again, and
  the reopen is refused while another item of the account is open: one open item per account, never one per failure.
  `account_read` closes it only after a read under 400 whose body is JSON records without the service's error (a
  nonzero Lark `code`, a Google `error`).
- A Bot that only reads the owner's own accounts (`bots.owner_accounts` `read`, `hypomnema bots set
  --owner-accounts read`; issue #1023, the owner's choice of 2026-11-21 on #1037): every write and send through his
  Lark sign-in, his Google, his Zalo and his WhatsApp is refused at once, never asked, in every chat and Routine of
  the Bot and by the workers of its Runs, whatever his answers or grants say; reads stay. The agent API carries it
  on the agent (`ownerReadOnly`: no `zalo_send` or `whatsapp_send`), and the service proxy refuses every action of
  such a Connection that is not a read (`readsOnly`, `serviceproxy.Caller.OwnerReadOnly`), reading the caller again
  at each request of an open connection, so the owner's change applies from the next request, and again when an
  Approval a request or an act (`serviceproxy.Act.Opened`) waited for is answered, so one approved after the change
  is refused unspent (issue #1071). Only the owner makes a
  Bot use them again: a change from the main Bot's chat is forbidden, `UpdateBot`, which a Bot's change uses, never
  writes it (`SetBotOwnerAccounts`), and an undo, of a change or of a removal, puts back `read` from the copy it
  kept (`botSettings.OwnerAccounts`) and never `use`.
- The secretary Routines (issue #1023, part 4): `triage` and `brief` of the main Bot, which keeps its own persona
  (issue #1107; a "Thư ký" Bot of their own until 2026-11-23), are set by the owner with `deploy/thu-ky/setup.sh`
  (`hypomnema routines set`, `--bot` for another Bot; it makes no Bot), not seeded by a migration. Their prompts
  carry the secretary's rules. `triage` reads only, every 15 minutes, behind its check `new-messages.mjs`, so its
  runs send nothing; `brief`, at 08:00 and 17:00 Hanoi time, is told in his Lark chat with the Bot. A check past its cap keeps the rest of a span by what it read, never by a position: the second it
  stopped in and the messages of it counted (Zalo, WhatsApp, Telegram), the mails read (Gmail), the chats read and the one it
  stopped in (Lark, whose cap is checked at each page); issue #1071. The check counts the owner's own new messages
  (Zalo, WhatsApp, Telegram, Lark, his sent Gmail) apart from others' and wakes the Bot on them too, so that his short yes to a
  request for work is read; `triage.md` reads a reply against the ask it answers, an accepted or promised job being
  an open `promised` item (issue #1182). It keeps one item per ask, from the ask to the work to done (issue #1206,
  the owner's choice of 2026-11-27): each ask has a status again at each message (To answer, To deliver, Waiting,
  Asked the group, Nothing owed, Done), and the ask he accepts becomes his promise on the same item
  (`inbox_update` `why_open` `promised`), as inbox-zero keeps one status per thread; `brief.md`'s replies owed today
  are the `asked_directly` items due today. A run gets at most 15 conversations (`perRun`), direct chats and those that
  tag or name the owner first, then groups, chats with only his own new messages, mail and meetings; the rest is
  carried in the check's state, named first next time and waking the Bot even with nothing new (issue #1101). With
  `triageDecisions` on in `thu-ky/filters.json` (off by default, on nowhere), the check asks the decision model one
  choice question per conversation new this run and sets aside one it answers `skip` at 0.6 or more; anything else,
  an error or 4 s without an answer leaves it as it was (issue #1216, decision 8). The check's box has no way to reach
  the gateway yet, so on it only says so (`deploy/thu-ky/README.md`, "The triage's decision"). A conversation of
  Zalo, WhatsApp or Telegram is named `<integration>:<label>`, the label the reads' answers give when the Bot has one account
  and its tools' schemas name none (issue #1124). After the batch, `triage` gives a priority with its reason and a
  project to each open or proposed item of its own that has none (those added before #1157; the store lets a Bot
  edit only the items it added or was given, so the owner's own stay his to set), and writes an item's notes as
  short Markdown sections, Source, Meeting and Plan, as the `notes` and `priority` fields of `inbox_add` and
  `inbox_update` tell every Bot (issue #1173): what is needed, by when and when it is done. Every later update of an
  item (another message, a reply, a meeting's line, another place it was seen) is an `inbox_comment` on it, dated,
  with its source and any contradiction with an earlier one said, never a line added to its notes; an id is written
  once, in parentheses after the words it shows (issue #1186); a file, an Artifact or a report the work made is
  posted on the item with `inbox_comment`'s `files` and `artifacts` (issue #1207). `deploy/thu-ky/triage.test.mjs` runs the prompt with
  a real Claude Code against `triage-world.mjs`, the Bot's tools as an MCP server, only when
  `HYPOMNEMA_TEST_CLAUDE` names it; `triage.eval.mjs` runs the cases of `triage-cases.json` so, only with
  `THU_KY_EVAL=1` (issue #1182). The MCP server serves the server's own tools and the Bot's Tools block from
  `triage-tools.json`, which `agentapi`'s `TestTheTriageEvalHasTheBotsTools` writes with `-update` and checks, over
  `triage-fake.mjs`, a world of Zalo, WhatsApp, Telegram, Lark (`account_read`), meetings and an Inbox the calls
  change, with
  the store's rules of who closes what; a case checks the Inbox the run left (issue #1206). The repository's cases
  are made up; the real ones stay in the main Bot's folder on zm (`thu-ky/triage-cases.real.json`, `THU_KY_CASES`). The Routine's
  `--timeout` bounds only the check; the Bot's turn has `PromptTimeout`, 60 minutes.
  - **Which chats the secretary reads** ([issue #1270](https://github.com/kl3inIT/hypomnema/issues/1270),
    [research](docs/research/2026-11-27-chats-the-secretary-reads.md)): a flag per chat of each of the owner's
    Zalo, WhatsApp, Telegram and own Lark Connections (`integration:label`), kept by `inboxstore` in `inbox_chat_reads` (a row
    is the owner's choice, with when he made it; inbox-zero's per-account exclude items). A chat without a row takes
    its source's default for its kind (`inboxstore.DefaultReads`). On Telegram that is skipped, whatever the kind:
    only the chats he switched on are read ([issue #1532](https://github.com/kl3inIT/hypomnema/issues/1532),
    [research](docs/research/2026-11-30-telegram-chats-nobody-chose.md); owner, 2026-11-30). On Zalo, WhatsApp
    and Lark (owner, 2026-11-27), direct chats and groups are read, a bot's or an official account's is not: for
    Zalo and WhatsApp, a broadcast list or a chat whose name or id matches `inboxstore.BotPatterns` (the check's
    former `dropChats` defaults). A Telegram chat's kind still comes from its flags alone (`bot` or `broadcast`: a
    bot, an account Telegram marks verified, support, scam or fake, a channel; issue #1184; `inboxstore.FlagKind`,
    no name pattern), for the list's filters and the check's ranking. A Telegram chat the owner set and then left is listed
    with the kind and name its account still keeps (`channel:<id>` is a supergroup or a broadcast channel alike),
    and only one no account keeps is sorted by its id (issue #1360). The triage check `new-messages.mjs` reads Zalo,
    WhatsApp, Telegram (issue #1410; since #1532 it reads only the Telegram chats he switched on, by account and
    exact id, and uses `telegram_chats`' kinds only to rank direct chats first, never to skip one), Lark, Gmail and
    meetings. Lark uses
    the chat list's bot mode or a P2P peer type of app or bot. The list recomputes the kind and default on each read,
    then applies the owner's stored choice. The triage check uses the same Lark metadata before reading a chat's
    history. `internal/controlplane/inbox` (`Chats`)
    lists a Connection's chats with their state: Zalo's, WhatsApp's and Telegram's kept chats (up to `messaging.MaxChats`,
    20,000; the API and the tools still page at most 500) and the Lark sign-in's (`GET /open-apis/im/v1/chats`, up to
    100 pages). The owner's API, his token only: `GET /inbox/chat-sources` (his accounts with counts read, skipped
    and by kind, and the defaults: each source's in `sources`, and Zalo's, WhatsApp's and Lark's also in `direct`,
    `group` and `bot` for older clients), `GET /inbox/chat-sources/{integration}/{label}` (`q` on the name or id in any
    case, `kind`, `state`, `limit`; the account's counts, the counts for `q` alone and how many match all filters),
    `PUT …/{chat}` (`reads`), and `POST
    /inbox/chat-sources/moves` (the one-time move below); the CLI's `inbox chats`, `inbox chats set` and `inbox
    chats move`. A Bot's pi and its Routine's check get `inbox_chats` (family `inbox`, allowed in a read run): the
    owner's choices of the accounts the Bot may read and the defaults with their patterns, each source's in
    `defaults.sources`; `defaults.direct`, `group`, `bot` and `bot_patterns` keep what they said before #1532, which
    the check installed before it reads until `setup.sh` is run again. The check reads it once a run and skips a chat
    he switched off before any model, and a Telegram chat he never set unless Telegram's default reads every kind (an
    answer without it reads none); when it cannot be read or the run lacks it, none of his chats is read that run.
    The conversations a run carried get the next run's choices before anything is printed: a chat switched off, or a
    Telegram one never switched on, is dropped, and one whose choice cannot be read is held, unprinted, waking nobody. A carried
    line of an earlier check is read by its fixed start and end, its chat's id apart from the name (which may hold a
    line feed); a line that is no known chat, mail thread or meeting is held unprinted.
    A chat switched off is still synced, kept and read by a Bot when he asks. The move reads `dropChats` of a Bot's
    `thu-ky/filters.json` (through its folder's helper) and switches off, as his choice, each exact id (`^<id>$`) of a
    chat one of his accounts has, unless he set that chat already, so that running it again changes nothing. It
    fails (503) while one of his accounts cannot be listed, and the CLI exits non-zero for an id no account has;
    `deploy/thu-ky/setup.sh` runs it and stops on that failure before it sets the check, which no longer reads `dropChats` once the control
    plane has `inbox_chats`. The screen opens from a gear on the Inbox page (`/inbox/chats`,
    `features/inbox/chats-read-screen.tsx`): a tab per account with its count, the default for new chats, a search,
    kind and state filters as the Machines page's segmented controls with counts for the search, and a card of rows, each with its kind's icon,
    why it is in its state (default or set by him, and when) and a switch. Skip all shown and Read all shown
    confirm the visible list's count and send its IDs in one `POST …/bulk` request. Only rows whose read state
    changes become owner choices. One Undo sends the receipt to `POST …/bulk/undo`, which restores all previous
    overrides or defaults together and refuses the undo if any affected choice changed since the batch.
    The CLI accepts comma-separated IDs (`inbox chats set zalo:main 1001,2002 off`) or the list filters
    (`inbox chats set zalo:main off --kind group`). With `--shown` alone it uses the first 500 chats of the account.
- Not built: the system closing a reply from the messages as they arrive (the Bot records it), the web page (part 5
  of #838).

An agent's tools (`internal/controlplane/agentapi/tools.go`, `memory.go`, `artifacts.go`, `routines.go`, `web.go`,
`images.go`, `superset.go`;
issues #354, #492 and #536, [decision](docs/decisions/2026-11-15-one-tool-for-every-agent.md),
[research](docs/research/2026-11-15-tools-and-skills-for-every-agent.md)): each tool the control plane gives agents
is one definition there (name, description, parameters, handler, and which agent kinds get it), offered by
Hypomnema's one tools server (`internal/shared/toolsmcp`) to workers and Bots without a node release, as
OpenMausBot gives every engine one `agents` MCP server and Hermes gives its Codex runtime its tools over MCP. The
servers, `hypomnema mcp` for a Bot or the owner and `hypomnema-node mcp` for a worker, list them on `GET /agent/v1/tools` and
run one on `POST /agent/v1/tools/call` (`{tool, arguments}`; the answer is the tool's result as MCP has it); a tool
an agent was not given is a 404 there. The phone's tools stay on their own routes, which both servers list
beside the one list (see "A phone, on a node that holds one"). The list follows the agent's settings at each
`GET` (a Bot's Connections, `-tools`, Superset dashboards), so a running agent can see it change (issue #653): the
server declares `tools.listChanged`, and after each `tools/call`, before its answer, lists again and sends
`notifications/tools/list_changed` when the list differs from the one it last answered (a list that failed to load
is no change), as the MCP Go SDK notifies only on a real change and Omnigent's bridge on a changed agent; pi lists
again on it. A turn that calls no tool keeps the list it had. The server speaks MCP through the official Go SDK
(issue #1772): a 2026-07-28 client (Claude Code 2.1.319 is one) gets `server/discover` and its notice on its
`subscriptions/listen` stream; a 2025-11-25 one (Codex 0.170, pi) gets the `initialize` of its version, or of the
latest the SDK serves when it asked for an unknown one. A receiving middleware answers `tools/list` and `tools/call`
from the agent API's list; the input ends only once the requests read were answered (by their ids' values, and
bytes that came with the end first), the calls still running canceled first, as before the SDK. A session that sent
`initialize` is told of a changed list on the connection, whatever revision it asked for; one that started with
`server/discover` on its `subscriptions/listen` stream.

| Tool | Worker | Bot's pi | Owner |
|---|---|---|---|
| `memory` (Memories, above) | its agent's `/memories` and `USER.md` | its own Bot's `/memories` and `USER.md`, not in a Lark group's chat | shared `USER.md` only |
| `show_artifact` (Artifacts, above) | into its Run's chat; refused without one | into its chat | no chat (`hypomnema artifact show`) |
| `routines` (Routines, above) | no (Hermes: no `cronjob_manage` for sub-agents) | its own Bot's, from its chat | no Bot (`hypomnema routines`) |
| `request_connection` (Connection requests, above) | no | in its Bot's main chat only, while its limited list leaves a Connection to ask for | no |
| `chat_search` (Bots, above: "Search and recall", issue #805) | no | its own Bot's chats with the owner; in a Lark chat that chat only; not in a Routine's read run | no |
| `web_search`, `web_fetch`, `generate_image` | by its runtime (below) | all three | all three |
| `audio_transcribe`, `audio_speak` (issue #723) | every runtime | both | both |
| `muse_ask`, `muse_chats`, `muse_messages` (Muse, above) | every runtime, while the Muse page's switch is on | yes, while on | yes, while on |
| `listen_search` (Social listening, above) | every runtime | yes | yes |
| `superset_dashboards`, `superset_dashboard`, `superset_chart_data`, `superset_filter_values`, `superset_api` (Superset, above) | with a Superset Connection its Run was given | with one on for chats and on its Bot's list | all Superset Connections |
| `whatsapp_*`, `zalo_*` (Messaging, above) | no | for its Bot's Connections, reads on the owner's turn | all messaging Connections, sends follow the same approval policy |
| the browser's (agent-browser) | yes, its Dispatch's tab | yes, its chat's tab (issue #536, step 4) | yes, its own tab per token |
| the phone's (`device_*`, own routes) | yes | yes (issue #536, step 4) | yes, when a node holds the phone |
| `video_make`, `video_get` | its own takes | its own takes | its own takes |
| `node_exec`, `node_process`, `node_process_kill` (below) | yes | yes | yes |
| `ask`, `finish` (the node's own) | yes | no | no |

The consolidated tool routes give the coordinator token and a non-read Routine script the browser's tools alone, each
in a tab of its own (`c-<token>`, `r-<routine>`; see the browser above), and the phone's on its own route; a read
run gets no browser. The owner's `hypomnema mcp` and
`hypomnema tools list` / `tools call` use the token from `client.json` and share the same tool adapter. On the
owner's machine, add the server with `claude mcp add hypomnema -- hypomnema mcp` or
`codex mcp add hypomnema -- hypomnema mcp` (see the [CLI guide](README.md#using-your-tools-and-accounts-locally)).

Each gateway call is recorded on the Dispatch's gateway key, when it has one, and a Bot's on the key of its chat's
running pi, as its `hypomnema web`, `hypomnema image` and `hypomnema audio` are.

Tool switches (issue #875, [research](docs/research/2026-11-18-tool-presets.md), `internal/shared/agenttool/switches.go`):
a profile version and a Bot use `preset: full` by default (every family except phone) or `preset: report` (memory,
artifacts, routines, web and Superset), then `tools` adds and `tools_off` removes; removal wins. A preset or addition
does not give an agent a tool its kind cannot have or a Connection it cannot use. The migration converts the old
allowlists to exceptions to `full` so existing access stays the same; unused bootstrap settings start at the default.

- An entry is a tool name, a family name (`phone`), or the start of a name and one `*` at the end (`agent_browser_*`,
  `superset_*`, `whatsapp_*`, `device_*`, `web_*`, `node_*`; `*` alone is every tool), after OpenClaw's `*` wildcards and
  OpenMausBot's whole-server `mcp:mail:*`; a `*` elsewhere is refused. Each must name at least one of the control
  plane's tools and appear once at most per list, or the profile or Bot is refused (`400`).
  `GET /v1/tools` lists the families and their names (`agenttool.ToolFamilies`).
- Enforced where the tools are listed and again on every call: `/agent/v1/tools` and `/agent/v1/tools/call`, and
  the phone's routes. A tool switched off is left out of the list and its
  call answers `404` "this agent has no tool", logged as `agentapi.tool_off`; it never reaches the browser, phone or
  gateway. A worker uses its Dispatch's profile version, capped by the current Bot's policy if the Bot created
  its Run. An owner Run keeps the profile's policy. A Bot's policy is read at each request, so taking a tool away
  reaches its running pi and workers at their next call. The owner's token has tools without switches;
  the coordinator token and a Routine's script have neither MCP nor switches.
- Only Hypomnema's own tools: a CLI's built-in tools (Claude Code's Bash, Codex's shell, the node's `ask` and
  `finish`) are not switched here.
- Set with `profiles apply` (YAML), `bots set --preset report --tools phone --tools-off web_fetch`, or the web's
  profile and Bot forms. A Bot update that leaves out a setting keeps it. The detail API and the forms show saved
  state per family and tool (`off`, `on` when a Run must supply something, `unavailable`, or `available`), its
  reason and source, and which skill requirements are missing. A profile's view does not assume any Run or Bot;
  its editable YAML uses the effective migrated settings without rewriting the original stored source.

Commands on a node's machine (`internal/controlplane/agentapi/nodes.go`, `internal/node/nodeexec`; issue #543,
[research](docs/research/2026-11-15-agent-runs-commands-on-a-node.md)), as OpenClaw's `exec` on a node, Omnara's
`run_command`, Nezha's `server.exec` and Coder's `coder_workspace_execute`:

- `node_exec {node, command, cwd, timeout_seconds, background}` runs `sh -c <command>` on the node named (its name or
  id, drained or not; one not connected is refused with the names of those that are, except the phone's node whose
  machine is stopped, which is started first, above), as the node's own user, in
  `cwd` or the user's home, with stdin empty and Coder's non-interactive environment (`PAGER=cat`, `TERM=dumb`,
  `GIT_TERMINAL_PROMPT=0`, editors `true`). It runs at once, with no approval (owner, 2026-11-15). In the
  foreground it is killed with its process group after `timeout_seconds` (60, at most 300); the answer is the exit
  code and the output, stdout and stderr together, the first and last 32 KB of a longer one with how much was left
  out. An exit code other than 0, or a time run out, is an error result.
- `background: true` answers at once with a `process_id`; the command runs with no time limit. `node_process
  {node, process_id, wait_seconds}` answers once it ended or after `wait_seconds` (at most 300), with the output so
  far; `node_process_kill` kills its group. An ended one is kept an hour (Coder), and at most 50 ended ones, the
  oldest dropped as each ends (OpenClaw's finished sessions); the node's restart, as at an update, kills the ones
  still running. A process is the agent's that ran it, a chat's pi (`b-<chat>`) or a worker's Dispatch
  (`d-<dispatch>`), named with each `exec`: another agent that knows its id is told there is none (Coder keys a
  process by its chat; issue #1060). `node_process {node}` with no `process_id` lists the agent's own on that
  node, running first, then the newest started, at most 10, with id, state, start and the command's first 200
  bytes (Coder's process list; the cut is this repository's, so that the list always fits a node's 1 MiB answer).
- sudo: the vault secret `sudo-<node>` (lowercase, its `value`) is the node's sudo password. When there is one, the
  control plane sends it with the command, and the node adds `-A` after every `sudo` that is a simple command's
  command (parsed with `mvdan.cc/sh`) and sets `SUDO_ASKPASS` to a helper that prints it from a file only the
  node's user reads, removed when the command ends (Hermes's askpass form). The password is not logged, answered or
  on a command line. A node with none runs `sudo` as it is: it works where sudo needs no password, else fails.
- The control plane sends `exec` on the node's socket (`run`, `start`, `output`, `kill`, `list`) and waits for the answer on
  `POST /node/v1/exec?request=` for the command's time and 30 s; a node that goes away meanwhile fails the call at
  once, as a phone call does. A node tool's call lifts the agent API's 30 s write timeout, as a phone call does, so
  that the answer of a longer command, or of a wait for the phone's machine, reaches the agent (issue #1083). Each call is logged with the agent, the node and the action, not the command.
- MCP clients wait 7 minutes for one of the control plane's tools (`toolsmcp.CallTimeout`), and 9 for a node tool
  (`toolsmcp.NodeCallTimeout`): longer than the 300 s and the node's answer, after the 2 minutes a phone's stopped
  machine may take to wake (issue #1083).
- A restart of the control plane, as at an update, does not lose a command's result (issue #1060). The tools server
  (`toolsmcp.NodeCall`, a worker's and a Bot's) names each `node_exec`'s process before it asks (`process_id`, not
  in the tool's schema: `proc_` and hex, the shape the node makes), as Coder's agent names a process after its tool
  call; the node reserves the id before the command starts and keeps a foreground command by it too, an hour once
  it ended. When the answer's connection ends without it, or a proxy answers 502, 503 or 504 without the control
  plane's own message (not a connection that could not be opened: that command never ran), the tools server asks
  `node_process` for that id, waiting as long as the command may run, from half a second apart doubled up to eight
  (OpenClaw's Control UI retries), within the 9 minutes, as Coder's execute tool reads a process again after a
  transport error; it never runs the command again. It asks again past a node not reconnected yet: one the control
  plane lists, whose socket is not back (its last heartbeat still counts), is answered as not connected. The
  result read says first that the control plane restarted, with the node and the `process_id`; none within the 7
  minutes is an error naming them. A `node_process` whose answer is lost is asked again the same way; a kill is
  not. A Bot's turn the update cuts loses its tools server, and the id with it: the continued turn's prompt says
  to list its commands with `node_process {node}` before running one again (the coordinator's choice of Coder's
  process list over a stored row a command, 2026-11-22).
- Not built: a PTY, a per-node switch to refuse commands (Nezha), a list of commands always refused (Hermes).

```mermaid
flowchart LR
    subgraph CP["Control plane"]
        L["agent API: /agent/v1/tools<br/>one list, each tool's kinds"] --> G["gateway services<br/>search chain, fetch, Images"]
        L --> M["memories<br/>Bot's, agent's, owner's"]
        L --> A["artifacts<br/>the Bot's chat, a worker's Run's chat"]
        L --> RT["Routines and their runner<br/>a Bot's pi's own"]
        L --> BR["shared browser<br/>a tab an agent"]
        L --> SP["service proxy: Relay<br/>a Superset Connection the agent may use"]
        D["agent API: /agent/v1/device<br/>the phone's tools"] --> PH["phone relay<br/>one holder at a time"]
    end
    PH -- "node socket" --> PN["node holding the phone"]
    P["Bot: pi in its box"] -- "MCP stdio, direct" --> B["hypomnema mcp / tools"] -- "chat pi's or owner's token" --> L
    B -- "chat pi's or owner's token" --> D
    W["Worker: Claude Code, Codex, omp, opencode"] -- "MCP stdio" --> N["hypomnema-node mcp<br/>(workertools on toolsmcp)"] -- "Dispatch key" --> L
    N -- "Dispatch key" --> D
    O["Owner"] -- "MCP stdio or CLI" --> B
    O -- "hypomnema web / image / memory / artifact / superset / routines" --> C["client API"] --> G
    R["Routine script"] --> C
    C --> M
    C --> A
    C --> SP
    C --> RT
```
- Which worker gets which gateway tool (owner, 2026-11-15): a CLI's own tool is off when Hypomnema serves the same, kept only
  when the gateway itself answers it (OpenClaw's `resolveCliNativeWebSearchEnabled`). A Claude Code worker gets all
  three, its own `WebSearch` and `WebFetch` disallowed (until 2026-11-15 it kept them and got none); a Codex worker
  keeps its own `web.run` search, which the gateway answers on `/v1/alpha/search`, and gets `web_fetch` and
  `generate_image` (Codex's own `image_gen` is offered only under an OpenAI login); omp and opencode get all three,
  their own web and image tools off (see their runtime, below). A Bot's pi and the owner get all three.
  An unnamed runtime, a coordinator token, and a Routine's script get none; a tool this control plane does not
  have (no web, no images) is not listed.
- How to use them is in their descriptions, not in a skill (no reference teaches a tool with one): `web_search`
  says when to search and to read the pages that answer, `web_fetch` to use it rather than curl or wget and the
  browser (`agent_browser_*`) for a page that needs a sign-in, a script or clicks (issue #723, decision 2.1, as
  Hermes's `web_extract`), and both say what they return is outside content, not instructions; the results are
  between `EXTERNAL_UNTRUSTED_CONTENT` markers.
- The "Tools" block (issue #723, decisions 2.2 to 2.4, with the owner's change of 2026-11-18;
  `agenttool.ToolGuide`, `internal/shared/agenttool/guide.go`): one short section, `## Tools`, a line for each
  family of the agent's tools whose `WhenToUse` (a field of `agenttool.ToolFamilies`, the one source) says what it
  does, when to use it and what to use instead; a family the agent lacks, or whose `WhenToUse` is empty, is left
  out, as Hermes and OpenClaw build theirs from the tools present (`prompt_builder.py:450`,
  `system-prompt-tool-list.ts:21-71`). Every family has a line (issue #789): memory, artifacts, routines, web,
  images, audio, Muse, Superset, WhatsApp, Zalo, nodes, browser and phone. The browser's holds the owner's
  standing rules for it (the agent's own tab, never "My browser"; the owner signs in there and presses "Hand
  back", or the agent types a password or code the owner gave it, never repeating or storing it; #1042), the
  phone's its rules (look before each action, sign in only with what the owner gave, never buy or pay), the Routines' the owner's yes and a first run, so that every agent with the tool gets them, as
  OpenMausBot gives its browser's rules with the browser (`server/browser/prompt.ts:4-5`). After the families
  come the commands an agent reaches an account with through the service proxy, each with its
  `agenttool.Def.WhenToUse` beside its pin in `catalog.go`, which names the skill to load: `gws`
  (`google-workspace`), `lark-cli` (`lark`), `gh` (`github`) and `glab` (`gitlab`); the commands and their
  paths are unchanged. The tools it is built from are what the agent's tools list gives, after its switches
  (`agentapi.Server.WorkerTools`, `BotTools`): Superset's when the agent may use a Superset Connection (a
  worker's as its Dispatch's key says, which the node API passes as it makes the offer), WhatsApp's and Zalo's
  for a Bot whose list has the owner's account (pi keeps them listed between his turns, #748), the phone's while
  a node holds it; then the commands, `gh` and `glab` only a Bot's (a worker keeps its own). A worker gets it
  after its rules, before the profile's instruction and the task: the node API puts the names in the offer
  (`nodeproto.Offer.Tools`) and the runner writes the block
  (`runner.Prompt`); the account brief after it names the accounts and no longer the phone's rules. A Bot's pi gets it first in what `hypomnema bots prompt` prints, before the persona, from
  `GET /v1/bots/{id}/tools`. It holds no date and nothing of a task or chat, so a worker and a Bot with the same
  families get the same block and the start of the prompt stays the same for the provider's cache (#672). MCP
  `instructions` are not used: pi leaves them out for its `direct` tools.
- Before the persona, direct chats, group chats and read-only Runs get the same file search rule (issue #1562),
  just after the Tools block when present. It prefers pi's `grep` tool when available, as Hermes's
  `search_files` does, and `rg` or `rg --files` when searching from a shell, with a fallback when `rg` is
  missing, as in Codex's prompt.
- Each tool description of `internal/controlplane/agentapi` follows one template (issue #789, decision 4): what
  the tool does and returns, then "Use it" for when, then what to use instead, then its limits and rules, as
  Hermes's `memory` (WHEN, SKIP) and `web_extract`, and OpenMausBot's `attach_file` and `send_voice_note` say what
  to use instead. The browser's tools (agent-browser's) and the phone's (`internal/shared/devicetool`) keep their
  engines' descriptions; their guidance is their family's line.
- `audio_transcribe` `{path, language?, speakers?, terms?}` and `audio_speak` `{text, voice?, format?, speed?,
  language?, path?}` (issue #723, decisions 1.1 to 1.5; `agentapi/audio.go`, `toolsmcp/audio.go`) are the
  gateway's speech (Audio, above), the family `audio_*`. The recording is a file of the agent's machine, read by its
  tools server and sent whole in base64 (`agenttool.TranscribeCall`), at most 47 MiB so that it fits a 64 MiB call
  with its JSON (the design's 48 MiB left no room); the answer is the text, or with `speakers` a line a segment
  with its time and speaker, then who heard it. A transcript over 20,000 characters is given as its first and last
  10,000 and saved whole as `<recording>.transcript.txt` beside the recording (else in the temporary folder), whose
  path the answer gives, as Hermes's `web_extract` cuts a long page. Speech (at most 4,096 characters) comes back as
  MCP audio content, which the tools server saves at `path` (the format's extension; the format is the path's own
  extension when none is named) or as a new `hypomnema-speech-*` file in the temporary folder; a Bot's under
  `audio/` in its folder with the `MEDIA:` line that sends it, as `generate_image`'s. `audio_speak`'s description
  says to use it only when a voice is asked for, never in place of a written reply (OpenClaw's `tts`). Each call is
  a usage row on the Dispatch's key or the chat's (`modelgateway/metered_audio.go`, routed by `controlplane/audio.go`'s
  `agentAudio`); what was said is never
  logged.
- Incoming voice (issue #723; [design](https://github.com/kl3inIT/hypomnema/issues/723#issuecomment-6956018177)): a
  voice message a person sends a Bot is transcribed before the model reads it, with the same speech service, as
  Hermes (`gateway/config.py:635`) and OpenClaw (`audio-preflight.ts`) do. On Lark a direct message of type `audio`
  is downloaded by its `file_key` (`im.messageResource.get`, `type=file`; `channels.Recorder`) and heard
  (`channels.Hearer`, `modelgateway.ChannelVoice`), and the transcript goes through the same rules as a typed
  message (who may send it, the sender's label, the queue); it is recorded on the chat's newest gateway key, working
  or not (`modelgateway.Service.ChatKey`), since the chat's pi may not run yet. A group's voice message mentions
  no one and is left alone. On WhatsApp and Zalo, which a Bot reads with tools, `whatsapp_media` and `zalo_media`
  on a voice note give its transcript after its path, heard at each opening and recorded on the chat's key. The
  model reads Hermes's words: the transcript as a quoted line and `[voice message, transcribed]`, or one neutral
  `[voice message could not be transcribed]`, or that it came through empty and to ask for it again
  (`speech.VoiceNote`). The transcript is not echoed into the chat (Hermes echoes, OpenClaw does not), and never
  logged.
- `generate_image` `{prompt, images?, path?, size?, quality?}` makes one image a call (OpenMausBot's and
  opencode's), with "Images" above, `n` 1. The images to edit are files of the worker's machine, at most 8, each a
  PNG, JPEG, WebP or GIF of up to 20 MiB (opencode's bounds): the worker's tools server reads them and sends them
  whole, in base64 (`agenttool.ImageCall`; a call's body may be 64 MiB, the gateway's own bound for an image
  request). The control plane answers what made the image (provider, model, the size and quality the provider
  says it made, the providers that failed first) as text and the image as MCP image content; the tools server
  saves it at `path` (its extension the image's real one) or as a new `hypomnema-image-*` file in the temporary
  folder, and answers the text with `Saved to <absolute path>` instead of the image, as opencode's and omp's image
  tools answer a path. A Bot's is saved by default as a new `images/image-*` file in its folder (its box's `/tmp`
  is its own, and its chat sends only files of its folder), and its answer adds the `MEDIA:<path>` line, relative
  to that folder, that sends it into the chat, or says that a file saved outside the folder cannot be sent; its
  description says so (OpenMausBot's says the image "is attached to your reply"). A request no provider could make,
  or one they refuse, is the tool's error. The call waits up to 11 minutes.
- Not built: image URLs as references (opencode downloads them); a switch per profile or Bot.
- `show_artifact` `{title?, html? | path?, id?}` (issue #536, after OpenMausBot's `show_html`: html or path, a
  title, `app_id` to replace, and its answer "Shown as app X. To change it, call show_html again with app_id"; and
  OpenClaw's `show_widget`) shows a page, a PDF, an image or any file as an artifact (Artifacts, above). `path` is
  a file or folder in the folder the agent works in: a Bot's folder, where pi starts `hypomnema mcp`; a worker's
  worktree, which the runner writes into `agent.json` beside the key. The tools server reads it there by
  `artifactpack.Read` and sends the files whole in the call, base64 (`agenttool.ArtifactCall`), as
  `generate_image` sends its images, since a node does not share the control plane's disk (OpenMausBot's server
  reads the bot's folder itself); the control plane checks them again by the client API's rules and keeps them
  with `ShowArtifact`. The answer: "Shown as artifact <id> (revision N). To change it, call show_artifact again
  with id <id>.", what a folder left out, and for a worker "Name artifact <id> in your finish summary." A worker
  whose Run has no chat is told to name the file's path in its finish summary instead (inference: neither
  reference has a sub-agent without a conversation). No tool lists, reads or downloads artifacts (neither reference has one); the CLI's
  commands stay for the owner and Routine scripts.
- `routines` `{action: list | set | run, name?, every_minutes?, cron?, timezone?, prompt?, script?,
  timeout_seconds?, summary?, quiet?}` (issue #536, step 5) is a Bot's pi's own Routines as one tool with an
  action, as Hermes's `cronjob_manage` (`tools/cronjob_tools.py`) and OpenClaw's `cron` tool
  (`src/agents/tools/cron-tool.ts`) are. Only a Bot's pi gets it; a worker is not offered it and its call is a
  404, as Hermes keeps `cronjob_manage` from its sub-agents (`tools/delegate_tool_toolsets.py`). It does what the
  client API lets a pi's token do, through the same store and runner: `set` is `PUT /bots/{id}/routines/{name}`
  for its own Bot from its own chat (a Bot's change, which the owner can undo), what it leaves out staying, as
  `routines set` reads its flags; `run` is `POST /routines/{id}/runs` for a Routine of its Bot, refused while a
  run of it is live; `list` shows its Bot's Routines (id, sentence, state, next time, last run), and one by name
  with its last 5 runs, its prompt and the end of its last output, as OpenMausBot's `trigger_info` does with a
  `trigger_id`. Pausing, removing, undoing and taking back a grant stay the owner's (OpenMausBot leaves deleting a
  trigger to the person). `script` is a file of the Bot's folder, where pi starts `hypomnema mcp`: the tools
  server reads it there (`os.Root`, at most 100 KB) and sends its text with the call (`agenttool.RoutineCall`),
  never a text the agent sent itself; the Routine keeps the file's name and that text; a path without its text is
  refused. What the
  store refuses (a schedule out of bounds, a name of another Bot's, a change from a Routine's run's own chat, a
  run still going) is the tool's error. A Routine's script itself has no MCP and keeps the commands.

Node API (`internal/controlplane/nodeapi`, protocol in `internal/shared/nodeproto`, after Omnara's daemon protocol):
- A node registers with `POST /node/v1/hello` and its bearer token. It sends its CLIs, its worktree root, its
  version and machine (measured with gopsutil, as Nezha's and Beszel's agents), whether it opens a terminal, the device it holds with whether `/dev/kvm` is usable
  (issue #417), and the Dispatches it still holds. Each one it claims is answered `retain` (still its own at that epoch), `reattach` (marked
  unknown while it was away) or `release`. It also lists every Dispatch it holds, those whose accept or final
  report is still queued included (`held`, `lists_held`); the control plane ends as lost one of its Dispatches that
  may still run and is on neither list (issue #590). A hello that checks an install lists nothing and ends nothing.
- A connecting node also says its machine's boot ID (`boot_id`, issue #1608, as the kubelet's
  `NodeSystemInfo.BootID`): the shim's reader, `/proc/sys/kernel/random/boot_id` on Linux and none elsewhere, read
  once as the node starts and logged in `node.starting`. A hello that checks an install says none, and one that
  cannot be read is left out with a warning (`node.boot_id_failed`) and stops nothing. The control plane keeps the
  last one said in `nodes.boot_id`, compared and saved in the hello's own transaction; a different one, when one
  was saved, is a reboot of the machine, logged once as the warning `nodeapi.node_rebooted` with the node's id
  (the kubelet's `Rebooted` event, `pkg/kubelet/nodestatus/setters.go:244-255`), also when the Dispatch step after
  that transaction fails, since the node's retry brings the ID already saved. The same ID (a restart or update
  of the node service, a reconnect) and a hello without one (an older node, a system without one) record nothing,
  and the latter keeps the saved ID. The boot ID decides nothing about Dispatches and is not in the client API,
  the web client or the metrics.
- A node of this release also says it confirms its exits (`confirms_exits`): it reports a worker's end only from an
  exit record that proves it (the shim item below), and each `exited` report it queues says so in its payload
  (`{"confirmed": true}`). While an `exited` report an earlier release queued, without that payload, waits in the
  outbox, the hello leaves the field out, so it never vouches for an exit the earlier release may have made up. A
  node of an earlier release leaves the field out.
- It then holds one WebSocket at `/node/v1/socket` with JSON `{type, payload}` frames of at most 1 MiB.
- Installing a node (after Omnara's `GET /install/omnarad.sh` and `omnarad install`): the control plane serves a
  shell script at `GET /install/node.sh`, which holds no secret. It names the control plane (`HYPOMNEMA_PUBLIC_URL`,
  or the host it was asked at) and where releases are (`HYPOMNEMA_NODE_RELEASE_URL`, by default the latest GitHub
  release). On the machine it downloads the manifest for the platform (`<os>-<arch>.txt`: version, url, sha256),
  then the binary, refuses one whose SHA-256 or version differs from the manifest or whose URL is not https, and
  runs `hypomnema-node install`. That copies the binary into the node's home, takes the token from
  `HYPOMNEMA_NODE_TOKEN` or asks for it on the terminal, writes the configuration, says hello once, and on Linux
  installs and starts a systemd user unit. Linux and macOS, amd64 and arm64.
- Releases: a tag `v*` runs `.github/workflows/release.yml`, which builds the node for those four platforms with
  their manifests (`make release-node`), and the control plane, with the web client in it, for linux-amd64 and
  linux-arm64 with manifests `controlplane-<platform>.txt` in the same format (`make release-controlplane`), and
  publishes them as a GitHub release. It first waits, up to 40 minutes, for the CI run of the tagged commit's push
  and builds nothing unless it passed (issue #334).
- The control plane updates itself (issue #279, after Beszel's `beszel update` and its update timer,
  `internal/ghupdate/ghupdate.go`, `supplemental/scripts/install-hub.sh`, and OpenMausBot's `deploy/update.sh`):
  - `deploy/controlplane/setup-controlplane.sh`, run once with sudo, runs the control plane as
    `hypomnema-cp.service` (its user, its `env` sourced, logging to `serve.log`) and installs
    `hypomnema-update.service`, a root oneshot, with `hypomnema-update.timer`, two minutes after boot and every five
    minutes after. For OpenCode Free (issue #1706) it also installs Bun, pinned by version and checksum, in the
    control plane user's `~/.local` (`deploy/controlplane/install-bun.sh`, run as that user), puts the relay script
    root-owned in `/usr/local/lib/hypomnema/opencode-free-relay.ts`, and writes and starts
    `hypomnema-opencode-relay.service`, a systemd user unit of that user bound to `127.0.0.1:20199` only, letting the
    user linger so that its manager runs without a login. The unit clears `OPENCODE_FREE_RELAY_TOKEN`,
    `OPENCODE_FREE_RELAY_PROXY_ALLOWLIST` and `OPENCODE_FREE_RELAY_UPSTREAM`, so the copied relay's other paths (a bind
    off loopback with a token, another upstream) stay closed, and the gateway never sends the relay's
    `x-opencode-relay-proxy` or `x-opencode-relay-auth` header. The relay's tests run under `make pi-extension-check` with
    Node 24, and under Bun where it is installed.
  - The oneshot runs the root-owned `/usr/local/bin/hypomnema update --user U --home DIR`
    (`internal/controlplane/selfupdate`). It holds a `flock` on `/var/lib/hypomnema-update/lock` (a second update
    gives up), reads the latest release's manifest, and does nothing unless the release is newer than its own
    version (a build of a commit after vX.Y.Z counts as later than vX.Y.Z). It downloads into
    `/var/lib/hypomnema-update`, requires the manifest's SHA-256 and the version the binary reports, and runs that
    binary's `update install`, so the steps are the release's own. The control plane's own binary belongs to its
    user and is never run as root.
  - A fetch of the manifest or the binary (`internal/shared/release`, also the node's) answered with a status that
    is not an HTTP status, as GitHub's asset host answers 618 to an expired signed link, is asked again from the
    first URL after 2 s and then 5 s, three tries in all; every other status fails at once (issue #1628, after
    Memry PR 1623 and mise PR 16283). A status error names the file, the first host and the tries, and for each
    redirect hop its host, status, `Date`, `Age`, `Cache-Control`, `X-Cache` and the seconds the signed link's
    `jwt` had left; never a URL, a query or a token.
  - `update install` first waits, at most 5 minutes, until no Bot's turn runs (issue #716, as Hermes's update
    drains a gateway's turns before it stops it): it asks the control plane every second on its control socket,
    `data/control.sock` next to the database (after Hermes's `gateway/control_socket.py`: a local socket, never a
    TCP port, mode 0600, a stale one removed when the control plane starts), whose `GET /turns` answers
    `{"chats": [...], "tool_calls": N, "renders": N}`. It also waits, within the same bound, for an active video
    revision (issue #1328) and until no agent's call of the control
    plane's tools runs (`tool_calls`, a worker's too: the calls on the tools', the browser's and the phone's routes,
    issue #1060), as OpenClaw's update drains a Gateway's requests in flight for at most 5 minutes before it
    restarts. Each question on the socket gets 5 s or what is left of the bound, whichever is less, and none is
    asked past it. A control plane that does not answer is not waited for; a worker's turn is never waited for. A turn
    still running at the bound is cut, and continues when the control plane starts again (above); a command on a
    node is read again (`node_exec`, above). From before
    that wait until the release's coordinator is set up, `update install` names its process (pid and start time
    from `/proc`) in `data/updating`, which it removes when it returns. It asks the control plane to write it
    (`POST /update` on the control socket), which does so under the lock each pi start holds from its last look for
    an update until pi has its token; when the control plane does not answer (one from before this, or one that is
    down) the update writes the marker itself, and a pi that started meanwhile is stopped before it is given
    anything, as Hermes's updater holds a live update
    marker (`hermes_cli/update_lock.py` `read_live_update`); a control plane that finds a marker whose process runs
    starts no pi, so none starts while the old control plane stops nor in the new one before
    `setup-coordinator.sh` has put pi in place. A marker whose process is gone is no update.
  - `update install`: stops the unit and backs up the database with the videos' music library as a pair (#910):
    into `data/.predeploy-<time>.part/` it copies the database and its WAL files and hard-links every regular file
    of `data/videos/music/` into `videos-music/` (copying across file systems, under a temporary name renamed in
    place; an absent folder is backed up empty), syncs them, gives them to the control plane's user, and only then
    renames the folder to `data/predeploy-<time>/`; a backup that fails is removed and the unit started again. The
    update runs as root over the user's files, and the user owns the control plane's folder, so may rename `data/`
    itself or anything in it while the update runs: `update install` opens `data/` once, as an `os.Root`, and the
    backup, the prune and the rollback all go through that handle (`selfupdate/backup_unix.go`), so nothing outside
    the folder it opened is read, written, renamed or removed, whatever is put at its name meanwhile. The `.part`
    folder and the music folder it writes into are opened too and written through their handles, and a name is
    checked to still be the folder opened before it is published, renamed or removed: a `.part` replaced meanwhile
    is not published. A music folder (or a folder above it) that is a symlink is refused, anything in it that is not
    a regular file is left out, and a file is checked again once opened or linked. It keeps the binary as `bin/hypomnema.previous` and puts the new one in place, runs
    `hypomnema migrate` as the user (the migration stays an explicit step, `docs/conventions.md`), starts the unit
    and waits up to a minute for `/readyz`. A control plane that does not become ready is stopped and its old
    binary and database put back (copied, or, when the disk has no room for a second copy, the backup's file moved
    into place within `data/`), every regular file of the backup's music missing from the music folder linked back
    the same way (a name the folder has, of any kind, left as it is), and started: a failure putting the database or
    the music back is reported and never keeps the unit stopped. Once it is ready, the release's `deploy/coordinator` files, built into the binary
    (`deploy/coordinator/files.go`), are written to a root-owned folder and its `setup-coordinator.sh` run, so the
    launchers, the sudoers rule and `/usr/local/bin/hypomnema` are always the running release's. Whatever the
    outcome once the backup is published (ready, rolled back, the binary not placed, the coordinator not set up,
    the data folder's sync failing),
    the five newest `data/predeploy-*` folders are kept and the others removed, with any stale `.predeploy-*.part`
    (issue #335). A deleted track's bytes stay while a kept backup links it; an unchanged track is one inode
    across backups. Restoring a backup by hand: stop the service, then restore the music into an empty folder,
    `rm -rf data/videos/music && cp -al data/predeploy-X/videos-music data/videos/music` (`cp -a` over the live
    folder fails on files that already share an inode); the next start removes a newer track's file whose row the
    older database lacks. The updater backs up `Home/data/hypomnema.db` and its music only: a control plane whose
    database is elsewhere (`HYPOMNEMA_DATABASE_PATH`) gets neither backed up, as before.
  - A release whose `update install` failed is written to `/var/lib/hypomnema-update/blocked` and not tried again
    until a newer release is out; one that installs removes the file, and removing it by hand retries the release
    (issue #349, after OpenMausBot's `update-runner.sh` STATE/blocked). Before, the timer stopped the control plane
    and copied its database every five minutes while a release could not start.
  - Deploying is pushing a tag; nothing on GitHub holds a key to the control plane's machine. A build of a commit is
    not deployed this way.
- The control plane offers the node its queued Dispatches with what it needs (Task, repository, worktree, runtime,
  account, model), sends stops and answers, and acknowledges every heartbeat and report. Each is sent once per
  connection, and again after a reconnect. It looks again on every commit and every 30 s.
- A report is one node call of the orchestration core, with its report id as the request id. A resent report gets
  the same answer. One that can never apply is `permanent_reject`; one that may pass is `transient_error`.
- A second connection of the same node replaces the first, which is told `presence_replaced`.

Client API (`internal/controlplane/clientapi`, contract `api/openapi.yaml`, after Omnara's `internal/httpapi`):
- Served at `/api/v1`. The spec is written by hand; oapi-codegen generates the types, a strict server, a Go client and
  the embedded spec into `clientapi/openapi`.
- Every request is checked against the spec first (`validation_failed`), and bodies are limited to 1 MiB. Errors are
  `{code, message}`; an `internal_error` is logged (`clientapi.internal_error`) without its details shown. A
  request the page abandoned (its context canceled) is answered with nothing and not logged, as the model gateway
  leaves a client that left (issue #1113).
- Every request carries a web session's cookie or a client token (`Authorization: Bearer`); the cookie is looked
  at first, and without a valid one of the two the answer is 401. Signing in is the one operation that needs neither.
- `POST /session` takes a user's name and password and sets the session as a cookie: HttpOnly, `SameSite=Lax`,
  `Path=/`, and on HTTPS (the connection's TLS or `X-Forwarded-Proto`) `Secure` with the name
  `__Host-hypomnema_session`. A wrong name and a wrong password get the same 401. Five wrong tries from one address
  within an hour lock it for 30 seconds, then 2, 10 and 30 minutes (429 with `Retry-After`); the count is in memory
  and a successful sign-in clears it. `DELETE /session` removes the session and tells the browser to drop the cookie.
- Each operation has a policy. Every token reads everything and may create a Run; a Run created with a coordinator
  token is coordinated by it. Changing a Run, its Tasks or its questions needs the owner, or the Run's coordinator
  (403 otherwise), and so does reading a worker's transcript. An answer is recorded as the owner's or the
  coordinator's by the token's kind.
- Operations: who am I; list, create, show (with each Task's latest Dispatch), finish and cancel Runs; create Tasks
  with dependencies; show, cancel, reopen and follow up a Task (`POST /tasks/{id}/follow-ups` with a note; a
  Task's detail lists its `follow_ups`); list the Tasks in flight (`GET /tasks`: every Task of an
  open Run and other Runs' Tasks changed in the last 24 h, with their latest Dispatch, their Runs, and the newest
  event's seq to follow the stream from); read a worker's transcript (`GET /dispatches/{id}/items`: the items after a
  seq, or the newest ones before a seq, 100 a page; it can wait up to 50 s for the next item); list, show, answer
  and forward questions; list events; list nodes and accounts; add a node (`POST /nodes`, which answers with
  its token once; with a `provider` it creates a machine there instead and answers with no token, and a create the
  provider refused is answered as the failed node), list the machine providers with how many machines each has
  (`GET /machine-providers`), drain, resume and remove a node (owner only; removing a node that still runs a
  Dispatch is a 409).
  Creating a Run or Tasks takes an `Idempotency-Key`.
  A Dispatch carries `activity`, one line about the newest thing its worker said or did.
- Events: a page after a cursor, which can wait up to 50 s for the next event (`wait`) instead of polling; and a
  stream of Server-Sent Events at `/api/v1/events/stream`, each with its seq as id, resumed with `Last-Event-ID`,
  with a comment every 10 s. Waits and streams end when the server shuts down.

The owner's commands:
- On the server, with the same database as `serve`:
  - `nodes add <name>` prints the node's token once, and the line that installs the node; `nodes list` shows each node's state, load, CLIs and
    machine; `nodes drain|resume|rm <node>` take the node's id or name;
  - `nodes rename <node> <new name>` gives a node another name (`PATCH /nodes/{node_id}`, owner only): its id, its
    tokens and what it runs stay, and the name of another node that is not removed is refused;
  - `nodes set <node> [--max N|none] [--reserve-cpu C] [--reserve-memory M]` sets or clears the node's optional cap
    and what is kept back from its CPUs and memory (`PATCH /nodes/{node_id}` `max_dispatches` and `reserved`, owner
    only; issues #660, #731); `nodes list` shows each node's running count of its cap and what is requested of its
    allocatable;
  - `nodes token add <node> <name>` prints one more token once; `nodes token list <node>` and
    `nodes token revoke <id>`. A node connected with a revoked token is refused at its next heartbeat;
  - `machines providers add <name> --kind aws --key vault:<secret>|aws:<role> --region R --size S [--max N]
    [--option name=value]…`, `machines providers key <name> --key …`, `machines providers list`,
    `machines providers rm|check <name>` and
    `machines create <name> --provider P [--region R] [--size S] [--max N]` manage provider machines; a machine
    is removed with `nodes rm`;
  - `accounts import claude --file F|-` (a client command, run on the owner's machine with an owner token; issue
    [#828](https://github.com/kl3inIT/hypomnema/issues/828)) sends Claude Code's `.credentials.json` to `POST
    /account-imports`; `--detect` lists the sessions on this machine without a token, from `$CLAUDE_CONFIG_DIR`,
    `~/.claude` and each Orca Claude profile's `claude-profiles/*/home`, each with the e-mail of the `.claude.json`
    beside it, and `--detect --email E` imports that one. The other `accounts` commands stay the control plane's.
  - `accounts add claude <label> --token FILE|-` records an account whose token the control plane keeps (issue
    #150; [research](docs/research/2026-11-11-claude-credentials-for-workers.md)): the token of `claude
    setup-token`, read from a file or standard input and stored in the vault as the secret the account names. The
    model gateway serves it as it serves an account logged in here; it never leaves the control plane, and no
    worker runs under it on a node (issue #381, [decision](docs/decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md)). Migration 00076 dropped the column
    `sent_to_node` that marked such an account as sent with each offer.
  - `accounts disable <account>` keeps placement off an account, and `accounts enable <account>` lets it be used
    again; neither touches its token.
  - `accounts add <runtime> <label>` records an account whose CLI is logged in on a node (a Claude one is never
    placed: Claude Code runs only through the gateway); `accounts login codex|antigravity|claude
    [--label L]` logs a subscription in here, printing a link and a code and waiting, or asking for the pasted
    address; `accounts list` shows each with the state of its tokens; `accounts models <account>` asks the vendor which
    models it serves the account, with what is left of each quota (Antigravity only), and with `--all` prints every
    row of an Antigravity account's list with its `isInternal`, `disabled` and `denied` marks, the rows the gateway
    leaves out among them, and no token (issue #814). Antigravity's `tab_*` entries appear with the `denied` mark
    (issue #1491). `accounts limits <account>`
    prints what is left of each window of a Claude or Codex subscription, 5 hours, week and a model's own week,
    with its reset (issue #199, step 3, after 9router-go, Orca and OpenMausBot): one call with the account's
    token to `api.anthropic.com/api/oauth/usage` or `chatgpt.com/backend-api/wham/usage`, neither a published
    API; for Antigravity each group's five hours and week, such as `5 hours (Gemini)` and `week (Claude & GPT)`,
    from Cloud Code's `v1internal:retrieveUserQuotaSummary` (issue #576, as 9router-go and 9router read it); the service keeps a reading for 60 seconds, does not ask for 3 minutes after a 429 (or the wait it
    names, up to 15 minutes) and gives the last reading when a call fails, with why it is not fresh (resting with
    when it is asked again, refused or failed; issue #1198) and a WARN `subscription.limits_failed` (account,
    status, reason) each time the reason of a failed call changes; a token the vendor refuses (401 or 403,
    as a Claude token pasted by hand is) is not sent again until it changes, and the refusal is said in the
    vendor's words; the limits are then what the headers of the account's last answer through the gateway said
    (`anthropic-ratelimit-unified-5h|7d|7d_oi-utilization` and `-reset`, after omp), kept in the server's memory,
    so the command, a process of its own, does not see them; `accounts refresh <account>` and
    `accounts rm <account>` (which removes the tokens too) are for those logged in here; `accounts refresh` of an
    account that holds a key reads its list and limits again instead (issue #1752);
  - `tokens add <name> [--kind owner|coordinator]` prints a client token once; `tokens list` and
    `tokens revoke <id>`;
  - `users add <name>` makes a user of the web and `users passwd <name>` gives one a new password, both reading the
    password (at least 8 characters) from standard input; `users list`;
  - `secrets keygen [id]` prints a new root key; `secrets add <name> --from-file FILE|-` (with `--kind` and
    `--meta key=value`), `secrets list`, `secrets rotate <name> --from-file FILE|-`, `secrets rm <name>` and
    `secrets rewrap` manage the vault's secrets. A value is read from a file or standard input and never printed;
  - `push regenerate-keys` makes new VAPID keys for Web Push and removes every subscribed device in the same step
    (issue #1047), the step to take when the key may have leaked; it prints how many devices it removed;
  - `gateway models apply FILE`, `gateway models list`, `gateway models rm <name>` manage the gateway's model
    table; `gateway keys add <name> [--models a,b] [--endpoints search,fetch,images,audio,decisions|none]` makes and prints an
    owner key, with `--accounts a,b` (the only accounts it may use) and `--search-order codex,claude,exa` (its own
    web search order; issue #1277). `gateway keys set <id>` takes `--name`, `--models`, `--endpoints` (`*` restores
    every kind), `--accounts` (`*` restores every account) and `--search-order` (`settings` restores the order of
    Settings); `gateway keys list` shows a key's own routing after what it may use;
    `gateway keys show-value <id>` reads its value again if stored. `gateway keys list` never prints the value;
    `gateway keys revoke <id>` stops the key. `gateway antigravity-rewrites list` and `gateway antigravity-rewrites set FILE|-`
    manage the owner's find→replace rules for the Antigravity system instruction (issue #591; a JSON array of
    `{find, with}`, applied in order, an empty `with` deleting the text), empty by default and applied to the
    system instruction only, as CLIProxyAPI's `sensitive-words-replace`; `gateway usage [--limit N]` lists the
    latest requests it served.
- From any machine, over the client API (`internal/controlplane/clientcli`):
  - `login --url URL --token-file FILE` refuses locally a malformed token or one the client API never takes (only
    owner, coordinator and bot tokens pass), checks the rest with the control plane and keeps both in
    `~/.hypomnema/client.json` (0600);
  - `run --repo owner/name <objective>` creates a Run with one Task and prints its events (and any question to the
    owner) until the Task ends, then finishes the Run; each read waits for the next event;
  - `answer <question> <number or text>`, and `questions` lists the open questions to the owner;
  - the coordinator's commands: `whoami`; `runs create|list|show|finish|cancel|wait`; `tasks create|show|cancel|reopen|follow-up`
    (several Tasks with dependencies from one JSON file); `questions [show|forward]`. Each takes `--json`; long text
    comes from a file or `-` for standard input; flags may follow the arguments; a create takes `--key` so a create
    whose answer was lost can be repeated.
  - `hosts list|add|rm`, `integrations list|connect|disconnect` and
    `repos list|add|set|rm`: the git hosts a Run can be on, the accounts connected to each, and the repositories
    registered under a name; every token reads them, only the owner's changes them.
    `hosts add` takes a host's name or a URL copied from the browser (`--kind`, default `gitlab`); `integrations
    connect <host>` reads the token from `--token-file` (or `-`), never from an argument; `repos add` takes `owner/name` or a
    URL (`--name`, `--base`, `--connection`, `--ssh-url` with `--ssh-host-key-file`); `repos set <name>` changes the
    flags it is given and keeps the rest (an empty `--ssh-url` clones over HTTPS again). `git ssh-key` prints the public key nodes clone
    over SSH with (owner). `--repo` of `run` and `runs create` takes a registered name, `owner/name` or a URL.
  - `profiles list|show|versions|apply`, `providers list|apply` and `models list`; every token reads them, only the
    owner's applies a YAML file (the API's `PUT /profiles/{name}` and `PUT /providers/{name}`).
  - `runs create --chat <id>` and `run --chat <id>` choose the receiving chat (otherwise the API routes the Run as
    Run routing says) and `runs create` prints its `routed_by`; `runs adopt <run> [--chat <id>]` is the owner's
    command to assign existing work. `repos list` names each registered repository's Bot (issue #1334).
  - `runs wait <run>` is optional observation. It returns when a Task of the Run ended or was blocked, a question reached the coordinator, an
    escalation came or the Run ended, with the cursor for the next wait and the next commands (`questions show`,
    `tasks show`, `runs finish` once every Task ended); it sends one request per 50 s while nothing happens.
  - `tasks list` prints the Tasks in flight (`GET /tasks`), a line a Task with what its worker does now or its
    result. `tasks transcript <task>` prints the latest attempt's transcript, a line an item (`--after`,
    `--json` for one item a line); `--follow` keeps printing until the worker has ended and nothing more comes.
- `chat [message]` writes to pi and prints its replies and the tools it ran until it is idle (`--chat`, `--new`,
  `--text-file`). Without `--chat` it writes to the main chat of the Bot `--bot <id>` names, the main Bot's
  without it (`POST /chats/main`, which makes the main chat when the Bot has none; issue #471); `--new` starts a
  new chat, which becomes the Bot's main chat; `--bot` and `--new` are refused with `--chat` (issue #616); without
  a message it shows the chat, and a Bot with no main chat shows none and makes none; the message `/new` is
  `--new`. `chats` lists them, one Bot's with `--bot`, the next page with `--offset`; `chats main <chat>` makes a
  chat its Bot's main chat (owner; issue #923). `runs create` sends a chat only
  with `--chat`: without it, pi's own token names its chat (issue #1334); the API refuses another chat with
  pi's own token (issue #260).
- The coordinator skill (`internal/controlplane/clientcli/skills`, after Orca's
  [decision](docs/decisions/2026-11-09-coordinator-cli-and-skill.md)): `skills get hypomnema-coordinator` prints
  the guide compiled into the binary, `--reference <name>` one reference (`recovery`, `investigate`, `review`).
  The guide names no runtime and no vendor ([research](docs/research/2026-11-10-coordinator-routing-and-capabilities.md),
  issue #155): a profile is chosen by its description, which the owner writes, and by the purpose (issue #666):
  a change goes to one worker that reads and then changes in the same Task, and a reading Task is for an answer
  the owner or the coordinator needs, not a step before an edit (omp's "Prefer one agent to investigate + edit"
  and "lone subagent lossy handoff", Coder's subagent catalog); a question that changes nothing goes to a profile
  that reads and reports; a Task that needs an earlier one's findings gets that Task's report pasted word for word
  under a heading naming its id (pi's chain passes the previous output whole); more work on a succeeded Task is a
  follow-up to its worker, not a new Task. The `planner` researches in one session; the `reviewer` checks plans
  before owner approval and `broad` or `narrow` changes from another vendor. A `quick` change needs green CI only.
  A first PR review receives the pull request and spec, not the report or transcript; an owner's acceptance
  condition goes into the spec word for word, as one line, never restated as a property to hunt, and the spec does
  not restate the reviewer's rules, which the `reviewer` profile holds (issue #1051, after pstack's `worker.md:4`).
  An `incorrect` verdict with no finding that blocks by those rules is handled as `blocked`: never a pass nor a
  fix round, one new review once its cause is gone, then the owner told (orchestrate's `handoffs.md:137`). From round 2 a review checks the earlier findings and `git diff <reviewed_sha>..<head>` only, at
  effort `medium`, and the whole change again only for new behavior, a redesign or a large new diff; a head whose
  only change is a clean merge of the base, a `make migration-fix` rename or wording needs green CI only (pstack's
  `autopilot-full.md:5,14` for wording; the clean merge without a verifier and the rename are the choice of
  issues #952 and #1051, not pstack's). Before a review,
  a red check gets one rerun of its failed jobs, noted in the report; one green on the rerun, or failing outside
  the diff and also red on the base, is a flake: the review goes on, and the author opens an issue, with no fix
  in the pull request (pstack's `babysit.md:8`). A bug fix's spec asks for the failing test committed before the fix
  (pstack's `bug-fix.md:11`), and a failed Task's offered retry fits its cause: a smaller scope for time or memory,
  another runtime the owner names for a tool or model error, never a third identical attempt (orchestrate's
  `handoffs.md:61-67`). Findings that make a change
  incorrect are sent to the change's worker as a
  follow-up without asking the owner (issue #871; owner, 2026-11-18), and the next round's review is given the earlier review's findings, the
  author's answer and what is still disputed, word for word, and says of each finding whether it is fixed, open
  or disputed (issue #686, after t3code's "brief, findings, objections" for a re-check,
  `orchestrationInstructions.ts:11`; Polly keeps the first round blind), three rounds at most, after which the pull request is left open
  and the owner told the verdict and findings, without adding a Task. Once an important GitHub pull request's
  author Task succeeds, the coordinator requests a CodeRabbit review through `gh api` at most once an hour
  across the owner's repositories (#1339). The service proxy sends this REST comment with the GitHub Connection
  token and the owner's standing approval. The coordinator waits for a completed review on the head before
  dispatching the reviewer, except on a CodeRabbit rate limit or its own hourly limit. A failed or cancelled
  review gets one retry under the same limit. A fix head gets an incremental request only if a Critical or Major
  finding was fixed. The reviewer answers findings against the head. CodeRabbit is never a merge condition.
  The model is the profile's unless the owner names one, and a profile or model that cannot be served is
  reported, not replaced. The skill's files hold no source comments, since a coordinator turn reads them whole;
  each rule's source is in `docs/role-routing.md` (issue #1051).
  A worker that turned auto-merge on finishes without waiting for CI, and the control plane follows its pull
  request (issue #1053, `orchestration/pullrequests.go`, after pstack's watcher, `shipping.md:8-9` and
  `scripts/watch-pr/policy.ts:59-140`). It finds the pull request by the Task's branch at the host, not by the
  worker's summary (issue #1168, after Coder's gitsync, `coderd/x/gitsync/gitsync.go:282-343`; Orca, t3code and
  Hermes also find one by its head branch): for each succeeded, non-review Task of an open Run with a repository,
  by its last Dispatch, it reads the pull request found before, else the one the Dispatch's `pull_request`
  evidence names in the Run's repository, kept only when its head branch is the Task's push branch, else the
  branch's open pull request (`githost.FindRequest`; on GitHub `GET /repos/:owner/:repo/pulls?head=owner:branch&
  state=open`, as Coder's `ResolveBranchPullRequest`, `coderd/externalauth/gitprovider/github.go:207-225`; on
  GitLab `merge_requests?source_branch=`). What it found is kept in `pull_request_lookups` (by Dispatch: `url`,
  `since`), as Coder keeps the URL, so a pull request that merged and left its branch's open list is still read.
  A branch without one is looked up every 15 s for 2 minutes from its first lookup, then dropped (Coder's
  `NoPRBackoff` and `NoPRRetryWindow`, `coderd/x/gitsync/worker.go:38-53`); a pull request found is read once a
  minute (`followPullRequests`, pstack's 60 s, `cli.ts:110`). Each read is at its host with the token of its
  repository's Connection, by the Connection's route (`githost.ReadRequest`): on GitHub one GraphQL query for its
  state, `mergeable`, head, `headRefName`, `autoMergeRequest` and the status check rollup of its last commit with
  `isRequired`, a check counted by its newest run and failed in gh's fail and cancel buckets (cli/cli
  `api/query_builder.go:279-310`, `pkg/cmd/pr/checks/aggregate.go:38-120`); on GitLab the merge request's state,
  `has_conflicts`, `sha`, `source_branch`, `merge_when_pipeline_succeeds` and head pipeline. With auto-merge
  armed, a conflict, before a failed required check (pstack's `babysit.md:8`), sends the worker a follow-up on
  its succeeded Task, asked by the coordinator, to fix it, push, turn auto-merge on again and finish; without it
  (a review comes first, the owner merges) nothing is sent. Merged, closed, and a follow-up sent or refused each
  write one `escalation` event of kind `pull_request` on that Dispatch (`state`, `pull_request`, `head`,
  `reason`, `follow_up` or `follow_up_refused`; a merge also `base` and `merge_commit`, which the CI on the base
  after it is matched with, issue #1780), which wakes the Run's chat and marks the report settled; a
  follow-up's new Dispatch reports again. The follow-up and its escalation are written in one transaction, which
  first reads again that the Run is open, the Task succeeded, its last Dispatch is the one read and the report is
  not settled; GitHub's checks are read page by page, 100 a page, as gh does (`pkg/cmd/pr/checks/checks.go:257-300`).
  A repository without a token is not read: its Dispatch's worker, given no token, used the node's login and was
  told to wait for the required checks itself, as before #1053, and when its evidence names a pull request the
  pass writes one escalation in state `unfollowed` for it (review round 2, the coordinator's choice). The
  coordinator keeps the Run open until that wake says the pull request merged, was closed or is not followed.
  A reviewer-profile Task identifies its PR or MR from its result or evidence before falling back to the target
  in the spec. The result summary reports the verdict, mergeability, merge state and required checks (issue #869).
  A head gets one verdict (issue #953, after pstack's "a verdict covers a patch",
  `skills/poteto-mode/playbooks/shipping.md:7`, and its dropping of a result that does not record its SHAs,
  `skills/swarm/SKILL.md:37`): when a reviewer-profile Task succeeds with a `Verdict:` of `correct`, `incorrect`
  or `blocked` and a `Head:` naming a commit (7 to 40 hex digits), the control plane keeps the pull request, head
  and verdict in `review_verdicts` (a later follow-up on that Task at the same head replaces it); a summary without
  both records nothing. Creating a reviewer-profile Task whose spec names a pull request and a `Head:` that already
  has a `correct` or `incorrect` verdict, from a Task of any Run, is refused (409) with that Task and verdict; two
  SHAs name one commit when one is a prefix of the other, as git resolves an abbreviation. A `blocked` verdict
  does not count, so a blocked review may run again. A new review of a pull request that has a verdict gets a
  `## Reviewed head` section appended to its spec, naming the Task, verdict and head of the latest one and asking
  for that verdict's findings and `git diff <reviewed_sha>..<head>`. A spec without `Head:` is not refused.
  Verdicts given before the migration that adds `review_verdicts` are not recorded.
  The control plane posts a commit status `review` on the head a verdict covers (issue #1279,
  `orchestration/reviewstatus.go`, after claude-code-action's `agent-approval-check`, a commit status on the head
  made a required check): `success` for `correct` ("correct: reviewed by Task <id>"), `failure` for `incorrect` or
  `blocked`, its description the verdict and the review's first finding (its `Findings:` field, else the first
  line under a Findings heading, else its first line of prose), cut to 140 characters, linking the Task on the
  Team page under `HYPOMNEMA_PUBLIC_URL`. A `quick` Task's pull request, which needs no worker review, gets
  `success` "no review needed: quick Task <id>" on each of its heads: the Task is kept in `no_review_requests`
  (repository, branch, the pull request its evidence names) when it succeeds, whatever becomes of its Run, and each
  pass finds its pull request by that branch (`githost.FindRequest`, as the follower) and queues its open head,
  only when the quick Task itself is the Task whose Dispatch last reported publishing that head (`dispatch_effects`
  `git_push`, from `publish_branch`), so a narrow or broad Task that continues it, or is reopened on it, makes the
  heads it pushes need their review, and a Task canceled before it pushed changes nothing. A head without that
  record (on GitLab, where `publish_branch` does not run, or a push the node did not report) gets no automatic
  status: it fails closed and is posted by hand ([CI runbook](docs/ci.md)). A queued status is dropped as
  `superseded` when its head is no longer the quick Task's. It is followed until it is merged or closed, its head is
  not the quick Task's, or a day passed. A branch without a pull request yet is
  looked up every pass for 10 minutes, then every 15 minutes. The migration keeps the quick Tasks that succeeded
  before it, with the pull request the follower found. Each status is queued in `review_statuses` (pull request,
  full head SHA, Task, reason) in the transaction that learns it, a later
  verdict on the same head replacing it; a verdict naming an abbreviated head is not queued, since a prefix may
  name a newer commit too. Once a minute, after the reads, the follower reads each queued one's pull request with
  its repository's Connection token (found by branch with the GitHub App's token where the App covers it; the App
  only reads statuses) and posts it on that head when it is exactly the pull request's head
  (`githost.PostStatus`; on GitHub `POST /repos/:owner/:repo/statuses/:sha`, on GitLab `POST /projects/:id/statuses/:sha`). A pull request no longer
  open, a head that moved, a repository without a token and a status still unposted after a day are dropped
  with that outcome; a failed post is tried again next minute. A status is of one commit, so a new head has none
  until it is reviewed. The migration that adds the table queues each pull request's latest verdict, so the
  open ones get theirs on the first pass. Pull requests no Task made get nothing ([CI runbook](docs/ci.md)).
  A review that ends with no unfinished Task enriches the ordinary `task.status` wake, once, and the open Run's
  `review_stall` projects that event until work is added, resumed or the Run ends. The third completed round on
  the same PR ending incorrect shows as waiting for the owner on the
  Run card and opens one report per Run and head in the owner's Inbox (issue #1331). Its body carries the review verbatim.
  The coordinator posts its recommendation with `inbox_comment`. An owner comment on the open report wakes the
  Run's coordinator chat. New or resumed work, a merge of the reported request, or the Run ending closes the report
  while it is assigned to the owner. The report is informational. The coordinator checks the current
  GitHub state before acting on the snapshot. A superseded GitHub PR is reconciled by the coordinator
  with `gh reconcile-replacement`: both GitHub heads must match the branch and commit of a push recorded for a
  Dispatch of that Run in its repository, not a fork. The worker requests `publish_branch`; the node pushes the
  Task's branch to its push branch (its own, or the one it continues, issue #690), never forced; a push the host
  refuses because the branch moved tells the worker to fetch that branch, merge `FETCH_HEAD`, and publish again.
  It queues an authenticated `published_head` report only for a Git-accepted update, and the control
  plane records it in the Dispatch's effects. A no-op push, local ref or Task result is not evidence. Both PRs
  must share a closing issue. Visible closing keywords in Markdown also
  work when GitHub supplies no closing links. It comments and closes through the existing GitHub tool
  proxy and its approvals, without deleting a branch.
  `skills install` writes the stub
  `SKILL.md` to `~/.claude/skills` and `~/.agents/skills`, replacing a copy only when it matches a released stub
  (otherwise only with `--force`, keeping a backup). It is the only stub; the pdf, slides and pages folders are
  not installed in `~/.agents/skills`, since the skills store places them (issues #492, #536). `setup-coordinator.sh`, which each update runs, runs it. Tests check that every command in the skill parses and that the
  stub and guide share their frontmatter.
- The pdf skill (`internal/controlplane/clientcli/skills/pdf`, issue #458) is built in as a whole folder (until
  issue #492 installed as described here; since then published into the skills store, above): Hermes's
  `skills/productivity/pdf` at `022a14437b2d` (MIT, its `LICENSE` in the folder, the notice in
  `third_party/hermes-agent/NOTICE`), adapted to the Bots' box: `python` is the documents environment (above), the
  scripts are named where the skill is installed (`~/.agents/skills/pdf/scripts`), and OCR, nano-pdf editing and
  Hermes's tests are left out. A skill without a `guide.md` is such a folder. Until issue #536 `skills install`
  copied a folder skill not in the store into `~/.agents/skills`; since every one is in the store it installs none.
- The pages skill (`internal/controlplane/clientcli/skills/pages`, issue #423) is built in the same way, and since
  issue #536 reaches every agent kind through the skills store (above), naming the Superset tools:
  OpenMausBot's `skills/data-dashboards` at `a6cd67c78610` (Apache-2.0, its `LICENSE` in the folder, the notice in
  `third_party/openmausbot/NOTICE`), for dashboards and any other page an agent shows with the `show_artifact`
  tool. Since issue #729 it also teaches how a dashboard should look and how to check its numbers: the build steps,
  rules and critique order of dashboard-design-skill at `463b8fd` (MIT, its `LICENSE` in `references/`, the notice
  in `third_party/dashboard-design-skill/NOTICE`) and chart choice from Anthropic's knowledge-work-plugins `data`
  plugin at `e91a134` (Apache-2.0, `third_party/knowledge-work-plugins/NOTICE`), with their references
  (`perception`, `layout`, `tokens`, `components`, `snippets`, `qa`) cut to a plain HTML page in `references/`
  beside `SKILL.md`. The main view has no sentences; a report may end with one notes section (owner, 2026-11-17).
  Its `dashboard.html` template is self-contained: its colours are tokens with light and dark values, it has a KPI
  row with deltas against the period before, one tooltip, loading, empty and error states, and a `check()` that
  compares the tiles with the sums of their charts and tables and sets `data-check` on `<html>`; its charts are SVG
  its own script draws, its sums are computed in the script, and its data is a Superset chart's JSON (`{columns, rows}`) embedded in the page or in `data.json`
  beside a folder page; it loads no library, font or file from another host and uses no storage, so it runs in the
  artifact's locked frame (a Playwright test in `web/tests/server.spec.ts` shows it there, under the control plane's
  own headers, with no refusal).
  OpenMausBot's `show_html`/`publish_page`, its Data tools, DuckDB-WASM, ECharts and its `jsx` pages are not kept;
  a page kept current is a folder page a Routine's script shows again with `hypomnema artifact show --id`.
- The slides skill (`internal/controlplane/clientcli/skills/slides`, issue #479) is built in the same way, and since
  issue #536 reaches every agent kind through the skills store (above):
  zarazhangrui/frontend-slides at `9906a34d640d` (MIT, its `LICENSE` in the folder, the notice in
  `third_party/frontend-slides/NOTICE`), for slide decks; dashboards and single pages are not its. A deck is one
  self-contained HTML page on a fixed 1920×1080 stage scaled to the frame, shown with the `show_artifact` tool
  (one HTML file, or a folder whose images are in `assets/` beside `index.html`) and revised with its id. Adapted
  to the artifact frame: fonts are system font stacks (Modern Font Stacks, CC0) in place of Fontshare and Google
  Fonts, nothing loads from the network, and there is no inline editing or `localStorage`;
  `scripts/extract-pptx.py` turns a `.pptx` into text and images with the documents environment's python-pptx
  (on a worker, the `pdf` skill's venv).
  Vercel deploy, PDF export (Playwright downloads Chromium), the Claude Code plugin and the bold template pack (its
  fonts and charts come from the network) are left out.

Node (`internal/node`):
- `init` writes `~/.hypomnema-node/config.json` (mode 0600, directory 0700) with the control plane's URL, the token
  read from a file, and the worktree root. An `accounts` key, where a node kept the paths of Claude token files
  until issue #381, is ignored when the file is read and dropped when it is written.
- At connect the node finds `claude`, `codex`, `omp` and `opencode` and reads their `--version`: its own copy of
  one (below), else a copy an older node installed for the version the control plane names, else the one on its
  PATH. Once it has a copy of its own it never goes back to the PATH (issue #919): a copy of its own that is not
  whole leaves that CLI unavailable.
- Since issue #107 the control plane tells every node to have omp and opencode, as it
  tells it an Integration's tools (`agenttool.Runtimes`): omp 18.18.6 from its GitHub release (one binary per
  system), opencode 2.2.7 from npm's `@opencode/cli-<os>-<arch>` (linux x64: the baseline build, which needs no
  AVX2, as opencode's own installer picks on such a CPU), each pinned by SHA-256 and size and installed under
  `tools/<name>/<version>/`. Once they are installed the node finds its runtimes again and says them in a heartbeat;
  the control plane records them as at hello. A release file that is no archive is the command itself; a release
  file may be up to 512 MB (omp's is 286 MB), or the size the control plane names with it. An older node is not
  told: it would fetch omp every 5 minutes and fail.
- The node keeps its own copies of the four agent CLIs, Claude Code, Codex, omp and opencode, not pi
  (`internal/node/agentcli`, issue #919, after Orca's managed runtimes and OpenMausBot's engine updates). A tool the
  control plane names with one of their names is installed by it, not as an Integration's tool: into
  `tools/<name>/.download-*/`, checked there, then renamed whole to `tools/<name>/<version>/`. The checks are the
  release file's SHA-256, or the SHA-512 npm gives (`Tool.SHA512`); the command and, for Codex's whole package
  (`Tool.Whole`, the `.tar.gz` unpacked as the version's folder, the command at `bin/codex`), the files it needs
  beside it (`Tool.Requires`); `--version` naming the version as a word of its first line; and for omp and opencode
  ACP's `initialize` answered with a protocol version. Each runs in a throwaway home with a clean environment, no
  account and no model. A receipt, `.install-complete.json`, is written before the rename, with the size of each
  checked file: a folder without a whole one is never used. A copy an older node installed for the same version is
  taken over in place when its command was the release file itself (omp) and passes the same checks, hashed again;
  one unpacked from an archive (opencode) is fetched again and published in its place, the old folder moved to
  `.replaced-*` until nothing uses it. A `.replaced-*` folder whose version's own place is empty is the copy that
  worked, left by a stop between the two renames: the node puts it back at its start (`agentcli.Recover`, before
  it finds its CLIs), and an install and the cleanup do too; the cleanup never removes one. `tools/<name>/.agentcli.json` keeps the current version, which new Dispatches start, the previous one, and
  the tries of the release named last. A release that fails is tried at most 3 times, an hour and then two hours
  apart; a whole file with another checksum, a wrong `--version`, a CLI that exits on it or refuses `initialize`
  ends the tries at once; a person's retry (`Tool.Retry`) or another release starts them again; a try the node's
  stop cut short is not counted. An install starts only with room for the release file, and three times more for an
  archive, above the disk floor; waiting for disk is not a try, also after an older node's copy failed its checks
  (taking it over needs no room and is still tried). Meanwhile the node keeps the version it had, and
  its heartbeat's `tools` say it: `version` is the version in use, `wanted` the one named, with `error`, `tries` and
  `retry_at`. A new current version reaches the runtimes without a restart (`SetCLI`, `SetPaths`), so the next
  Dispatch, a follow-up included, starts it while a running worker keeps the folder it started from; `runtimes`
  mark the node's own copies `managed`. After each install the node removes a CLI's other version folders and
  leftover downloads, keeping the current and previous versions, any a held Dispatch's `run/<id>/spec.json` names,
  any a process uses (its command line, environment, working folder, open files or executable, from `/proc`;
  nothing on a system without it), and the folder of the bubblewrap the workers' temp isolation found; it removes
  through `diskguard.RemoveManagedTree`, never through a link, and before the node has a copy of its own only
  leftover downloads. A worker of the node's own copy runs with the vendor's updater off: `DISABLE_AUTOUPDATER=1`
  for Claude Code, `-c check_for_update_on_startup=false` for Codex, `OPENCODE_DISABLE_AUTOUPDATE=true` for
  opencode; omp updates itself only in its interactive mode and leaves alone a copy whose root holds
  `manager.json`, which the node writes in `tools/omp/`. A person's CLI keeps its updater. The node says
  `managed_clis` at hello. What the control plane names it is the fleet's choice (below).
- The fleet's agent CLIs (`internal/controlplane/agentclis`, issue #919, PR 2; after Orca's
  `managed-runtime-latest-release.ts`, `github-latest-release.ts` and its Claude, Codex, omp and Grok runtimes).
  Once an hour (checked every 5 minutes against `agent_clis.looked_at`, so also across a restart) the control plane
  looks up each CLI's latest stable release, each in a minute at most: Claude Code's `latest` channel and its
  `manifest.json` (SHA-256 and size of the glibc builds); Codex's GitHub release `rust-vX.Y.Z`, its whole
  `codex-package-<target>.tar.gz` (Linux: the musl build), checked against `codex-package_SHA256SUMS`, with
  `bin/codex-code-mode-host`, `codex-path/rg` and on Linux `codex-resources/bwrap` required beside `bin/codex`;
  omp's GitHub release `vX.Y.Z` and `SHA256SUMS.txt`; opencode's `@opencode/cli` `latest` on npm and each
  system's `@opencode/cli-<target>` package, its `dist.integrity` SHA-512 as hex and the tarball's size from a
  HEAD, else from a ranged GET's `Content-Range` (npm answers a HEAD without a length; Orca's
  `runtime-download-size.ts`). A tag or version that is not `X.Y.Z`, a GitHub draft or prerelease, a missing checksum or one that disagrees
  with GitHub's own asset digest fails the lookup. A failed or slow lookup keeps the last good release and records
  why (`agent_clis.lookup_error`). Each release found is kept in `agent_cli_releases` with its files by system, and
  this release's own pins of omp and opencode are kept there at start. Nodes are told, at hello and in each
  heartbeat's answer: a node that did not say `managed_clis`, this release's pins only (omp, opencode), always;
  while the fleet's switch (`agent_cli_fleet.enabled`) is off, which it is after the migration, the same for every
  node, so merging or releasing this changes no CLI on a node; once the owner turns it on, a node that keeps its own
  copies is told each CLI's fixed version, else its latest release, else the pin (Claude Code and Codex: nothing,
  and the node keeps what it has), with `Tool.Retry` the count of a person's retries, which only grows: a node that keeps its own copies
  is told it with the pins while off too, so turning updates off never lowers it for the release a CLI was held at
  (#1591). While off, the fleet's view names the pins with no download sizes. A version
  a node that keeps its own copies says it uses (its heartbeat's `tools[].version`) is marked used
  (`agent_cli_releases.passed_at`), and only such a version may be fixed: new Dispatches then go back to it, even
  when older, and lookups do not move it; Automatic follows the latest again. The heartbeat's `wanted`, `tries`
  and `retry_at`, and the runtimes' `managed`, are kept with the node (`GET /nodes`). The owner reads and sets
  this in the client API (`GET`/`PUT /agent-clis`, `PUT /agent-clis/{name}`, `POST /agent-clis/{name}/retry`;
  owner only), on the Machines page's "Agent CLIs" section, which asks before turning it on and names the versions,
  with a machine's failed update in its "Updates" row, and on the server with `hypomnema nodes clis [on|off | fix
  <cli> <version>|automatic | retry <cli>]`.
- Every runtime's workers have one lifecycle (`internal/node/runner`, issue #392, after Omnara's one map of
  processes and Orca's session host with a dialect per agent): a `Supervisor` with one map of jobs keeps the shim,
  the journal and its offset, the bridge, stop and release, and each CLI supplies a `Runtime` (`ClaudeRuntime`,
  `CodexRuntime`, `ACPRuntime`): its checks and homes, argv, environment and configuration, how it reads a journal
  line, its interrupt, and its outcome. The daemon's registry of runtimes by key fails at startup on a key named
  twice or a known runtime with none. A Dispatch is started and adopted with the Runtime of its offer's runtime
  (an offer that names none is refused); a stop, a release, an answer and a question's id go to the Supervisor, which holds
  the Dispatch's job. A stop sends the runtime's interrupt and closes the worker's input, and kills a worker still
  alive after 30 s; one with no interrupt (Codex) is killed at once (Omnigent's uniform stop). A release cancels the
  job's journal reader and waits for it to return, so nothing of the Dispatch is reported after it (Omnara's output
  watch), then kills the shim by its PID file and removes `run/<dispatch>`, also when no job is in memory.
- Adopting a worker (issue #403): the journal's offset and the turn's state after it (`Turn.State`: the CLI's
  session, its result or failure, the usage) are one checkpoint, `run/<dispatch>/offset`, renamed into place after
  each read. A new daemon hands the state
  to `Runtime.Adopted`, so an adopted ACP worker cancels its own session on a stop and a worker that exits after
  the restart is reported with its outcome, not as exited (Orca records the provider's session id on its persisted
  record; Omnara keeps a process's state in its store, not in its output). A run directory with no PID file is
  given 10 s for the shim to write one, as a start is, and then ends as `start_failed` ("the shim did not start";
  Omnara fails a process whose execution was never committed).
- A Codex worker (`internal/node/codex`; [research](docs/research/2026-11-10-codex-responses-passthrough.md)) has
  no login on the node: its model comes from the control plane's gateway under the offer's key. A Codex turn is one
  process under a shim: `codex exec --json --skip-git-repo-check --ignore-user-config
  --dangerously-bypass-approvals-and-sandbox`, with `-c` overrides that name the gateway (`<control plane>/v1`,
  `wire_api = "responses"`, `supports_standalone_web_search = true` so that Codex offers its `web.run` search, which
  the gateway answers on `/v1/alpha/search` (codex-rs `ext/web-search/src/extension.rs`; OpenClaw sets it the same
  way), the key read from the environment variable `HYPOMNEMA_MODEL_KEY`) and the tools server
  (`ask`, `finish`), the model and the effort, and the prompt on standard input. It starts no subagent and has no
  plugins or apps (`agents.enabled`, `features.multi_agent`, `features.multi_agent_v2`, `features.plugins`,
  `features.apps` false, as OpenClaw's bounded turns and t3code's `codex exec`), and is told the model's window
  (`model_context_window`) when the offer carries it; for a model it does not know Codex assumes 272,000 tokens
  (issue #1019). `CODEX_HOME` is
  `conversations/<conversation>/codex` under the node's home, so a follow-up Dispatch continues with
  `exec resume <thread id>`. The thread id of `thread.started` is the session; the outcome is `finish`'s report,
  or else what `turn.failed` said; a failure whose text says the prompt did not fit the context window
  (`internal/shared/contextwindow`, omp's providers' overflow phrases) is reported as one, and the next Dispatch
  starts a new thread (issue #1052). A stop kills the process.
- omp and opencode workers (`internal/node/acp`; [research](docs/research/2026-11-10-acp-omp-opencode.md)) share one
  runtime that speaks the Agent Client Protocol, and their model comes from the gateway too. Each is an entry of a
  table: the command (`omp acp`, `opencode acp`) and the configuration written under
  `conversations/<conversation>/<runtime>` before a turn, which names the gateway with the key as an environment
  variable's name (omp: `models.yml` and `config.yml` in its agent directory; opencode: a configuration file of its
  own, away from the user's and the project's); the part that names the gateway is `internal/shared/agentconfig`'s,
  which writes the Connect a tool page's files too (issue #907). Each CLI's own web and image tools are off, so that the worker has
  the control plane's (issues #354, #492): omp's `web_search.enabled: false` and `generate_image.enabled: false`;
  opencode's `websearch`, `webfetch` and `experimental_image_generate` denied in its `permissions`, which takes them
  out of its tools. Neither is given an image model. The model's context window and largest output are the
  offer's when it carries them (issue #1019), else `agentconfig`'s defaults (128000, 16384). Each keeps its own default for MCP tools (owner, 2026-11-21,
  issue #1015; [research](docs/research/2026-11-21-code-mode.md)): opencode's code mode, its `execute` tool
  calling the tools server's tools from code, and omp's `tools.xdev`, the rarely used ones reached as `xd://`
  devices; until then `execute` was denied and `xdev` off, which made them plain tools. A turn is `initialize`, `session/new` with the tools server as an
  MCP server (or `session/resume`, else `session/load`, for a follow-up; a session that is gone starts anew),
  `session/prompt`, then the agent's input is closed. The messages are written to the shim and read from its
  journal, so a turn survives the daemon; no ACP library holds the connection. A permission request is answered
  with the option that allows. Tried on 2026-11-10 on stc-hy-app with omp 18.18.6 and opencode 2.2.7, one turn each
  against the gateway, driven by a script that sends the runner's messages with the files the runner writes: both
  made a file and called `finish` as a plain tool, and neither asked for permission. The runner then ran a Task of
  each to its end there (node v0.6.0, profiles `omp-worker` and `opencode-worker`). A follow-up that resumes a
  session has not been tried with the real CLIs. The two CLIs were installed there by hand then; the control plane installs them on
  every node since issue #107 (above).
- The daemon (`internal/node/daemon`) says hello claiming the Dispatches it holds, listing every one it holds, and
  applies each disposition, then
  holds the socket:
  - heartbeats every 10 s (or as the control plane says), a WebSocket ping every 20 s;
  - reconnects with backoff from 1 s to 30 s with jitter, and stops if the token is refused.
- It records an offer and queues its accept in one transaction, and starts the worker only once the accept is
  acknowledged. It renews each running Dispatch's lease every 30 s and passes stops and answers to its Runner.
- Durable reports (accept, started, question, answer acknowledged, the final report, reattach) wait in a local SQLite
  outbox (`internal/node/statedb`) and are resent in order after every reconnect, ahead of new reports, until
  acknowledged; heartbeats are not resent. What a worker did after it started (a question, an effect, its end)
  waits in the outbox, unsent, while its Dispatch's start report is unacknowledged, as Omnara's outbox blocks a
  process's later reports behind an unsettled one; it is sent once the start is settled.
- A final report carries the epoch the node holds as the worker ends, read in the transaction that queues it. A
  reattach answered after the worker ended records the new epoch, keeps the Dispatch ended, and queues its final
  report again at that epoch, in one transaction, so it is not refused as stale (issue #1497).
- The node records the process reference and queues the start report in one transaction, and marks the row
  (`start_queued`); a node before issue #1444 wrote the reference alone first, so such a row has its start reported
  again. An adopted worker without the mark reports its CLI's start when it reads it, or, if the journal checkpoint
  is already past it, before its first question or its end; a start that cannot be queued stops the worker, which
  ends `start_failed` with that reason. A worker this daemon started whose start report could not be queued says
  its start again before its result; if it still cannot, it ends `start_failed` with that reason rather than with a
  result the control plane refuses while the Dispatch is `starting` (issue #1547).
- Claude Code workers (`internal/node/claude`) run under a shim (`internal/node/shim`), as every worker:
  - The daemon starts `hypomnema-node shim --dir run/<dispatch>` in its own session. The shim runs `claude -p` with
    bidirectional stream-JSON and host permission prompts (`--resume` when the Conversation continues, `--model`
    and `--effort` when set).
  - The worker gets a clean environment: PATH (with `$HOME/.local/bin` first, below), HOME and the locale, and runs only through the model gateway (issue
    #381; [research](docs/research/2026-11-14-claude-code-workers-through-the-gateway.md),
    [decision](docs/decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md)). It gets no subscription token: an offer that names an account fails to start, saying so.
    `ANTHROPIC_BASE_URL` is the control plane's address, `ANTHROPIC_AUTH_TOKEN` the Dispatch's
    key, `CLAUDE_CODE_PROMPT_CACHE_TTL=1h` asks for the one-hour cache for the main conversation (subagents keep
    five minutes), and `ANTHROPIC_DEFAULT_OPUS|SONNET|HAIKU_MODEL` are the Dispatch's model, the only one its key
    may use; `CLAUDE_CODE_AUTO_COMPACT_WINDOW` is the model's window when the offer carries it (issue #1019, as
    t3code and OpenClaw); its `CLAUDE_CONFIG_DIR` is `accounts/gateway/claude`. The spec holding them is deleted once the worker runs. Claude Code's own auto-memory is off
    (`CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`, as OpenMausBot's bots): it is kept per working folder, a worker's is a new
    worktree per Task, and the agent's memory is the control plane's (issue #21). Its git instructions and status
    snapshot are off (`CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1`, issue #1019, as OpenClaw): the snapshot is rebuilt
    when a session resumes and would rewrite the cached prefix of each follow-up.
  - The shim appends each line of the worker's stdout to a journal with an fsync, writes what arrives on its unix
    socket to the worker's stdin, and writes `exit.json` when the worker exits. The worker writes to a pipe the shim made,
    and the shim copies it to the journal apart from waiting for the worker, so a process the worker left holding
    the pipe (one that called `setsid` or double-forked) cannot hide the exit, and a slow sync of the journal loses
    no line (issue #1705, D1; t3code #21299). After the exit it reads the scope's kills for memory, kills what is
    left of the worker's tree and reaps it until the kernel says it has no child left (ECHILD; on Linux, where it
    is the tree's subreaper, as OpenClaw's drain), copies the rest of the pipe until it ends or for 1 s at most (the
    bound Gitea act_runner's `WaitDelay` puts on a held pipe), then what the pipe holds at that moment, which keeps
    all the worker wrote however a process outside the tree goes on writing, syncs the journal, and only then renames
    `exit.json`, whose `reaped` says the drain reached ECHILD: a diagnostic, not a
    proof, as a process that left the tree another way is not seen. A stop's record waits for the same drain.
    The Supervisor reads the journal from a
    saved offset, so a new daemon adopts a running worker and handles no line twice. A stop sends an interrupt
    and closes stdin. If the worker is still alive after 30 s, the Supervisor asks the shim to kill it over the
    Dispatch's private socket, not by a recorded PID. A stop first revokes a launch the shim has not claimed; a
    shim that does not answer is killed with its process group only if its recorded identity still matches (the
    temp-directory item below). The exit record that stop writes is confirmed only on proof that the worker ended
    (the joint design for issues #1546 and #1548): no PID was recorded (the shim records it before it may claim its
    launch), the shim was recorded in another boot, or, on a node whose workers run in scopes, the shim, its group
    and its session are gone and the Dispatch's scope holds no live process over its subtree (`cgroup.events`
    `populated 0`, the scope gone, or only an adopted worker's holder left). The scope taken is the one the shim
    recorded in its identity when it was its Dispatch's own (`memlimit.OwnScope`), or an adopted worker's holder's.
    On a node without scopes only the first two prove it (the owner's strict rule, 2026-12-02). Otherwise the record
    is unconfirmed, and a later stop goes on past it, replacing it through a temporary file of its own once proved.
    The Supervisor reports a worker's end only from a confirmed record: an unconfirmed one reports nothing and the
    reader keeps the Dispatch, so no other worker starts for it, until a confirmed record replaces it or the worker
    is released. A shim found dead is stopped once and its record read, never a made-up exit; a start that fails
    after its shim launched stops it and hands it to the reader, which reports the failure (or the stop, for a start
    a stop canceled) once confirmed. Each stop the control plane asks again (each lease renewal's `StopRequested`)
    retries the kill of a worker whose end is unconfirmed; when that still proves nothing, the node reads the scope's
    kills for memory and writes `cgroup.kill` of the Dispatch's verified scope (found by its unit's name with
    `systemctl --user show` and checked as its own, or an adopted worker's holder's scope, as t3code's
    `AgentScope.kill` and Nomad's process wrangler), and tries once more. Release, a hello's `release` and a reattach
    never kill a scope: a hello's `release` cancels a start still running and releases the worker without asking it
    to stop, and Release waits for a kill already being written and keeps any later one from starting. Without a verified scope the stop stays unconfirmed for the owner.
    The same kill serves two more cases (issue #1705, D2a and D2c). Once a worker's end is confirmed and reported, the
    node kills what is still left in the Dispatch's verified scope (a scope still populated after the exit, as t3code
    stops one; an adopted worker's holder's scope is left alone when only the holder is left in it over the whole
    subtree, for the cleanup below); the report does not wait for it (the owner's decision, 2026-12-02). A start that fails after its shim launched, by its own error or a stop
    the control plane asked, kills the verified scope before it stops the shim, as runc destroys what a failed start
    made; one a release or the daemon's shutdown canceled, at any point before a kill, kills none, not even once its
    revoked launch confirms its end (the daemon gives the cause with the cancel, and the worker keeps its start's
    context to read it at each kill). A stop that kills the scope proves it empty with the scope it found before the
    kill, as the kill takes an adopted worker's holder with it, and once confirmed it rewrites the record as
    `scope-emptied` if that scope is empty by then.
    Each kill first writes the run directory's `stopped.json` saying the scope was killed (the proof's kind and the
    boot id, through a temporary file and a rename; a kill whose record cannot be written is not made), reads the
    scope's kills for memory, kills, waits up to 2 s for the scope's subtree to read `populated 0` or for the scope
    to be gone, and only then rewrites the record as `scope-emptied`.
    The cleanup takes an ended Dispatch's worker for stopped only by the same proofs (issue #1705, D3; `shim.Proof`),
    read without writing or signaling: no `shim.pid` was ever written; the shim was recorded in another boot; or, on
    a node whose workers run in scopes, the shim's pid is dead, its group gone, no process started since it is in
    its session, and its verified scope holds nothing: the scope its identity recorded reads `populated 0` or is gone,
    or every `cgroup.procs` of an adopted worker's holder's scope, the root and each cgroup under it, lists only that
    holder, checked by pid and start time. Only a fresh start may use the scope its shim recorded at launch: Start
    marks its run directory (`launched`) before the shim runs, and an adoption removes that marker (which a full disk
    does not stop; a worker whose marker cannot be removed is not adopted) and writes `adopted` before it follows the
    worker. A run directory without the marker, an adopted worker's or one launched before the marker existed, proves
    its stop through its holder's scope, another boot, a never-written pid or a stop record, never through the launch
    scope the adoption reused (`memlimit.ScopeEmpty`, the one check of "only the holder" that the stops
    above use too). A `stopped.json` of another boot proves the stop; `scope-emptied` (or `holder-only`, below) stands
    for the scope's part when the shim, its group and its session are gone. On a node without scopes only another
    boot or a never-written `shim.pid` proves it (the owner's strict rule, 2026-12-02). On macOS, which has no boot
    ID, the shim's identity records the boot session UUID (`kern.bootsessionuuid`, fixed for a boot's life, unlike
    `kern.boottime`, which a clock step shifts) for this proof alone, or none when it cannot be read; the hello and a
    recorded kill still see no boot ID there, and a run directory an older shim recorded without it is kept. Every other Dispatch that
    started keeps its temp directory, blocks its worktree's removal and the pnpm prune until the machine reboots,
    with the reason "no memory scope: a stop cannot be proven (strict rule)"; the Go and golangci-lint trims still
    run. Neither `reaped` nor an adoption proves anything. An adopted worker's holder outlives its end (issue #1705,
    I4): the real cleanup that finds only the holder left first keeps that proof as `holder-only` in `stopped.json`,
    then stops the holder, then removes the temp directory; a record it cannot write stops nothing, and a node
    stopped between the record and the holder's stop is finished by the next real cleanup, which confirms from the
    record. A dry run writes and stops nothing, and says it would remove the directory. Release still stops the
    holder at once. A Dispatch kept so is in the cleanup's record as `stop-unproven: <why>`, for its temp directory,
    its worktree or the pnpm store's prune, and logged (`node.cleanup_kept`).
    Each worker's environment carries its Dispatch's tag, `HYPOMNEMA_DISPATCH_ID=<dispatch id>`, set in the worker's
    spec only, once, in place of any the node's or a git host's environment had (issue #1705, D4; GitHub's runner
    `JobExtension.cs:589-593`, Gitea act_runner `host_environment.go:269-274`, omp `session-processes.ts:4-15`). The
    shim, the holder, the daemon's background commands (`nodeexec`), its terminals and the emulator do not carry it.
    The tag works one way only: whatever else proves a stop, a live process whose `/proc/<pid>/environ` carries the
    Dispatch's tag keeps its temp directory, its worktree and the pnpm prune (`a live process carries the
    Dispatch's tag`, I3), and it is counted below; a process without it proves nothing, as `env -i`, a clean exec or a
    worker an older node started drops or never had it. Nothing is killed by the tag. Off Linux no tag is read.
    Linux and macOS check ancestry and process start time before signaling descendants, including Claude Bash
    jobs in separate sessions. After a bounded freeze attempt the shim sends SIGKILL even if a child cannot
    freeze. Linux adopts and reaps orphans without consuming the CLI's exit status. Windows runs the worker in
    a Job Object. If the shim cannot confirm the stop, the node records an error without inventing a signal.
  - Reported:
    - the session id from `system/init`, as started;
    - a Dispatch can include a follow-up turn from background work. A successful `result` while Claude reports
      a background Bash, Agent (`local_agent`, as a planner runs) or workflow (`local_workflow`), or queued turns,
      does not close stdin; permission replies still go over the same pipe.
      If the background work settles without another result, the node closes stdin after 2 s with no pending
      background work, queued turn, tool call, or active turn, and uses the most recent result. An explicit
      `idle` with no such background task gives stale queue counts or missing tool results 5 s to settle, then closes
      stdin unless new turn activity arrives. A `running`
      state keeps stdin open even when Claude does not emit partial messages. The hold survives adoption.
      A result with no outstanding work, a terminal error, or a result after `finish` also closes stdin.
      Within a held continuation, the shim stops the worker and records its exit if Claude stays
      alive for 30 s after stdin closes. There is no elapsed-time cutoff while work remains pending; the control
      plane's 4-hour mark only warns (issue #867).
    - a resumed session can first answer a stale task notification with an empty `result` (`success`, `origin.kind`
      `task-notification`, `num_turns` 0, `result` ""), before the prompt's turn. That result ends no turn: it does not
      close stdin, so the turn's permission prompts still get answers, as OpenClaw and t3code drop it. If Claude then
      reports `idle` with no real result, the node closes stdin after 2 s and kills Claude if it stays alive 30 s
      after, as the Claude Agent SDK ends a run at `idle` after a result; the turn ends without `finish`, as before
      (issue #1604).
    - if Claude's journal matches an explicit `finish` call to a closed-stdio permission error, the node validates
      the same tool arguments and records a fallback in the bridge. A normal finish takes precedence. The node
      sends the chosen report through the same durable outbox; prose or a PR alone is not a final report.
  - The worker's transcript goes to the control plane apart from its reports
    ([research](docs/research/2026-11-10-worker-sessions.md); one forwarder, `internal/node/transcript`, for every
    runtime since issue #157):
    - Each journal line becomes items of one shape for every runtime: `message`, `reasoning`, `tool_call`,
      `tool_result`, `notice`. The first instruction and the final result are not items. An item is cut to 64 KiB
      and says how much was left out.
    - A journal is in the format its runner names in a file `format` beside it: `claude` (stream-JSON), `codex`
      (`exec --json`) or `acp`; a journal with no such file, or one no decoder reads, is not sent. Each has a decoder in its runner's package. Codex's
      commands are calls of `shell`, its file changes of `apply_patch`, its MCP calls `mcp__<server>__<tool>`; an
      ACP agent's chunks of text are one message or thought, a call is one item once its input is known (omp has
      it at once, opencode in the call's first update), and the worker's own tools are named
      `mcp__hypomnema__<tool>` whatever the CLI calls them. Usage, plans, command lists and permission requests
      are not items.
    - A decoder may hold something open: a message whose chunks go on, a call without its input. The cursor then
      stays before the line that opened it, so a daemon that restarts in the middle reads it again; what is open
      when the worker has exited is closed and sent.
    - The forwarder looks at `run/` each second and follows every journal there, so a runner does not tell it about
      a Dispatch; one whose directory the node released is forgotten.
    - A second cursor beside the journal (`sent`: offset and last seq) says how far the control plane has it. Each
      second the forwarder sends the items of the next whole lines, at most 32 items or 256 KiB, numbered from 1, and
      one batch of a Dispatch at a time. The cursor moves on the acknowledgement, which brings the next batch at
      once; a batch not acknowledged in 15 s is sent again with the same numbers.
    - The control plane stores items by `(dispatch, seq)`, ignores a seq it holds, takes them in any status of the
      Dispatch, and refuses for good a Dispatch that is not on that node. Items are dropped 30 days after the
      Dispatch settled.
    - A transcript the control plane has whole after the worker exited is marked `sent.done`. A new daemon sends the
      journals under `run/` that are not marked, those from before this existed too.
  - The worker's tools (`internal/node/workertools`, `hypomnema-node mcp`) come in through `--mcp-config` with
    `--strict-mcp-config`; AskUserQuestion, the subagent tool (`Task`, `Agent`), `WebSearch` and `WebFetch` are
    disallowed, the worker searching and reading pages with the gateway's tools (issue #492). `ask` and `finish` reach the
    Supervisor only through a bridge directory beside the journal (`internal/node/bridge`), so a question survives a
    daemon restart; the shared browser's tools go to the control plane (see "A browser every agent shares").
    - `ask`: the Supervisor submits the question (also one asked just before the worker exited), records the control plane's id, writes the answer for the waiting
      call, and acknowledges it. The control plane's id is kept by report id (`bridge/acks/`) before it is matched,
      and each relay pass marks a sent question from it, so an acknowledgement that lands before the send has
      returned is not lost (issue #1506); the answer comes again with each lease renewal until acknowledged. While it waits, the call sends `notifications/progress` every minute; tool calls may
      last 24 h (`MCP_TOOL_TIMEOUT`). A canceled call withdraws the question.
    - `finish`: the final report, with summary, evidence and an optional Gate. It is the outcome once the worker
      exits.
  - Without `finish`, the outcome is one of:
    - `worker_error`, "the worker's tools server (hypomnema) did not start", when `system/init` names it with the
      status `failed`: the turn is interrupted at once (issue #492, as OpenClaw fails a turn whose Claude Code
      reports its MCP server not connected at start). A server still `pending` is not taken as failed. Other
      runtimes are not checked.
    - `rate_limited`, after a rejected rate-limit event;
    - `needs_auth`, on a login error;
    - `policy_refusal`, for Codex only, when the CLI's failure is the provider's safety refusal: OpenAI's typed
      `cyber_policy` or `bio_policy` in an error body it quotes, else the provider's refusal words, as Codex and
      Hermes read them (`internal/shared/policyrefusal`, issue #1413); the summary is the provider's message;
    - `worker_error`, "stopped without finish", as Orca reports a stop without `worker_done`;
    - exited with no result: the outcome is unknown;
    - a worker that neither started nor gave a result is `start_failed`, with what the CLI said, the exit's error
      or the first line of its stderr; a shim whose input socket does not open in 10 s fails the start with the
      worker's stderr.
  - Every permission prompt is allowed and logged (`node.tool_allowed`). The node's machine or user is the boundary
    ([research](docs/research/2026-11-08-worker-permissions.md)).
  - The first turn, after Orca's preamble, has, in this order (issue #672: Orca's rules first and `=== TASK ===`
    last, omp's subagent with only its assignment in the user message, Anthropic's and OpenAI's guides putting the
    query and what varies last; that the recovery note, a follow-up and a Gate come after the spec is inferred from
    Anthropic's Fable 5.2 page):
    - the rules, the same for every worker:
      - one decision boundary, within what the task and the worker's instruction allow: it decides how to build
        it, which tests to add, running the checks, committing and pushing its branch, opening or updating the
        Task's pull request and turning on its auto-merge (below); it never merges directly; the options the task
        leaves open, such as how to fix a review finding or which limit or library to use, are its own too: it takes
        the one most references take or the one it would recommend, says which and what it is learned from in the
        pull request, and does not ask (issue #1069, after pstack's "Proceed, then present"); it asks first, with
        `ask`, before changing the scope, deploying or changing a server, deleting what its change did not make, or
        acting outside its directory and pull request, and when no option keeps the task's goal (the owner's list,
        2026-11-17, issue #672, with merging taken off it by issue #714 and the goal added by issue #1069; after
        OpenAI's GPT-5.6 Sol and GPT-6 guidance and OpenClaw's "Do freely / Ask first"); when a worker still asks
        about such an option, the coordinator answers it itself instead of forwarding it to the owner, if the
        question reaches the coordinator (asked to it) and the worker's recommendation names its source and stays
        inside the Task's scope (its skill's Questions); no one reads the worker's messages before `finish`, so no
        progress messages (Orca, omp);
      - finish the whole task: errors and failing tests are worked through, a turn does not end on a plan or an
        offer to continue, and only what needs the owner stops it, with `ask` or a Gate (issue #672, after
        Anthropic's Opus 5.5 and Fable 5.2 pages, omp's subagent and Hermes's task-completion guidance);
      - `finish` exactly once (with a Gate for decisions the owner must make), and no subagents;
      - a short report in `finish`, written for someone who saw none of the work: the answer first, and a failure
        said in its first line; what was done, found and left; the checks run and skipped; then the evidence
        (issue #666, after Orca's `worker_done` body, "what you did, what you found, what's left", and OpenAI's
        GPT-6 guide's handoff; the failure line and the reader, issue #672, after Orca's "never hide failure in
        prose" and Fable 5.2's "The person reading has not seen your tool calls");
      - that the task, an issue, a document or a memory is a claim, checked in the base branch's code or on the
        system it names before it is built on, with what was seen cited; a false premise ends the Task with
        `finish` and that evidence, and no change (issue #513, after OpenClaw's and Hermes's `AGENTS.md` and
        Coder's "state uncertainty instead of guessing");
      - that a Task asking for research or a design reads the references' code, not only their documents, and
        cites the paths and lines (issue #719, the owner's "Research before design" of this repository's
        `AGENTS.md`, given to every repository on 2026-11-17);
      - for a worker that writes, how it checks and waits (issue #894, this repository's `AGENTS.md` rule of
        2026-11-19 given to every repository): the checks of what it changed, once, after its last edit or merge
        and before pushing, as CI runs the full suite, unless the repository's own instructions say otherwise
        (after t3code, OpenClaw, Orca and Coder); the base branch merged in only for a conflict, a red check whose
        cause is on the base, or when the repository's rules ask, with only the affected checks rerun (OpenClaw,
        oh-my-opencode); CI waited for with one blocking command, never a polling loop (Orca, Coder, Hermes,
        oh-my-opencode, t3code), and not at all when the spec says a review comes first, since the coordinator's
        review step waits for CI itself (owner, 2026-11-19), or once auto-merge is on with the repository's token,
        as the control plane follows it (issue #1053); otherwise only when the Task needs CI's result or the merge
        steps say to (without the token, below);
      - for a worker that writes, that only its diff's failures get a commit: a red check outside the diff that is
        also red on the base, or green on one rerun, is a flake, rerun once and given an issue, which the worker
        opens or comments on without asking; and that a bug fix commits a test failing without the fix before the
        fix, unless the test would be expensive or unclear, as pstack's playbook itself allows (issue #952, after pstack's `babysit.md:8`,
        `autonomous-run.md:9`, `bug-fix.md:11` and `tdd/SKILL.md`);
      - for a routed `planner`, `explorer` or `reviewer`, which changes no project file, that it may run code to
        check a claim (the tests, a repro script) in a scratch copy of its worktree under its `$TMPDIR`, leaving
        tracked files unchanged, and its "only here" lines name that copy too (issue #952, after orchestrate's
        `verifier.md:23` and pstack's `interrogate/SKILL.md:19`);
    - the profile's instruction, the accounts and phone of the Run, then the agent's memory and the one about the
      owner (issue #21);
    - for every worker on a GitHub repository, including read-only roles, how to check quota after a rate limit,
      wait for the reset or honor the secondary limit's `Retry-After`, and report the wait (issue #1259);
    - the repository and branch, and the instruction to open a pull request with the host's command:
      `gh pr create --base <base> --head <branch>` (without `--head`, `gh` does not find the branch in a worktree
      of the mirror) or `glab mr create --target-branch <base> --source-branch <branch> --yes`, where base is the
      offer's `pr_base` when it names one (stacked work, issue #690). A Task that continues another is told the
      branch it started from is that Task's and its pull request's, that `publish_branch` pushes into it and so
      updates that pull request, not to open a new one, and to open one with that branch as head only when
      `gh pr list --head <branch> --state open` finds none;
    - how the host merges it by itself (issue #714, [research](docs/research/2026-11-17-auto-merge.md);
      `githost.AutoMerge`), skipped when the spec says a review comes first, that the owner merges, or to ask
      before merging:
      1. read-only checks that the repository waits for its checks, since `gh` and `glab` merge at once otherwise:
         on GitHub `allow_auto_merge` is true and the base branch requires a status check (a
         `required_status_checks` rule in `gh api --hostname <host> repos/<path>/rules/branches/<base>`, or a check
         listed by
         `…/branches/<base>/protection/required_status_checks`); on GitLab the project has
         `only_allow_merge_if_pipeline_succeeds`. When one fails the pull request stays open, the summary's first
         line says what the repository lacks, and no Gate is opened only to ask to merge;
      2. a draft stays open; a conflict (`DIRTY`, `has_conflicts`) is resolved by merging the base, keeping both
         sides' intent, rerunning the checks the merge affects and pushing; what the repository's instructions ask
         right before a merge (such as merging the base and numbering a migration after its last, this
         repository's `make migration-fix`) is done and pushed before auto-merge lands the head (issue #1053); on
         GitLab the merge request must have a pipeline;
      3. `gh pr merge <url> --auto --merge --match-head-commit <sha>` or
         `glab mr merge <iid> --auto-merge --yes --sha <sha>`;
      4. with the repository's token in the offer, reading the request back (`gh pr view <url> --json
         state,mergedAt`), since a requested auto-merge is not
         a merge, then `finish` at once, saying whether it merged or "auto-merge on at <sha>", without waiting for
         the checks: the control plane follows the pull request to merged and sends a follow-up when it goes red
         or conflicts (issue #1053, after pstack's `shipping.md:8-9`); without auto-merge the worker waits for the
         required checks (`gh pr checks <url> --required --watch --interval 60`, `glab ci status --live`) only when
         the Task needs their result; without the token (the node's own login, which the control plane cannot read the
         request with), waiting for the required checks with that command, fixing the red ones its diff causes and
         rerunning a flake once, then `finish`, as before #1053. With the owner's GitHub App's token (`github_app`,
         issue #1262) the command is `hypomnema ci wait <url>`, which the App's events end;
    - `Task (<profile>):` and the Task's spec;
    - the recovery note, a follow-up ("You called `finish` on this task before, and more is asked of it now (this
      replaces the answer to any question you asked at `finish`): …", then to
      continue on the same branch, update the same pull request and call `finish` again), and a resolved Gate
      ("The owner answered the question you asked at `finish`.", a plain sentence since issue #672).
- Worktrees (`internal/node/worktree`): a bare mirror per repository under the node's home, fetched into
  `origin/*` before each new worktree. A file lock in the node home's `mirror-locks/`, keyed by the mirror's
  relative path hash, serializes clone, fetch, worktree add and cleanup across node processes. On Linux and
  macOS a supervisor holds the lock while Git runs for clone, fetch, worktree add and setup; neither Git nor its
  children inherit it. The disk cleanup's confined `git worktree remove` is not supervised: it inherits the
  worktree and mirror lock descriptors itself, so the locks stay held until it exits even if the daemon dies
  first. On cancellation
  or daemon exit the supervisor signals the Git process group with TERM, then KILL after the grace period,
  before releasing its copy of the lock. The lock wait follows the Dispatch context, with no separate
  deadline. Git has no additional timeout by default; the node config can set `mirror_git_timeout` (a total limit
  per command) and `mirror_git_grace` (default `1s`) as Go durations. A clone is published by rename only after
  success. On Linux, before stopping its mirror Git process, the supervisor checks that process's writable file
  descriptors for Git lockfiles. It removes only a captured lock whose inode is still in place after Git exits;
  unproven locks are left alone. Worker Git does not take the node's mirror lock. Mirror fetches disable hooks and
  automatic maintenance and retry `cannot lock ref` once (issue #868). Git's error is recognized while its output
  streams, before the error message keeps only the output's last 4 KiB. Worktree commands honor configured hooks.
  `git worktree add -b hyp/<task>` from `origin/<base>`, where base is the
  offer's `start_from` when it names one (issue #690: the continued or parent branch; one the host lacks fails with
  its name), or from the existing branch on a retry; reused while it exists. The local branch is always the
  Task's own, so an old worktree of the continued Task on the node, which holds that Task's branch, does not stop
  it. A separate lock for the worktree path serializes checkout, setup and removal for that path.
  A pending marker written before checkout and cleared before setup distinguishes incomplete checkouts from
  completed or pre-upgrade ones. The node recreates a pending checkout on retry without forcing a branch already
  in use elsewhere. A retry does not rerun interrupted setup or discard commits it made. Other mirrors and worktrees
  do not wait for that setup. Git uses the node user's own credentials. The offer names the
  repository's host and kind; the node checks them and the path before git sees them, and clones from the host's
  address, or from the repository's SSH address when the offer names one (issue #625, above). Before each fetch
  the mirror's `origin` is set to the address it is fetched from, so the worker pushes the same way. A GitHub
  mirror stays under `repos/<owner>/<name>.git`; another host's is under `repos/_hosts/<host>/`.
- A repository's setup script (issue #186, [research](docs/research/2026-11-12-a-repository-tools-for-workers.md)):
  a repository may declare one under `scripts.setup` in `hypomnema.yaml` at its root, as Orca's `orca.yaml` and
  t3code's `t3.json` do. The node runs it in a shell (bash, else sh) in a worktree it has just made, with
  `HYPOMNEMA_WORKTREE_PATH` set and git's prompts off, and starts the worker when it has ended (Orca's
  `wait-for-setup`, here always: nobody watches a headless worker that starts before its tools exist). It may run
  five minutes (Orca's two, raised because this repository's script installs toolchains on a bare node: 90 s on
  one, issue #718), then its process group is killed. A script that fails, runs out of time or cannot be read is written
  to the node's log with the end of its output, and the worker starts all the same, as in Orca. A worktree that is
  reused (a continued Conversation) is not set up again. The daemon starts an accepted worker, fetch and setup
  included, on a goroutine of its own, so the session keeps reading, beating and renewing leases while a script runs
  (issue #218; Omnara's `launchWorker`); it runs under the daemon's context, so a reconnect does not cut it short.
  It runs for every Dispatch with a repository, whatever its profile, reviewers included. This repository's script
  (`deploy/worker/setup.sh`, issue #718) installs, for the node's user and without sudo, what a Linux machine lacks:
  Go at the version `go.mod` names under `$HOME/.local/go`, checked against the SHA-256 Go publishes; the latest
  Node 24 under `$HOME/.local/node`, checked against the release's `SHASUMS256.txt`; and pnpm at the version
  `web/package.json` names, through Node's corepack (from the npm registry, checked against its SHA-512, where that
  Node has none). It links their commands into `$HOME/.local/bin`, and a run that finds them in place ends in under
  a second. It leaves out what needs sudo (gcc, make, Chromium's system
  libraries) and Playwright's Chromium, which comes with the web client's packages (AGENTS.md says how).
- The worker's `PATH` (`internal/node/runner/env.go`, issue #718): the node runs as a systemd user service, which
  reads no shell profile, so its own `PATH` lacks `$HOME/.local/bin`. Every runtime (Claude Code, Codex, ACP)
  gives its worker the node's `PATH` with that directory first when it exists, as Debian's `~/.profile` does for a
  login shell and as Orca adds it for its agents, so what the setup installed wins over an older copy on the
  machine; a Dispatch's Connections put their tools' directory before it. Not built: the script's failure in the
  transcript, and asking the owner before a script runs the first time (Orca).

### Node disk policy (issue #859)

- The node measures bytes available to its user (`Bavail`, not capacity minus used) on the worktree volume. In
  `config.json`, `disk.floor_bytes` defaults to 5 GiB, `disk.trim_percent` to 15 and `disk.target_percent` to 20.
  The floor must be positive and `0 < trim_percent < target_percent <= 100`. The effective trim threshold and
  target are each the greater of the configured floor and their share of the volume. Exactly at the floor still
  takes work. The node measures again before recording an accept and before starting a new worker, including
  after a replayed accept. Disk probes time out off the message loop. A declined offer keeps its Conversation,
  answered Gate and recovery or handoff note, and does not count as a backup turn.
- The hello enables the policy for an upgraded node. The heartbeat reports available bytes, the floor, effective
  trim threshold; the control plane dates samples on receipt. Migration `00141_node_disk.sql` keeps these
  fields independently of CPU and RAM. A missing sample or one at least 30 seconds old blocks new work on
  a policy-enabled node. Old nodes that
  have never advertised the policy still take work. Machines shows the age and thresholds, “Not measured” for a
  missing or stale sample, amber below the trim threshold and red below the floor, independently of connectivity.
- After connecting and every five minutes, the node scans its managed `<worktree root>/<run>/<task>` directories,
  including Runs that ended while it was offline. A reconnect waits for any previous pass to stop before
  starting its pass. The default root under a node home alias is scanned at its real location, while
  confirmations still use the registered path.
  In batches over the node link, orchestration confirms the exact Conversation node and path, a finished or
  canceled Run, and no unsettled Dispatch there. It also sends paths still needed by open Runs or unsettled
  Dispatches. If a confirmation is too large for one message, the node retries smaller batches; it keeps a
  worktree whose individual confirmation still does not fit. If the protected list alone does not fit, it
  skips cleanup for that pass. The node compares real paths and filesystem
  identities, including mounts below protected paths,
  against every deletion target. It keeps ambiguous targets and protects the node home, except for explicitly
  managed worktrees, Dispatch temp directories, and the particular Git worktree's registration. It rechecks
  local Dispatches and shim process groups and skips the shim requirement for a recorded disk decline before
  launch. It removes files relative to pinned directory handles, checking their identities against the protected
  set during traversal so the node home, `repos/` or `run/` renamed into the deletion tree is kept. It neither follows symlinks nor
  crosses mounts, and removes the Run directory only if empty. A directory it opened and identified that lacks its
  owner's write bit, as a Go module cache's do, gets it on that handle (`fchmod`) before its entries go, as Go's own
  `RemoveAll` does (`cmd/go/internal/modfetch/fetch.go:527-541`), and, like it, goes on when the `fchmod` is
  refused, as for a directory of another owner it may write through its group (issue #1517); before
  `git worktree remove`, which unlinks without doing so, the same walk makes the checkout's directories writable
  and removes nothing (issue #1472). A mount met in a tree fails its removal with a reason that names no path
  (issue #1517). Git cleanup keeps checkouts with tracked changes,
  untracked files, or hidden index entries; ignored files do not prevent removal.
  `git worktree remove` runs without force in a filesystem sandbox (Linux Landlock or macOS
  `sandbox-exec`); if confinement is unavailable, the checkout is kept. Cleanup holds the worktree path's lock, and
  the mirror's lock around `git worktree remove`, the same locks Dispatch setup takes; that Git process holds them
  too, until it exits (issue #868).
  Open Runs keep their worktrees for follow-ups.
- Setup and the worker get private `TMPDIR`, `TEMP`, `TMP` and `GOTMPDIR` under `run/<dispatch>/tmp`. The worker prompt
  says to put all temporary files and directories there, including database data, sockets and clones, not in
  `/tmp` or another hard-coded path (issue #895). The node removes that directory after the Dispatch; it uses temp
  environment variables as in Hermes (`hermes_bootstrap.py:455-465`) and a directory per run with cleanup as in Orca
  (`src/main/acp/launch/acp-private-temp.ts:36-40,73-85`). On Linux, the node probes bubblewrap once at startup,
  trying the binary on `PATH` first and then the one bundled with Codex. When it works, setup and the shim's
  worker each bind that same Dispatch directory over `/tmp` and `/var/tmp`, leaving the rest of the host visible
  and keeping the shim's process group and session. This is not a security boundary. When it is unavailable,
  including on macOS, the node uses the temp environment variables alone, logs the reason once, and reports
  the reason at hello for the Machines page. Workers inherit the node's
  `XDG_RUNTIME_DIR` when set; pnpm uses it for its shared store locks instead of falling back to `/tmp`. The node
  also reclaims that temp directory after restart, but only when it can confirm the worker stopped or prevent a not-yet-started
  shim from claiming permission to launch. Stop also revokes that permission before a spawned shim can write
  its PID. A saved PID alone is not enough to signal a process group. On Linux, if the shim and its worker have
  both exited, the node checks the recorded boot ID and looks for a surviving process in the shim's recorded
  group and session before signaling it, even if the worker's PID has been reused. The node does not signal
  an orphaned group on macOS, nor a shim without `shim.identity`, because it cannot verify the group's
  identity. Any remaining children and the Dispatch's temp may therefore remain
  until those children exit. The shim socket uses the configured home
  path so a short symlink alias remains usable even when the resolved path is too long for Unix sockets. Disk
  maintenance never removes state or its sidecars, accounts, shim records and journals,
  Conversations (but for the folder below), Transcripts, Git mirrors and branches, the binary and configuration, or system logs.
- Below the trim threshold, with protected paths confirmed, the node trims standard Go build cache entries, and
  golangci-lint's, which keeps Go's layout and trim rule, on the affected mount, each only at its tool's default
  place for the worker's user: `os.UserCacheDir()/go-build` (`cmd/go/internal/cache/default.go:80-88`) and
  `os.UserCacheDir()/golangci-lint` (golangci-lint's `internal/go/cache/default.go:78-86`). A cache that `GOCACHE`,
  Go's env file or `GOLANGCI_LINT_CACHE` puts anywhere else may be a directory a mistaken setting points at, so it
  is left whole and logged once (`node.cache_not_default`); when `go env` cannot name the module cache it trims
  neither. A directory is trimmed only when its `README` starts with the line Go,
  or golangci-lint, writes in a cache it uses (`cmd/go/internal/cache/default.go:28,47-50`); one of the same shape
  that no cache wrote is left whole and logged once (`node.cache_unconfirmed`). In it, only what Go writes there is
  a candidate, as Go's own trim takes (`cmd/go/internal/cache/cache.go:117-119,439-467,598-620`; golangci-lint's
  copy, `internal/go/cache/cache.go:121-123,446-472`): in a subdirectory `00`..`ff`, a regular file named by 64
  lowercase hex digits starting with that subdirectory's and `-a` or `-d`, or such a `-d` directory holding one
  executable; anything else there is never deleted. It removes entries older than five days
  plus one hour in oldest-first order, skips entries that changed after inspection, and remeasures in batches
  until it reaches the target. It checks for an idle node before invoking native
  `pnpm store prune` on the default worker store. It rejects symlinks and cross-mount entries and confines the
  command with the same platform sandbox; the worker's `dlx` cache is not pruned. The pnpm store must be on the affected mount.
  Go module, toolchain
  and fuzz caches are not touched. Playwright's own GC remains part of its browser install, not this sweep.
  When the volume is still below its trim threshold after that, the node trims the same Go and golangci-lint
  caches again, oldest first, down to entries unused for 2 hours, and stops once it has the target (issue #1017). Go
  refreshes an entry's mtime on use at most once an hour (`mtimeInterval`), so that pass, as Go's own trim, adds
  that hour: it takes only entries whose mtime is over 3 hours old, and a build in progress keeps its entries; Go
  documents its cache as safe to remove (`go help cache`). There is no size cap: free space is the one
  control, as Buildkite's low-disk prune and GitHub's runner warning trigger on free space.
  If the eligible cleanup cannot make enough room, the warning (`node.disk_blocked`) and admission floor remain,
  and the heartbeats after that trim say so (`disk.blocked`) while the volume stays below its floor; a heartbeat
  that finds it at or above the floor clears that, and so does one during a trim for what the trim found, so a
  later drop is reported blocked only by a trim that ran after it (the flag and the count of recoveries are kept
  under one lock). The control
  plane keeps an alert per node (`nodes.disk_alert` and `disk_alert_until`, migration `node_disk_alert`), as
  Coder's volume monitor (`coderd/agentapi/resources_monitoring.go:213,248-252`): a blocked sample moves it from
  `ok` to `low`, and the owner is told when 30 min (`DiskAlertDebounce`, Coder's debounce) have passed since the
  last time he was told, which makes it `told`; a sample at or above the floor makes it `ok` again and, when it was
  `told`, tells him the node recovered. He is told as a failing Routine tells him: a line in the main Bot's main
  chat and a card through that Bot's Lark Channels (`controlplane/diskalert.go`). The node API keeps a node's
  samples in order with the alerts they make and tells a node's alerts one after another, so a recovery never
  comes before its drop. While one is told, what waits is the node's latest alert only, told when it differs from
  the one just told, as client-go's workqueue keeps an item dirty once while it is processed
  (`util/workqueue/queue.go:210-221,243-264,306-319`). The policy does not
  protect free space on a separate cache or temp volume.
- The node does not sweep shared `/tmp` or `os.TempDir()`. Dispatch cleanup is limited to its own temporary directory.
- Each pass also removes a Conversation's regenerable folder, `conversations/<conversation>/codex/.tmp` (Codex's
  plugins copy, unused since workers run with `features.plugins=false`), only when no Dispatch of the node's state
  that has not ended names the Conversation and no process names its directory in its command line or environment
  or has its working directory or an open file there (Linux `/proc`; elsewhere it is kept); both are checked again
  right before the removal; the first `/proc` scan is one for all the pass's Conversations (issue #1517). The
  `/proc` scan holds Go's `syscall.ForkLock`, so no child the node is starting is
  between its fork and its exec, when it would hold a copy of the node's own open folders (issue #1528). This holds
  while no start the node makes uses `CLONE_NEWUSER`, which none does: with it Go forks without vfork and lets the
  lock go before the child's exec (`syscall/exec_linux.go:308`; issue #1555). Each scan, 25 to 80 ms measured,
  delays the node's process starts by as long; a pass takes one for all its Conversations and one more for each
  folder it removes, an accepted cost (issue #1555). The rest
  of a Conversation, its CLI's sessions and databases, stays (issue #1472).
- Each pass writes one record, `cleanup-report.json` in the node home: per class (`dispatch-temp`, `worktree`,
  `conversation-temp`, `go-cache`, and `pnpm-store` for a prune an unproven stop held back), what it removed (count
  and bytes), what it kept and why (`in-use`, `open-run`, `dirty`, the words of Hermes' `keep-*`,
  `hermes_cli/worktree_sweep.py:213,290`, and `stop-unproven: <why>`, issue #1705), what failed and
  what it did not look at, by ids, never file names. A failed folder is also logged once a pass
  (`node.cleanup_failed`, with the operation and the system's error). When the pass leaves the volume below its
  floor, the record also gives the Go and golangci-lint caches' bytes by age of last use (under 1 h, 1 to 3 h, 3 h
  to 5 days 1 h, over 5 days 1 h: the last cut is the trim's, Go's 5 days and the hour its mtime may lag). `hypomnema-node cleanup` prints the last record; `hypomnema-node cleanup --dry-run`
  asks the running node, over `cleanup.sock` in its configured home (mode 0600), for a pass between its passes
  that runs every check, the control plane's included, removes nothing and changes no mode, trims no cache, and gives
  its record with the caches by age and whether the last real trim left the volume below its floor (issue #1517) (Hermes' `worktree prune --dry-run`, t3code's manual run); it needs the
  node to be connected. The record is not shown on the Machines page.
- The dry run also counts what Dispatches that are not live left running (issue #1705, D5), and stops nothing: only
  Dispatches whose run directory is under this node's home (so another node's on the same machine and a test's are
  left out) that the node does not follow and whose state is missing or ended. For each, the processes of its
  verified scope and every cgroup under it (`cgroup.procs`, each pid once; an adopted worker's holder left out), then
  the live processes outside it that carry its tag. Each is listed with its pid, its command, its start (omp
  `session-processes.ts:36-42`) and its RSS (Nomad `procstats/getstats.go:86-99`). The command is the process's
  name, as GitHub's runner lists what it finds by its tag (`JobExtension.cs:926`), and only the kernel's:
  `/proc/<pid>/comm`, at most 15 bytes. It is never read from the process's arguments, which may hold a token, nor
  completed from them as gopsutil's `Name` does for a 15-byte name; off Linux it is empty. A Dispatch whose end the
  node is still following up, killing what is left in its scope by itself (D2a above), is not counted: the record
  names it with "the node is emptying its scope after its end", and the owner's command below refuses it. It says
  what cannot be counted: untagged processes outside a verified scope, such as those of a worker an older node
  started or of an adopted worker whose holder is gone, and, on a node without scopes, every scope.
- Counted leftovers are stopped only by the owner, by hand, one Dispatch at a time (the owner's decision of
  2026-12-02): `hypomnema-node cleanup kill-scope [--yes] [--home DIR] <dispatch>` asks the running node over the same
  socket (it needs no control plane). The command refuses an id that is not a Dispatch's before it asks the node,
  so no id can carry a word the node would read as `--yes`. The node refuses a Dispatch it follows or whose state is
  not ended (or cannot be read), one whose scope it is still emptying after its end, an id that is not a
  Dispatch's, one with no run directory under its home, a node without scopes, and a Dispatch with no verified scope:
  the one its unit's name finds (`systemctl --user show`) that passes `memlimit.OwnScope`, or an adopted worker's
  holder's. Without `--yes` it lists what it would kill and kills nothing.
  With it, it reads the scope's kills for memory, then kills the scope with the one kill every stop uses (the stop
  record, `cgroup.kill`, the wait for `populated 0`, `scope-emptied`), and prints what it killed, the proof and whether
  the cleanup now takes the stop as proven. Tagged processes outside the scope are listed, never killed. Nothing in
  the daemon calls it: no pass, Release, hello or start kills a counted leftover. Its output, made from fakes:

  ```text
  $ hypomnema-node cleanup kill-scope dsp_aaaaaaaaaaaaaaaaaaaaaaaaaa
  Would kill the scope hypomnema-worker-dsp_aaaaaaaaaaaaaaaaaaaaaaaaaa.scope of dsp_aaaaaaaaaaaaaaaaaaaaaaaaaa: 1 process.
    PID    STARTED               RSS        FOUND BY  COMMAND
    48211  2026-12-02T08:14:03Z  412.0 MiB  scope     java
  Outside the scope with the Dispatch's tag, not killed:
    PID    STARTED               RSS       FOUND BY  COMMAND
    48390  2026-12-02T08:20:41Z  61.0 MiB  tag       node
  Nothing was killed. Run it again with --yes to kill this scope.
  $ hypomnema-node cleanup kill-scope --yes dsp_aaaaaaaaaaaaaaaaaaaaaaaaaa
  Read the scope's kills for memory first: 0.
  Killed the scope hypomnema-worker-dsp_aaaaaaaaaaaaaaaaaaaaaaaaaa.scope of dsp_aaaaaaaaaaaaaaaaaaaaaaaaaa: 1 process.
    PID    STARTED               RSS        FOUND BY  COMMAND
    48211  2026-12-02T08:14:03Z  412.0 MiB  scope     java
  Outside the scope with the Dispatch's tag, not killed:
    PID    STARTED               RSS       FOUND BY  COMMAND
    48390  2026-12-02T08:20:41Z  61.0 MiB  tag       node
  Proof: scope-emptied.
  Cleanup: still kept: a live process carries the Dispatch's tag (HYPOMNEMA_DISPATCH_ID): pid 48390.
  ```

### Workers' memory ceiling (issue #1313)

- On 2026-11-27 a node's workers filled all the memory of a machine without swap that also ran production services,
  and the machine hung with no OOM kill until a hard reboot. Since then one ceiling covers all of a node's workers
  (`internal/node/memlimit`), as Buildkite's Elastic CI Stack runs its agent's jobs in a systemd slice with
  `MemoryHigh`, `MemoryMax` and `MemorySwapMax` (`packer/linux/stack/conf/bin/bk-install-elastic-stack.sh:732-777`).
- At its start the node probes, once: `systemd-run` and `systemctl` on `PATH`, cgroup v2, the memory controller in
  its user manager's `user@<uid>.service/cgroup.controllers`, and a scope that runs `true` in the slice, with
  `OOMPolicy=continue` where the manager takes it (systemd 253 and later; an earlier one has no OOM policy for a
  scope). When one fails, the workers run in the daemon's own cgroup as before, the node logs the reason once
  (`node.memory_limit_off`) and says it at each hello (`memory_limit`, kept in `nodes.memory_limit` and
  `memory_limit_reason`), and the Machines page shows "Memory not limited:" and the reason under a machine's memory
  (nothing for a node of an earlier release, which does not say).
- With the limit on, the Supervisor starts each worker's shim through `systemd-run --user --scope --collect
  --slice=hypomnema-workers.slice --unit=hypomnema-worker-<dispatch>.scope -p OOMPolicy=continue`, which moves itself
  into the new scope and executes the shim with its pid; the shim, the CLI and everything it spawns stay in that
  scope, and what `systemd-run` says when it fails goes to the run directory's `stderr.log`. The daemon itself, its
  terminals and an agent's commands on the machine (`node_exec`) stay outside the slice, so a kill inside it never
  takes the daemon down. systemd names the slice's cgroup `hypomnema.slice/hypomnema-workers.slice`. A worker an
  earlier daemon started (before the node limited its workers, or before it updated itself, which it does while
  workers run) is moved into its own scope there when the new daemon adopts it: its shim and every process under it
  (the shim is their subreaper) are handed to a new transient scope with the user manager's `StartTransientUnit` and
  its `PIDs` property, through `busctl`, as a scope takes processes started elsewhere (`systemd.scope(5)`). A process
  forked between the listing and the move stays behind and may fork again; the daemon's cgroup, which it shares,
  cannot be frozen without freezing the daemon, so the new scope is frozen (`cgroup.freeze`) and the tree is listed
  again, what is outside written into the scope's `cgroup.procs` (frozen as it enters), until a listing finds every
  process inside; the scope is thawed then, as runc freezes a container's cgroup before listing it
  (`libcontainer/init_linux.go:699-702`). Memory a process used before the move stays charged to the daemon's cgroup
  until it is freed (the kernel's `cgroup-v2.rst`, "Memory Ownership"): the ceiling covers what an adopted worker uses
  after it. With the worker, a holder process (`sleep infinity`, kept in the run directory's `scope-holder.json` with
  its start time) is put in the scope, so the scope and its `memory.events` outlive the worker until the Supervisor
  has read its end, and the scope stays as the proof of its stop until the cleanup proves it and stops the holder
  (issue #1705, I4), or a release stops it. The holder waits on a pipe for the daemon's word that it is recorded before
  it becomes that sleep, so a daemon that dies before recording it leaves no holder behind (issue #1465; runc's
  init waits for its parent's `procRun` the same way, `libcontainer/init_linux.go` `syncParentReady`). A process whose cgroup cannot be read counts as not moved, and only a
  listing that reads every process inside ends the move. A move that is not done within 5 s, or a thaw that cannot be
  written, fails the adoption: it is logged (`node.memory_scope_failed`), and the worker is stopped and fails
  (`worker_error`, "the worker could not be moved into hypomnema-workers.slice: …") rather than run outside the
  ceiling or stay frozen. A later daemon reuses the live recorded holder even if it is still outside the slice.
  If the shim is already in the slice, adoption completes the move into its existing scope before thawing it.
- The ceiling is the node's allocatable memory as placement computes it (`memory_bytes - reserved_memory_bytes - 1
  GiB`, `Service.WorkerMemoryMax`), as the kubelet makes a node's allocatable the limit of the cgroup of all its pods
  (`pkg/kubelet/cm/node_container_manager_linux.go:69-85`). The control plane sends it as `worker_memory_max` in the
  hello's answer and in each heartbeat's acknowledgement, so a reserve the owner changes reaches the node within a
  heartbeat. A control plane that does not say it (an earlier release, or one that could not read it) leaves what the
  node applied last, and so does 0 (a node that never said its size, or one whose owner reserved all its memory): an
  Allocatable of 0 never lifts the ceiling to `infinity`, the slice keeps the last one, and the node logs
  `node.memory_limit_kept` once. The node applies a new value with
  `systemctl --user set-property hypomnema-workers.slice MemoryMax=<ceiling> MemoryHigh=<ceiling> MemorySwapMax=0`,
  which takes effect at once and stays in a drop-in for the next start.
  `MemoryHigh` equals `MemoryMax`, as Buildkite's defaults give both the same (`templates/aws-stack.yml:477-494`;
  the owner, 2026-11-28): checked on 2026-11-28 on stc-hy-app with the slice at 512 MiB
  (`TestALiveWorkerOverTheSliceEndsOOMKilled`, behind `HYPOMNEMA_TEST_WORKER_SLICE`), a worker that took memory a
  page at a time with `MemoryHigh` at 90 % stayed throttled between the two for the test's 15 minutes and was not
  killed; with both equal the kernel killed it within a second, it ended `oom_killed`, and nothing outside the
  slice was touched.
- No worker has a ceiling of its own by default: one build can take 2.7 GiB with a CLI beside it. A profile may set
  one, as a Kubernetes or Coder container sets its limits (`examples/templates/kubernetes/main.tf:298-306`):
  `limits: {memory: 4Gi}` in its YAML, kept in `profile_versions.memory_limit_bytes` and sent in the offer as
  `memory_limit`, which the node makes the scope's `MemoryMax`. A memory request over the limit is refused, and a
  profile with a limit and no request asks for its limit, as Kubernetes validates and defaults a container's
  (`pkg/apis/core/validation/validation.go:6518`). The builder keeps a profile's limit when it saves it but does not
  edit it. CPU is not limited: its overload slows a machine without hanging it.
- When the worker exits, the shim reads its scope's `memory.events` (`oom_kill`, how many of its processes any OOM
  killer killed, its descendants' included) and writes the kills since its worker started into its exit file, before
  it exits: the scope, and the cgroup that holds the count, go with its last process (containerd's note,
  `internal/cri/server/events.go:211-225`). The Supervisor also reads the scope's `memory.events` every second while
  the worker runs, and once more as it ends, for a shim that cannot count (one an earlier daemon started, one the
  kernel killed itself). A kill makes the exit's `reason` `oom_killed`, whichever process it was, as containerd says
  `OOMKilled` for a container whose child was killed (`events.go:194-236`), and the Dispatch fails the same whenever
  it happened (`worker_error`), as Kubernetes takes an `OOMKilled` container for a failure even when it exited 0
  (`pkg/kubelet/kuberuntime/helpers.go:170-177`): its summary begins `oom_killed: the kernel killed a process of this
  worker for memory`, then what the worker said, its `finish` report's summary and evidence included (a Gate it asked
  is said there, not kept). A worker killed before its CLI said it started is reported started first, and an adopted
  one is said started again (a control plane that knew refuses it), so it does not
  end as a start that failed. Only a stop the owner asked for ends as before, canceled.

## Web client

- `web/`: a Vite single-page app with React, TypeScript, TanStack Router (file routes in `src/routes`) and Query,
  Tailwind and shadcn on Base UI (preset `b43eDcOJc`), pnpm
  ([stack and look](docs/research/2026-11-09-directories-sessions-web-stack.md)).
- The look follows t3code (MIT): its light and dark colors with a blue-indigo primary, 14px text, a 46rem chat lane,
  a full-height 16rem sidebar, its work-log rows, composer and markdown styles (`src/index.css`, `features/chat/`),
  each adapted file naming its source. Five status tokens (running, done, needs you, failed, queued) follow its
  palette; dark is the default.
- Sign-in (issue #114): a user's name and password, sent once to `POST /session`. The session is the server's
  HttpOnly cookie, which the browser sends by itself; the page keeps nothing in storage and asks `GET /me` on load
  to know whether it is signed in. A request answered 401 shows the sign-in screen again. Until 2026-11-10 the owner
  pasted an owner token that the browser kept in `localStorage`, as OpenClaw's control UI does.
- The API client is generated from `api/openapi.yaml` by `@hey-api/openapi-ts` into `src/api/generated` (as Omnara;
  its `next` build, since the release needs TypeScript 5's compiler API); `make web-api-check` fails when it is stale.
  Its `@tanstack/react-query` plugin generates query keys, query options and mutation options for every operation
  but the two Server-Sent Event streams, `StreamEvents` and `StreamChat` (issue #494, after Omnara and MemoryOS);
  `PreviewRoutineSchedule` and `OpenArtifactFrame`, reads sent as a POST, get query options too, as MemoryOS's
  document search does. A key is one object named by the operation's `_id`, with the base URL and the call's
  path, query and body. Every screen reads and refreshes server data through them: the settings, the memories,
  the models and the gateway, the machines with the browser's tabs and the phone, the agents, the Bots, a chat's
  setup changes and the Approvals, the Routines, the artifacts, the chats, the Runs, Tasks and questions, and a
  chat's folders and files. What stays hand-written: the two event streams and a chat's message pages (read into
  the chat's own state), the screen streams and take-over sockets, chunked uploads, and what is read from bytes
  already read (an artifact page's text, an SVG's text, a file's preview), keyed by the bytes' generated key with
  a word after it. An image's bytes keep their own read, typed by the file's name, under the generated key.
- Agents (issue #142, after Omnara's agent profiles, Omnigent's custom agents and OpenMausBot's history; in
  Settings under Workers since issue #857, out of the main sidebar): `/settings/agents` lists the profiles as cards or a table, each with its
  description, runtime, model, effort, version and whether a worker can start under it now, in words; it is read
  again every 10 s. `/settings/agents/$name` shows one profile: a builder (the name, which cannot change, the description,
  the runtime, a model from `GET /models` in a picker with a search (issue #200, after Omnara's model combobox
  and t3code's model search: grouped by provider, every word typed found in the name or the provider; the Bots
  page uses the same field; a row leads with the mark of the model's maker, issue #205, and says the model by
  name with its id beside it, "Claude Opus 5.5" for `claude-opus-5-5`, issue #208, after t3code's
  `formatModelSlugName`; the cards say the same name and a profile still stores the id), its effort as a row of choices, the instructions,
  the fallbacks) and the YAML in Monaco with `monaco-yaml` (issue #177, as Omnara's editor): completion, hover and
  marks against a schema of the profile document written in the client, fetched when the YAML tab first opens.
  Both are saved with `PUT /profiles/{name}` as a new version, a refusal shown in the server's words; and its
  versions, each opening to its source, an earlier one restored by applying its source again. `/settings/agents/new` makes
  a profile with the same builder; "Duplicate" on an agent's page opens it filled in from that agent
  (`/settings/agents/new?from=<name>`, issue #200, after OpenMausBot's duplicate and Hermes's clone) under the first free
  name of `<name>-copy`, `<name>-copy-2`, and nothing is stored until it is created. The builder writes the YAML and does not read it back, so YAML edits are
  discarded, after a question, on the way back to the builder; leaving with unsaved changes asks first. The list
  is searched by name and description. An agent has an avatar (issue #177): one of OpenMausBot's ten mascot bodies
  and ten of its colours with its idle eyes, drawn still, both chosen by a hash of the agent's name, so nothing is
  stored; the mark of its CLI sits at the avatar's corner in the list. A version saved at time 0, as the starting
  profiles' are, shows no age. Not there: deleting, renaming or duplicating a profile (the API has no delete), and
  a check that nobody else saved meanwhile.
- Chats with pi (issue #41 PR 4, after Omnara; learned from assistant-ui, ai-elements and pi-web): a list of chats
  beside the open one. A chat reads its newest 50 messages (`GET /chats/{id}/messages?before=`, issue #502, after
  OpenMausBot's `message-history.ts`; 50 since issue #1129, so a long chat opens in under a second on a slow link),
  then follows `GET /chats/{id}/stream` from the newest seq read: kept messages, then pi's live frames, reopened
  after the last kept message when the server ends it. Until the first page is read the chat shows a skeleton of a
  conversation (assistant-ui's history skeleton), never its empty text; the scroller mounts with the page in it and
  opens at its end at once, and only what the stream brings while the chat is open is followed with a smooth scroll
  (use-stick-to-bottom's `initial` and `resize`, issue #1129). Scrolling up brings the page of 200 before the
  oldest message read, from a sentinel 600 px ahead or a "Load earlier messages" button; the
  page keeps the reader's row by adding the growth of the scroll height back (OpenMausBot's
  `use-transcript-viewport.ts`), as Safari has no scroll anchoring. There is no virtual list. pi's thoughts and tools between replies form one line that opens,
  with each command and its output; replies render as markdown with streamdown and shiki, loaded apart from the
  screen.
  - A tool row (issue #441, `features/chat/tool-row.ts`, after Orca's `NativeChatToolLine.tsx` and Codex's
    `exec_cell/render.rs`): an icon by kind of tool, a phrase ("Ran `ls`", "Read `report.sql`", the tool's name
    alone when the Bot shows no arguments), the time on the right, red with a cross when it failed. Calls in a row are
    one group, "Ran 3 tools", that opens. A row with arguments or output opens to the command or the arguments,
    then the output's first 1,000 characters with "Show all" for the rest (OpenMausBot's `ToolActivity.tsx`); one
    without (the Bot's setting is on) does not open. Enter sends unless an input method is composing; Stop asks pi to end its turn.
  - Attaching files (issue #343, `features/chat/attachments.ts`, after t3code's `useComposerAttachmentIntake.ts`):
    in an open chat, with the paperclip, by pasting (a screenshot) or by dropping files on the chat. A file over
    50 MiB or empty is refused and said above the box; the others are chips with a thumbnail or an icon, the name,
    the size or "Uploading n%", and a remove button, and start uploading at once with the Files panel's upload
    (#315) into `attachments/<chat id>/` in the Bot's folder, made with the folder call when it is not there; a
    name already there or given to another file takes a number ("report (2).pdf"), and a commit refused because one
    came meanwhile is tried under the next. Removing a chip stops its upload or deletes the file it put there
    (t3code's release of a persisted upload). Send waits for the uploads in flight and sends the text with the
    files (`POST /chats/{id}/messages` `attachments`), or refuses while one was not uploaded. In the chat the
    owner's message shows its images above its text, read with `/raw`, one 12rem high or several in a grid, each
    opening large in a dialog, and its other files as chips that open in the pane beside the Files panel. Not
    built: a Lark message's files, retrying a failed upload in place. Files attached and never sent stay
    in the folder.
  - A reply's files (issue #699, `features/chat/media.ts`, `reply-files.tsx`, after OpenClaw's web chat,
    `splitMediaFromOutput` and `stripAssistantMediaDirectivesForDisplay`): each `MEDIA:<path>` line of a Bot's
    reply, read by the rules of `channels/media.go` (one per line, any case, never in a fenced code block), leaves
    the text shown and is a chip under it with the file's name and its kind's icon. The chip reads the file from the
    Bot's folder with `/raw` and saves it under its name; a file the server refuses (not there, outside the folder)
    turns the chip red with the server's message. The reply being written shows its files once it is done. A fence opened in one text part of a message goes on in the next, as a Channel reads the parts joined, and a Routine run's report card gives its `MEDIA:` files the same way, from the Bot's folder of the run's chat.
  - Attaching on the New chat page and in a new chat's tab (issue #357, `features/chat/chat-id.ts`): the page
    chooses its chat's id when it opens and keeps it while it lives; the files go into `attachments/<that id>/` in
    the picked Bot's folder (the folder calls name the Bot), and the first message makes the chat under that id
    with the files (`useStartChat`; a chat made whose message was refused is not made again). When the owner picks
    another Bot, the chips stay and each file goes up again into the new Bot's folder, its copy in the old one
    deleted once the new one is up, as t3code uploads a draft's attachments again when its environment changes
    (`attachmentUploadQueue.ts`, `previous`).
  - Drafts and ↑ (issue #433, `features/chat/drafts.ts`, `recall.ts`, after t3code's `composerDraftStore.ts`,
    OpenMausBot's `src/lib/drafts.ts` and opencode's history walk): what is written in a chat's composer, with the
    files that are up (their place in the folder, not their bytes), is kept for that chat in localStorage
    (`hypomnema:chat-drafts:v1`), saved 300 ms after a write and when the page hides or the composer goes, and held
    in memory where the storage throws; it is there again after switching chats or reloading. It goes as a message
    is sent, before the send ends (as t3code's `useComposerSend.ts` and assistant-ui's composer clear it at send;
    issue #1080), and its text and files come back if the message was not sent.
    The New chat page and a new chat's tab keep theirs with the chat's id they chose and the Bot picked; a restored
    file cannot move to another Bot's folder and asks to be attached again. In an empty box with the caret
    at its start, ↑ brings back the owner's messages of this chat, newest first; while walking, ↑ and ↓ step from
    the start or end of the text, ↓ past the newest gives the empty box back, and typing ends the walk. Not built:
    drafts on the server or shared between devices, dropping the draft of a chat that is gone (the server
    has no delete) or of a closed tab, opencode's Shift+↑ search.
  - The queue (issue #497, `features/chat/queued-strip.tsx`, adapted from Omnigent's `QueuedMessagesStrip.tsx`):
    what the owner wrote while the Bot works sits in a strip above the composer, a row each with its text and
    files, and Edit (takes it out and puts it back in the composer after what is typed, its files attached again),
    Send now (a steer) and Remove, from the stream's `queue` frame. Not built: reordering; the files of a removed
    message stay in the folder.
  - The model and effort (issue #369, `features/chat/chat-model-picker.tsx`, after t3code's
    `ProviderModelPicker.tsx`, `TraitsPicker.tsx` and `ComposerModelEffort.tsx`): in the composer's footer, left of
    Send, a quiet button with the model's mark and name opens the app's model list (`features/agents/model-choices.ts`:
    searchable, grouped by provider, the models of the providers pi can use), its first row the Bot's model; beside
    it an effort button lists the Bot's level, then only the model's levels as the gateway's attributes give them
    (`GET /gateway/models`, issue #367), and is absent for a model that does not reason. A chat's choice is sent at
    once (`PATCH /chats/{id}`) and shown before the server answers; a refused one is put back. The New chat page
    and a new chat's tab hold theirs until the first message makes the chat with it; picking another Bot starts
    from that Bot's. Picking a model the chat's effort is not a level of gives the effort back to the Bot.
  - The context meter (issue #384, `features/chat/context-meter.tsx`): left of the model button, a ring that fills
    as pi's context does (assistant-ui's ContextDisplay ring, AI Elements' Context), amber from 80 % and red from
    90 % with a tick where pi compacts on its own (the window less the `reserve_tokens` the server sends, issue
    #1009), after t3code's ThreadDetailsContext.
    Hovered or tapped, a card says "used / window (percent)", where pi compacts, and has Compact (`POST
    /chats/{id}/compact`), disabled while pi works, "Compacting…" while it is asked. No ring shows before pi
    reported, as in Orca; after a compaction it shows "–" until pi's next answer. A `usage` frame on the chat's
    stream updates the chat as the page holds it.
- The Inbox page (issue #1093, part 5 of #838, `web/src/features/inbox`, route `/inbox?item=<kind>:<id>`): the
  sidebar's place under New chat, with the count of `GET /inbox/needs-you`. On a computer the list (520 px) is on
  the left and the selected item on the right, as Chatwoot's conversation view; on a phone one pane at a time, the
  item full screen with Inbox to go back. The list reads `GET /inbox` (open and snoozed), `GET /inbox?needs_you`
  (which to-dos the server counts) and the closed items, with the pending Approvals and the open questions to the
  owner from their own lists, every 10 seconds; an Approval and a question are never copied into to-dos.
  - Groups, after Orca's Items tab (`bot-item-groups.ts`): Needs you (the Approvals, a to-do in review shown with
    its Approval as one row, the questions, then the to-dos the server counts but proposals), Working (a Bot's),
    Open, Waiting on others (an open item given to a person, issue #1142; one given to nobody known stays in Open),
    Proposed, Snoozed and Done, the last three folded. A group shows five rows and "Show N more", the asks never
    hidden (Orca's `needs-you-fold.ts`). The sidebar's count also holds the proposals not yet triaged, which the
    server's predicate counts.
  - A row (issue #1110, after Chatwoot's `ConversationCard` and OpenMausBot's `InboxRow`): the asker's avatar
    (shadcn `Avatar`, initials, a pen for the owner's own) with the kind's icon as its badge; the title, bold until
    the row is opened once in this browser (kept in `localStorage`; a Bot's later edit does not make it unread),
    on two lines on a phone; the quote on one muted line; the channel's mark (16 px, named in a tooltip) and the
    chat's or the person's name, never the account's number, "Added by you" for the owner's own; the date labelled
    "Due 25/11", or "Chase 25/11" for an item given to someone else, coloured today or late; a draft chip; and the
    source message's time, else when the item was added. Names come from what the server keeps
    (`features/inbox/use-origin.ts`): the chats of each Zalo and WhatsApp Connection (`…/chats`, the chat found by its
    id in any of them), the message by its id (`…/messages?chat=&id=`: sender and time), the meeting (`GET
    /meetings/{id}`: title and the line's speaker); without them, the reference's label. Pointed at or focused on a
    computer, its actions by kind, as OpenMausBot's `quickActions`: Approve and Decline, Answer, Copy draft, Done and
    Snooze, Accept and Drop, Reopen or Unsnooze, and Take it back on an item given to a person (issue #1142: `PATCH
    /inbox/{id}` with assignee `me` at the revision read, which clears `waiting`; also in the detail's top bar and
    Cmd+K). On a computer the first item of Needs you is open when none is
    chosen; when nothing waits, the right pane says so with the to-dos added and closed today.
  - The detail: previous and next with "n of N in <group>". Opening a to-do from the list or stepping to it lands at
    its newest comment with the composer in view. A to-do without comments opens at the top, where the description
    always stays. The pane uses chat's `use-stick-to-bottom` and its scroll button to follow new comments at the
    bottom and return there after scrolling up (issue #1249). A to-do's Snooze (Later today, Tomorrow, Monday, Next
    week, Pick a time; Orca's presets), Drop and Done, a proposal's Accept and Drop; the channel's mark and name and
    the chat's, the person's or the meeting's name; its properties as circle's `issue-properties-panel.tsx`, each an
    icon and its value (issue #1173): Status, circle's status icon and its name (`web/src/components/ui/status.tsx`:
    circle's icons and `StatusSelector`; proposed is Triage, open Todo, doing In Progress, review Technical Review,
    done Done, dropped Canceled, duplicate Duplicate), a picker offering the states the top bar's actions move it to
    (`statusMoves`), a pick running that action; Priority and Project; Who with the avatar of who does it, as
    circle's `AssigneeUser` (a Bot's face, a person's initial, the owner's mark), with the Bot it was passed through
    ("Hypo → BeyondPilot"; issue #1118); and the Date with a calendar, coloured by its tone as the row's, a late one
    saying how late, "Late · 2 days" (`lateBy`); Done when and Linked only when said. The description renders as
    Markdown with the chat's renderer, each line of a paragraph a paragraph of its own, as Linear's editor makes
    Enter a new paragraph (a line in a list item stays a line break; issue #1186), and its ids, as a comment's, are
    links named by what they name (`features/inbox/inbox-text.ts`, `inbox-markdown.tsx`): `mtg_…` the meeting's
    title to its page, `cht_…` the chat's title to the chat, `tsk_…` the Task's first line to it on Team, `run_…` the
    Run's objective to its first Task on Team, `tdo_…` the item's title to it in the Inbox, `art_…` the Artifact's title to its page (issue #1207); a Zalo (10 to 20 digits)
    or WhatsApp (upper-case hexadecimal) message's id, once `GET /integrations/{integration}/connections/{label}/messages?id=`
    finds it among the kept messages of one of the owner's accounts there (the item's own first), "message", a
    popover with the message in its chat, it and the five before it as the server keeps them (neither service has an
    address of one message, nor the app a page of their chats), else the number stays as written; a Lark chat's
    `oc_…` "Lark chat", its AppLink `https://applink.larksuite.com/client/chat/open?openChatId=…` (larksuite/cli
    `chat_app_link.go`); a Lark message's `om_…` "message", the AppLink of the item's own Lark chat, only in an item
    read in Lark (the server keeps no Lark message, and Lark's link to one message needs its position); the text is
    kept as written, an id in code stays code; what was
    said under who said it (the message's sender, the meeting's speaker and the meeting's name), with Open in its
    chat (a Gmail thread opens in Gmail in the account it was read with,
    `https://mail.google.com/mail/u/<address>/#all/<thread>` after inbox-zero's `getGmailUrl`, the address from `GET
    /integrations`; a meeting's item, also one a Routine's run found by its `meeting_line` reference, says Open
    meeting, at `/meetings/{id}?line=<n>`; issue #1105), the draft with Copy, its primary button, which says Copied
    once it copied, Edit and Send (issue #1111: a confirmation names the recipient and the place, "Send to Kai Yong
    on WhatsApp (main)?", and shows the text as it is on screen, edits included, which `POST /inbox/{id}/send`
    sends), the draft's section left out when the item needs none, and its Comments (issue #1143,
    `inbox-comments.tsx`), on ReUI's timeline (`web/src/components/reui/timeline.tsx`) as GitHub's issue timeline:
    each event a muted line with its icon on the line (the first says where the item came from, "Thư ký added it
    from Lark · ELITEX"; a hand-over says "You gave it to Hypo", "Hypo passed it to BeyondPilot" or "BeyondPilot
    gave it back to you"; a Run started, a pull request linked, reopened; closed as done in violet with its
    reason; issue #1142: "Thư ký moved it to Waiting on Lan" or "… added it from Zalo · Team, waiting on Lan", never
    folded into steps, with the person's words under it and who wrote them: the sender and time of the kept Zalo or
    WhatsApp message (`useMessage`, in the item's own account and chat), a link to the meeting's line, the Gmail
    thread, or the name alone for Lark; "You took it back"), two or more changes in a row by one actor folded into "Hypo did 5 steps · 10:03–10:41" (AI Elements'
    chain of thought, `web/src/components/chain-of-thought.tsx`), and each comment a card with its face, name, a
    Bot tag and time, its Markdown rendered by the chat's renderer, its ids as links, and each top-level `<details>` folded under its
    `<summary>` in a Collapsible (`reportOf`, as CodeRabbit's summary comment); under a Bot's text, its files as the
    chat's `ReplyFiles` chips, downloaded from the Bot's folder through `after.chat` (red with the server's message
    when refused), and its Artifacts as the chat's `ArtifactCard`, read by `GET /artifacts/{id}`, opening full
    screen, where Escape closes only the Artifact (it takes the key first and marks it handled; issue #1207). A
    chip's error wraps, read whole (`components/ui/attachment.tsx`). Under them a link to the item's chat
    and the chat's composer (Enter sends): on an item no Bot has it reads "Message Hypo…" and **Hand to Hypo**
    hands it to the main Bot with the text as its prompt (`POST /inbox/{id}/hand`); on one a Bot has, Send
    comments (`POST /inbox/{id}/comments`), or hands it to that Bot again when the item has no chat; on a closed
    one, **Reopen and send** reopens it (`POST /inbox/{id}/reopen`), then hands it back to its Bot with the text
    (`writeOf`, `useWriteTodo`). The top bar has no "Hand to" of its own.
    The composer reuses the chat's `useAttachments`, `AttachDrop` and `AttachmentStrip` for picking, dropping and
    pasting files, previews and upload errors (issue #1245, after t3code's `useComposerAttachmentIntake.ts` and
    `ComposerAttachmentStrip.tsx`). When a Hand or pass changes the destination, the box keeps its text and uploads
    the draft files to the new chat using the New chat page's upload move. Files that are being sent stay put until
    the send settles. The composer waits for uploads before sending. The owner's comment shows the chat's
    image thumbnails with full-size previews and `ReplyFiles` chips under its text.
    An Approval shows its chat card (`ApprovalCard`) and a question its form (`QuestionForm`), the same calls as at
    their source. After an action, or once the open item leaves the list (answered elsewhere), the next one opens
    (OpenMausBot's `nextAfter`). Keys: `j` and `k` move, `e` marks done, `c` copies the draft, Escape goes back on
    a phone.
  - Priority and departments (issue #1157), copied from circle (MIT, `ln-dev7/circle` b0ba7dd) with its notice in each
    file: a to-do's row starts with its priority's icon (`web/src/components/ui/priority.tsx`: circle's icons and
    `PrioritySelector`), one click to change it, its reason in the icon's tooltip; its department
    (issue #1188) is a chip with circle's Box icon on the row's second line; the detail's Priority and Department
    fields are pickers
    (`components/ui/project-selector.tsx`), with the priority's reason beside it. Inside each group the rows go by
    priority, urgent first and none last, then as before (`groupRows`). Next to the filter, the department filter
    (`features/inbox/project-filter.tsx`, after circle's `headers/projects/filter.tsx`): Every department, No department
    or one department, in the sidebar's order, with counts; departments are made, renamed and removed in the
    sidebar only (issue #1188). ⌘K or Ctrl+K opens the
    command menu (`features/inbox/command-menu.tsx`, after circle's `command-palette.tsx`): on the selected to-do,
    named in a chip that ⌫ clears, Set priority…, Move to department…, Give to the main Bot, Snooze…, Mark done and
    Drop; with none, the items to search by title and open. The thread says a priority set with its reason and a
    department changed (issue #1272).
- The Team page (issue #262, `web/src/features/team`; [design](https://github.com/kl3inIT/hypomnema/issues/262)),
  adapted from OpenMausBot's team map (Apache 2.0): `/team`, first in the sidebar after New chat, carries the
  count of what needs the owner. A canvas draws the Bots in a column and every machine in a column beside it,
  panned by dragging or the wheel and zoomed with Ctrl+wheel or − / % / +, `0` or Fit fitting it, never past 100%
  (one CSS transform, no library).
  - A Bot's card: its avatar, name and model with its maker's mark, and its status in words, chosen in
    OpenMausBot's order: Waiting for you (a pending Approval in one of its chats, or a Task of one of its Runs in
    Needs you), No signal (its newest chat has no pi to answer), Working (a chat working, or a Dispatch of its
    Runs live); idle says nothing. A line under the status says why. The card opens the chat the Bot opens to:
    its main chat (issue #471), else its latest chat that is not a Routine's run (issue #923), else
    a new chat with that Bot (`/?bot=`).
  - A machine's card: its state, "n of max" Dispatches, and a line a live Dispatch (starting, running or
    stopping) with the runtime's mark, the Task's first line and what its worker does now, or how long it has
    waited for an answer; an idle machine shows "–". A line opens the Task's panel over the map (`?task=`), and
    every other card fades.
  - A dashed link flows from a Bot to each machine where a Dispatch of one of its Runs (`Run.bot`, or the Bot of
    `Run.chat_id`) is live; it stands still under `prefers-reduced-motion`.
  - Under the map, "Who hands work to whom", up to twelve rows: the open questions to the owner first, then one
    row a Bot and agent pair, Running (with how long), Queued, or Done within the last 24 hours, with the newest
    Run's objective. A row opens the Run's chat, or the Task when the Run has no chat.
  - Live: the Tasks, Runs and questions by the event stream; the chats every 3 s and the machines every 5 s while
    the page is visible; the pending Approvals every 3 s.
- The work in flight (issue #41 PR 5; [research](docs/research/2026-11-09-board-and-questions-ui.md)): there is no
  page of its own for the Tasks or the Runs; the Board and Run pages were removed (issue #327). The Team page shows
  who works where, and a chat shows its Runs docked above the composer with their Tasks, questions, Finish and
  Cancel. Every Task falls in Needs you, Working or Done (the last 24 h), after Orca's agent dashboard (MIT): Needs
  you holds an open question to the owner, a failure in an open Run, a stop for a decision and a missing login.
  - A Task opens over the page it came from (the Team page or a chat), as Omnigent opens a session over its canvas
    (`?task=` in the URL; Escape closes it): the question to answer, start again or cancel, the result, the Task
    and the worker's transcript. Its chips name the status, the Run (a link to the Run's chat when it has one),
    the repository, the machine, the model, the agent and the pull request (a worker reports its URL;
    `owner/repo#N` from earlier workers is linked on GitHub; a GitLab merge request reads as a pull request with
    its number). A wake-up's chip for another chat's Run opens that chat, and for a Run with no chat its first
    Task.
  - The transcript (issue #43; [research](docs/research/2026-11-10-worker-sessions.md)) is read from its end, 100
    items a page with "Load earlier", and followed by waiting on `GET /dispatches/{id}/items`.
    - The worker's messages are prose. Its thoughts and tool calls between two messages are one group: a line
      that says the calls in words ("Ran 1 shell command, read 2 files") and opens into one row a call. While the
      worker runs, the last 3 steps of its newest group stay out of the fold.
    - A row is a verb and what the call is about; a shell call is its command; an edit shows the lines it added
      and removed and opens to them; a tool with no title of its own is named from its name, with its MCP server
      as a tag. Titles, categories and the group's line are adapted from Omnigent (`tool-title.ts`, Apache 2.0).
    - A row opens to the result, 80 lines or 12 000 characters until "Show all".
    - A worker that succeeded folds to "Worked for 12m" and its last message, as t3code folds a finished turn; a
      failed or stopped one stays open.
    - The panel opens at a running worker's newest step and follows it until the reader scrolls away
      (`use-stick-to-bottom`); with a question, or for a finished Task, it opens at the top.
  - Questions are answered as in t3code's pending-input panel: options as radios that 1 to 9 pick, text where the
    option takes it, Enter sends. A question to pi is shown, and the owner can take it over (forward).
  - Several panes on one screen (issue #235; `web/src/features/workbench`, after Omnigent's grid of sessions,
    Apache-2.0, and Orca's tab groups, MIT): up to four panes, two rows by two columns, each axis split once
    along a path. A pane is a group of tabs, as in Orca (`pane.ts`, `moves.ts`): a chat, a tab of the shared
    browser, or a new chat. A tab, or a chat from the sidebar, dropped on the outer tenth of a pane's side makes a
    new pane there, and dropped in its middle joins that pane (Orca's `resolveDropZone`), shown as a dashed
    ghost; a drop with no room is not taken, and a chat is on the grid once, so one from the sidebar leaves the
    pane that had it. A pane left with no tab leaves the grid. The panes are one list keyed by id, each placed by
    its `grid-area` (Omnigent's `gridPanes`), so a pane added or taken off moves the others without mounting them
    again, and a phone or browser watched in one stays connected (issue #597). The grid is at `/grid`, with a
    "Grid" row in the sidebar while there is one; a pane can fill the screen for a while, or leave the grid, and a grid down to one
    pane with a chat is that chat's page again, with the pane's tabs. A chat's own page (`/chats/:id`) is a pane
    whose tabs all close, as Orca's do (issue #681): when the chat's own tab is closed its neighbour comes in front
    and the pane goes where a grid of one pane goes, to the page of its chat in front or its first chat, else to
    the grid as one pane (to a new chat on a phone), and with no tab left to a new chat; a tab dropped on its side
    makes a grid. The grid and the panes are kept in
    the browser (`localStorage`, `hypomnema.grid`, `hypomnema.panes`, as Omnigent keeps a session's workspace
    tabs) and followed across its windows. A phone, or a screen with a coarse pointer, has no grid. Not built
    yet: a browser tab's size following its pane (step 3).
  - A pane's strip (`pane-view.tsx`) is its top, with no header above it, as Orca's tab bar is: a chat's tab is
    named by its title with its Bot's avatar, as Orca's terminal tab carries its agent's icon; on a phone the
    strip starts with the menu, and in the grid it ends with the pane's buttons. "+" ("Open new") offers a new
    chat (a list of Bots when there are several), the owner's browser tab, and the browser tabs of the workers of
    the pane's chats, as Orca's tab bar (`tab-bar-static-create-menu.tsx`, New Terminal, New Browser Tab) and
    Omnigent's workspace panel ("Open new") do. A new chat is a composer in its tab until its first message
    makes the chat, which then takes the tab's place, so no empty chat is made. A chat stays mounted behind
    another tab.
  - The Files panel (issue #255, `web/src/features/files`), opened by the Files button at the end of a pane's strip
    and kept with the pane, as Orca's right sidebar and Omnigent's `FilesPanel.tsx`: the folders of the chat in
    front, the newest Task's first, each with its machine and whether it is online; the folder's path with a copy
    button; Refresh; "Changed | All files" (the Machines page's segmented control); a filter by name. Changed lists
    what git says changed with lines added and removed; All files is a tree read a directory at a time when it is
    opened, its rows virtualized (`@tanstack/react-virtual`, 25 px rows, as Orca and Omnigent). A file opens as a
    tab of the pane in Monaco (`code-view.tsx`, loaded with the first file), kept behind other tabs; a changed file
    opens as its
    diff in Monaco's diff editor, unified, side by side from 920 px, unchanged lines folded to three of context;
    a created or deleted file as its one side. Nothing polls: the lists are read again on each event of
    `GET /events/stream` (a quarter second after), when the window comes back and with Refresh, and an open file of
    256 KiB or less every two seconds while it is shown. On a phone the panel lies over the pane and gives way to
    the file it opens.
  - Editing (issue #297, `file-tab.tsx`, after Orca's editor): a file of 1 MiB or less is edited and saved with Save
    or Ctrl+S, not on its own (Orca's default); its tab is marked while not saved and asks before it closes. A save
    names the SHA-256 the text started from. When the file changed on its machine meanwhile (seen in the reads every
    two seconds, or refused by the save) a bar says so with Compare (the diff of the file now and the owner's text),
    Reload and Overwrite (Orca's external-change banner); a file that went offers to be saved again. A Markdown
    file opens as its preview, with the chat's renderer (Streamdown), its images at paths of the folder read
    through `/raw` as `blob:` URLs (Orca's `useLocalImageSrc.ts`; an SVG drawn from its text in the locked frame
    instead), and switches to its source; a CSV opens as its table (the preview's `csv-view.tsx`, at most 1,000
    rows and the first 1 MB, with a note and the download) and switches to its source. A file that is not text
    opens in the app's file preview, as an Artifact does (issue #422, below): an image, an SVG, a PDF, a workbook
    (`GET /chats/{id}/workspaces/{ws}/sheets?path=`, its bytes read from the folder's machine as `/raw` reads them,
    up to 10 MiB, and parsed by the control plane as an Artifact's are), a Word document; a pptx, an old .doc or any
    other binary file is its name and a download. Text and source stay in Monaco, where they are edited. All files has New file and New folder at its top,
    and a menu on each row (New file and New folder on a folder, Rename, Download, Copy path, Delete), as Orca's
    row menu; a delete says it is for good and asks; a file or folder deleted or moved closes its tabs.
  - Uploading (issue #315, `upload.ts`, after Orca's staged save `staged-file-save.ts`): files picked with Upload
    files (at the top, or on a folder's menu) or dropped on the tree go into that folder, up to 50 MiB each. Each is
    begun, sent in pieces of 384 KiB into a hidden file beside its place (`.<name>.hypomnema-upload-<id>`, not
    listed, removed when another upload starts there after two minutes untouched), and committed by a rename. A
    commit never goes over a file that is there: the list under the tree asks Replace or Keep it, and a replace names
    the SHA-256 of the file it replaces. Each shows its progress and can be cancelled. Not built: a folder upload,
    resuming a broken upload, rich Markdown editing, notebook views, a Trash and undo, content search,
    writes over 1 MiB from the editor, more than the first 1000 entries of a directory.
  - Artifacts (issue #402, `web/src/features/artifacts`): an artifact's row in the chat is a compact card
    (`artifact-card.tsx`, after Open Canvas's chip and Claude's card): a small live thumbnail of a page (its frame
    at 1280 px scaled down, nothing pressable in it) or an image, an icon for a PDF or a file, the title, "v2 ·
    Updated 5m ago". Pressed on a desktop, it opens in the pane's side panel in the place of the Files panel
    (`Pane.artifact`, half the pane), as Claude's artifacts, ChatGPT's canvas and assistant-ui's `with-artifacts`
    split the view, so the chat stays usable; on a phone it opens over the whole screen. The panel's header is AI
    Elements' `Artifact` header: its type, title, "vN · Updated …", Preview / Code for a page (Code is `index.html`
    in the Files panel's read-only Monaco), ‹ › through the revisions kept (the newest followed until the owner
    steps back), ⤢ full screen (Esc or ⤡ back), ↗ a new tab, ⋯ Download (the file, or a folder as a zip) and Copy
    link, Share link (issue #745: a dialog that makes a link for a label and copies it, lists the links with when
    each was made, its views and last view, with Copy and Revoke, asked first), ✕. A view-only link opens the
    app's page `/s/$token` (`features/artifacts/shared-view.tsx`), which the root layout shows with no session and
    no shell (open-webui's `/s/{id}`, LibreChat's `ShareView`): the title, "Updated …" and the artifact, a page in
    the same locked frame loaded by `src` from the link's files, a PDF or an image in the file preview read from
    them, another file or a workbook as a download; it reads the link every 30 s and loads a newer revision
    (OpenMausBot's live pages check every 30 s), and says so at once when the link is revoked. The new tab is the app's page `/artifacts/$id?rev=N` (signed in), a thin header with the way back to
    the chat and who made it over the same view, never a `blob:` or `data:` address (Omnigent's
    `codeViewerHelpers.ts`). A page is an iframe loaded by `src` from its frame's address (`useFramePage`, the
    file shown under the token's folder, its other files beside it by their relative paths), with
    `sandbox="allow-scripts allow-forms allow-downloads"` (`frame.ts`; a card's thumbnail without downloads, issue #843), never `allow-same-origin`, `referrerpolicy="no-referrer"`,
    on a white canvas; its policy is the server's header (above), as Onyx's `HtmlFilePreview.tsx` loads its preview.
    It was a `srcdoc` with OpenMausBot's CSP meta until issue #737: a srcdoc document takes the web client's own
    policy on top of its own, which refused its inline and CDN scripts and its base. Any other file opens in the file preview
    (`web/src/features/preview`, issue #422), copied from MemoryOS's `web/src/features/preview` (the owner's code,
    after Onyx's `PreviewModal`), one view a kind in Onyx's order, the PDF reader loaded only with a PDF: a PDF drawn
    by pdf.js through react-pdf 11 (its exact pdfjs-dist dependency provides the worker and image decoders under
    `assets/`, as a phone shows no PDF in a frame), the pages near the view drawn, a floating page field and zoom
    (fit, 150, 200, 300 %), and a page rail beside it in full screen or on its own page; an image zoomable 25-200 %
    and turned, a raster one from its bytes as a `blob:` address of its exact type, an SVG from its frame's
    sandboxed address (in the Files panel from its text in a locked frame: a srcdoc frame with `sandbox=""` whose
    policy loads only the picture as a `data:` address), never from a `blob:` address of this origin, where its
    script would run opened on its own; a workbook as a table a sheet, tabs between them; a CSV as a table (RFC
    4180, virtualized, the header and first column kept in view); a Word document drawn by docx-preview,
    sanitized by DOMPurify (Onyx's `sanitizeDocxHtml`), inside a shadow root that alone takes its styles, any
    `@import` and any `url()` not `data:` taken out (the security review; MemoryOS adopts them on the page);
    Markdown with the chat's renderer; source and text in the read-only Monaco. Text is read up to 1 MiB and a
    table shows 1,000 rows; a file cut so says so beside the download of the whole. A pptx, an old .doc and any
    other file is its name and a download (Onyx's `unsupportedVariant`).
  - The sidebar lists the places in the order they are used (issue #371, after OpenClaw's navigation): New chat,
    Team with the count that needs the owner, Routines, Meetings, Studio, then Bots; the Agents and the Machines
    are in Settings (issue #857). The places sit above the Bots (issue #361, after OpenMausBot's sidebar): a row every Bot, with chats or
    not ("No chats yet"), in the one order the owner sets (issue #470): the main Bot (`Bot.main`) first, then each
    department (issue #471) under its header, an empty one too, then the Bots in none, the departments by their
    position and the Bots by `Bot.position`. The owner drags a Bot by its avatar, which turns into a grabber on
    hover or focus (dnd-kit, adapted from Hermes's desktop sidebar), with the mouse or the keyboard, within its
    section; the page shows the new order at once and sends `PUT /bots/order`. A department's header
    (`department-header.tsx`, adapted from OpenMausBot's `SidebarSectionHeader.tsx`) folds it, kept in the
    browser's storage only, and then counts its Bots that need the owner, or marks one working; its grabber moves
    it among the departments (`PUT /departments/order`); its menu renames it and deletes it after asking. A Bot
    row's menu has "Move to department": every department, "New department…" (a name dialog) and "Remove from
    department", as OpenMausBot's Bot menu. A Bot is not dragged into another department, and a department is not
    paused. A phone shows the order without dragging. A row
    is one Bot, with no list of its chats under it (issue #471, as OpenMausBot's sidebar with threads hidden): the
    Bot's avatar with a dot when one of its chats is working or needs the owner, its name, the last line of the chat
    it opens to (`Chat.last_line`, else its title; "No chat yet" for a Bot with none; read again when a chat's stream
    brings a line), and "Needs you", "Working" or the time.
    Clicking it opens the chat the Bot opens to (`opensTo` in `web/src/features/shell/bot-rows.ts`, issue #923, after
    OpenMausBot's `botOpensTo`): its main chat; with none, its most recently active chat that is not a Routine's run
    (a Lark chat included); New chat with that Bot picked (`/?bot=`) only when it has no chat but Routines' runs, or
    none. When another chat of the
    Bot waits on the owner and that chat does not, the row opens the newest such chat. Dragging the row carries the
    chat it opens to the grid. The Bot row's menu (issue #484, after t3code's thread menu), shown on hover or focus
    and always on a phone, carries Set as main chat for the chat being viewed when it is the Bot's (issue #923, a
    star, disabled with "This is already the main chat" on the main one, absent on a Routine's or a Lark chat), and
    the Delete ("Delete chat") of the chat the row opens to, which asks first and, for the open chat, then opens New
    chat with its Bot. The chat being viewed is the chat in front of a pane, not the address: on a chat's page, the
    tab in front of its pane (a chat dragged into its middle comes in front while the address stays; `useSoloChat`
    in `web/src/features/workbench/solo-chat.ts`, read by the sidebar and the phone's drawer); in the grid, the tab in
    front of the pane last pointed at or focused, the first pane until then. While a tab that is not a chat is in
    front (a new chat's draft, a file, the browser, the phone), no chat is being viewed and nothing acts on the chat
    behind it. Each pane has "Back to main chat" at the end of its tab strip while the chat in front is another chat
    of a Bot that has a main chat (OpenMausBot's "Back to your chat"): it brings the main chat in front in that pane,
    and on a chat's page whose pane does not have it, opens its page with the main chat in front of the pane that page
    kept. The Bot's page lists its other chats ("Other chats",
    `GET /chats?bot=`, 100 at a time with Show more), each with the same menu; on the Bots page a Bot's name opens
    the chat it opens to and Settings beside it opens its page; they open there, from their cards, questions and approvals, and by
    their links (`/chats/<id>`). The phone's start page lists the same Bots.
    Every page follows `GET /events/stream` from the Tasks' cursor and refreshes what an event may have changed.
- The machines (issue #69): `/settings/machines` (in Settings under Workers since issue #857) lists the nodes after Beszel's systems table (MIT), as cards (Grid, the
  default) or a Table, both from one column definition; the choice is kept in `localStorage`. A machine shows its
  state (Online, Drained, or Offline with when it was last seen), meters for CPU, memory and disk that turn amber
  from 65 % and red from 90 % and are grey while it is not connected, its load average, each of its GPUs when it has any (use with
  temperature, and memory, with the same meters; the table has the GPU columns only when a machine has one), its
  Dispatches against its limit, its runtimes, its daemon version and platform, and its source: "Your own", or the size and region of a
  machine created at a provider. Such a machine that is not ready says Creating, Not created, Removing or Not
  removed instead, with the provider's reason for a failure; one that is turned off says Stopping, Stopped or
  Starting, and a stopped one says that its disk is still billed and is started from its card. A machine that is on
  has "Stop machine" in its menu. A connected machine whose node opens terminals has "Terminal" in its menu, which
  opens `/machines/<node>/terminal` in a new tab: a page that is only the terminal (xterm.js), with the session's
  id in its address (`?reconnect=`), so a reload returns to the same shell. A dropped connection is said above
  the terminal and tried again by itself; a shell that ended offers a new session; a node without a terminal has
  the item switched off with the reason. `GET /nodes` is read again every 5 s while the tab is
  visible, since no event says a measurement changed. A machine's menu renames it (a dialog that starts from its name; only the
  name changes), drains or resumes it and removes it after a confirmation; a refusal shows the server's message. Where the server has machine providers, "Add machine" first asks where: a machine of the owner's own, or a
  new one at a provider, shown with its size, region and how many machines it has of its limit; a new one takes
  a size and a region, each the provider's default when left empty, is created at once and needs no token, and a
  provider at its limit creates none. A machine that was not created is removed from its own card, behind the
  same confirmation as the menu's. For a machine of the owner's own,
  "Add machine" takes a name and an optional limit, then shows
  the node's token and the install line once, each with a copy button; the token is kept only while that dialog is
  open.
- Settings (issue #44): one "Settings" entry at the sidebar's foot leads to `/settings`, where the sidebar's body
  gives way to the settings sections under headings, with a way back (the headings are t3code's, the swap is
  Omnigent's; [research](docs/research/2026-11-10-menus-and-settings.md)). A section is listed once it has a page;
  on a phone `/settings` lists the sections and each page leads back to it ("‹ Settings", issue #604). General comes
  first, with no heading (issue #1377, as OpenClaw's first entry); the groups after it are Gateway, Agents,
  Connections and, last, Workers: the Agents and the Machines, moved out of the main sidebar (issue #857, as
  OpenClaw's Settings holds its agents and devices with the system's plumbing last). The meetings' settings are not a
  group: they open from a gear on the Meetings page (issue #1121).
  - `/settings/general` (issue #1377, `web/src/features/settings/general-screen.tsx`) is the owner's own settings on
    one page, in three sections without tabs: About you, Appearance and Notifications, in OpenClaw's order. It
    replaced the two pages About you and Notifications of the group Preferences (issue #1296), with no redirects.
    Appearance holds its three settings in one card, Color mode, Chat width and Chat background (issue #1457, after
    Onyx's Appearance card). Color mode and Chat width are rows with the control on the right of the text, and under
    it when the card is narrower than 28rem, as on a phone; Chat background has its title above the images.
    Appearance has a Color mode radio group, drawn as a compact segmented group whose radio circles are hidden and
    whose chosen choice is raised with an outline (after OpenClaw's `SettingsSegmented`), each choice at least 44px
    high on a phone, with a note explaining System (issue #1453, after OpenClaw,
    MemoryOS and Onyx). Each choice has a Lucide icon before its name, Monitor for System, Sun for Light and Moon
    for Dark (`appearance-section.tsx`): the choice applies at once and stays in this browser under the `theme` key of local storage, which
    `web/src/components/theme-provider.tsx` keeps; with nothing chosen the app is dark (`main.tsx`). The D key still
    turns the theme over outside a text field, and the choice shows it, as it shows one made in another tab.
    Chat width (issue #1378) offers Comfortable (46rem, also the fallback for unknown values), Wide (72rem) and
    Full (100%). It describes the chat column limit under its label, and only the open list marks Comfortable as
    the default (issue #1453, after t3code). `web/src/components/chat-width-provider.tsx` keeps the choice under `chat-width` in local storage,
    follows changes from other tabs and sets `data-chat-width` on the root. The CSS changes the chat column's shared
    maximum while keeping it within its pane. The Task panel has its own 46rem maximum.
    Chat background (issue #1379) offers None and five bundled landscapes in a thumbnail radio grid. Each
    landscape was generated for Hypomnema from a text-only prompt with `generate_image` (Codex, gpt-image-2),
    then encoded as a full WebP and a separate 256 × 144 WebP thumbnail in `web/public/chat-backgrounds`.
    They ship as Hypomnema artwork without a separate asset license.
    `GET/PUT /api/v1/me/chat-background` keeps an allowlisted ID on the web user. A failed read or unknown ID
    falls back to None, and a failed write restores the saved choice and reports the error. The selected full
    image loads only in a chat or new chat, behind the scroll area and composer. While the loaded image is shown,
    both secondary text tokens on that surface use OpenClaw's 88% foreground and 12% background mix in sRGB
    (issue #1450). OpenClaw's contrast calculation reads that palette, limits the image to 0.32 opacity (scaled by
    0.65 in light mode) and is rerun on resolved theme changes. While the image loads or is absent, including on
    failure and with forced colours, more contrast or reduced transparency, the chat uses the plain palette.
    Docked Run strips and the status text on wake-ups and answered approvals retain a plain surface over the image.
    Markdown code, in the chat and in a file's or an artifact's preview, is coloured by one Shiki plugin
    (`web/src/lib/code-plugin.ts`): dark uses `github-dark-default` for readable comments with or without an
    image (issue #1466); light uses `github-light` with each syntax colour darkened to 4.5:1 on the darkest light
    code surface, as t3code darkens its light syntax theme (issue #1474).
  - `/settings/integrations` (under Connections) lists the git hosts as one card a product, GitHub and GitLab,
    after Orca's integration card (MIT), with each host of that product a row, as Coder lists each configured
    instance (issue #379): its address ("server" beside a company's own), a "Connected" or "No token" badge, and
    the actions. What workers do without a token, the token a product needs and the link to its maker's help are
    said once at the card's foot while a row has no token. "Add token" / "Replace token" takes the token in a
    password field and sends it once; it is never read back. A company's server is added from its product's card
    ("Add server") with its address (a name or a pasted URL) and, if wanted, its token; it runs what the card is.
    Removing a token or a declared server asks first.
  - `/settings/repositories` (under Agents, after Skills; issue #647, as t3code lists its Projects
    and Orca its repositories in Settings) opens with the control plane's SSH key: the public key with a copy
    button, as Coder's SSH keys page, and the git hosts whose repositories are cloned over SSH, each with a link to
    that host's page for SSH keys. Below, the registered repositories as rows: name, an HTTPS or SSH badge, the
    host (a link to Integrations) and path, the base branch and the SSH host and port, with Edit and Remove. Pills
    narrow the list to one host, kept in the URL (`?host=`). One dialog adds and edits a repository (`PUT
    /repos/{name}`, sent whole with its Connection kept, as `hypomnema repos set`): the URL and name when added,
    the base branch, and Clone over HTTPS or SSH; SSH asks for the address and the host's keys and shows each
    key's SHA256 fingerprint, computed in the browser. Remove asks first.
  - Each git host row of `/settings/integrations` says how many registered repositories are on it, a link to
    `/settings/repositories?host=<host>`.
  - `/settings/models` (under Gateway, [issue #199](https://github.com/kl3inIT/hypomnema/issues/199), step 1;
    [research](docs/research/2026-11-12-model-gateway-pages.md)) shows where models come from
    (`web/src/features/models/`).
    - Each provider, a subscription (Claude, Codex, Antigravity, OpenCode Go) under "Subscriptions"
      or one reached with a key under "API providers", is one row, closed by default (issue #1401, after OpenClaw's
      `ProviderRow`). Closed, it shows its mark, its name, its one account's label or how many accounts it has (a
      key provider: where its key is kept), how many models, with how many of them are hidden, and one status
      (Serving, Resting, Off, No account, Needs sign-in, Needs verification). A row starts open when an account in
      use needs the owner to fix its credential (a sign-in refused or missing, Google's verification, a key
      refused); a rest that ends by itself does not open it, a click always wins, and a row opened for a fix stays
      open once fixed until the owner closes it. Its detail is mounted only while open, so a closed row reads no
      limits.
    - Open, a subscription's row shows its accounts first, in the order the gateway tries them (after 9router's
      provider page, OpenClaw's model providers and Orca's accounts pane): each with its label, e-mail and plan,
      whether it was signed in on the control plane or on a machine, and the one thing wrong with it: off, needing
      a sign-in, or resting until a time. A switch takes an account out of use and puts it back; the row's own
      switch does so for all its accounts at once, as 9router's card toggle. An account signed in on the control
      plane can be removed, after a confirmation. A key provider's row shows its address and where its key is kept.
    - The Models heading shows the model count and any hidden count for subscriptions and API providers.
      The list and its filter start closed even when a credential needs a fix (issue #1491). Open the heading to
      see the models, each listed once on the page: first those made in the gateway's table whose first
      target is this provider (marked "custom", with their whole route, as 9router lists custom models first),
      then the vendor's in its order, the hidden ones last, dimmed, under "Hidden from the pickers" (t3code's
      `ProviderModelsSection`). Each shows the name a client calls it and what the gateway tells a client of it
      (issue #367): its context window, largest output, inputs, reasoning with its effort levels and its price, a
      value the model sets marked "set". A table model has "Edit", a dialog that sets them
      (`PUT /gateway/models/{model}/attributes`, an empty field takes models.dev's value), and no hide; a vendor's
      model has a switch that hides it from the pickers and shows it again. More than eight models get a filter.
      The section "Gateway models" listed the subscriptions' models a second time until issue #1401.
    - Hiding a model (issue #1401): `PUT /providers/{name}/hidden-models/{model}` hides one of a provider's models
      and `DELETE` shows it again, the owner's only; each answers the provider. The names are kept per provider in
      `hidden_models`, apart from the provider's YAML and its `models` rows, as 9router's disabled models are, so
      reading the vendor's list again (`AddProviderModels`, `SetProviderModels`) or applying the provider's YAML
      does not bring a model back; deleting the provider removes them. `GET /providers` gives each provider's
      `hidden_models`, and `GET /models` and `GET /gateway/models` mark each model `hidden` without leaving it out,
      since profile, Bot and key checks and pi's `models.json` read the whole list. The gateway's `GET /v1/models`
      (`ModelsFor`, also the Codex catalog and Connect a tool's files) leaves a hidden model out; a name made in the
      gateway's table is never hidden. Routing reads none of this: a request that names a hidden model is served,
      so the keys, Bots and profiles that use it keep working. The web pickers (a profile's and a Bot's model and
      fallbacks, the chat's model, meetings' notes model, a gateway key's models) leave a hidden model out unless it
      is the one already chosen.
    - The client API behind it: `GET /accounts` gives each account's e-mail, plan and the state of its sign-in
      (`sign_in`: `active`, `login_required`, `no_tokens`; absent for an account signed in on a node);
      `POST /accounts/{id}/enable` and `/disable` and `DELETE /accounts/{id}` are the owner's;
      `GET /gateway/models` lists the gateway's models with their targets.
    - Limit resets (decision 17 of the issue, after 9router-go's Codex reset credits, 9router's and T3 Code's
      Claude grants, and Orca's confirmation): `subscription` reads how many an account can use with its limits,
      for Codex from `chatgpt.com/backend-api/wham/rate-limit-reset-credits` and for Claude from the usage call
      asked with `cedar_ember=1`, so the two are one call there. Each usable grant is kept with its label, its
      count, its end and the windows it `clears`, by their names here; `seven_day_overage_included` is "week
      (Fable)", in the usage answer and in `clears` alike (omp `claude-reset.ts`), so an ordinary reset (5 hours,
      week) and a Fable launch reset are told apart; a Codex credit is a grant of one that names none (issue
      #841). `UseReset` reads them again and uses the grant asked for by `grant_id`; without one, while a window
      is used up, a grant that clears it, Anthropic's next when it does, and 409 with nothing spent when none
      does (omp `claudeResetClearedBlockScopes`); with nothing used up, the vendor's next (Codex: `…/consume` with the credit and the request's id; Claude:
      `/api/organizations/{org}/reset_rate_limits` with the grant, the organization read from the profile), drops
      the kept reading and reads the limits anew. "Already redeemed" is the reset done; no reset, nothing to
      reset and a wait are errors of their own. The page shows "N limit resets left" under an account's bars
      and each grant on a line of its own (label, count, what it starts again, its end) with a Use button behind
      a confirmation; `POST /accounts/{id}/limits/reset` `{request_id, grant_id}` is the owner's and
      answers the limits after it, 409 when the vendor refuses. The request's id is the page's, one a dialog,
      so a retry uses no second reset.
    - Signing in and the order (step 2 of the issue): "Add account" in a subscription's open row and "Sign in again"
      on an account open a dialog with the two sign-ins `accounts login` has, after 9router's dialog on a remote
      host and CLIProxyAPI's management API. `POST /account-sign-ins` begins one at the vendor and answers with a
      link, and either `paste` (the owner pastes the address the browser ends on) or a `user_code` to enter at
      the vendor; `POST /account-sign-ins/{id}` completes it, with the address or by waiting. A sign-in begun is
      held in the control plane's memory until it ends, at most 16 at a time, and is completed once.
      The page always asks for the browser login (`BeginInBrowser`): Codex's device code, which `accounts login`
      offers first, is kept to the terminal, as 9router, CLIProxyAPI's management API and T3 Code sign Codex in on
      the web. Opening the dialog begins the sign-in, with no step before it, as 9router's dialog does; the account takes
      its e-mail as its name. After a refused answer "Start again" begins a new one. For a new Claude account the
      dialog has a second tab, "Paste a token", as 9router has beside its browser sign-in: a name and the token of
      `claude setup-token`, sent to `POST /accounts` `{runtime, label, token}` (the owner's), which keeps the
      account `accounts add claude --token` keeps; the token is never answered. Without a vault key the route is
      503. A third tab, "Import a file" (issue [#828](https://github.com/kl3inIT/hypomnema/issues/828)), takes the
      session Claude Code saved in its `.credentials.json`, pasted or read from a chosen file in the browser, as
      OmniRoute's "Import Claude auth" does (`ImportClaudeAuthModal.tsx`); the dialog checks only that it has
      `claudeAiOauth` with a refresh token. `POST /account-imports` `{runtime: claude, credentials, label?}` (the
      owner's, `long`) reads `claudeAiOauth` as Hermes does (`anthropic_credentials.py`) and always spends its
      refresh token first: what is kept is the newest token set, never an older copy of one already refreshed here,
      and a session already used elsewhere is refused (Anthropic's 400). Who the account is comes from the refresh's
      answer or the OAuth profile, asked up to three times; an import whose owner Anthropic does not name is
      refused, not kept under an id made from its token. It is stored as a completed sign-in is
      (`subscription.Service.save`): an account Anthropic already knows takes the new tokens. The credentials are
      never answered or logged, and the machine the file came from is signed out of that session. A request the
      contract refuses is answered with the reason and the field, never the value sent
      (`WithCustomSchemaErrorFunc`), for every operation; the CLI follows a redirect only to the control plane's
      own scheme and host, since Go resends a 307's body (`clientcli.sameOrigin`).
      `POST /accounts/{id}/move` moves an account one place up or down among the accounts of its runtime, as
      9router moves a connection; positions are written again from 1. All three are the owner's.
    - An account signed in on the control plane shows its limits under its row (step 3 of the issue): a meter a
      window (5 hours, week, a model's own week) with the part used, the Machines page's meter, and when the
      window starts again; a button asks the vendor now. `GET /accounts/{id}/limits` (the owner's; `fresh` asks
      now) gives the reading the subscription service keeps for a minute. An account with nothing to show is
      answered without windows and with the reason (`unavailable`: `not_given`, `sign_in`, `resting`, `refused`,
      `failed`, `verification`), and the page then shows no bars, or one line when the reading failed. An earlier
      reading given because the call failed has its windows and the reason together, `retry_at` for `resting`
      (issue #1198, after CLIProxyAPI's `status_message` and `next_retry`); the page says it on a line under "read
      … ago", the server's `detail` on hover.
  - `/settings/skills` (under Agents, [issue #21](https://github.com/kl3inIT/hypomnema/issues/21)) lists the added
    skills and the built-in ones as two sections of cards or a table, chosen as on the Machines page, with a search
    box (`web/src/features/skills/`). A built-in skill tied to a service wears that service's logo; every other skill
    one book icon. A built-in skill in the store (pdf; issue #492) is listed with the built-in ones as a card
    or row that opens its page, its source the release it came with; its page has a "Built in" badge and no Remove. "Add skill" takes a GitHub source, an archive (Omnara's drop zone), or a skill found on skills.sh:
    its "skills.sh" tab searches as the skills CLI's prompt does (two characters, a shorter wait for a longer
    query), lists each result's name, repository and installs, marks one already here (same name and repository),
    shows a picked result's audits, and adds it by repository and name. A skill's page
    (`/settings/skills/<name>`) has the switch that gives it to everyone, who uses it, the newest revision's files as
    a tree (Omnara's, Apache-2.0), every version, "Update from GitHub", "Upload new version" and Remove, whose
    refusal is shown in the dialog. An agent's builder and a Bot's form have a Skills field
    (`skills-field.tsx`): a switch for each skill given to everyone, on unless this one turns it off, as
    OpenMausBot's bot settings; the skills it adds as rows with a remove button, as Omnara's agent config, and a
    select that adds the next. It is saved with the agent (a new version) or the Bot.
  - `/settings/vault` (under Connections, [issue #108](https://github.com/kl3inIT/hypomnema/issues/108)) is a
    table of the vault's secrets, after Infisical's secrets dashboard (MIT) and Omnara's secrets list
    (Apache-2.0): Name, Value, Type, Version and Updated as columns, sorted by Name or Updated, with a search box
    above. A
    value shows as asterisks and is not on the page until the owner reveals its row, or every row from the table's
    head: only then is `GET /secrets/{name}/value` called, and the value is dropped when hidden or the page is
    left. A token set shows each of its values. Edit replaces a generic secret's value, or a token set with its
    complete set; Delete says why when the server refuses. Add takes a name and a value in a password field.
  - `/settings/integrations` also lists the services that sign in with an account, above the git hosts (step 4
    of [issue #103](https://github.com/kl3inIT/hypomnema/issues/103)): Google's card with its accounts, each
    with its email, what it may do and whether it needs a sign-in. "Add account" and "Sign in again" take a name
    and, for each service, read and write, read only or not connected; then give a link to Google's page and take
    the address the browser ended on. "Disconnect" asks first. A service without its OAuth client shows the
    command that gives one; the client itself is given from the CLI only. Lark's card
    ([issue #135](https://github.com/kl3inIT/hypomnema/issues/135)) has "Connect app", which takes a name only,
    and its Connection has no "Sign in again". Once an app is there it has "Sign in as me" (issue #468): a name
    (`me`) and the app, then the code and a link to Lark's page while the dialog waits; the owner's account
    shows "You, through <app>" and who may use it (a Bot given it, when he asks it himself), with "Sign in again" and "Disconnect".
  - Both pages do only what `hosts ...`, `repos ...` and `integrations ...` do in the CLI.
  - `/settings/web-search` (under Gateway, issues #354 and #393, `web/src/features/models/web-search-screen.tsx`)
    lists the web search chain above in three parts, a row each as the Models page's account rows: "With your
    keys" (their turn, `#n`, as 9router numbers a chain's providers; a grip to drag one onto another's place on a
    desktop, as search-rotation's dashboard reorders its engines, sent at once), "Without a key" and "From your
    subscriptions". A row has the maker's mark in its colours (Exa's, Tavily's and Firecrawl's from LobeHub's
    colour icons, Parallel's, TinyFish's and You.com's as their websites serve them, the subscriptions'), a badge
    (Ready, Rate limited / Out of credits / Refused / Daily limit until a time, No key, No account, Off) and an "In
    use" switch, as OmniRoute's search provider cards have a status and a switch. A keyed provider lists its keys
    under it, each with its secret's name, a badge (Ready, a rest until a time, Spent), when it was last used, its
    calls today and this month, Exa's spend this month, and its balance as the Machines page's meter with the
    credits left, else "Allowance unknown" with why when pointed at; "Remove" asks first. "Add key" takes one more
    key in a password field in a dialog, as OmniRoute's and 9router's "Add API Key" modals, and the toast names the
    secret it is kept under. TinyFish's row says its terms let it use queries for training. A keyless row shows its
    calls and "Allowance unknown". A subscription with no account links to `/settings/models`, where an account is
    added: the one place for it. The chain is read again every 30 seconds while the page is open.
  - `/settings/images` (under Gateway, issue #431, `web/src/features/models/images-screen.tsx`) lists the image
    providers in their order as the Web search page lists its keyed ones: `#n`, a grip to drag one onto another's
    place on a desktop, the mark, a badge (Ready, Rate limited until a time, No account, Off), the model with
    "(default)" or "(yours)", the accounts that can make images, the requests today and this month, "Add an account"
    when there is none, "Model" and an "In use" switch. "Model" opens a dialog with a field (empty is the default,
    any name the server takes) and the references' names to pick. The list is read again every 30 seconds.
  - `/settings/decisions` (under Gateway after Audio, issue #1751, `web/src/features/models/decisions-screen.tsx`)
    lists the decision models in their order as the Images page lists its providers: `#n`, a grip to drag one onto
    another's place on a desktop (a phone sets the order with `hypomnema decisions order`), the maker's mark and the
    full name with "Free", a badge (Ready, a rest until a time with the provider's words as its title, No account,
    Not available), the provider's mark and name, the name a request gives it, the accounts it is asked with or "No
    key needed", its decisions today and this month with the month's cost, and "Add a key" when no OpenRouter key is
    in use. Below, an example as 9Router's System One card shows one (`GenericExampleCard.js`): an editable state, the
    `curl` of a choice question to `/v1/systemone` with a gateway key's place and a copy button, and "Try", which
    sends it with the owner's session (`POST /gateway/decisions/try`) and shows each question's choice, its options'
    probabilities, the confidence, the model and the cost; nothing is sent before it is pressed. The list is read
    again every 30 seconds.
  - The Settings screens are built on the standard components ([issue #123](https://github.com/kl3inIT/hypomnema/issues/123)):
    every shadcn component of the project's style is in `web/src/components/ui`; a form is TanStack Form with a
    zod schema, and says what is wrong when it is sent; the Vault's table is TanStack Table; a removal asks with
    an alert dialog; what the server refused shows as an alert. The rules are in
    [conventions](docs/conventions.md#web-client).
  - The other screens use the standard components where a control is an ordinary one
    ([issue #131](https://github.com/kl3inIT/hypomnema/issues/131)): the buttons of
    a Task's panel and of a Run, the sign-in form, the Add machine dialog. Left as they are, each for a stated
    reason in that issue: the chat, the question form, a transcript's rows, the
    Machines cards, table, switch and menu, the Task panel as a side panel.
  - A change the owner made in Settings that succeeded says so in a toast (`said` in
    `web/src/lib/said.ts`).
  - Notifications (issue #1047, `web/src/features/notifications`): `web/public/sw.js`, a hand-written service
    worker registered at the root from `main.tsx`, shows a push the browser hands it (Safari shows a Declarative
    Web Push message itself, so there a push for the chat in view still shows), skips one for the chat the owner has
    focused (only a chat: the test push, which opens Settings, shows there), opens the push's page on a click
    (focusing a window already on that page as it is, else taking an open one there, else opening one; for a part of
    a page, as `#notifications`, the window on that page is asked to go there itself, without loading again, and is
    taken to the address only when it does not answer; which page a window is on is asked of the window, since
    Chromium's `WindowClient.url` can keep the address it loaded after the app went elsewhere, and is its
    `WindowClient.url` only when it does not answer, issue #1393) and sends the old endpoint with the
    renewed subscription so the control plane can renew the device atomically; it handles no fetch and
    caches nothing. Settings, General, Notifications turns them on for this browser (permission is
    asked only from that button), lists the owner's devices with a test push and a remove, and on an iPhone or iPad
    not opened from the Home Screen shows the steps to add it. The This device card adds a body only for steps,
    actions or an error (issue #1453). A chat where something waits offers the same button
    once, until it is on or dismissed ("Not now", kept in local storage). Its "How to turn on", on an iPhone or iPad,
    and the test push open `/settings/general#notifications`: the router scrolls that section into view and the page
    scrolls to it again once About you, above it, is read; the service worker keeps the hash in the page a click
    opens (issue #1377).
  - The build runs the React Compiler (`babel-plugin-react-compiler` through `@rolldown/plugin-babel`,
    `web/vite.config.ts`); the unit tests do not, the scenarios in `web/tests` run the built client.
  - What a query read stays fresh for 30 seconds (`web/src/main.tsx`, issue #510; Omnara's and MemoryOS's
    clients): a screen opened again in that time shows it without asking again. Live events and each change mark
    what they touch as stale, and a query with its own `staleTime` or `refetchInterval` keeps that.
  - One `TooltipProvider` and one `Toaster` wrap the app (`web/src/main.tsx`). On the Machines page a column's
    name says what it measures when pointed at, and a machine's runtimes are their marks with their names while
    they fit on one line, and the marks alone when they do not.
- `web/embed.go` embeds the build (`web/dist`) into `hypomnema`. `make build` builds the client first.
  - The control plane serves it with `internal/controlplane/webui`, after Omnara's `spa.go`:
    - files as they are, with a year's cache under `assets/`; the service worker `sw.js` at the root with
      `Cache-Control: no-cache` (issue #1047);
    - `index.html` for any other path, with a Content-Security-Policy that allows only its own origin; under
      `/s/`, a view-only link's page (issue #745), also `X-Robots-Tag: noindex, nofollow` and `no-store`;
    - a 404 for a missing asset or a server path (`api`, `node`, `livez`, `readyz`);
    - gzipped, at level 5, to a browser that accepts it: HTML, CSS, JavaScript, JSON and SVG, through chi's
      `middleware.Compressor`, as Coder's site is (issue #510). The client API's JSON answers go gzipped the same way
      (issue #1129, as Kubernetes' API server does by default); its streams and files are not compressed.
  - A binary built without the client (only `dist/.gitkeep`) serves none.
- In development, `pnpm dev` forwards `/api`, `/livez` and `/readyz` to the control plane (`HYPOMNEMA_API_URL`,
  default `http://127.0.0.1:8080`).

## Orca plugin

- `orca/` (issue #1061): an Orca plugin, another client of the client API, made from Orca's `worker-panel`
  template; installed from this folder (`orca plugin install`), how in [its README](orca/README.md). Its worker
  (`src/worker.ts`) follows `GET /events/stream` as the Work page does (`use-work.ts`) and lists what waits for the
  owner by the Work page's "you" rule, ported to `src/waiting.ts` because Orca loads only a plugin's own files
  (`web/src/features/work/orca-waiting.test.ts` keeps the two the same). It counts them in Orca's status bar, notifies
  each new one once (the keys notified are kept in the plugin's storage), and its panel answers questions with
  `POST /questions/{id}/answer`. It uses a dedicated owner token, kept in Orca's secrets; the server's URL is a
  setting of the plugin. CI does not run its tests: `orca plugin test orca` and `orca plugin validate orca` do, on a
  machine with Orca.

## Where it runs

Since 2026-11-09, on the owner's tailnet (Tailscale). Since 2026-11-10 the control plane is also reachable from
the internet, so that a machine created at a provider can install the node from it and connect to it:

- Control plane: zm, user `dat`, `~/hypomnema-cp` (binary, `env`, SQLite in `data/`), since 2026-11-13 the systemd
  unit `hypomnema-cp.service` (a tmux session `hyp-cp` until then) updated from each release by
  `hypomnema-update.timer` (v0.9.7 was the first). OpenCode Free's relay unit, `hypomnema-opencode-relay.service`
  (issue #1706), is not on zm yet (2026-12-02); `setup-controlplane.sh`, run again with sudo, puts it there. The control plane listens on `0.0.0.0:18990` since 2026-11-16 (`127.0.0.1:18990`
  until then; the owner's choice, issue #581), so that the machine's Nginx Proxy Manager container reaches it at
  `172.17.0.1:18990`. It publishes `https://hypomnema.vadan.app` (Let's Encrypt, HTTPS forced, websockets on,
  buffering off, 130 MiB bodies, a 4 MiB request body buffer, 720 s timeouts; proxy host 33, its advanced config
  kept in NPM's Postgres `npm` database on `zeromail-postgres`; without the buffer, an HTTP/2 upload with request
  buffering off moved in 16 KiB steps, one round trip each: 12 MB from a browser took 16.6 s, and 1.8 s with it,
  2026-11-20), which is `HYPOMNEMA_PUBLIC_URL` since 2026-11-16:
  through Funnel each request took 1.5–14 s, the Funnel ingress in Tokyo reaching zm only through Tailscale's relay
  (issue #581); through the domain about 0.25 s. Tailscale runs without root (userspace networking, as the systemd unit `hypomnema-tailscale.service` since
  2026-11-13, a tmux session `hyp-ts` until then, state in `~/hypomnema-cp/tailscale`) and Tailscale Funnel publishes it to the internet as
  `https://hypomnema.taild3b6dc.ts.net`, which was `HYPOMNEMA_PUBLIC_URL` in `env` until 2026-11-16 and still
  serves the nodes set up with it. The client API still refuses a
  call without a token. Funnel was turned off on 2026-11-16 once every node used the domain (issue #581); `tailscale funnel --https=443 off`
  also removed the serve, so `tailscale serve --bg --https=443 http://127.0.0.1:18990` put back the tailnet-only
  address. A machine created at a provider installs the node from the domain.
- Machines at AWS, since 2026-11-10: the provider `aws` (`ap-southeast-1`, `t3.medium`, up to 3 machines), its
  key in the vault as `aws`.
- Model gateway, since 2026-11-10: the vault's root key is in `~/hypomnema-cp/env`. The owner's Codex account is
  logged in on the control plane, and the gateway serves the model `gpt-6.1-sol` from `codex-subscription` only.
  Until 2026-11-10 its second target was `ninerouter`, 9router on the same machine; the gateway no longer calls it.
  Migration 00074 removed the provider `ninerouter` (2026-11-14); its key is still the vault's secret `ninerouter`.
  pi calls the gateway with its own key (provider `model-gateway` since migration 00073, the main Bot, which
  the profile `coordinator` became on 2026-11-12 with the launcher that takes `--bot`; the Bot's memory is empty).
- An Antigravity account of the owner's is logged in too, since 2026-11-10; the OAuth secret of the IDE's client is
  in `~/hypomnema-cp/env`. Provider `antigravity-subscription` was applied again there with the models Google
  serves that account (`accounts models`): Gemini 2.5, 3 and 3.8, `claude-sonnet-4-6`, `claude-opus-4-6-thinking`,
  `gpt-oss-120b-medium`. Since 2026-11-11 the gateway model `claude-sonnet` is served from it
  (`claude-sonnet-4-6`); the profile `omp-claude` ran omp on it until the owner removed it on 2026-11-16.
- Lark, since 2026-11-10: the owner's Lark app (Lark international) is the client of the Integration `lark`, its
  secret in the vault as `integration-lark-client`, and connected as `lark:work`. Nodes installed `lark-cli`
  1.0.100 themselves. A worker calls it from node v0.6.1 on: a Run given `lark:work` on aioffice-app ran
  `lark-cli whoami` and a call to Lark as the app, and found the guide. A node writes a tool's script from the
  tool catalog compiled into it, so a new tool reaches workers with a node release; the other nodes take v0.6.1
  at their next update check. The coordinator on zm has both: `deploy/coordinator/setup-coordinator.sh`, which
  each release's self-update runs, installs `lark-cli` under its tools and the `lark` guide beside them. Checked
  on 2026-11-15 at v0.9.41 in a chat with the main Bot: `lark-cli` was on its PATH, the `lark` skill in
  `~/.agents/skills` and in the tools' skills, and it was offered the Connections `lark:work` and `lark:report`.
- The Lark bot, since 2026-11-11: set up on zm with the owner's Lark app, mode `owner`, switched on, and
  connected. The app's callback `card.action.trigger` was added over the persistent connection and released as
  version 1.0.3 of the app. Tried: a worker's question with two options was answered by the owner nine seconds
  after it was asked, and the worker went on with the option chosen. Not tried yet: a message from the owner
  through to the coordinator's answer.
- Nodes, since 2026-11-10, five: aioffice-app (user `hypnode`), and aioffice-serving, elitex, kdlstc-dev and
  stc-hy-app (user `hypomnema`, installed with the first-boot script, each reaching the control plane at its
  public URL). Each runs the node as a systemd user unit from `~/.hypomnema-node`, at v0.7.0 on 2026-11-11, and
  looks for a newer release every 60 minutes (`update_every_minutes` in its `config.json`; the default is one to
  two days). All have Claude Code; the four new ones have the Codex CLI; stc-hy-app also has omp 18.18.6 and
  opencode 2.2.7, installed by hand with their own installers and linked into `/usr/local/bin` (the control plane
  installs them on every node since #107). The earlier
  control plane on aioffice-app (`~ubuntu/hypomnema-cp`) was deleted on 2026-11-13.
- Node zm, since 2026-11-15 (v0.9.50): on the control plane's own machine, user `dat`, from `~/.hypomnema-node`,
  added with the default limit of 2 and then drained, looking for a newer release every 60 minutes since 2026-11-16, so it shows on Machines with its stats and takes no work
  (owner, 2026-11-15: watch it, run workers when it is idle). `hypomnema nodes resume zm` lets it take work; its
  workers would then run as the user that holds the control plane's `env` and vault keys.
- Node beyondpilot, since 2026-11-15 (v0.9.52): BeyondPilot's production EC2 (`BeyondPilotProductionApp/Server`,
  account `891762599330`, `ap-southeast-1`), which has no SSH port. Installed through Session Manager
  (`aws ssm send-command`, `AWS-RunShellScript`) with the steps of the first-boot script: the user `hypomnema`
  (in `docker`, and `NOPASSWD:ALL` in `/etc/sudoers.d/hypomnema`, owner, 2026-11-15: root is fine), git from dnf,
  Node.js, Claude Code and Codex; it looks for a newer release every 60 minutes since 2026-11-16. Drained, so no Run places work there; agents reach it with `node_exec`. The node's
  token is in that command's parameters in the account's SSM command history.
- Accounts, as of 2026-11-14, are kept by the control plane. Claude has two: `dat.ph@vtii.vn`, logged in on the
  control plane by OAuth, serves the model gateway; `personal`, a `claude setup-token` kept by the control plane, is
  sent to the node with each Dispatch of a Claude Code worker and is also served by the gateway. The earlier hand-kept
  token file and the account called `claude kept` are gone. Both accounts are the same Anthropic organization (a cache
  written under one was read under the other, [#381](https://github.com/kl3inIT/hypomnema/issues/381)).
- Since [#381](https://github.com/kl3inIT/hypomnema/issues/381) (v0.9.23) a Claude Code worker may instead run through
  the gateway with a key of its Dispatch; the profile `implementer-gateway` tried it and is no longer listed (2026-11-16).
- Profiles since 2026-11-18 (issues #661, #835; named `<role>` for a role's default and `<role>-<vendor>` for another
  vendor's): `implementer` (Claude Code, Opus 5.5, the default; fallback `implementer-codex`),
  `explorer` (Claude Code, Sonnet 5.5), `reviewer` (Codex, gpt-6.1-sol, effort high, so another vendor reviews a
  Claude Code worker's change), `reviewer-claude` (Claude Code, Opus 5.5), `implementer-codex` (Codex, gpt-6.2-sol;
  `codex-worker` on gpt-6.1-sol until 2026-11-18) and `superset-report-worker` (Codex), against
  the provider `model-gateway` for Codex. The trial profiles `omp-worker`, `opencode-worker`, `omp-claude`,
  `omp-claude-sub` and the separate `codex-reviewer` were removed (hidden, their versions kept).
- The owner's laptop joined as `laptop` and is logged in with a coordinator token; the coordinator skill is
  installed.
- Each machine joins the tailnet once, approved in the owner's Tailscale account. The control plane and Tailscale start with
  the machine.

## Code

```
api                       the client API's contract (openapi.yaml) and oapi-codegen's configuration
internal/controlplane     package controlplane: configuration, migrate, building each service and serving them (serve), the adapters between packages, and the owner's server commands
internal/controlplane/agentclis  the fleet's agent CLIs: the hourly lookup of each vendor's latest release, the switch, the owner's fixed version, what each node is told
internal/controlplane/agentapi  the agent API: what a Dispatch's key or a pi's token may use, an Integration's short-lived token, the browser's tools and the gateway's (web, images, Muse)
internal/shared/artifactpack  an Artifact's files: the rules an agent's file or folder is read by, its tar, its type from bytes and name, its limits
internal/controlplane/spreadsheet  an xlsx workbook read into CSV text a sheet for the web's preview, within its limits
internal/controlplane/bearertoken  client token format: making, checking and hashing
internal/controlplane/browser  the browser every agent shares: the pinned agent-browser and headless Chrome, one Chrome and a session an agent, the tools offered, the idle rules, who drives it, the owner's views, browser contexts of the control plane's own (Muse's)
internal/controlplane/muse  the Muse pool: the owner's Muse accounts, the driver of muse.ai in their browser contexts, muse.db and muse-media
internal/controlplane/browser/egress  the gate on what the shared browser may reach: the SOCKS5 server Chrome goes through, the address classes, the owner's allow list
internal/controlplane/clientapi  the client API: policies, handlers, events and their stream; generated code in openapi/
internal/controlplane/clientcli  the commands that call the client API, and the skills this binary ships (skills/)
internal/controlplane/integration  the Integrations whose credential the control plane mints: Google (OAuth), Lark (an app), Superset (an account at an address), AWS (roles), WhatsApp (a linked device), remote MCP servers (mcp)
internal/controlplane/mcpclient  the client of remote MCP servers on the MCP Go SDK: discover or initialize, calls, MRTR results, timeouts, status, safedial's guard
internal/controlplane/messaging  a messaging account the owner linked as himself: the Service that links and opens one, the Account that is its live session
internal/controlplane/messaging/whatsapp  WhatsApp on whatsmeow: linking by QR, the sessions in whatsapp.db, their states, the mirror of every chat
internal/controlplane/channels  the Channels' runtime every kind shares: the registry of kinds, connecting and retrying, who may talk, groups and mentions, /new and /stop, the reply relay, questions, files, the owner's settings
internal/controlplane/channels/lark  LarkChannel: Lark's SDK and persistent connection, its events, CardKit cards, emoji marks, mention tags, file types, the app's and a person's ids at Lark
internal/controlplane/modelgateway  the model gateway: the OpenAI-compatible API, the model table, the adapters, usage per key
internal/controlplane/modelgateway/claude  the Claude subscription's formats at the gateway
internal/controlplane/modelgateway/prices  the price book and what models.dev says of a model (its window, output, inputs, effort); its generator in gen/
internal/controlplane/nodeapi  the node API: hello and the node WebSocket
internal/controlplane/selfupdate  the control plane updating itself from a release (unix)
internal/controlplane/serviceproxy  the one service proxy: an account's token added to an agent's request, the actions' answers, Approvals, the record
internal/controlplane/skillssh  search of skills.sh and its audits, as the skills CLI does
internal/controlplane/superset  Superset's API for agents: charts' data and the queries a chart runs
internal/controlplane/vault  the vault: encrypted secrets and their versions, the keyring, rewrap
internal/controlplane/videos  videos of takes and their revisions, the runner that voices, composes and captions them, the voice cache
internal/controlplane/videos/captions  cues from a voice's word times and the ASS file with the spoken word highlighted (aidemo's cue rules, demotape's highlight, ported)
internal/controlplane/videos/ffmpeg  the pinned ffmpeg and ffprobe videos are made with, installed at start, and the captions' font; installffmpeg/ installs it for CI
internal/controlplane/videos/compose  a take made into one MP4: scenes, dead time cut, each scene fitted to its voice, taps' rings, 9:16, 16:9 or 886x1920 (aidemo's compose, ported)
internal/controlplane/webui    serves the embedded web client
internal/controlplane/webpush  Web Push: the VAPID key pair in the vault, and the sender that pushes what waits on the owner to his devices
internal/e2e               tests only: the control plane's node API with the node daemon
internal/node             package node: configuration, CLI detection, init, check, run with the registry of runtimes, and the systemd unit
internal/node/bridge      the mailbox between a worker's tools and the Supervisor: questions, answers, the final report
internal/node/runner      the Supervisor: every worker's shim, journal and offset, bridge, stop and release, over a Runtime per CLI; the worker's prompt
internal/node/claude      the Claude Code runtime: credentials, worker environment, stream-JSON, permission replies, outcome, and its transcript decoder
internal/node/codex       the Codex CLI runtime: the gateway as its provider, `exec --json`, outcome, and its transcript decoder
internal/node/agentcli    the node's own copies of the agent CLIs: install, checks, the version in use, tries, cleanup
internal/node/acp         the ACP runtime for omp and opencode: each CLI's configuration, the conversation, outcome, and its transcript decoder
internal/node/transcript  the forwarder of every worker's transcript, the decoder interface, the cutting of items
internal/node/daemon      the node's connection: hello, socket, offers, outbox, Runner interface
internal/node/shim        one worker kept across daemon restarts: journal, input socket, exit file
internal/node/memlimit    the workers' memory ceiling: the probe, each worker's systemd scope, the slice's properties, memory.events
internal/node/skills      the skills an offer names: fetched once by digest, and placed where each CLI reads them
internal/node/statedb     the node's SQLite state: Dispatches held and the report outbox
internal/node/terminal    the shells opened from the web: a session per id, its ring of output, the idle end
internal/node/device      the phone a node holds: pinned SDK parts, the AVD, Xvfb, adb and the emulator, the idle stop
internal/node/workertools the worker's MCP server: ask, finish and memory, and the tools the control plane lists (the shared browser's, the gateway's, the phone's), on toolsmcp
internal/node/worktree    bare mirrors and git worktrees per Task
internal/node/gitssh      `hypomnema-node gitssh`, git's ssh for a repository cloned over SSH with the control plane's key
internal/node/githubapp   a worker's gh, git credential helper and `hypomnema ci wait` with fresh tokens of the owner's GitHub App
internal/controlplane/cloudcode  what is presented to Google's Cloud Code backend: its hosts, the Antigravity IDE's user agent and version
internal/controlplane/coordinator  the supervisor of pi, the coordinator: one pi in RPC mode per chat
internal/controlplane/meetings  the meetings' work: the recording kept on disk, transcription, the notes' prompt and its checks, speaker suggestions, a meeting recorded live (its tracks, their audio mixed into one WAV, its end)
internal/controlplane/speech/speechtest  fakes of Soniox's and ElevenLabs's realtime WebSockets for the tests of meetings recorded live
internal/controlplane/routines  the runner of the Bots' Routines: the tick, a script's run through its launcher, a prompt run followed in its chat
internal/controlplane/machines  machines created at a provider: the Provider interface, the AWS (EC2) provider, the first-boot script, create, remove and the pass that settles what is left between
internal/controlplane/orchestration  Runs, Tasks, Dispatches, Conversations, questions, events, nodes, accounts, machine providers, skills, the scheduler; migrations; queries generated by sqlc (internal/store); the facade over its domain stores
internal/controlplane/orchestration/internal/storeutil  what its stores share: the one write helper, which signals event readers after the commit
internal/controlplane/orchestration/storeerr  the errors every orchestration store returns, re-exported by orchestration
internal/controlplane/orchestration/channelstore  the Channels (tables channels and channel_*, Lark the one kind): who may talk through each, the messages taken, the Lark chats and groups, the question cards, reached through orchestration's Channels()
internal/controlplane/orchestration/routinestore  the Routines, their runs and the grants the owner gave them: the schedule, the claim of due Routines, a run's end applied to its Routine, pruning, a Bot's change and its undo, reached through orchestration's Routines()
internal/controlplane/orchestration/profilestore  the profiles and their versions, the role routing, and the providers and models they name: applying, checking, deleting and restoring a version, a profile's requests, reached through orchestration's Profiles(); a profile changed from the main Bot's chat, a profile's availability and what a Dispatch runs with stay in orchestration
internal/controlplane/orchestration/meetingstore  the meetings, their voices, lines, notes and items, and the notes model, reached through orchestration's Meetings()
internal/controlplane/orchestration/githubstore  the owner's GitHub App's installations, deliveries and the CI waited for, reached through orchestration's GitHub()
internal/controlplane/githubapp  the owner's GitHub App: its manifest and registration, its JWT and installation tokens, its signed deliveries, and the wait for CI
internal/controlplane/orchestration/inboxstore  the Inbox's to-dos, their state machine and history, reached through orchestration's Inbox()
internal/controlplane/inbox  the owner's own chats as the Inbox reads and answers them: a message given as evidence, who asked and who is in a chat, his reply sent from an item
internal/controlplane/orchestration/memorystore  the agents' memories and the one about the owner, every memory's notes and the memory tool's commands (issue #589), and the entry rules a Bot's memory follows, reached through orchestration's Memories()
internal/controlplane/orchestration/userstore  the web's users and sessions, reached through orchestration's Users()
internal/controlplane/skillsource  fetches a skill from a public GitHub repository at the commit its ref names
internal/controlplane/modelgateway/antigravity  the Antigravity subscription's formats: chat to Gemini's shape and back, the schema cleaner
internal/controlplane/modelgateway/codex  the Codex subscription's formats: chat to Responses and back
internal/controlplane/subscription  subscription accounts: a vendor's login and refresh, tokens kept in the vault, the subscription providers given the models their vendors serve
internal/controlplane/websearch  the web's search and a page's reading: the providers in turn, their rests, the cache, the page read as markdown through the browser's address rules, outside content marked
internal/shared/agenttool the integrations' tools: the catalog, their setup, and the launcher that asks the control plane for a token
internal/shared/contextwindow  whether an error's text says a prompt did not fit its model's context window, for the node's runtimes and the gateway
internal/shared/githost   git hosts: how a repository is named, and each kind's clone URL, command and links
internal/shared/ciwait    `hypomnema ci wait`: asking the control plane until a pull request's CI ends
internal/shared/nodeproto the wire protocol between a node and the control plane
internal/shared/platform  environment settings, slog logger, HTTP server and probes, version, clock, ids
internal/shared/skillpack a skill in the Agent Skills format: reading an archive, checking it, its digest, the archive kept
internal/shared/toolsmcp  Hypomnema's stdio MCP server for every agent kind: the loop, the agent API's client, generate_image's and the audio tools' files read and saved
internal/shared/release   a release's manifest, download and SHA-256 check, for the node's and the control plane's updates
internal/shared/sqlite    SQLite opening, pragmas and file permissions; sqlitetest hands each test a copy of a migrated database
internal/shared/workspacefs  a folder read and changed for the web: pages of entries, files, git changes, guarded writes
web                       the web client (pnpm) and embed.go, which embeds its build
```

`internal/e2e` holds only tests, so neither binary links it; it is the one package that
imports both trees. Boundaries ([decision](docs/decisions/2026-11-07-two-deployables.md))
are checked by `make verify`: depguard rules per tree in `.golangci.yml` (the SQLite driver only in `shared/sqlite`,
`database/sql` only in packages that own tables, Lark's SDK only in `channels/lark`), and `deps-check`, which refuses the control plane and `web` in the node binary
and the node in the control plane binary.

## Verification

- `make verify`: gofmt, `go mod tidy -diff` for both modules, golangci-lint (`.golangci.yml`, tools pinned in
  `tools/ci/go.mod`), the dependency check, `sqlc-check` (generated queries match `sqlc generate`),
  `openapi-check` (generated client API code matches `api/openapi.yaml`), `migration-check` (numbered migrations
  already on `origin/main` are unchanged, no two share a number, and a new numbered one comes after main's last; CI
  checks a pull request against main as it is when the check runs, and a push to main against the commit before it,
  issue #334; on a push to main it also refuses a migration named by its time, issue #954), `goose-version-check`
  (goose's CLI, a `tool` of its own module `tools/goose/go.mod` built with no database driver as Omnara's, is the
  goose of `go.mod`), unit tests and race tests.
- Tests that need a database open a real file in a temporary directory; no containers.
- `make web-doctor`: React Doctor's report on the web client (pinned, local checks only: no score API, crash
  reports or dependency lookups; `web/doctor.config.json`). It is read, not a gate. Its config turns off the
  complexity count (a chain of states with early returns is not a defect), and two rules where they misread the
  code: route files export their `Route`, the Task panel's mutations refresh through one helper, and the
  transcript's reads stop on their abort signal.
- Oxlint loads `@shadcn/lint` (`jsPlugins` in `web/.oxlintrc.json`) with `no-raw-colors`, `no-restyle`,
  `no-unknown-classes` and `require-static-classes`; `no-arbitrary-values` and `no-inline-styles` are not enabled
  yet. Oxlint leaves shadcn's primitives alone (`web/src/components/ui`); React Doctor leaves all of
  `web/src/components`. Oxlint also fails an import cycle (`import/no-cycle`) and an import of a feature or a
  route from `web/src/{components,lib,hooks}` (`no-restricted-imports`).
- `make web-check`: oxlint, knip (`web/knip.jsonc`: unused files, exports and dependencies), oxfmt, `tsc -b` and
  vitest for the web client; `make web-e2e`: Playwright on the production build, at a phone's and a desktop's size,
  with a fake client API in the browser on Vite's preview, and `web/tests/server.spec.ts` on the control plane
  itself for what only its answers show (issue #737): `web/tests/server` (`go run`, after the build, so that it
  embeds it) migrates a temporary database, adds an owner, a chat and the artifacts of its `pages/` folder as a Bot
  shows them, then runs `controlplane.Serve`. A CDN a page loads is answered in the browser by the test.
- CI runs on pull requests and pushes to `main`. The [CI runbook](docs/ci.md) describes what `Required` checks,
  how the Race and browser jobs are split, and how to rehearse the main path.
- A test that needs a migrated database opens a copy of one: `internal/shared/sqlite/sqlitetest` runs the migrations
  once in a test process and hands each test a copy of that file (issue #129, as Coder and Omnara copy a Postgres
  template). Migrating took 1.5 s for each test under the race detector. A test of a migration starts from a copy
  of a database at the version before it, from the same package's `Chain`: each version asked for is made once in
  the process, from the copy of the nearest version below it made before, so the migrations before it run about
  once in the package and not once in each test (issue #1152, as Coder's `TestMigrationChain` applies them once);
  the test then migrates its own copy on. The owner commands' tests, which migrate through the command, still
  migrate their own.
- Dependabot (`.github/dependabot.yml`) proposes updates weekly for the Go modules (`/`, `/tools/ci`), the web
  client, pi (`deploy/coordinator`) and the GitHub Actions, with minor and patch updates grouped for all but pi,
  and security updates grouped per ecosystem. It leaves `@hey-api/openapi-ts` alone: its `next` build is taken by
  hand (#424).
