package diskguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrInUse says a tree was kept because what uses it had not stopped when it was checked.
var ErrInUse = errors.New("in use")

// ErrStopUnproven says a Dispatch's tree was kept because the stop of its worker is not proven (issue #1705): what
// follows it says why. It is an ErrInUse.
var ErrStopUnproven = fmt.Errorf("%w: the worker's stop is not proven", ErrInUse)

// ErrDirty says a worktree was kept because it holds tracked or untracked changes, or index entries that can hide
// them.
var ErrDirty = errors.New("holds changes")

type dryRunKey struct{}

// WithDryRun marks a cleanup pass that runs every check and removes nothing (Hermes' `worktree prune --dry-run`,
// git-worktrees.md:245; issue #1472).
func WithDryRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, dryRunKey{}, true)
}

// DryRun says whether ctx is of a pass that removes nothing.
func DryRun(ctx context.Context) bool {
	dry, _ := ctx.Value(dryRunKey{}).(bool)
	return dry
}

// TreeSize is the number of entries under path and their bytes on disk, without following a link or crossing a
// mount: what removing the tree frees.
func TreeSize(ctx context.Context, path string) (entries, bytes int64) {
	base, err := volume(path)
	if err != nil {
		return 0, 0
	}
	_ = filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			if mount, err := volume(name); err != nil || mount != base {
				return filepath.SkipDir
			}
		}
		if info, err := entry.Info(); err == nil {
			entries++
			bytes += allocated(info)
		}
		return nil
	})
	return entries, bytes
}

// FailureReason is what a failed removal says without the names of files: the operation and the system's error
// for a path error, else the error's text up to its first named path.
func FailureReason(err error) string {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Op + ": " + path.Err.Error()
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		return link.Op + ": " + link.Err.Error()
	}
	text, _, _ := strings.Cut(err.Error(), "\n")
	text, _, _ = strings.Cut(text, ": ")
	text, _, _ = strings.Cut(text, " /")
	return text
}
