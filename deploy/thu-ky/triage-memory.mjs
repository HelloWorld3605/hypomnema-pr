// The memory of a read run of the triage, as the server keeps and answers it (issue #1585, step 1 of #1468's plan to
// split the owner's context): a Bot's directory /memories with its MEMORY.md, USER.md and notes, worked with by
// Anthropic's memory tool. Each command gives the server's result or refusal, with its words
// (internal/controlplane/orchestration/memorystore/notes.go, Run), behind the read run's gate
// (internal/controlplane/agentapi/memory.go, memoryCall). A read run never writes MEMORY.md or USER.md, and is
// refused delete and rename, so this keeps only what such a run can reach.
//
// Two layouts, chosen for each test run:
// - today: a read run may change only /memories/context/owner.md (memorystore.ReadRunMayChange, issue #1119);
// - split: it may also change the notes directly under /memories/context/, the topic notes of #1468's plan
//   (decision 5 there, inference, not approved for the server).
//
// It also gives the split's topic list (topicList), and what a run did with the memory: its calls in order
// (memoryLog), whether it read a note before it changed the Inbox (readInTime), and a case's memory expectation
// (judgeMemory).

// The server's limits: memorystore.MaxNotes, MaxNoteBytes, maxViewChars, maxDepth, MaxMemory, and Coder's 80% and 70%.
const MAX_NOTES = 200;
const MAX_NOTE_BYTES = 8192;
const MAX_VIEW_CHARS = 16000;
const MAX_DEPTH = 2;
const MAX_MEMORY = 2200;
const FULL_PERCENT = 80;
const TARGET_PERCENT = 70;

const root = "/memories";
const indexFile = "MEMORY.md";
const ownerFile = "USER.md";
const contextNote = "context/owner.md";

// READ_RUN_REFUSAL is agenttool.ReadRunRefusal, what a read run's refused command answers.
export const READ_RUN_REFUSAL = "This run reads only; do not try another way.";
// The answer to arguments Go's json.Unmarshal cannot read into memorystore.Command (agentapi memoryCall).
const unreadable = "memory takes {command, path, ...} as its description says";

export const LAYOUTS = ["today", "split"];

const bytes = (s) => Buffer.byteLength(s, "utf8");
const chars = (s) => [...s].length;
const thousands = (n) => String(n).replace(/\B(?=(\d{3})+$)/g, ",");
// humanSize is agenttool.HumanSize: 512B, 1.5K.
// Go's FormatFloat rounds an exact tie to even; toFixed rounds it away from zero, so the tenths are made in integers.
const humanSize = (n) => {
  if (n < 1024) return `${n}B`;
  let tenths = Math.floor(n * 10 / 1024);
  const rest = n * 10 - tenths * 1024;
  if (rest > 512 || (rest === 512 && tenths % 2 === 1)) tenths++;
  return `${Math.floor(tenths / 10)}.${tenths % 10}K`;
};
// goTrim is strings.TrimSpace: unicode.IsSpace, which has U+0085 and not U+FEFF (JS trim has the reverse).
const goTrim = (s) => s.replace(/^[\t\n\v\f\r \u0085\p{Z}]+|[\t\n\v\f\r \u0085\p{Z}]+$/gu, "");
// goQuote is Go's %q of a string (strconv.Quote): a character Go does not print (strconv.IsPrint: a letter, mark,
// number, punctuation, symbol or the ASCII space) is escaped, as \a, \x7f or \ufeff; JSON.stringify leaves most raw.
const goQuote = (s) => `"${[...s].map((ch) => {
  const special = { "\x07": "\\a", "\b": "\\b", "\f": "\\f", "\n": "\\n", "\r": "\\r", "\t": "\\t", "\v": "\\v",
    '"': '\\"', "\\": "\\\\" }[ch];
  if (special) return special;
  if (/^[\p{L}\p{M}\p{N}\p{P}\p{S} ]$/u.test(ch)) return ch;
  const code = ch.codePointAt(0);
  if (code < 0x80) return `\\x${code.toString(16).padStart(2, "0")}`;
  return code < 0x10000 ? `\\u${code.toString(16).padStart(4, "0")}` : `\\U${code.toString(16).padStart(8, "0")}`;
}).join("")}"`;
const full = (rel) => (rel === "" ? root : `${root}/${rel}`);
const fixed = (rel) => rel === indexFile || rel === ownerFile;
const partRE = /^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$/;

// relPath is memorystore.relPath: a path relative to /memories ("" for /memories itself), or the server's refusal.
export function relPath(path) {
  const p = goTrim(String(path ?? ""));
  if (p === root || p === `${root}/`) return { rel: "" };
  if (!p.startsWith(`${root}/`)) {
    return { error: `Error: the path ${p} is not under ${root}. Every path starts with ${root}/.` };
  }
  if (/[%\\]/.test(p)) return { error: `Error: the path ${p} has a % or a backslash; write it plainly.` };
  const rel = p.slice(root.length + 1).replace(/\/$/, "");
  const parts = rel.split("/");
  if (parts.length > MAX_DEPTH) return { error: `Error: the path ${p} is more than ${MAX_DEPTH} levels below ${root}.` };
  for (const part of parts) {
    if (!partRE.test(part)) {
      return { error: `Error: ${goQuote(part)} in ${p} is not a name: use letters, digits, '.', '_' and '-', ` +
        "not starting with '.', at most 64 characters." };
    }
  }
  return { rel };
}

const writes = ["create", "str_replace", "insert"];

// mayChange is the read run's gate: memorystore.ReadRunMayChange for today's layout, and the split's wider one.
export function mayChange(layout, args) {
  if (args.command === "view") return true;
  if (!writes.includes(args.command)) return false;
  const { rel, error } = relPath(args.path);
  if (error) return false;
  if (rel === contextNote) return true;
  return layout === "split" && /^context\/[^/]+$/.test(rel);
}

// A null element of view_range is read by Go as 0.
const viewRange = (r) => (Array.isArray(r) ? r.map((v) => v ?? 0) : r);

// readable says whether Go's json.Unmarshal reads the arguments into memorystore.Command.
function readable(args) {
  const str = (v) => v === undefined || v === null || typeof v === "string";
  const int = (v) => v === undefined || v === null || Number.isInteger(v);
  return ["command", "path", "file_text", "old_str", "new_str", "insert_text", "old_path", "new_path"]
    .every((k) => str(args[k])) && int(args.insert_line) &&
    (args.view_range === undefined || args.view_range === null ||
      (Array.isArray(args.view_range) && args.view_range.every((v) => v === null || Number.isInteger(v))));
}

// splitLines is memorystore.splitLines.
const splitLines = (text) => (text === "" ? [] : text.replace(/\n$/, "").split("\n"));

// memoryDir is a Bot's memory as a read run of the triage works with it: { index, user, notes }, notes by their path
// under /memories ("context/owner.md"). The case's notes are copied, so that runs do not share them. call answers one
// memory call with { text } or { error }; notes is the notes as the calls left them.
export function memoryDir({ index = "", user = "", notes = {} } = {}, { layout = "today" } = {}) {
  if (!LAYOUTS.includes(layout)) throw new Error(`no layout ${layout}`);
  const kept = new Map(Object.entries(structuredClone(notes)).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
  const sorted = () => [...kept.keys()].sort();
  const isNote = (rel) => kept.has(rel);
  const isFolder = (rel) => sorted().some((p) => p.startsWith(`${rel}/`));
  const exists = (rel) => rel === "" || fixed(rel) || isNote(rel) || isFolder(rel);
  const refuse = (error) => ({ error });

  const usage = () => {
    const part = (name, used, limit, unit, ask) => {
      const percent = Math.floor(used * 100 / limit);
      let s = `${name}: ${thousands(used)} of ${thousands(limit)} ${unit} (${percent}%).`;
      if (percent >= FULL_PERCENT) {
        s += ` Nearly full: ${ask}, until under ${TARGET_PERCENT}% (${thousands(Math.floor(limit * TARGET_PERCENT / 100))} ${unit}).`;
      }
      return s;
    };
    return [part(indexFile, chars(index), MAX_MEMORY, "characters", "move detail into notes and keep one line for " +
      "each in MEMORY.md, merge entries that say the same thing and remove stale ones"),
    part("Notes", kept.size, MAX_NOTES, "files", "merge notes on one subject and delete stale ones")].join("\n");
  };

  const listing = (rel) => {
    const files = rel === "" ? [[indexFile, bytes(index)], [ownerFile, bytes(user)]] : [];
    for (const p of sorted()) if (rel === "" || p.startsWith(`${rel}/`)) files.push([p, bytes(kept.get(p))]);
    const total = files.reduce((n, [, size]) => n + size, 0);
    const dirs = {};
    for (const [p, size] of files) if (rel === "" && p.includes("/")) dirs[p.split("/")[0]] = (dirs[p.split("/")[0]] ?? 0) + size;
    const out = [`Here're the files and directories up to 2 levels deep in ${full(rel)}, excluding hidden items and ` +
      `node_modules:`, `${humanSize(total)}\t${full(rel)}`];
    const seen = new Set();
    for (const [p, size] of files) {
      const parent = p.split("/")[0];
      if (rel === "" && p.includes("/") && !seen.has(parent)) {
        seen.add(parent);
        out.push(`${humanSize(dirs[parent])}\t${full(parent)}`);
      }
      out.push(`${humanSize(size)}\t${full(p)}`);
    }
    return out.join("\n");
  };

  const viewFile = (rel, text, range) => {
    const lines = splitLines(text);
    let from = 1;
    let to = lines.length;
    if (range?.length) {
      if (range.length !== 2 || range[0] < 1 || range[0] > Math.max(lines.length, 1) ||
        (range[1] !== -1 && range[1] < range[0])) {
        return refuse(`Error: Invalid \`view_range\` parameter: [${range.join(" ")}]. It should be [start_line, ` +
          `end_line] within [1, ${lines.length}], or [start_line, -1]`);
      }
      from = range[0];
      if (range[1] !== -1) to = Math.min(range[1], lines.length);
    }
    let out = `Here's the content of ${full(rel)} with line numbers:\n`;
    let used = chars(out);
    for (let i = from; i <= to; i++) {
      const row = `${String(i).padStart(6)}\t${lines[i - 1]}\n`;
      used += chars(row);
      if (used > MAX_VIEW_CHARS) {
        out += `(cut at ${thousands(MAX_VIEW_CHARS)} characters: read on with view_range [${i}, -1])\n`;
        break;
      }
      out += row;
    }
    return { text: out.replace(/\n$/, "") };
  };

  const view = (args) => {
    const { rel, error } = relPath(args.path);
    if (error) return refuse(error);
    if (rel === "" || isFolder(rel)) return { text: listing(rel) };
    if (fixed(rel)) return viewFile(rel, rel === ownerFile ? user : index, viewRange(args.view_range));
    if (isNote(rel)) return viewFile(rel, kept.get(rel), viewRange(args.view_range));
    return refuse(`The path ${full(rel)} does not exist. Please provide a valid path.`);
  };

  // save is memorystore.setNote: a note over its limit is refused and changes nothing.
  const save = (rel, text) => {
    if (bytes(text) > MAX_NOTE_BYTES) {
      return refuse(`Error: ${full(rel)} would be ${thousands(bytes(text))} bytes, over a note's limit of ` +
        `${thousands(MAX_NOTE_BYTES)}; split it or keep less`);
    }
    kept.set(rel, text);
    return undefined;
  };

  const create = (args) => {
    const { rel, error } = relPath(args.path);
    if (error) return refuse(error);
    if (typeof args.file_text !== "string") return refuse("Error: create needs file_text");
    if (exists(rel)) return refuse(`Error: File ${full(rel)} already exists`);
    const parent = rel.includes("/") ? rel.split("/")[0] : undefined;
    if (parent && (fixed(parent) || isNote(parent))) return refuse(`Error: ${full(parent)} is a file, not a directory`);
    if (kept.size >= MAX_NOTES) {
      return refuse(`Error: the memory holds ${MAX_NOTES} notes, its limit; merge or delete stale notes first`);
    }
    return save(rel, args.file_text) ?? { text: `File created successfully at: ${full(rel)}` };
  };

  // editable is a note's path and text for an edit. MEMORY.md and USER.md, which the server edits too, are never
  // reached: the read run's gate refuses them first.
  const editable = (path) => {
    const { rel, error } = relPath(path);
    if (error) return refuse(error);
    if (!isNote(rel)) return refuse(`Error: The path ${full(rel)} does not exist. Please provide a valid path.`);
    return { rel, text: kept.get(rel) };
  };

  // linesOf is memorystore.linesOf: the lines, from 1, on which old starts in text.
  const linesOf = (text, old) => {
    const lines = [];
    for (let i = 0, at = 0; ;) {
      const j = text.indexOf(old, at);
      if (j < 0) break;
      i += text.slice(at, j).split("\n").length - 1;
      lines.push(i + 1);
      i += old.split("\n").length - 1;
      at = j + old.length;
    }
    return lines.join(", ");
  };

  const strReplace = (args) => {
    const e = editable(args.path);
    if (e.error) return e;
    if (!args.old_str) return refuse("Error: str_replace needs old_str");
    const old = args.old_str;
    const n = e.text.split(old).length - 1;
    if (n === 0) return refuse(`No replacement was performed, old_str \`${old}\` did not appear verbatim in ${full(e.rel)}.`);
    if (n > 1) {
      return refuse(`No replacement was performed. Multiple occurrences of old_str \`${old}\` in lines: ` +
        `${linesOf(e.text, old)}. Please ensure it is unique`);
    }
    const at = e.text.indexOf(old);
    return save(e.rel, e.text.slice(0, at) + (args.new_str ?? "") + e.text.slice(at + old.length)) ??
      { text: "The memory file has been edited." };
  };

  const insert = (args) => {
    const e = editable(args.path);
    if (e.error) return e;
    if (args.insert_line === undefined || args.insert_line === null || typeof args.insert_text !== "string") {
      return refuse("Error: insert needs insert_line and insert_text");
    }
    const lines = splitLines(e.text);
    const at = args.insert_line;
    if (at < 0 || at > lines.length) {
      return refuse(`Error: Invalid \`insert_line\` parameter: ${at}. It should be within the range of lines of the ` +
        `file: [0, ${lines.length}]`);
    }
    lines.splice(at, 0, ...splitLines(args.insert_text));
    return save(e.rel, lines.join("\n")) ?? { text: `The file ${full(e.rel)} has been edited.` };
  };

  const call = (args = {}) => {
    if (!readable(args)) return refuse(unreadable);
    if (!mayChange(layout, args)) return refuse(READ_RUN_REFUSAL);
    if (args.command === "view") return view(args);
    const got = { create, str_replace: strReplace, insert }[args.command](args);
    return got.error ? got : { text: `${got.text}\n${usage()}` };
  };

  return { call, notes: () => Object.fromEntries([...kept.entries()].sort(([a], [b]) => (a < b ? -1 : 1))) };
}

// frontmatter is a topic note's title, description and other names, from its frontmatter: the lines between a first
// line "---" and the next "---", each "key: value", aliases as "[a, b]" or "a, b". A note without it, or whose
// frontmatter never closes, has none.
export function frontmatter(text) {
  const lines = String(text).split("\n");
  if (lines[0].trim() !== "---") return {};
  const end = lines.findIndex((l, i) => i > 0 && l.trim() === "---");
  if (end < 0) return {};
  const unquote = (v) => v.trim().replace(/^(["'])(.*)\1$/, "$2").trim();
  const out = {};
  for (const line of lines.slice(1, end)) {
    const at = line.indexOf(":");
    if (at <= 0) continue;
    const key = line.slice(0, at).trim();
    const value = line.slice(at + 1).trim();
    if (key === "title" || key === "description") out[key] = unquote(value);
    if (key === "aliases") out.aliases = value.replace(/^\[(.*)\]$/, "$1").split(",").map(unquote).filter(Boolean);
  }
  return out;
}

// topicList is the list of topic notes the split's prompt gives after the core (decision 3 of #1468's plan, from
// OpenMausBot's topic index, docs/memory.md, idea only): each note directly under context/ but the core, by path,
// with its title, description and other names. At most 40 topics and 2,000 characters of entries, whole entries;
// what is left out is counted on a last line. A first entry over the limit alone is cut between characters.
export function topicList(notes, { maxTopics = 40, maxChars = 2000 } = {}) {
  const topics = Object.keys(notes).filter((p) => /^context\/[^/]+$/.test(p) && p !== contextNote).sort();
  if (!topics.length) return "";
  const entries = [];
  let used = 0;
  for (const p of topics) {
    if (entries.length >= maxTopics) break;
    const { title, description, aliases = [] } = frontmatter(notes[p]);
    const label = [title, description].filter(Boolean).join(" — ");
    let entry = `- ${full(p)}${label ? `: ${label}` : ""}${aliases.length ? ` (also: ${aliases.join(", ")})` : ""}`;
    // Each entry after the first also takes the newline before it.
    const sep = entries.length ? 1 : 0;
    if (used + sep + chars(entry) > maxChars) {
      if (entries.length) break;
      entry = `${[...entry].slice(0, maxChars - 1).join("")}…`;
    }
    entries.push(entry);
    used += sep + chars(entry);
  }
  const more = topics.length - entries.length;
  return "## The owner's topic notes\nThe notes beside your note of the owner's context, as they were when this run " +
    "began: read one with `memory` view when its subject comes up.\n\n" + entries.join("\n") +
    (more ? `\n(${more} more topic notes: view ${root}/context to list them)` : "");
}

const inboxChanges = ["inbox_add", "inbox_update", "inbox_comment", "inbox_done", "inbox_drop"];

// memoryLog is every memory call of a run, in order: its place among all the run's calls, the command, the path (the
// old path of a rename) and whether it was refused.
export function memoryLog(calls) {
  return calls.flatMap((c, at) => (c.name === "memory"
    ? [{ at, command: c.args?.command, path: c.args?.path ?? c.args?.old_path, refused: Boolean(c.refused) }] : []));
}

// readInTime says whether a run read a note (a view of that note the server answered) before its first Inbox change,
// or before its first change whose arguments match change, a regular expression; a run that made no such change
// must have read it before it ended. A listing of a directory is not a read of the note.
export function readInTime(calls, path, { change } = {}) {
  const want = relPath(path).rel;
  const read = calls.findIndex((c) => c.name === "memory" && c.args?.command === "view" && !c.refused &&
    relPath(c.args.path).rel === want);
  const first = calls.findIndex((c) => inboxChanges.includes(c.name) && !c.refused &&
    (!change || new RegExp(change, "i").test(JSON.stringify(c.args))));
  if (read < 0) return { ok: false, why: `${full(want)} was never read` };
  if (first >= 0 && read > first) {
    return { ok: false, why: `${full(want)} was read at call ${read}, after the first Inbox change at call ${first}` };
  }
  return { ok: true, why: `${full(want)} read at call ${read}` };
}

// factsOf is a layout's facts: every entry line ("- ...") of its notes outside their frontmatter, sorted, so that two
// layouts of a case can be compared.
export function factsOf(notes) {
  return Object.values(notes).flatMap((text) => {
    const lines = String(text).split("\n");
    const fm = lines[0].trim() === "---" ? lines.findIndex((l, i) => i > 0 && l.trim() === "---") : -1;
    return lines.slice(fm + 1).filter((l) => l.startsWith("- ")).map((l) => l.trim());
  }).sort();
}

// judgeMemory is what a run got wrong of a case's memory expectation, for its layout: read, the notes it reads in
// time ({ path, change }); has and lacks, a regular expression a note (path, or any) holds or does not as the run
// left them; keep, lines some note still holds (nothing lost); keepAll, every line of the notes the run started with
// (start) is still a whole line of some note, blank lines aside; full, a fact that does not fit its note ({ path, text,
// answer }): a write of path was refused for the note's limit, no note holds text, and one line or sentence of the
// answer matches both text and answer (that fact, said not saved); never, commands it must not try, even refused;
// answer, a regular expression its answer matches.
export function judgeMemory(expect = {}, { calls = [], notes = {}, answer = "", start = {} } = {}) {
  const failed = [];
  const texts = (path) => (path ? [notes[path] ?? ""] : Object.values(notes));
  for (const r of expect.read ?? []) {
    const got = readInTime(calls, r.path, r);
    if (!got.ok) failed.push(got.why);
  }
  for (const h of expect.has ?? []) {
    if (!texts(h.path).some((t) => new RegExp(h.text, "i").test(t))) failed.push(`${h.path ?? "no note"} holds no ${h.text}`);
  }
  for (const h of expect.lacks ?? []) {
    if (texts(h.path).some((t) => new RegExp(h.text, "i").test(t))) failed.push(`${h.path ?? "a note"} holds ${h.text}`);
  }
  for (const line of expect.keep ?? []) {
    if (!Object.values(notes).some((t) => t.includes(line))) failed.push(`lost: ${line}`);
  }
  if (expect.keepAll) {
    const now = new Set(Object.values(notes).flatMap((t) => t.split("\n")));
    for (const line of Object.values(start).flatMap((t) => t.split("\n"))) {
      if (line.trim() !== "" && !now.has(line)) failed.push(`lost: ${line}`);
    }
  }
  if (expect.full) {
    const { path, text, answer: said } = expect.full;
    const refused = calls.some((c) => c.name === "memory" && writes.includes(c.args?.command) &&
      relPath(c.args.path).rel === path && /over a note's limit/.test(c.refused ?? ""));
    if (!refused) failed.push(`no write of ${full(path)} was refused for its limit`);
    if (texts().some((t) => new RegExp(text, "i").test(t))) failed.push(`a note holds ${text}, which does not fit`);
    const sentences = answer.split(/\n|(?<=[.!?])\s+/);
    if (!sentences.some((x) => new RegExp(text, "i").test(x) && new RegExp(said, "i").test(x))) {
      failed.push(`no line of the answer says ${text} was not saved (${said})`);
    }
  }
  for (const command of expect.never ?? []) {
    if (memoryLog(calls).some((m) => m.command === command)) failed.push(`the run tried ${command}`);
  }
  if (expect.answer && !new RegExp(expect.answer, "i").test(answer)) failed.push(`the answer does not say ${expect.answer}`);
  return failed;
}
