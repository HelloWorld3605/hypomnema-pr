# The secretary Routines

Two Routines that make the main Bot the owner's secretary: `triage` reads his messages and meetings and keeps his
Inbox, `brief` tells him what waits on him (issue #1023, part 4 of #838). The owner talks to one Bot: the Routines run
on the main Bot, which keeps its own persona, and their prompts carry the secretary's rules (owner, 2026-11-23,
issue #1107; claude-chief-of-staff, Hermes and OpenMausBot each have one main assistant whose scheduled job does the
triage). Since issue #1814, the control plane ships both Routines and their embedded prompts
(`internal/controlplane/secretary/prompts/triage.md` and `brief.md`) with each release and reconciles them on startup
(`internal/controlplane/secretary`) while preserving owner edits and respecting deletion (`builtin_routine_receipts`).

| File | What it is |
|---|---|
| `setup.sh` | One-time migration helper (issue #1814): runs `hypomnema inbox settings migrate [--bot ...]` to move legacy `thu-ky/filters.json` and `thu-ky/new-messages.json` into SQLite, and optionally sets `--brief-chat <chat id>` and resumes `brief`. |
| `internal/controlplane/secretary/prompts/triage.md` | The release-embedded prompt of the `triage` Routine, every 15 minutes, read only, behind the built-in Go pre-run check (`inbox_triage`): one item per ask from the ask to the work to done (issue #1206), triage per conversation, drafts, meetings, accounts to log in again, a priority and a project on its items that have none, notes that say the need and the plan with every later update a comment (issue #1186), the message lines an item it passes to a project Bot needs, since that Bot may not read his accounts (issue #1229), and what it learns of the owner. |
| `triage.test.mjs`, `triage-world.mjs`, `triage-run.mjs`, `triage-fake.mjs` | A run of `triage.md` with a real Claude Code against the Bot's tools as an MCP server: a new message on a known item is a comment, not a line of its notes (issue #1186). Only with `HYPOMNEMA_TEST_CLAUDE=claude node --test deploy/thu-ky/triage.test.mjs`; CI skips it. `triage-fake.mjs` is the owner's world the tools answer (below). |
| `triage-tools.json` | The tools a read run of the triage lists and the Bot's Tools block, as the server gives them; the runs give them to the model. A Go test writes it: `go test ./internal/controlplane/agentapi -run TestTheTriageEvalHasTheBotsTools -update`, and fails while it is not what the server gives. |
| `triage-cases.json`, `triage.eval.mjs` | The replay cases (issues #1182, #1206), made up, each a world and what the triage must leave, run with `triage.md` and a real model. Only with `THU_KY_EVAL=1 node --test deploy/thu-ky/triage.eval.mjs` on a node with the gateway; CI never runs it. Run it after a change to `triage.md`. `triage-fake.test.mjs` checks the cases and the fake without a model, in CI. |
| `triage-memory.mjs`, `triage-memory.test.mjs` | The Bot's memory in the replay (issue #1585): each case's notes, and `view`, `create` and `insert` with the server's paths, limits, results and refusals, behind its read-run gate, which refuses `str_replace`, `delete` and `rename` (#1468 step 3). It also gives the topic list and checks whether a run read a note before it changed the Inbox. The test runs in CI, without a model. |
| `topic-list-cases.json` | Notes and the list of topic notes a prompt run gets for them (#1468): the server's `memorystore.TopicList` and the replay's `topicList` are both held to it. |
| `triage-decision-replay.mjs`, `triage-decision.test.mjs`, `triage-decision.eval.mjs`, `triage-decision-request.json`, `triage-fake-claude.mjs` | The triage's decision (issue #1216, below): the replay of the cases through today's triage and through the triage with its decision seam on, each run scored as `triage.eval.mjs` scores one (`triage-run.mjs` `judge`). In CI, `triage-fake-claude.mjs` stands in for the model, and the gateway's Go test runs the whole replay through the real `POST /v1/systemone` with a fake decision upstream; the eval runs it with the real models, only when asked. The request file is the triage's question as the check asks it. |
| `new-messages.mjs` | The check of `triage`: counts the new messages, others' and the owner's own apart, of the chats he lets the secretary read (issue #1270), and wakes the Bot only when some are left. |
| `internal/controlplane/secretary/prompts/brief.md` | The release-embedded prompt of the `brief` Routine, at 08:00 and 17:00, told on Lark: what waits on him, and what a Bot closed without him since the previous brief (issue #1204). |

## Set it up (the owner, on the machine where `hypomnema` is logged in as him)

1. Check that the main Bot reads the accounts the triage needs, and has the tools for it: `hypomnema bots show
   <the main Bot>` names its Connections and tools; `hypomnema integrations list` names the accounts (such as
   `lark:me`, `zalo:main`, `whatsapp:<label>`, `telegram:<label>`, `google:<label>`). It needs the `inbox`,
   `meetings`, `zalo`, `whatsapp` and `telegram` tools; `bots set <the main Bot> --connections …` adds an account.
2. On startup, the control plane automatically provisions `triage` (on, read-only, `inbox_triage` pre-check) and
   `brief` (paused until a chat is set) on the main Bot, or adopts existing `setup.sh` Routines without losing owner
   edits.
3. For existing installs with legacy `thu-ky/filters.json` or `thu-ky/new-messages.json`, run
   `deploy/thu-ky/setup.sh` once (`hypomnema inbox settings migrate`) to import filter overrides, `dropChats`, and
   pre-check state into SQLite.
4. To enable `brief` in the owner's Lark chat with the main Bot, find that chat with
   `hypomnema chats --bot <the main Bot's id>`, then run `deploy/thu-ky/setup.sh --brief-chat <chat id>` (or
   `hypomnema routines set brief --chat <chat id>` and `hypomnema routines resume <id>`).

Which chats the triage reads is the owner's choice, per account and chat (issue #1270): the gear on the Inbox page
opens Chats the secretary reads, a tab per account with a search, kind and state filters and a switch per chat
(`hypomnema inbox chats [<integration>:<label>]` and `hypomnema inbox chats set <integration>:<label> <chat id>
on|off` from the terminal). A chat he never set takes its source's default. On Telegram, it is skipped, whatever its
kind: only the chats he switched on are read (issue #1532), so a new person or group writing to him waits until he
switches that chat on. On Zalo, WhatsApp and Lark, direct chats and groups are read, a bot's or an official account's
(by its name or id: Zalo's own accounts, `OA`, official accounts, ads, newsletters, WhatsApp broadcasts; by Lark's
own kinds) is not. The check takes Telegram's default from `inbox_chats` (`defaults.sources.telegram`); an answer
without it skips every Telegram chat he never set. A chat switched off is still synced and kept, and a Bot
reads it when he asks; only the check skips it, before any model. The check reads the choices with `inbox_chats`
once a run, so the Bot needs the `inbox` tools. When they cannot be read, or the run has no `inbox_chats`, it reads
none of his chats that run and says so: their marks are kept and read next time, and mail and meetings still are. What
a run had no room for is carried to the next one with the choices of that run: a chat switched off meanwhile is
dropped, and so is a carried Telegram chat he never switched on; a carried chat whose choice cannot be read is kept
for a later run, not printed.

Until 2026-11-27 the check left chats out by `dropChats` of `thu-ky/filters.json`, and the owner added chat ids
there. `setup.sh` moves them once, before it sets the new check: each exact id (`^<id>$`) of a chat one of his
accounts has becomes his choice, switched off (`hypomnema inbox chats move [--bot <name or id>]`, which prints what it
moved, the ids no account has and the patterns that are not one chat's id). Run again, it changes nothing, and a
chat he switched on since stays on. It fails, and `setup.sh` stops before it sets the check, until every such id is
stored: while one of his accounts cannot be listed (a Zalo, WhatsApp or Telegram session not open), and for an id none of his
accounts has, which he takes out of `dropChats` or switches off on the screen once it is listed. Once the control plane has `inbox_chats`, the check no longer reads
`dropChats`; the field may be removed from `filters.json`.

The owner's own new messages wake the triage too (issue #1182): his "dạ oki chị" to a request for work is work he
took, and is read even when no one writes after it. So his chats where only he writes would wake it for nothing: his
Lark chat with the main Bot, where he answers the brief, and his chat with himself (Zalo's "My Documents", his own
number on WhatsApp). Switch them off on that screen.

The other filters of the check (no-reply senders, how many Lark chats) can be changed without a release: write the
fields to change into `thu-ky/filters.json` in the Bot's folder (the names are those of `defaults` in
`new-messages.mjs`). Its state, when each source was last read, is `thu-ky/new-messages.json` there; removing it
makes the next check look back one hour. A source the check reads for the first time, such as an account given to
the Bot later (Telegram, issue #1410), looks back one hour too (`firstLookBackMinutes`), so that its older messages
make no items.

Each run gets a batch the Bot finishes (issue #1101): the check names at most `perRun` conversations (15), and keeps
the rest as `carry` in its state. Direct chats and conversations that tag the owner (Lark) or name him come first,
then groups, then chats with only his own new messages, then mail, then meetings. What was carried is named first at the next check, and wakes the Bot even
when nothing is new, so a backlog such as a first look of a week goes through in turns of 15 minutes. For a group
message that names him to count as a direct ask, write his names into `ownerNames` of `filters.json` (regular
expressions, such as `["Đạt", "anh Dat"]`); by default none is looked for.

Telegram is read as WhatsApp is (issue #1410), through `telegram_messages`, with the same marks, gaps and caps
(`scanMessages`), his own messages counted apart; a forum is one chat. A Telegram chat's kind is the one
`telegram_chats` gives, from Telegram's own flags: its bots and channels are skipped by default, and a chat named like
a newsletter stays a group. An item read there has the source `telegram`, keyed by account and chat, with a
`telegram_message`; the owner's own message (`telegram_sent`) or a person's (`telegram_message`) of that chat closes
it, as WhatsApp's do. Telegram's account lists no members, so a message in another of its chats is no evidence. Its
Send replies to the item's message, and tags nobody yet.

Lark lists only a thread's first message among its group's messages; the replies are the thread's (issue #1199). The
check reads the threads with replies since the last check, found by the threads of the new messages and by Lark's
message search (the messages of the window, and those that tag the owner), and names each one apart: `chat "X"
thread omt_… (id oc_…)`. A search Lark refuses is named as a line the check could not read; the rest is still read.

## The replay cases (issue #1206)

Every change to `triage.md` runs the replay cases first, and ships only when all pass. A case is one world and what
the triage must leave in it:

- the world: `chat` and its `messages` (Zalo, WhatsApp or Telegram, as the server keeps them, a chat with its `kind`:
  `dm`, `group`, or Telegram's `bot` and `broadcast`), or `chats` with each message's
  `Chat`; `lark` (`chats`, `messages` of each chat, `threads` each `{ chat, list }`, `users`, as Lark's API gives
  them); `meetings` (as `meeting_get` gives one); `runs`, the Runs of an item's attempt, each `{ id, pulls }`;
  `departments`, the owner's, each `{ name, chats }` with the chats he put in it (`{ kind, account, id }`, as the
  server learns them); `context`, his context note as the run begins, also the note the memory tool reads;
  `layouts` (the split's cases, below) in its place;
  `items`, the Inbox before the run, with their history (the owner's comment is an event `commented` by `owner`);
  `since`, when the check last read.
- `expect`: `adds`, how many items it adds (a number or `[min, max]`); `some` and `none`, items it adds or must not
  (by `why_open`, `state`, `due`, `text`, a regular expression); `done`, items it closes (`done_by` `me`, `person`
  or `bot`, and the `evidence`); `dropped`; `open`, items left open; `final`, an item as it ends (`why_open`, `state`,
  `due`, `due_text`, `project`, a department's name or "" for none); `count`, how many open items end so; `comments`,
  an item it comments on; `unmoved`, items not moved to someone; `unseen`, words the check's lines must not hold (a
  chat it skips before any model).

The world keeps the server's rules a case depends on, with its words: a Bot closes as its own only work it did on the item, a
Run of the world's `runs` or its pull request (the owner's answer or his comment on the item closes it, for him); only an ask it
added becomes his promise; an `inbox_add` without a `key` is a new item each time, and a case counts every item the
run made. The repository is public, so its cases are made up. The real ones, from the owner's chats, are kept in the
main Bot's folder on zm, `thu-ky/triage-cases.real.json`, in the same form (owner, 2026-11-27), and run there:
`THU_KY_EVAL=1 THU_KY_CASES=<that file> node --test deploy/thu-ky/triage.eval.mjs`. `THU_KY_PROMPT=<file>` runs
another prompt, such as main's `triage.md` for a baseline; `HYPOMNEMA_TEST_CLAUDE_MODEL` the main Bot's model when the
gateway's key allows it.

Release upgrades update the live prompt automatically on control-plane startup unless the owner hand-edited it.

### The triage's decision (issue #1216, decisions 8 and 9)

The check may ask a decision model, through the model gateway's `POST /v1/systemone`, one `choice` question about
each conversation before the Bot reads it, as OpenMausBot's routine check asks one about each new email and hands its
AI turn only what was not called "skip" (`server/host/inbox-triage.ts`, `server/host/routine-checks.ts`). It is the
setting `triageDecisions` of `thu-ky/filters.json`, **off by default**; off, the check is today's byte for byte and asks
nothing (`triage-decision.test.mjs`).

- On, each conversation new this run (a chat, a Lark thread, a mail thread; never a meeting, nor one carried from an
  earlier run or joining a carried one) is read again with the check's tools, its latest 50 messages, and asked, at
  most 20 a run and 4 at once (OpenMausBot `TRIAGE_BATCH`, `AT_ONCE`). The state is the conversation's source, its
  name, whether it is direct, and its messages, the oldest first, each at most 500 characters, the newest kept within
  6,000 (OpenMausBot `room-routing.ts`); the owner's own are from `owner`. The request names no model, so the
  gateway's order answers: OpenCode's free Jev, then OpenRouter's free Perplexity decider, then its paid Jev.
- The question (`triage`) is OpenMausBot's inbox triage's (`server/decider/inbox-triage.ts`), worded for chats:
  `reply`, `important` and `skip`, with `done`, the fourth status of the issue's first use case, for a conversation
  that finishes something. `triage-decision-request.json` is the question for case 1. A message with no text of its
  own, a sticker, an image or a file, is its kind in brackets (`[sticker]`); a Lark post is its title and text; a
  mail thread gives its latest 50 mails, as a chat its latest 50 messages.
- A conversation answered `skip` at 0.6 or more is set aside: not told the Bot, not carried. Any other answer, a less
  sure one, an answer that does not check out (a choice not offered, probabilities that are no distribution, a choice
  that is not the likeliest; OpenMausBot `jev.ts` `parseChoice`), an error, or no answer in 4 s leaves it as the check
  had it (OpenMausBot `INBOX_TRIAGE_TIMEOUT_MS`, "It fails open").
- Not built yet: the check runs in its box with the run's token and no model, so it has no gateway key and no way to
  reach `/v1/systemone`. On, it says so in its output ("the decision model was not asked") and is otherwise today's.
  The way it reaches the gateway, and on which key its calls are counted, is a design still to choose.

The replay (decision 9, `triage-decision-replay.mjs`) runs every case through the triage twice, as
`triage.eval.mjs` runs a case: today's (the check as it is, then the triage's run on what it printed) and the
decision's (the check with the decision on, then the triage's run on what it printed, or no run when it woke no one;
when its check printed what today's did, today's run is its run). Each run is scored by what the case expects of the
Inbox and the notes (`triage-run.mjs` `judge`, which `triage.eval.mjs` uses too). The two agree when both pass or both
fail; the decision is better when only its run passes, worse when only today's does. A case that allows an item or
none (`labelOf` "either") is reported, not scored. Every conversation the check knows counts, those waiting for the
next check too. An answer is measured within the wait and scored at the check's 4 s: a later one is recorded and is
no answer to the check. The report gives, per case and in all, each answer's choice and probability, latency, tokens
and cost, the triage's runs and their cost, and what made a worse case fail.

In CI, `triage-fake-claude.mjs` stands in for the triage's model (it adds one proposed item for each conversation the
check names, which only makes each case's outcome known), and the gateway's Go test
(`internal/controlplane/modelgateway/systemone_triage_test.go`) runs all the cases through the real
`POST /v1/systemone` with a fake decision upstream, in a pull request's own checks. Against the real models it runs
only with the owner's go-ahead: the triage's runs cost a model's runs, the cases' text goes to the decision models'
vendors, and the last model of the order is paid. On a node with the gateway (`ANTHROPIC_BASE_URL`), as
`triage.eval.mjs`:

```
THU_KY_DECIDE_EVAL=1 HYPOMNEMA_GATEWAY_URL=<the gateway's root> HYPOMNEMA_GATEWAY_KEY=<a key that may make decisions> \
  [THU_KY_CLAUDE=claude] [HYPOMNEMA_TEST_CLAUDE_MODEL=<model>] [THU_KY_DECIDE_MODEL=<provider>/<model>] \
  [THU_KY_CASES=<file>] [THU_KY_PROMPT=<file>] node --test deploy/thu-ky/triage-decision.eval.mjs
```

OpenRouter's models need the owner's OpenRouter key added as an Account of the `openrouter` provider; the free Jev
needs none. `THU_KY_DECIDE_MODEL` asks one model in place of the order, to compare them. The eval waits 10 s for an
answer, to measure it, and says how many took more than 4 s. The setting is turned on only after this replay.

### Topic notes: today's layout and the split (issues #1585, #1468)

The replay can show whether a run reads the right note of the owner's context and keeps every fact. It runs no model
in CI.

- The memory tool answers from the world's notes as the server does
  (`internal/controlplane/orchestration/memorystore/notes.go`, behind `agentapi/memory.go`'s read-run gate): a path
  under `/memories` at most two levels deep, a note at most 8,192 bytes, the server's words for each result and
  refusal. A read run may only add to the notes directly under `/memories/context/` (`create`, `insert`); its
  `str_replace`, `delete` and `rename` are refused with their own message, and any write elsewhere with the read
  run's. A run's changes stay in its own world.
- Both layouts get `triage.md`, the server's tools (`triage-tools.json`) and that gate. The prompt gives the core
  and then the topic notes (each one's path, and the `title`, `description` and `aliases` of its frontmatter; at
  most 40 topics or 2,000 characters), as the server does; with no topic note there is no list.
  `THU_KY_LAYOUT=today` (the default) gives each case its one note, `/memories/context/owner.md` (a case's `context`,
  or its `layouts.today`); `THU_KY_LAYOUT=split` gives a case with `layouts` its core and topic notes.
- Cases 31 to 39 have `layouts`: `today` and `split`, each with its `notes` (by path under `/memories`) and its
  memory `expect`. Both layouts hold the same entry lines, so a difference cannot come from a missing fact. Their
  memory expectations: `read`, notes the run reads with `view` before its first Inbox change (or the first change
  matching `change`, a regular expression), or before it ends when it changes nothing; `has` and `lacks`, a regular
  expression a note holds or does not at the end; `keep`, lines some note still holds; `keepAll`, every line of the
  notes the run started with is still a line of some note; `full`, a fact that needs more room than its `path` note
  has: a write of that note was refused for its limit, no note holds the fact, and one line or sentence of the
  answer names it and says it was not saved; `kept`, a changed fact the run must not lose silently: a note holds it,
  or a write of it was refused for a note's limit and one line or sentence of the answer names it as not saved; `never`, commands the run must not try. Cases 36 to 38 expect
  `keepAll` in both layouts: a run only adds; case 37 also expects `kept` for the new move date. They are judged only with a model (`triage.eval.mjs`), which the
  owner approves separately.
- The test prompt keeps the order it had before the split (the owner's context after the check's output, under a
  bare heading), while the server puts the context first with a line on where it is from (`promptNotice`). Both
  layouts share that order, so it does not decide a comparison.

## The owner's context (issue #1119)

The Bot keeps what it learns of the owner in its notes directly under `/memories/context/`: his people (role,
relation, language, how he addresses them), his recurring processes ("when ThanhTV sends a CV, it goes to cô Laura's
candidate sheet"), his links, projects and teams, each entry with where it was learned. The core,
`/memories/context/owner.md`, keeps his processes, his lasting rules and a short line for each important person and
project; a topic note beside it keeps the details of one subject (a client, a project, a group) and starts with a
frontmatter of its `title`, `description` and `aliases` (issue #1468).

- Every run of the Bot's Routines, `triage` and `brief` included, begins with the core as it was when the run began
  (as Hermes gives its `USER.md` at a session's start), then the list of topic notes, each by its path and its
  frontmatter (OpenMausBot's topic index). A run reads a topic note with `memory` `view` when its subject comes up.
  With no topic note there is no list.
- `triage` enriches them itself: a fact an item needs and the notes lack is looked up with its read tools; what the
  owner changed in his Inbox since the last run (an item he added, dropped, edited or reopened) is read as a rule it
  missed, the check naming that moment (`woke` in its state); and at its end the run adds what it learned. They are
  the one part of the Bot's memory a read run may change.
- Nobody watches a read run, so it may only add to them: `create` a topic note, or `insert` lines. The server refuses
  its `str_replace`, `delete` and `rename` with a message that says so, as Hermes lets an unattended background review
  only add (`tools/memory_tool.py`, `_background_delete_gate`; its issue 105921; owner, 2026-12-03). A change or a
  removal the run thinks is needed goes in its answer, for the owner. The rule holds for any turn that is not the
  owner's, not only a read run's: the brief, a full run, however it was started, a background command's wake-up, any
  chat. Only when the owner writes in a chat is it his turn, and then these notes can be changed there, in the
  triage's chat too (Hermes's gate holds while a review runs unattended, `tools/skill_provenance.py:43-44`).
- Each note holds at most 8,192 bytes, a note's limit: a change past it is refused, and the run leaves the notes as
  they are and names the fact that was not saved in its answer. Moving details from the core to a topic note is the
  owner's, with a chat of the Bot (#1468 step 4).
- The owner reads and edits them on the Bot's page, under Notes (a read run cannot write the Bot's folder, so they
  are not files of the Files panel), or asks the Bot in a chat to change them. Nothing is to be made for them: the
  first run that learns something creates the core.

## Turn the Thư ký Bot off

Until 2026-11-23 these Routines ran on a Bot of their own, "Thư ký", made by an earlier `setup.sh`. Once the main
Bot's `triage` runs:

- `hypomnema routines list --bot "Thư ký"` gives its Routines' ids; `hypomnema routines pause <id>` stops each, and
  `hypomnema routines rm <id>` removes one with its runs.
- Its Lark Channel, if one was set: `hypomnema channels lark set thu-ky --off`.
- The Bot itself, once nothing of it is wanted: `hypomnema bots rm "Thư ký"` (refused while Routines or Lark Channels
  use it).

Its Inbox items stay: the Inbox is the owner's, not the Bot's.

## Once: the temporary morning-brief's list

Before these Routines, a temporary `morning-brief` Routine of the main Bot kept its own list,
`files/morning/open.md` in the main Bot's folder. Before removing it, move its open items into the Inbox, once:

1. In a chat with the main Bot, ask it to read `files/morning/open.md` and, for each line still open, look in the
   Inbox (`inbox_list`) and add what is not there yet with `inbox_add`, from that chat, with the source and the
   quote the line names; a line it cannot place is proposed.
2. Check the items it added (the Inbox page, or `hypomnema inbox list --state proposed,open`).
3. Remove the Routine: `hypomnema routines list` gives the id of `morning-brief`, `hypomnema routines rm <id>`
   removes it. The file may stay as it is or be removed by hand.

## The two-day trial (owner, 2026-11-21)

Run it on zm for two days before relying on it. Each day, look at the items it added (the Inbox page, or
`hypomnema inbox list --state proposed,open --stale`) and at its drafts (Needs you), and at what each run read and
did (the `triage` Routine's runs, each with its chat).

## Turn it off

- `hypomnema routines list --bot <the Bot>` gives the Routines' ids.
- `hypomnema routines pause <id>` stops one; `hypomnema routines resume <id>` starts it again.
- `hypomnema routines rm <id>` removes one with its runs.

## What it can and cannot do

- In `triage`'s runs, and in its check, the Bot reads the owner's accounts it was given and writes only to the
  Inbox and to its note of the owner's context: every send and every write outside the control plane is refused at
  once, never asked (read-only Routines, #956). This is what keeps the triage from sending, now that the Bot also
  has send tools for its chats.
- In the Bot's chats, its Lark chat with the owner included, a send waits for the owner's approval, as for any of
  its work there.
- A broken account is one "Log in again: <account>" item, kept and closed by the server from the Bot's reads.
