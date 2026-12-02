// The live replay of the triage's decision (issue #1216, decision 9): triage-decision-replay.mjs's replay of the
// triage's cases against the real decision models, through the model gateway's POST /v1/systemone. It may spend money
// (OpenRouter's paid Jev, at the end of the gateway's order) and sends the cases' text to the decision models'
// vendors, so it runs only when asked, with the owner's go-ahead:
//
//   THU_KY_DECIDE_EVAL=1 HYPOMNEMA_GATEWAY_URL=<the gateway's root> HYPOMNEMA_GATEWAY_KEY=<a gateway key that may make
//     decisions> [THU_KY_DECIDE_MODEL=<provider>/<model>] [THU_KY_CASES=<file>] \
//     node --test deploy/thu-ky/triage-decision.eval.mjs
//
// OpenRouter's models need the owner's OpenRouter key added as an Account of the openrouter provider; OpenCode's free
// Jev, at the head of the order, needs none. THU_KY_DECIDE_MODEL asks one model instead of the gateway's order, to
// compare them; THU_KY_CASES another file of cases, such as the real ones kept in the main Bot's folder on zm
// (thu-ky/triage-cases.real.json; the repository's are made up). Its name is not *.test.mjs, so CI never runs it, as
// OpenMausBot's live eval runs only with its switch and a key (server/decider/room-routing.eval.test.ts). As that eval,
// it waits 10 s for an answer, to measure it rather than cut it at the check's 4 s, and says how many took longer.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { gatewayDecide, replay, report } from "./triage-decision-replay.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const live = process.env.THU_KY_DECIDE_EVAL === "1";

test("the triage's decision replays the cases against the real decision models", {
  timeout: 1_800_000,
  skip: !live && "set THU_KY_DECIDE_EVAL=1, HYPOMNEMA_GATEWAY_URL and HYPOMNEMA_GATEWAY_KEY, with the owner's go-ahead",
}, async () => {
  const url = process.env.HYPOMNEMA_GATEWAY_URL ?? "";
  const key = process.env.HYPOMNEMA_GATEWAY_KEY ?? "";
  assert.notEqual(url, "", "set HYPOMNEMA_GATEWAY_URL to the gateway's root");
  assert.notEqual(key, "", "set HYPOMNEMA_GATEWAY_KEY to a gateway key that may make decisions");
  const file = process.env.THU_KY_CASES ? resolve(process.env.THU_KY_CASES) : join(here, "triage-cases.json");
  const { cases } = JSON.parse(readFileSync(file, "utf8"));
  const decide = gatewayDecide({ url, key, model: process.env.THU_KY_DECIDE_MODEL });
  const result = await replay(cases, { decide, timeoutMs: 10_000 });
  console.log(report(result));
  assert.deepEqual(result.rows.flatMap((r) => r.answers.filter((a) => a.error).map((a) => `${r.name}: ${a.error}`)), []);
});
