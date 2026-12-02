// The live replay of the triage's decision (issue #1216, decision 9): triage-decision-replay.mjs's replay of the
// triage's cases with the real models: today's triage and the decision's each run with a real Claude Code, as
// triage.eval.mjs runs a case, and the decision model asked through the model gateway's POST /v1/systemone. It spends
// money (the triage's runs, and OpenRouter's paid Jev at the end of the gateway's order) and sends the cases' text to
// the decision models' vendors, so it runs only when asked, with the owner's go-ahead:
//
//   THU_KY_DECIDE_EVAL=1 HYPOMNEMA_GATEWAY_URL=<the gateway's root> HYPOMNEMA_GATEWAY_KEY=<a gateway key that may make
//     decisions> [THU_KY_CLAUDE=<the claude to run>] [HYPOMNEMA_TEST_CLAUDE_MODEL=<its model>] \
//     [THU_KY_DECIDE_MODEL=<provider>/<model>] [THU_KY_CASES=<file>] [THU_KY_PROMPT=<file>] \
//     node --test deploy/thu-ky/triage-decision.eval.mjs
//
// on a node with the gateway (ANTHROPIC_BASE_URL), as triage.eval.mjs. OpenRouter's models need the owner's OpenRouter
// key added as an Account of the openrouter provider; OpenCode's free Jev, at the head of the order, needs none.
// THU_KY_DECIDE_MODEL asks one model instead of the gateway's order, to compare them; THU_KY_CASES another file of
// cases, such as the real ones kept in the main Bot's folder on zm (thu-ky/triage-cases.real.json; the repository's
// are made up). Its name is not *.test.mjs, so CI never runs it, as OpenMausBot's live eval runs only with its switch
// and a key (server/decider/room-routing.eval.test.ts). As that eval, it waits 10 s for an answer, to measure it
// rather than cut it, and scores it at the check's 4 s: a later answer is none to the check.
import assert from "node:assert/strict";
import { test } from "node:test";

import { fromEnvironment, replay, report } from "./triage-decision-replay.mjs";

const live = process.env.THU_KY_DECIDE_EVAL === "1";

test("the triage's decision replays the cases against today's triage, with the real models", {
  timeout: 7_200_000,
  skip: !live && "set THU_KY_DECIDE_EVAL=1, HYPOMNEMA_GATEWAY_URL and HYPOMNEMA_GATEWAY_KEY, with the owner's go-ahead",
}, async () => {
  const { cases, ...options } = fromEnvironment();
  const result = await replay(cases, { ...options, waitMs: 10_000 });
  console.log(report(result));
  assert.deepEqual(result.rows.flatMap((r) => r.answers.filter((a) => a.error && !a.late)
    .map((a) => `${r.name}: ${a.error}`)), []);
});
