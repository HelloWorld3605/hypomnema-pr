package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// The stop record (issue #1705, I5, approved by the owner on 2026-12-02): when the kill of a Dispatch's verified
// scope sees the scope's whole subtree at "populated 0", or the scope gone, that proof is kept in the run directory, so
// a later cleanup still has it once the scope, and an adopted worker's holder with it, are gone. It proves only the
// scope part of N3 (b) of the joint design for issues #1546 and #1548: the reader still checks, live, that the shim,
// its group and its session are gone. No reference keeps such a record; the closest pattern is the shim's own
// exit.json, written once through a rename.
const (
	stopRecordFile = "stopped.json"
	// proofScopeEmptied is the proof of a kill that found the Dispatch's verified scope empty or gone.
	proofScopeEmptied = "scope-emptied"
	// proofScopeKilled is written before the kill and proves nothing: the scope was killed and not yet seen empty.
	proofScopeKilled = "scope-killed"
	// proofHolderOnly is the proof of a cleanup that found only an adopted worker's verified holder left over its
	// scope's whole subtree (D3 (b2) of issue #1705), kept before it stops the holder, which takes the scope away.
	proofHolderOnly = "holder-only"
)

// stopRecord is what the run directory's stop record says: the proof's kind, and the boot it was seen in.
type stopRecord struct {
	Proof  string `json:"proof"`
	BootID string `json:"boot_id"`
}

// adoptedFile marks a run directory whose worker an earlier daemon started and this node adopted (Supervisor.Adopt).
// It outlives the holder, which a release stops and forgets, so a later cleanup still proves the stop of an adopted
// worker only through its holder's scope or a stop record, never through the scope its shim recorded at launch (the
// design of issue #1705, Diff 1 of its extra round; review round 1 of PR #1735).
const adoptedFile = "adopted"

// launchedFile marks a run directory whose worker this node's Start launched and no daemon has adopted since: only
// such a Dispatch may prove its stop through the scope its shim recorded at launch (D3 (b1)). Start writes it before
// the shim runs; an adoption removes it before it follows the worker, which needs no free space, unlike writing
// adoptedFile. A run directory without it, or whose marker cannot be read, is not provably a fresh start and proves
// its stop only by another boot, a never-written pid or a stop record (review round 2 of PR #1735).
const launchedFile = "launched"

// markLaunched writes the fresh start's marker in dir, synced, before the shim runs.
func markLaunched(dir string) error {
	return writeSynced(dir, launchedFile, nil)
}

// forgetLaunch removes the fresh start's marker from dir, and syncs dir so the removal outlives a crash.
func forgetLaunch(dir string) error {
	if err := os.Remove(filepath.Join(dir, launchedFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	handle, err := os.Open(dir) //nolint:gosec // the runner's own directory
	if err != nil {
		return err
	}

	err = handle.Sync()
	if closeErr := handle.Close(); err == nil {
		err = closeErr
	}

	return err
}

// freshLaunch says dir holds the fresh start's marker, a regular file: its worker was launched here and not adopted.
func freshLaunch(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, launchedFile))
	return err == nil && info.Mode().IsRegular() && !wasAdopted(dir)
}

// markAdopted writes the adoption's marker in dir, synced, through a temporary file of its own and a rename.
func markAdopted(dir string) error {
	return writeSynced(dir, adoptedFile, nil)
}

// wasAdopted says the run directory dir has the adoption's marker; one that cannot be read is taken for adopted.
func wasAdopted(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, adoptedFile))
	return !errors.Is(err, os.ErrNotExist)
}

// writeSynced writes raw as dir's file name through a temporary file of its own, synced, and a rename, so a reader
// sees the whole file or none.
func writeSynced(dir, name string, raw []byte) error {
	temp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name()) //nolint:errcheck // gone after the rename

	_, err = temp.Write(raw)
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}

	return os.Rename(temp.Name(), filepath.Join(dir, name))
}

// writeStopRecord keeps what a kill of the Dispatch's scope proved in its run directory, through a temporary file of
// its own and a rename, so a reader sees the whole record or none.
func writeStopRecord(dir, proof string) error {
	boot, err := shim.ProofBootID()
	if err != nil || boot == "" {
		return errors.Join(errors.New("the boot id cannot be read"), err)
	}

	raw, err := json.Marshal(stopRecord{Proof: proof, BootID: boot})
	if err != nil {
		return err
	}

	return writeSynced(dir, stopRecordFile, raw)
}

// stopProof says, reading only, whether the run directory dir's stop record proves its worker gone: recorded says
// there is a record, and why, when it does not prove it, what keeps it. A record of another boot proves it, as the
// reboot ended every process; one of this boot needs the node to run its workers in scopes (on: the owner's strict
// rule of 2026-12-02), and the shim, its group and its session gone too. It never writes and never signals, so a dry
// run may call it.
func stopProof(dir string, on bool) (proven, recorded bool, why string) {
	record, err := readStopRecord(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, ""
	}

	if err != nil {
		return false, true, "the stop record cannot be read: " + diskguard.FailureReason(err)
	}

	boot, err := shim.ProofBootID()
	if err != nil || boot == "" {
		return false, true, "the boot id cannot be read"
	}

	if record.BootID != boot {
		return true, true, ""
	}

	if !on {
		return false, true, shim.StrictReason
	}

	if record.Proof == proofScopeKilled {
		return false, true, "the scope was killed but never seen empty: a process may be left in it, or the node " +
			"stopped before the proof was kept"
	}

	if !shim.SessionGone(dir) {
		return false, true, "the scope was emptied, but the shim, its group or its session still has a live process"
	}

	return true, true, ""
}

// readStopRecord is the run directory dir's stop record, one of a known proof and a boot; an error wrapping
// os.ErrNotExist when there is none.
func readStopRecord(dir string) (stopRecord, error) {
	raw, err := os.ReadFile(filepath.Join(dir, stopRecordFile)) //nolint:gosec // the runner's own directory
	if err != nil {
		return stopRecord{}, err
	}

	var record stopRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return stopRecord{}, err
	}

	known := record.Proof == proofScopeEmptied || record.Proof == proofScopeKilled || record.Proof == proofHolderOnly
	if !known || record.BootID == "" {
		return stopRecord{}, fmt.Errorf("unknown proof %q", record.Proof)
	}

	return record, nil
}
