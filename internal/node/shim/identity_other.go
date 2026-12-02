//go:build !linux

package shim

import (
	"errors"
	"os"
)

func bootID() (string, error) { return "", nil }

func identityStart(pid int, _ string) (int64, error) { return wallStart(pid) }

func identifyShim(pid int, dir string) (processIdentity, error) {
	started, err := wallStart(pid)
	if err != nil {
		return processIdentity{}, err
	}
	// The boot is recorded for the stop's proof alone (issue #1705, review round 1 of PR #1735): BootID stays empty,
	// so a recorded kill and the hello behave as before.
	boot, err := proofBoot()
	return processIdentity{PID: pid, Started: started, Dir: dir, ProofBoot: boot}, err
}

func recordWorker(*os.Root, int) error { return nil }

func killOrphanedGroup(string, processIdentity) error {
	return errors.New("orphaned shim group cannot be verified")
}

// sessionGone cannot be checked without the process table's groups and sessions.
func sessionGone(processIdentity) bool { return false }
