package policyrefusal_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/shared/policyrefusal"
)

// Scenario (issue #1413): a refusal is told by the provider's typed code, else by its own refusal words; ordinary
// text that names the code, such as the issue itself, is not one.
func TestARefusalIsToldByItsCodeOrItsWords(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]policyrefusal.Kind{
		`unexpected status 400 Bad Request: {"error":{"message":"refused","type":"invalid_request",` +
			`"code":"cyber_policy"}}, url: https://chatgpt.example/backend-api/codex/responses`: policyrefusal.Cyber,
		`unexpected status 400 Bad Request: {"error":{"code":"bio_policy"}}`:      policyrefusal.Bio,
		"This request has been flagged for possible cybersecurity risk.":          policyrefusal.Cyber,
		"This request has been flagged for potentially high-risk cyber activity.": policyrefusal.Cyber,
		"This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your " +
			"request. To get authorized for security work, join the Trusted Access for Cyber program.": policyrefusal.Cyber,
		"This content was flagged for possible biological risk.":                           policyrefusal.Bio,
		"From 20 to 28 November, 7 Dispatches ended with OpenAI's `cyber_policy` refusal.": policyrefusal.None,
		`the worker printed {"note":"a cyber_policy refusal"}`:                             policyrefusal.None,
		"429 Too Many Requests: usage limit":                                               policyrefusal.None,
		"":                                                                                 policyrefusal.None,
	} {
		assert.Equal(t, want, policyrefusal.OfText(text), text)
	}
}

func TestACodeNamesItsPolicy(t *testing.T) {
	t.Parallel()

	assert.Equal(t, policyrefusal.Cyber, policyrefusal.OfCodes("invalid_request", " Cyber_Policy "))
	assert.Equal(t, policyrefusal.Bio, policyrefusal.OfCode("bio_policy"))
	assert.Equal(t, policyrefusal.None, policyrefusal.OfCodes("content_policy_violation", "refusal", ""))
	assert.Equal(t, "https://chatgpt.com/cyber", policyrefusal.AccessURL(policyrefusal.Cyber))
	assert.NotEmpty(t, policyrefusal.AccessURL(policyrefusal.Bio))
	assert.Empty(t, policyrefusal.AccessURL(policyrefusal.None))
}
