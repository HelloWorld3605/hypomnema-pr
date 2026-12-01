package nodeexec

import (
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each sudo the shell runs as a command asks its helper (-A), wherever it is
// in the command; a word "sudo" that is not a command is left alone, and so
// is a command the parser cannot read (Hermes rewrites the same words).
func TestEverySudoTheShellRunsAsksItsHelper(t *testing.T) {
	t.Parallel()

	tests := []struct {
		command string
		want    string
		found   bool
	}{
		{"df -h", "df -h", false},
		{"sudo apt-get update", "sudo -A apt-get update", true},
		{
			"sudo apt-get update && sudo apt-get install -y jq",
			"sudo -A apt-get update && sudo -A apt-get install -y jq", true,
		},
		{"echo hi | sudo tee /etc/x", "echo hi | sudo -A tee /etc/x", true},
		{"for f in a b; do sudo rm $f; done", "for f in a b; do sudo -A rm $f; done", true},
		{"cd /srv && (sudo du -sh .)", "cd /srv && (sudo -A du -sh .)", true},
		{"X=1 sudo -u dat id", "X=1 sudo -A -u dat id", true},
		{"echo sudo is here; grep sudo /etc/group", "echo sudo is here; grep sudo /etc/group", false},
		{"'sudo' id", "'sudo' id", false},
		{"sudo id; echo 'unclosed", "sudo id; echo 'unclosed", false},
	}

	for _, tt := range tests {
		got, found := withAskpass(tt.command)
		assert.Equal(t, tt.want, got, tt.command)
		assert.Equal(t, tt.found, found, tt.command)
	}
}

// A long output keeps its first and last half and says how much of its
// middle was left out, however it was written.
func TestALongOutputKeepsItsStartAndItsEnd(t *testing.T) {
	t.Parallel()

	b := newHeadTail(8)
	for _, part := range []string{"ab", "cdef", "ghijk", "l", "mnop"} {
		_, _ = b.Write([]byte(part))
	}

	got, cut := b.String()
	assert.Equal(t, "abcd\n[… 8 bytes left out …]\nmnop", got)
	assert.Equal(t, int64(8), cut)

	short := newHeadTail(8)
	_, _ = short.Write([]byte("abcdef"))

	got, cut = short.String()
	assert.Equal(t, "abcdef", got)
	assert.Zero(t, cut)
}

// The helper is written while no fork can start (issue #1510): sudo execs it, and a fork made by another Dispatch
// while the helper's writable descriptor is open would hold that descriptor until its own exec, so sudo's exec would
// fail with ETXTBSY (golang/go#22315, as issue #1411 found for the worker's scope). Holding the fork lock here stands
// for a fork under way; the helper waits for it.
func TestTheSudoHelperIsWrittenWhileNoForkStarts(t *testing.T) {
	syscall.ForkLock.Lock()

	written := make(chan error, 1)

	go func() {
		a, err := newAskpass("s3cret")
		if err == nil {
			t.Cleanup(a.remove)
		}
		written <- err
	}()

	select {
	case err := <-written:
		syscall.ForkLock.Unlock()
		t.Fatalf("the helper was written while a fork could start (err %v)", err)
	case <-time.After(200 * time.Millisecond):
	}

	syscall.ForkLock.Unlock()
	require.NoError(t, <-written)
}
