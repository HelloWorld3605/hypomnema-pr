package modelgateway

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestAntigravityQuotaGroupClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		model string
		want  agyQuotaGroup
	}{
		{"gemini-3.8-flash-high", agyGroupGemini},
		{"google/gemini-3.1-pro-high", agyGroupGemini},
		{"gemma-3-27b", agyGroupGemini},
		{"tab_flash_lite", agyGroupGemini},
		{"claude-sonnet-5-5-high", agyGroup3P},
		{"anthropic/claude-opus-5-5-high", agyGroup3P},
		{"gpt-oss-120b-medium", agyGroup3P},
		{"openai/gpt-5-codex", agyGroup3P},
		{"o3-mini", agyGroup3P},
		{"o4-mini", agyGroup3P},
		{"o1", agyGroup3P},
		{"", agyGroupAll},
		{"custom-unknown-model", agyGroupAll},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, antigravityQuotaGroup(tc.model), "model %q", tc.model)
	}
}

func TestAntigravityStateGroupCooldownScoping(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	state := newAntigravityState("", func() time.Time { return now })

	// Cooling an unknown model ("all") blocks both gemini and 3p on that account.
	allUntil := now.Add(time.Hour)
	state.wait("acc_1", "custom-unknown-model", Rest{Until: allUntil, Code: CoolingUsageLimit, Reason: "all"})

	assert.Equal(t, allUntil, state.cooling("acc_1", "gemini-3.8-flash-high", now))
	assert.Equal(t, allUntil, state.cooling("acc_1", "claude-sonnet-5-5-high", now))
	assert.Equal(t, allUntil, state.cooling("acc_1", "custom-unknown-model", now))
	assert.True(t, state.cooling("acc_2", "gemini-3.8-flash-high", now).IsZero())

	// Cooling 3p on acc_2 blocks 3p and "all" queries, but NOT gemini.
	p3Until := now.Add(30 * time.Minute)
	state.wait("acc_2", "claude-sonnet-5-5-high", Rest{Until: p3Until, Code: CoolingUsageLimit, Reason: "3p"})

	assert.Equal(t, p3Until, state.cooling("acc_2", "claude-opus-5-5-high", now))
	assert.Equal(t, p3Until, state.cooling("acc_2", "gpt-oss-120b-medium", now))
	assert.Equal(t, p3Until, state.cooling("acc_2", "custom-unknown-model", now))
	assert.True(t, state.cooling("acc_2", "gemini-3.8-flash-high", now).IsZero())

	// Once expired, entries are cleared.
	after := now.Add(31 * time.Minute)
	assert.True(t, state.cooling("acc_2", "claude-opus-5-5-high", after).IsZero())
	assert.True(t, state.cooling("acc_2", "custom-unknown-model", after).IsZero())
}
