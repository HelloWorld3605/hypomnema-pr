package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

const neverStartedFile = "never-started"

func tempEnv(env []string, dir string) []string {
	env = slices.DeleteFunc(env, func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return key == "TMPDIR" || key == "TEMP" || key == "TMP" || key == "GOTMPDIR"
	})

	return append(env, "TMPDIR="+dir, "TEMP="+dir, "TMP="+dir, "GOTMPDIR="+dir)
}

func (s *Supervisor) Stopped(id string, missingOK bool) bool {
	return s.stopped(id, missingOK, false)
}

// stopped is Stopped; withoutLaunching judges a Dispatch as if its launching marker were gone, as CleanTemp removes
// it from one that never started, for a dry run that removes nothing (issue #1472).
func (s *Supervisor) stopped(id string, missingOK, withoutLaunching bool) bool {
	ok, _ := s.stoppedWhy(id, missingOK, withoutLaunching)

	return ok
}

// stoppedWhy is stopped, and, when the Dispatch's stop record does not prove its worker gone, why (issue #1705).
func (s *Supervisor) stoppedWhy(id string, missingOK, withoutLaunching bool) (bool, string) {
	if s.get(id) != nil {
		return false, ""
	}

	dir := s.dir(id)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		parent := filepath.Dir(dir)
		_, parentErr := os.Lstat(parent)

		return missingOK && (diskguard.RealDir(parent) || errors.Is(parentErr, os.ErrNotExist)), ""
	}

	if !diskguard.RealDir(dir) {
		return false, ""
	}

	pidFile := filepath.Join(dir, shim.PIDFile)
	if info, err := os.Lstat(pidFile); err == nil && info.Mode().IsRegular() {
		// A kill that emptied the Dispatch's verified scope left its proof (issue #1705); without one, the check is
		// still the shim's group, until the rest of the design's D3 lands.
		if proven, recorded, why := stopProof(dir); recorded {
			return proven, why
		}

		pid, err := shim.PID(dir)

		return err == nil && shim.GroupGone(pid), ""
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, ""
	}

	info, err := os.Lstat(filepath.Join(dir, neverStartedFile))
	if err == nil && info.Mode().IsRegular() {
		return true, ""
	}
	for _, name := range []string{shim.LaunchingFile, shim.ClaimedFile} {
		if name == shim.LaunchingFile && withoutLaunching {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return false, ""
		}
	}
	info, err = os.Lstat(filepath.Join(dir, shim.PreparingFile))

	return err == nil && info.Mode().IsRegular(), ""
}

func (s *Supervisor) CleanTemp(ctx context.Context, id string) error {
	path := filepath.Join(s.dir(id), "tmp")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	// why is what keeps a Dispatch whose stop record does not prove its worker gone, for the cleanup's report.
	var why string
	err := diskguard.RemoveManagedTree(ctx, path, s.Home, path, func() bool {
		dir, err := diskguard.OpenRealDir(s.dir(id))
		if err != nil {
			return false
		}
		defer dir.Close() //nolint:errcheck // directory handle
		withoutLaunching := false
		if info, err := dir.Lstat(shim.PreparingFile); err == nil && info.Mode().IsRegular() && s.get(id) == nil {
			if diskguard.DryRun(ctx) {
				withoutLaunching = true
			} else if err := dir.Remove(shim.LaunchingFile); err != nil && !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		var ok bool
		ok, why = s.stoppedWhy(id, false, withoutLaunching)
		return ok
	})
	if why != "" && errors.Is(err, diskguard.ErrInUse) {
		return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, why)
	}

	return err
}
