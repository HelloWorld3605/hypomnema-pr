package codex

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #1413): a Codex turn the provider refused for its safety policy is a policy_refusal, whether the CLI
// names the provider's typed code (an HTTP body it did not map, "unexpected status 400 …: {…}") or prints only the
// provider's message, as Codex does for its typed CyberPolicy and BioPolicy errors. A failure that only mentions the
// code's name in ordinary words, such as a worker reading the issue, stays the worker's failure; limits and refused
// keys are read as before.
func TestASafetyRefusalIsAPolicyRefusal(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct{ line, class string }{
		"typed cyber code": {
			`{"type":"turn.failed","error":{"message":"unexpected status 400 Bad Request: {\"error\":{\"message\":` +
				`\"Request refused.\",\"type\":\"invalid_request\",\"param\":null,\"code\":\"cyber_policy\"}}"}}`,
			"policy_refusal",
		},
		"typed bio code": {
			`{"type":"error","message":"unexpected status 400 Bad Request: {\"error\":{\"code\":\"bio_policy\"}}"}`,
			"policy_refusal",
		},
		"cyber message without a code": {
			`{"type":"turn.failed","error":{"message":"This content was flagged for possible cybersecurity risk. ` +
				`If this seems wrong, try rephrasing your request. To get authorized for security work, join the ` +
				`Trusted Access for Cyber program."}}`,
			"policy_refusal",
		},
		"Codex's own cyber message": {
			`{"type":"turn.failed","error":{"message":"This request has been flagged for potentially high-risk ` +
				`cyber activity."}}`,
			"policy_refusal",
		},
		"bio message without a code": {
			`{"type":"error","message":"This content was flagged for possible biological risk."}`,
			"policy_refusal",
		},
		"the code named in ordinary words": {
			`{"type":"turn.failed","error":{"message":"tests failed: the reviewer read issue 1413, which says ` +
				`a cyber_policy refusal was recorded as worker_error"}}`,
			"worker_error",
		},
		"a usage limit": {
			`{"type":"turn.failed","error":{"message":"429 Too Many Requests: usage limit"}}`, "rate_limited",
		},
		"a refused key": {
			`{"type":"turn.failed","error":{"message":"401 Unauthorized: invalid_api_key"}}`, "needs_auth",
		},
		"another failure": {
			`{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}`, "worker_error",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var tr turn
			tr.Line(t.Context(), nil, []byte(c.line))

			outcome := tr.Outcome(nodeproto.Exit{Kind: "exited"})
			assert.Equal(t, c.class, outcome.Class, outcome.Summary)
			assert.NotEmpty(t, outcome.Summary)
		})
	}
}

// Scenario (issue #1413): the owner is told the provider's own message, so a refusal's summary is that message as it
// came, without the "stopped without finish" a worker's failure gets.
func TestARefusalKeepsTheProvidersMessage(t *testing.T) {
	t.Parallel()

	message := "This content was flagged for possible cybersecurity risk."
	tr := turn{failure: message}

	assert.Equal(t, message, tr.Outcome(nodeproto.Exit{Kind: "exited"}).Summary)
}
