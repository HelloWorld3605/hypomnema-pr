package profilestore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1792): the built-in mapping is the owner's live mapping of 2026-12-03, and no chain offers the
// Hy4 flash Free model that OpenCode Go no longer serves.
func TestBuiltInRoutingIsTheLiveMapping(t *testing.T) {
	t.Parallel()
	var routing roleRouting
	require.NoError(t, decodeStrict(DefaultRoleRouting, &routing))
	models := func(role, kind string) []string {
		var names []string
		for _, entry := range routing[role][kind] {
			names = append(names, entry.Model)
		}
		return names
	}
	opus, codex, sonnet := "claude-opus-5-5", "gpt-6.2-sol", "claude-sonnet-5-5"
	deepseek, glm := "deepseek-v4.1-flash", "glm-5.3-flash"
	assert.Equal(t, []string{opus, codex, deepseek}, models("implementer", "broad"))
	assert.Equal(t, []string{sonnet, deepseek}, models("implementer", "narrow"))
	assert.Equal(t, []string{sonnet, deepseek, glm}, models("implementer", "quick"))
	for _, kind := range taskKinds {
		assert.Equal(t, []string{opus, codex, deepseek}, models("planner", kind), "planner "+kind)
		assert.Equal(t, []string{sonnet, deepseek, glm}, models("explorer", kind), "explorer "+kind)
		assert.Equal(t, []string{codex, opus, deepseek}, models("reviewer", kind), "reviewer "+kind)
	}
	assert.NotContains(t, DefaultRoleRouting, "hy4-flash-free")
}
