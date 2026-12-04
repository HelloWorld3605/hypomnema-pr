// Issue #1182, rebuilt on one model in #1206: the triage prompt's replay cases, in triage-cases.json, each run with
// triage.md and a real model through Claude Code (the gateway, ANTHROPIC_BASE_URL, on a node) against
// triage-world.mjs, the server's own tools (triage-tools.json) over a fake of the owner's world (triage-fake.mjs). It
// costs a model's runs, so it runs only when THU_KY_EVAL=1 is set:
//
//   THU_KY_EVAL=1 [THU_KY_CASES=<file>] [THU_KY_PROMPT=<file>] [THU_KY_LAYOUT=today|split] \
//     node --test deploy/thu-ky/triage.eval.mjs
//
// and its name is not *.test.mjs, so CI never runs it (inbox-zero runs its model tests only when RUN_AI_TESTS is
// set, apps/web/__tests__/ai-regression/determine-thread-status.test.ts:15-17). THU_KY_CASES names another file of
// cases, such as the real ones kept in the main Bot's folder on zm (thu-ky/triage-cases.real.json; owner,
// 2026-11-27: real cases stay private, the repository is public); THU_KY_PROMPT another prompt, such as main's
// triage.md for a baseline. HYPOMNEMA_TEST_CLAUDE names the Claude Code to run (claude by default),
// HYPOMNEMA_TEST_CLAUDE_MODEL its model (its default when unset). Each case is a world: the check's lines are what
// new-messages.mjs prints for it, and what the run added, changed and closed, and the Inbox it left, are compared
// with what the case expects (README.md, "The replay cases"). THU_KY_LAYOUT (issue #1585) runs the cases in today's
// layout of the owner's context, one note and the default, or in #1468's split, a core beside topic notes; a case
// with layouts is also checked for what its layout expects of the memory (triage-memory.mjs judgeMemory): the notes
// read before the Inbox changed, where the facts ended, and the run's answer.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import { memoryLog } from "./triage-memory.mjs";
import { checkLines, judge, runTriage, worldOf } from "./triage-run.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const casesFile = process.env.THU_KY_CASES ? resolve(process.env.THU_KY_CASES) : join(here, "triage-cases.json");
const prompt = process.env.THU_KY_PROMPT ? resolve(process.env.THU_KY_PROMPT) : join(here, "..", "..", "internal", "controlplane", "secretary", "prompts", "triage.md");
const { cases } = JSON.parse(readFileSync(casesFile, "utf8"));
const claude = process.env.HYPOMNEMA_TEST_CLAUDE || "claude";
const model = process.env.HYPOMNEMA_TEST_CLAUDE_MODEL;
const layout = process.env.THU_KY_LAYOUT || "today";

describe(`the triage prompt's replay cases (issues #1182, #1206), ${layout} layout`, {
  concurrency: 4,
  skip: process.env.THU_KY_EVAL !== "1" && "set THU_KY_EVAL=1 to run the triage prompt's cases with a real model",
}, () => {
  for (const c of cases) {
    it(c.name, { timeout: 900_000 }, async () => {
      const world = worldOf(c, layout);
      const { text, wake, lines } = await checkLines(c, world);
      assert.ok(wake, `the case's messages wake the Bot:\n${text}`);
      for (const word of c.expect.unseen ?? []) {
        assert.ok(!text.includes(word), `the check skips ${word} before any model:\n${text}`);
      }
      const run = await runTriage({ claude, model, lines, world, prompt });
      const { calls, models, answer } = run;
      const said = `${lines.join("\n")}\nmodels: ${models.join(", ")}\n${JSON.stringify(calls.filter((x) =>
        x.name.startsWith("inbox_") && x.name !== "inbox_list" && x.name !== "inbox_get"), null, 1)}\nmemory: ` +
        `${JSON.stringify(memoryLog(calls))}\nanswer: ${answer}`;
      // What the case expects of the run (triage-run.mjs judge, shared with the replay of the triage's decision).
      assert.deepEqual(judge(c, run, layout), [], said);
      console.log(`${c.name}: passed (${layout}, ${models.join(", ")})\n  ${lines[0]}\n  memory: ` +
        JSON.stringify(memoryLog(calls)));
    });
  }
});
