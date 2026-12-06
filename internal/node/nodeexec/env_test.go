package nodeexec

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExecEnvStripsServiceManagerVars(t *testing.T) {
	t.Parallel()

	got := execEnv([]string{
		"PATH=/usr/bin",
		"INVOCATION_ID=unit-123",
		"XPC_SERVICE_NAME=com.hypomnema.node",
		"HOME=/Users/alice",
	})

	assert.Contains(t, got, "PATH=/usr/bin")
	assert.Contains(t, got, "HOME=/Users/alice")
	assert.NotContains(t, got, "INVOCATION_ID=unit-123")
	assert.NotContains(t, got, "XPC_SERVICE_NAME=com.hypomnema.node")
	assert.Contains(t, got, "GIT_TERMINAL_PROMPT=0")
}
