package modelgateway_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// triageDecisionRequest is the triage's one choice question for a conversation (issue #1216, decision 8), as the
// Thư ký Bot's check builds it: deploy/thu-ky/triage-decision.test.mjs checks that the check builds this file, and
// writes it with THU_KY_UPDATE=1, as agentapi's TestTheTriageEvalHasTheBotsTools writes triage-tools.json for the
// other side.
const triageDecisionRequest = "../../../deploy/thu-ky/triage-decision-request.json"

// triageAnswer is a decision model's answer to the triage's question, in System One's shape.
const triageAnswer = `{"model":"jev-1.13-free","answers":{"triage":{"choice":"reply",` +
	`"probabilities":{"reply":0.91,"important":0.06,"done":0.01,"skip":0.02},"confidence":0.91}},` +
	`"usage":{"input_tokens":512,"output_tokens":1,"cost":0}}`

// Scenario (issue #1216, decision 9): the triage's question, as the check asks it, goes through POST /v1/systemone
// with no model: the gateway takes its shape, asks the head of its own order, OpenCode's free Jev, with the state and
// the question as they came, and gives the answer back byte for byte, recorded as one usage row.
func TestTheTriagesQuestionGoesThroughTheGateway(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.FromSlash(triageDecisionRequest))
	require.NoError(t, err)

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{"jev-1.13-free": plain(http.StatusOK, triageAnswer)})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{none: true})

	status, _, body := g.decide(t, g.key, string(raw))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, triageAnswer, body)
	assert.Zero(t, upstream.got.calls(), "OpenRouter is not asked")

	_, sent := free.got.last(t)

	var want, got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &want))
	require.NoError(t, json.Unmarshal([]byte(sent), &got))
	assert.JSONEq(t, `"jev-1.13-free"`, string(got["model"]))
	assert.JSONEq(t, string(want["state"]), string(got["state"]))
	assert.JSONEq(t, string(want["questions"]), string(got["questions"]))

	u := g.lastUsage(t)
	assert.Equal(t, "opencode-free/jev-1.13-free", u.Model)
	assert.Equal(t, int64(512), u.Tokens.Prompt)
}
