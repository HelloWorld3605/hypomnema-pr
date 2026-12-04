package coordinatorsync

import (
	"path/filepath"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
)

// ReadStatus inspects the host read-only for coordinator file drift and installed pi state.
// If lastReport is non-nil (received over control.sock from the privileged root helper), it supplies pi state
// and coordinator-private file status when the caller lacks permission to read CoordinatorHome directly.
func ReadStatus(o Options, target agentclis.HostTarget, lastReport *Status) Status {
	o = o.withDefaults()

	outOfDate, unreadable, _ := CheckFiles(o)
	piRoot := filepath.Join(o.CoordinatorHome, "pi")

	installed := InstalledPiVersion(o.CoordinatorHome)
	st := readPiState(piRoot)

	// If the non-root control plane cannot read CoordinatorHome (0700 coordinator:coordinator), fall back to the
	// last report posted by the privileged root helper.
	if installed == "" && lastReport != nil {
		installed = lastReport.PiInstalled
	}

	if st.Error == "" && st.Tries == 0 && lastReport != nil && lastReport.PiError != "" {
		st.Wanted = lastReport.PiWanted
		st.Error = lastReport.PiError
		st.Tries = lastReport.PiTries
		st.RetryAt = lastReport.PiRetryAt
	}

	// Unreadable files count as out-of-date only when no clean report from the root helper has confirmed them.
	if lastReport == nil {
		for _, p := range unreadable {
			if !slices.Contains(outOfDate, p) {
				outOfDate = append(outOfDate, p)
			}
		}
	} else {
		for _, p := range lastReport.OutOfDateFiles {
			if !slices.Contains(outOfDate, p) {
				outOfDate = append(outOfDate, p)
			}
		}
	}

	wanted := st.Wanted
	if wanted == "" && target.Version != "" && installed != target.Version {
		wanted = target.Version
	}

	status := Status{
		PiInstalled:    installed,
		PiWanted:       wanted,
		PiError:        st.Error,
		PiTries:        st.Tries,
		PiRetryAt:      st.RetryAt,
		OutOfDateFiles: outOfDate,
	}

	if len(status.OutOfDateFiles) > 0 || (status.PiWanted != "" && status.PiInstalled != status.PiWanted) {
		status.FixCommand = o.FixCommand()
	}

	return status
}
