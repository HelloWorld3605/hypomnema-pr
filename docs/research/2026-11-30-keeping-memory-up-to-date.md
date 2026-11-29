# Keeping memory up to date: a full note, background upkeep, and who wrote a message

Date: 2026-11-30. Question from the owner (issue #1468): what do the references do to keep memory up to date in the
background, and what is Hypomnema missing? This follows
[2026-11-18-long-term-memory.md](2026-11-18-long-term-memory.md). It is research, not an approved design.

## Sources

A sub-agent read the clones in `.tmp/` in two rounds, and upstream pull requests and issues with `gh`: hermes-agent
`e93b3da9`, openmausbot `c175749a`, openclaw `e0cdb71c`, codex `345f166d`, coder `c1fec5f6`, onyx `da837e69`,
open-webui `b0e6098e`, librechat `9529c99f` and omi `13058a13`. The clones are shallow.

**Checked again directly.** Code:

- OpenMausBot: its capture prompt and the step that files facts, the facts it learns for About me, `makeRoom`, the
  organize prompt, part of tidy, the opening comment and limits of its dream step, and the dream's filter of requests.
- Hermes: the review's trigger and prompt, the gate on unattended changes, and the refusal of a lone add at the limit.
- Coder's refusal when full, OpenClaw's `classifySessionMessageOrigin`, and Open WebUI's two defaults.

Documents and issues: OpenMausBot's 2026-09-26 decision, part of OpenClaw's dreaming page, and the openings of Hermes
issues 30220, 42405 and 105921. **Everything else here is the sub-agent's report. Check it before relying on it.**

## Three jobs

| Job | References |
|---|---|
| Capture: learn from a chat | OpenMausBot after 2 quiet minutes or 6 turns, with evidence quoted and checked. Hermes after 10 user turns by default. Open WebUI also has an interval of 10 turns, off by default |
| Tidy: merge, correct, move | OpenMausBot nightly, with at most 20% of the entries marked as contradicted in a pass. Replaced entries are struck through, not deleted. Coder reminds its agent from 80% full |
| Dreaming | OpenMausBot: facts that show only across chats. OpenClaw: strong short-term signals move into `MEMORY.md`, within a limit on how much may be replaced. Codex has a similar consolidation step, off by default. No reason was found for that default |

## When memory is full

| Product | What happens |
|---|---|
| OpenMausBot | `makeRoom` moves struck, then expired, then the oldest entries that are not core to `memory/archive.md`. **The archive is written before the entry leaves `MEMORY.md`** (`server/workspace.ts`, `makeRoom` and its caller). Separately, `organize` moves details about one subject into topic files. Its prompt never moves the person's rules or core facts (`server/memory-organize.ts`). The sub-agent reports that it checks the topic file before it removes the line. Nobody checked in the code that the archive can be searched |
| Hermes | A lone add over the limit is refused, and the agent is shown the entries to shorten or remove in one batch (`tools/memory_tool_store.py`, `_add_overflow`). There is no archive. A background review's changes and removals wait for approval |
| Coder | A save past 200 notes is refused, and the agent is told to merge or drop notes. Nothing cleans up in the background (`chattool/memory.go`) |
| OpenClaw (reported) | What does not fit is held back, or the oldest generated blocks are dropped. A rewrite is refused if it replaces more than 25% of the entries by default. It keeps the last 8 versions from before a rewrite. No command to restore one was found |
| Codex (reported) | A second phase removes stale material. Its diff is deleted afterwards, so that removed content is not kept |
| Onyx (reported) | Past 10 memories, the oldest is deleted silently. Its pull request, 8331, gives no reason for 10 |

## Who wrote a message

- OpenClaw marks each message `owner`, `agent`, `system` or `untrusted`. A user message is the owner's only when
  `senderIsOwner` is true (`packages/memory-host-sdk/src/host/session-provenance.ts`). Nobody checked what that flag
  says for an API or CLI client.
- OpenMausBot's dream leaves out automation, other senders, other bots, webhooks, relayed messages and messages sent
  through its API (`server/memory-dream.ts`). The sub-agent reports that its capture step checks less.
- The sub-agent found no such field per message in Hermes. It did not read how each gateway sets a message's origin.

## Failures they met

- Hermes 105921: a background review deleted four standing permission rules, and nothing told the user.
- Hermes 42405: at the limit, failed replacements could loop until the user got no reply.
- Hermes 30220: its review prompts led it to save things in the wrong store.
- OpenMausBot first asked people to approve each fact for About me. After hand testing, its plan says that people
  "will not do" that (`docs/plans/2026-09-25-memory-layer.md`). It now adds them itself, lists each one and lets the
  person remove it.
- Reported, not checked: OpenClaw issue 206625 (a wrong field name made every consolidation fall back to append-only)
  and Hermes issue 98330 (with nowhere to review them, waiting writes piled up).

## Measured on production

Read only, v0.9.149, 2026-11-30. Only counts are kept here.

**The note of the owner's context** (`/memories/context/owner.md`, issue #1119) held 8,182 of 8,192 bytes:

- From 25 to 29 November (UTC), 169 of the 352 recorded writes since #1119 were refused as too long, 4 failed for other reasons and 179
  succeeded. Copies in `codemode` results are not counted.
- 97 chats and runs wrote it, and 75 had a refusal. A later write in the same chat or run succeeded in 61 of these,
  and none did in 14.
- All 179 successful writes were replayed in order, and the result matches the current note. 79 of them made it
  shorter. The note has had 198 different entry lines. 37 are still there word for word, and 161 were changed or
  removed.
- Each of the 161 was compared with the current note by its words of four or more characters:

  | Share of its words still in the note | Lines |
  |---|---|
  | At least 80% | 69 |
  | 50% to 79% | 75 |
  | Less than 50% | 17 |

  For 2 of the 17, at least 80% of the words were found across the note and the other memories. **15 were not mostly
  found.** No link was removed.

This compares words, not meaning. Older versions of one entry count as separate lines. The 15 may be lost, outdated or
corrected on purpose, and facts may also be missing from the other 144. Nobody has read these lines, so **the count
does not show how many facts were lost**.

**Who wrote the messages:** `chat_messages.role = owner` also covers messages sent with the owner's CLI token. No
column says which client sent a message. Of the 1,031 such messages, 781 match commands that local agents ran, and 132
do not. Another 118 were left out: too short to check, unclear, or from another sender, a group or a wake-up. No match
does not prove that the owner wrote a message. The method and its limits are in issue #1468.

## What follows

Capture cannot safely rely on `role = owner`. The full note is the first need that has been shown, and any change to
it needs its own approved design. Nothing measured here shows a need for capture or dreaming.
