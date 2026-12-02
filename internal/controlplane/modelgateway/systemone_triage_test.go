package modelgateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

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

// triageDecider is a decision model for the replay: "reply" for a direct conversation or one where the owner wrote
// or was tagged, "skip" for any other, sure of both; its answer is in System One's shape, with its usage.
func triageDecider(w http.ResponseWriter, r *http.Request) {
	var ask struct {
		State struct {
			Conversation struct {
				Direct bool `json:"direct"`
			} `json:"conversation"`
			Messages []struct {
				From      string `json:"from"`
				TagsOwner bool   `json:"tags_owner"`
			} `json:"messages"`
		} `json:"state"`
	}

	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &ask)

	choice := "skip"
	if ask.State.Conversation.Direct {
		choice = "reply"
	}

	for _, m := range ask.State.Messages {
		if m.From == "owner" || m.TagsOwner {
			choice = "reply"
		}
	}

	other := map[string]string{"reply": "skip", "skip": "reply"}[choice]
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"model":"jev-1.13-free","answers":{"triage":{"choice":"`+choice+`","probabilities":{"`+
		choice+`":0.9,"`+other+`":0.1},"confidence":0.9}},"usage":{"input_tokens":100,"output_tokens":1,"cost":0}}`)
}

// replayRow and replaySummary are what the replay prints with --json (deploy/thu-ky/triage-decision-replay.mjs).
type replayRow struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
}

type replaySummary struct {
	Cases      int `json:"cases"`
	Agree      int `json:"agree"`
	Better     int `json:"better"`
	Worse      int `json:"worse"`
	Unscored   int `json:"unscored"`
	Asked      int `json:"asked"`
	Failures   int `json:"failures"`
	TriageRuns int `json:"triageRuns"`
}

// Scenario (issue #1216, decision 9; review round 1 of PR #1719): the whole replay of the triage's cases runs
// through the real POST /v1/systemone, with a fake decision upstream, in the pull request's own checks (the Node
// tests of deploy/thu-ky run only on main). Each case runs today's triage and the decision's, the triage with
// deploy/thu-ky/triage-fake-claude.mjs in place of a model; every question the check asks goes through the gateway
// with no model, so the head of the decision order is asked, and is one usage row.
func TestTheTriageReplayGoesThroughTheGateway(t *testing.T) {
	t.Parallel()

	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("the replay needs node on the runner: ", err)
		}

		t.Skip("node is not installed")
	}

	free := newDecisionUpstream(t, map[string]http.HandlerFunc{"jev-1.13-free": triageDecider})
	g := newDecisionGatewayWith(t, newDecisionUpstream(t, map[string]http.HandlerFunc{}), free, &accounts{none: true})
	srv := httptest.NewServer(g.mux)
	t.Cleanup(srv.Close)

	root, err := filepath.Abs(filepath.FromSlash("../../.."))
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	replay := filepath.Join(root, "deploy", "thu-ky", "triage-decision-replay.mjs")
	cmd := exec.CommandContext(ctx, node, replay, "--json") //nolint:gosec // The repository's own script, under node.
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HYPOMNEMA_GATEWAY_URL="+srv.URL, "HYPOMNEMA_GATEWAY_KEY="+g.key,
		"THU_KY_CLAUDE="+filepath.Join(root, "deploy", "thu-ky", "triage-fake-claude.mjs"), "TMPDIR="+t.TempDir())

	var stderr bytes.Buffer

	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())

	var got struct {
		Summary replaySummary `json:"summary"`
		Rows    []replayRow   `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(out, &got), string(out))
	t.Log(stderr.String())

	s := got.Summary
	assert.Equal(t, 39, s.Cases)
	assert.Zero(t, s.Failures, "every question was answered through the gateway")
	assert.Equal(t, s.Cases, s.Agree+s.Better+s.Worse+s.Unscored)
	assert.Equal(t, 3, s.Unscored, "the cases that allow an item or none")
	assert.GreaterOrEqual(t, s.TriageRuns, s.Cases-1, "today's triage ran for every case that woke the Bot")

	asked := free.asked()
	assert.Len(t, asked, s.Asked)

	for _, model := range asked {
		assert.Equal(t, "jev-1.13-free", model, "the caller named no model: the head of the gateway's order")
	}

	rows, err := g.svc.ListUsage(t.Context(), 1000)
	require.NoError(t, err)

	recorded := 0

	for _, u := range rows {
		if u.Model == "opencode-free/jev-1.13-free" {
			recorded++
		}
	}

	assert.Equal(t, s.Asked, recorded, "one usage row a question")

	outcome := map[string]string{}
	for _, r := range got.Rows {
		outcome[r.Name[:3]] = r.Outcome
	}

	// A Telegram group between other people is set aside: today's run adds an item where none is owed, the
	// decision's wakes no one. A direct ask is kept: the decision's run is today's.
	assert.Equal(t, "better", outcome["27."])
	assert.Equal(t, "agree", outcome["23."])
}
