package shim

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Scenario (issue #1705, N3 (a); review round 1 of PR #1735): a stop is proven by another boot only when the boot the
// shim recorded and the current one are both known and differ: Linux's boot ID, or, where the system has none, the
// boot a stop's proof records (macOS's boot session UUID). An identity of an older shim that recorded no boot proves
// nothing.
func TestAnotherBootIsProvenOnlyFromABootBothKnow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		identity    processIdentity
		boot, proof string
		rebooted    bool
	}{
		{name: "linux, another boot", identity: processIdentity{BootID: "a"}, boot: "b", proof: "b", rebooted: true},
		{name: "linux, the same boot", identity: processIdentity{BootID: "a"}, boot: "a", proof: "a"},
		{name: "linux, the boot cannot be read", identity: processIdentity{BootID: "a"}, proof: "b"},
		{name: "macos, another boot", identity: processIdentity{ProofBoot: "u1"}, proof: "u2", rebooted: true},
		{name: "macos, the same boot", identity: processIdentity{ProofBoot: "u1"}, proof: "u1"},
		{name: "macos, the boot cannot be read", identity: processIdentity{ProofBoot: "u1"}},
		{name: "an older shim recorded no boot", identity: processIdentity{}, boot: "b", proof: "u2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.rebooted, rebootedFrom(tc.identity, tc.boot, tc.proof))
		})
	}
}

// Scenario (review round 2 of PR #1735, P2): macOS refuses to read its boot session UUID. The shim still starts, its
// identity naming no boot, rather than fail before it writes its pid.
func TestABootThatCannotBeReadIsRecordedEmpty(t *testing.T) {
	t.Parallel()

	assert.Empty(t, bootOrEmpty(func() (string, error) { return "", errors.New("sysctl refused") }))
	assert.Equal(t, "u1", bootOrEmpty(func() (string, error) { return "u1", nil }))
}
