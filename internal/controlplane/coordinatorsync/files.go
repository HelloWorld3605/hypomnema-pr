package coordinatorsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
)

// ManagedFile describes one embedded coordinator file installed on the control plane host.
type ManagedFile struct {
	// Embedded is the path inside deploy/coordinator.Files.
	Embedded string
	// Dest is the target path on the host filesystem.
	Dest string
	// Mode is the required file permission bits.
	Mode fs.FileMode
	// DirMode is the permission bits when creating the parent directory.
	DirMode fs.FileMode
	// Owner is the Unix user (and group) that should own Dest ("root" or CoordinatorUser).
	Owner string
}

// Manifest returns the ordered list of coordinator files shipped inside the control plane binary.
func Manifest(o Options) []ManagedFile {
	o = o.withDefaults()

	return []ManagedFile{
		{
			Embedded: "hypomnema-pi", Dest: filepath.Join(o.BinDir, "hypomnema-pi"),
			Mode: 0o755, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "hypomnema-routine", Dest: filepath.Join(o.BinDir, "hypomnema-routine"),
			Mode: 0o755, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "hypomnema-chat-rm", Dest: filepath.Join(o.BinDir, "hypomnema-chat-rm"),
			Mode: 0o755, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "hypomnema-background", Dest: filepath.Join(o.BinDir, "hypomnema-background"),
			Mode: 0o755, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "pi-image-eviction.mts", Dest: filepath.Join(o.LibDir, "pi-image-eviction.mts"),
			Mode: 0o644, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "pi-compaction.mts", Dest: filepath.Join(o.LibDir, "pi-compaction.mts"),
			Mode: 0o644, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "pi-read-run.mts", Dest: filepath.Join(o.LibDir, "pi-read-run.mts"),
			Mode: 0o644, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "pi-background.mts", Dest: filepath.Join(o.LibDir, "pi-background.mts"),
			Mode: 0o644, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "pi-secret-mask.mts", Dest: filepath.Join(o.LibDir, "pi-secret-mask.mts"),
			Mode: 0o644, DirMode: 0o755, Owner: "root",
		},
		{
			Embedded: "AGENTS.md", Dest: filepath.Join(o.CoordinatorHome, "agent", "AGENTS.md"),
			Mode: 0o600, DirMode: 0o700, Owner: o.CoordinatorUser,
		},
	}
}

// FileSyncResult summarizes what SyncFiles did.
type FileSyncResult struct {
	// Updated lists destination paths that were written because they were missing or differed.
	Updated []string
	// Unchanged lists destination paths that already matched the embedded bytes and mode.
	Unchanged []string
	// OutOfDate lists destination paths that differed or could not be written due to EACCES/EPERM.
	OutOfDate []string
}

// SyncFiles compares each embedded coordinator file against the host filesystem, skipping unchanged files and
// atomically replacing changed ones. Permission errors (EACCES/EPERM) are recorded in OutOfDate rather than
// aborting so non-root callers can report drift and FixCommand without failing silently.
func SyncFiles(ctx context.Context, o Options) (FileSyncResult, error) {
	o = o.withDefaults()

	var res FileSyncResult

	for _, mf := range Manifest(o) {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		want, err := coordinator.Files.ReadFile(mf.Embedded)
		if err != nil {
			return res, fmt.Errorf("reading embedded %s: %w", mf.Embedded, err)
		}

		same, err := fileMatches(mf.Dest, want, mf.Mode)
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				res.OutOfDate = append(res.OutOfDate, mf.Dest)

				continue
			}

			return res, fmt.Errorf("checking %s: %w", mf.Dest, err)
		}

		if same {
			res.Unchanged = append(res.Unchanged, mf.Dest)

			continue
		}

		if err := writeAtomic(mf.Dest, want, mf.Mode, mf.DirMode, mf.Owner, o.SkipChown); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				res.OutOfDate = append(res.OutOfDate, mf.Dest)
				o.Logger.WarnContext(ctx, "coordinator file requires elevated privileges to update",
					slog.String("event", "coordinatorsync.file_permission_denied"),
					slog.String("path", mf.Dest),
					slog.String("error", err.Error()))

				continue
			}

			return res, fmt.Errorf("writing %s: %w", mf.Dest, err)
		}

		res.Updated = append(res.Updated, mf.Dest)
		o.Logger.InfoContext(ctx, "updated coordinator file",
			slog.String("event", "coordinatorsync.file_updated"),
			slog.String("path", mf.Dest))
	}

	return res, nil
}

// CheckFiles performs a read-only drift check of all managed files against the embedded bytes.
// Files that cannot be read due to EACCES/EPERM are returned in unreadable so callers can distinguish
// unreadable coordinator-private paths from confirmed drift.
func CheckFiles(o Options) (outOfDate, unreadable []string, err error) {
	o = o.withDefaults()

	for _, mf := range Manifest(o) {
		want, rerr := coordinator.Files.ReadFile(mf.Embedded)
		if rerr != nil {
			return nil, nil, fmt.Errorf("reading embedded %s: %w", mf.Embedded, rerr)
		}

		same, cerr := fileMatches(mf.Dest, want, mf.Mode)
		if cerr != nil {
			if errors.Is(cerr, fs.ErrPermission) {
				unreadable = append(unreadable, mf.Dest)

				continue
			}

			return nil, nil, fmt.Errorf("checking %s: %w", mf.Dest, cerr)
		}

		if !same {
			outOfDate = append(outOfDate, mf.Dest)
		}
	}

	return outOfDate, unreadable, nil
}

func fileMatches(path string, want []byte, wantMode fs.FileMode) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		return false, err
	}

	if !info.Mode().IsRegular() {
		return false, nil
	}

	if !checkFileMode(info, wantMode) {
		return false, nil
	}

	got, err := os.ReadFile(path) //nolint:gosec // managed host path from fixed Manifest
	if err != nil {
		return false, err
	}

	return bytes.Equal(got, want), nil
}

// writeAtomic writes data to dst via a sibling temp file, fsync, chmod, optional chown, and os.Rename.
func writeAtomic(dst string, data []byte, mode, dirMode fs.FileMode, owner string, skipChown bool) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}

	tmpPath := tmp.Name()
	keep := false

	defer func() {
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()

		return err
	}

	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()

		return err
	}

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()

		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	if err := chownPath(tmpPath, owner, skipChown); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}

	keep = true

	return nil
}
