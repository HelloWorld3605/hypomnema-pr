package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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
)

// stopRecord is what the run directory's stop record says: the proof's kind, and the boot it was seen in.
type stopRecord struct {
	Proof  string `json:"proof"`
	BootID string `json:"boot_id"`
}

// writeStopRecord keeps what a kill of the Dispatch's scope proved in its run directory, through a temporary file of
// its own and a rename, so a reader sees the whole record or none.
func writeStopRecord(dir, proof string) error {
	boot, err := shim.BootID()
	if err != nil || boot == "" {
		return errors.Join(errors.New("the boot id cannot be read"), err)
	}

	raw, err := json.Marshal(stopRecord{Proof: proof, BootID: boot})
	if err != nil {
		return err
	}

	temp, err := os.CreateTemp(dir, "."+stopRecordFile+".*")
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

	return os.Rename(temp.Name(), filepath.Join(dir, stopRecordFile))
}

// stopProof says, reading only, whether the run directory dir's stop record proves its worker gone: recorded says
// there is a record, and why, when it does not prove it, what keeps it. A record of another boot proves it, as the
// reboot ended every process; one of this boot needs the shim, its group and its session gone too. It never writes
// and never signals, so a dry run may call it.
func stopProof(dir string) (proven, recorded bool, why string) {
	raw, err := os.ReadFile(filepath.Join(dir, stopRecordFile)) //nolint:gosec // the runner's own directory
	if errors.Is(err, os.ErrNotExist) {
		return false, false, ""
	}

	var record stopRecord
	if err == nil {
		err = json.Unmarshal(raw, &record)
	}
	if err == nil && ((record.Proof != proofScopeEmptied && record.Proof != proofScopeKilled) || record.BootID == "") {
		err = fmt.Errorf("unknown proof %q", record.Proof)
	}
	if err != nil {
		return false, true, "the stop record cannot be read: " + err.Error()
	}

	boot, err := shim.BootID()
	if err != nil || boot == "" {
		return false, true, "the boot id cannot be read"
	}

	if record.BootID != boot {
		return true, true, ""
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
