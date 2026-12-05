package diskguard

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadMountedPathsAndNestedMountSafety(t *testing.T) {
	t.Parallel()
	mountinfo := strings.Join([]string{
		"11 1 8:1 / / rw - ext4 /dev/sda1 rw",
		"12 11 8:1 /var/lib/hypomnema /var/lib/hypomnema rw - ext4 /dev/sda1 rw",
		`13 12 8:1 /srv/cache /var/lib/hypomnema/conversations/cnv_1/agy/.cache/go-build/nested\040bind rw - ext4 /dev/sda1 rw`,
		"14 12 8:1 /srv/other /var/lib/hypomnema/run/dsp_1-sibling rw - ext4 /dev/sda1 rw",
		"15 12 8:1 /srv/direct /var/lib/hypomnema/run/dsp_direct rw - ext4 /dev/sda1 rw",
	}, "\n")

	mounts, err := readMountedPaths(strings.NewReader(mountinfo))
	require.NoError(t, err)
	require.Len(t, mounts, 5)
	assert.Equal(t, "/var/lib/hypomnema/conversations/cnv_1/agy/.cache/go-build/nested bind", mounts[2].path)

	// Nested bind mount beneath target must be rejected.
	err = checkNestedMounts("/var/lib/hypomnema/conversations/cnv_1/agy/.cache/go-build", mounts)
	require.ErrorIs(t, err, errMountBoundary)

	// Mount directly at target must be rejected.
	err = checkNestedMounts("/var/lib/hypomnema/run/dsp_direct", mounts)
	require.ErrorIs(t, err, errMountBoundary)

	// Ancestor mounts (/, /var/lib/hypomnema) and sibling with shared prefix (dsp_1-sibling) must be allowed.
	require.NoError(t, checkNestedMounts("/var/lib/hypomnema/run/dsp_1", mounts))
	other := filepath.Join("/var/lib/hypomnema", "conversations", "cnv_2", "agy", ".npm")
	require.NoError(t, checkNestedMounts(other, mounts))

	// Invalid mountinfo line returns an error.
	_, err = readMountedPaths(strings.NewReader("bad line"))
	require.Error(t, err)
}
