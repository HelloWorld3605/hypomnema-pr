package memlimit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issues #1546 and #1548, N3 and N4 of the joint design): only the Dispatch's own scope in the workers'
// slice is a scope a stop may kill or take as proof.
func TestOwnScopeIsTheDispatchsScopeInTheSlice(t *testing.T) {
	t.Parallel()

	slice := "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/hypomnema.slice/" + nodeproto.WorkerSlice
	assert.True(t, OwnScope(slice+"/hypomnema-worker-dsp_1.scope", "dsp_1"))
	assert.False(t, OwnScope(slice+"/hypomnema-worker-dsp_2.scope", "dsp_1"), "another Dispatch's")
	assert.False(t, OwnScope("/sys/fs/cgroup/user.slice/hypomnema-worker-dsp_1.scope", "dsp_1"), "outside the slice")
	assert.False(t, OwnScope(slice, "dsp_1"), "the slice itself")
	assert.False(t, OwnScope("", "dsp_1"))
}

// Scenario (N3 (b)): a scope is empty when the kernel says no live process is in it or under it, when it is gone,
// or when only an adopted worker's holder is left in its subtree. Anything else, or what cannot be read, is not
// empty. The cgroups are directories made by the test, with the kernel's file names.
func TestScopeEmptyReadsTheWholeSubtree(t *testing.T) {
	t.Parallel()

	const holder = 77
	for _, tc := range []struct {
		name   string
		files  map[string]string
		holder int
		empty  bool
		fails  bool
	}{
		{name: "not populated", files: map[string]string{"cgroup.events": "populated 0\nfrozen 0\n"}, empty: true},
		{name: "gone", files: nil, empty: true},
		{name: "only the holder", holder: holder, empty: true, files: map[string]string{
			"cgroup.events": "populated 1\n", "cgroup.procs": "77\n", "child/cgroup.procs": "",
		}},
		{name: "a process in a child cgroup", holder: holder, files: map[string]string{
			"cgroup.events": "populated 1\n", "cgroup.procs": "77\n", "child/cgroup.procs": "4242\n",
		}},
		{name: "populated, no holder", files: map[string]string{"cgroup.events": "populated 1\n", "cgroup.procs": "77\n"}},
		{name: "no events in a directory that is there", files: map[string]string{"cgroup.procs": ""}, fails: true},
		{name: "an unreadable count", files: map[string]string{"cgroup.events": "frozen 0\n"}, fails: true},
		{name: "a child's procs unreadable", holder: holder, fails: true, files: map[string]string{
			"cgroup.events": "populated 1\n", "cgroup.procs": "77\n", "child/cgroup.events": "populated 1\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "hypomnema-worker-dsp_1.scope")
			for name, content := range tc.files {
				path := filepath.Join(dir, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}

			empty, err := ScopeEmpty(dir, tc.holder)
			assert.Equal(t, tc.empty, empty)
			if tc.fails {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
