package shim

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Scenario (review round 1 of PR #1735, P1): on macOS a Dispatch is kept until the machine reboots, so the shim's
// identity must name the boot it was recorded in, and a stop is proven once the machine booted again. Before the
// fix macOS had no boot identity, and a Dispatch that started was kept forever.
func TestAShimRecordedInAnotherBootIsProvenOnDarwin(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	identity, err := identifyShim(os.Getpid(), dir)
	require.NoError(t, err)
	raw, err := json.Marshal(identity)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(raw, &fields))

	key := ""
	for name, value := range fields {
		if text, ok := value.(string); ok && strings.Contains(name, "Boot") && text != "" {
			key = name
		}
	}
	require.NotEmpty(t, key, "the identity names the boot it was recorded in: %s", raw)

	write := func(boot string) {
		fields[key] = boot
		raw, err := json.Marshal(fields)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, identityFile), raw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, PIDFile), []byte(strconv.Itoa(os.Getpid())), 0o600))
	}

	write(fields[key].(string))
	ok, why := Proof(dir, Scope{})
	require.False(t, ok, "the same boot proves nothing on a node without scopes")
	require.Equal(t, StrictReason, why)

	write("another-boot")
	ok, why = Proof(dir, Scope{})
	require.True(t, ok, why)
}
