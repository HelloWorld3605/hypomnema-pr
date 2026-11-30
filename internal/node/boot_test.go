package node

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Scenario (issue #1608): the node reads the machine's boot ID once as it starts, with the shim's own reader. One
// that cannot be read is said as none, with a warning, and stops nothing: the node starts and connects without it.
func TestABootIDThatCannotBeReadIsLeftOut(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer

	logger := slog.New(slog.NewTextHandler(&log, nil))

	got := machineBootID(t.Context(), logger, func() (string, error) { return "", errors.New("no such file") })

	assert.Empty(t, got)
	assert.Contains(t, log.String(), "event=node.boot_id_failed")

	log.Reset()
	assert.Equal(t, "boot-1", machineBootID(t.Context(), logger, func() (string, error) { return "boot-1", nil }))
	assert.Empty(t, log.String())
}

// Scenario (issue #1608): on Linux the boot ID is the kernel's, the one the shim checks its own identity with.
func TestTheBootIDIsTheKernels(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("only Linux has /proc/sys/kernel/random/boot_id")
	}

	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	require.NoError(t, err)

	got, err := shim.BootID()
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(string(raw)), got)
	assert.NotEmpty(t, got)
}
