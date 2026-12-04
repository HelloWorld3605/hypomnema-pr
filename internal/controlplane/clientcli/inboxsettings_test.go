package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
)

func TestInboxSettingsCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "inbox", "settings")
	require.NoError(t, err)
	assert.Contains(t, out, "per_run: 15")
	assert.Contains(t, out, "triage_decisions: false")

	out, err = w.cmd(t, "inbox", "settings", "set", "--per-run", "10", "--owner-names", "Đạt, anh Dat")
	require.NoError(t, err)
	assert.Contains(t, out, "per_run: 10")
	assert.Contains(t, out, "owner_names: Đạt, anh Dat")
}
