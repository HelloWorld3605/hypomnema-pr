package modelgateway

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario (issue #1707, OpenCode Zen removed): a gateway given no root of its own still calls OpenCode Go at
// opencode.ai's Go inference root, as before Zen went (opencode console/go.mdx; litellm opencode/common_utils.py).
func TestGoKeepsOpenCodesGoRoot(t *testing.T) {
	t.Parallel()

	s := NewServer(&Service{clock: platform.SystemClock{}}, nil, Config{})

	assert.Equal(t, "https://opencode.ai/inference/go", s.goURL)
	assert.Equal(t, "https://opencode.ai/inference/go/openai/v1/chat/completions", s.goURL+goPaths[goWireChat])
	assert.Equal(t, "https://opencode.ai/inference/go/openai/v1/responses", s.goURL+goPaths[goWireResponses])
	assert.Equal(t, "https://opencode.ai/inference/go/anthropic/v1/messages", s.goURL+goPaths[goWireMessages])
}
