package githubapp_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
)

func TestManifestAsksActionsWrite(t *testing.T) {
	m := githubapp.Manifest("https://example.test")
	perms, ok := m["default_permissions"].(map[string]string)
	require.True(t, ok)
	assert.Equal(t, "write", perms["actions"])
	assert.Equal(t, "read", githubapp.Permissions["checks"])
}
