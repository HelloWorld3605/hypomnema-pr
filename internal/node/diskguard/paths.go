package diskguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// errMountBoundary names no entry: a failed removal's reason goes to the cleanup record and the log, which give
// folders by their ids, never by file names (issue #1517).
var errMountBoundary = errors.New("an entry crosses a mount boundary")

func RealDir(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}

	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func SameVolume(first, second string) bool {
	firstVolume, err := volume(first)
	if err != nil {
		return false
	}

	secondVolume, err := volume(second)
	return err == nil && firstVolume == secondVolume
}

func CheckTree(ctx context.Context, path string) error {
	return checkTree(ctx, path, false)
}

func CheckCacheTree(ctx context.Context, path string) error {
	return checkTree(ctx, path, true)
}

func checkTree(ctx context.Context, path string, rejectLinks bool) error {
	if !RealDir(path) {
		return errors.New("not a real directory")
	}

	base, err := volume(filepath.Dir(path))
	if err != nil {
		return err
	}

	return filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if rejectLinks {
				return fmt.Errorf("%s is a symlink", name)
			}
			return nil
		}

		mount, err := volume(name)
		if err != nil {
			return fmt.Errorf("checking mount of %s: %w", name, err)
		}

		if mount != base {
			return errMountBoundary
		}

		return nil
	})
}

func OpenRealDir(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("not an absolute clean path: %s", path)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return os.OpenRoot(path)
	}
	root, err := OpenRealDir(parent)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck // closing a directory
	return openChild(root, filepath.Base(path))
}

func OpenDirFile(path string) (*os.File, error) {
	root, err := OpenRealDir(path)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck // closing a directory
	return root.Open(".")
}

func RemoveEmptyChild(ctx context.Context, path, home, allowed string) error {
	root, err := OpenRealDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	name := filepath.Base(path)
	mount, err := volumeAt(root, ".")
	if err != nil {
		return err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a real directory: %s", path)
	}
	if err := checkMountAt(root, name, mount); err != nil {
		return err
	}
	if err := Protect(ctx, path, home, allowed); err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		return fmt.Errorf("directory changed: %s", path)
	}
	return root.Remove(name)
}

func openChild(root *os.Root, name string) (*os.Root, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("not a real directory: %s", name)
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		_ = child.Close()
		return nil, fmt.Errorf("directory changed: %s", name)
	}
	return child, nil
}

func RemoveManagedTree(ctx context.Context, path, home, allowed string, stopped func() bool) error {
	root, err := OpenRealDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // closing a directory
	name := filepath.Base(path)
	before, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("cannot identify directory %s: %w", path, err)
	}
	if !before.IsDir() {
		return fmt.Errorf("not a real directory: %s", path)
	}
	protected, err := deletionProtection(ctx, path, home, allowed)
	if err != nil {
		return err
	}
	if err := CheckTree(ctx, path); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !stopped() {
		return ErrInUse
	}
	current, err := os.Lstat(path)
	if err != nil || !RealDir(path) || !os.SameFile(before, current) {
		return fmt.Errorf("directory changed: %s", path)
	}
	mount, err := volumeAt(root, ".")
	if err != nil {
		return err
	}
	if DryRun(ctx) {
		return removalWalk{mount: mount, protected: protected, inspect: true}.visit(ctx, root, name, before)
	}
	return removeAt(ctx, root, name, mount, before, protected)
}

// RemoveManagedChildren removes every entry of the managed directory at path, under the node's home, but the ones
// keep names, through the same checks and pinned handles as RemoveManagedTree: the directory and each entry must stay
// the ones it identified, on the directory's volume, and stopped must hold right before each entry goes. The
// directory itself and the kept entries stay; a directory that holds only kept entries is left as it is and stopped
// is not called. A dry run walks each entry with every check and removes nothing.
func RemoveManagedChildren(ctx context.Context, path, home string, keep []string, stopped func() bool) error {
	root, err := OpenRealDir(path)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // closing a directory
	before, err := root.Stat(".")
	if err != nil {
		return err
	}
	protected, err := deletionProtection(ctx, path, home, path)
	if err != nil {
		return err
	}
	if err := CheckTree(ctx, path); err != nil {
		return err
	}
	mount, err := volumeAt(root, ".")
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	walk := removalWalk{mount: mount, protected: protected, writable: true}
	if DryRun(ctx) {
		walk = removalWalk{mount: mount, protected: protected, inspect: true}
	}
	for _, entry := range entries {
		if slices.Contains(keep, entry.Name()) {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !stopped() {
			return ErrInUse
		}
		current, err := os.Lstat(path)
		if err != nil || !RealDir(path) || !os.SameFile(before, current) {
			return fmt.Errorf("directory changed: %s", path)
		}
		info, err := root.Lstat(entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := walk.visit(ctx, root, entry.Name(), info); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func removeAt(ctx context.Context, parent *os.Root, name string, mount mountID, expected os.FileInfo,
	protected []os.FileInfo,
) error {
	return removalWalk{mount: mount, protected: protected, writable: true}.visit(ctx, parent, name, expected)
}

// MakeTreeWritable gives the owner's write bit to every directory of the tree at path that lacks it, through the
// same checks and pinned handles as RemoveManagedTree and without removing anything: for a tree another program
// removes next, as `git worktree remove` does, which unlinks without making a read-only directory writable (issue
// #1472).
func MakeTreeWritable(ctx context.Context, path, home, allowed string) error {
	root, err := OpenRealDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // closing a directory
	name := filepath.Base(path)
	before, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("cannot identify directory %s: %w", path, err)
	}
	if !before.IsDir() {
		return fmt.Errorf("not a real directory: %s", path)
	}
	protected, err := deletionProtection(ctx, path, home, allowed)
	if err != nil {
		return err
	}
	mount, err := volumeAt(root, ".")
	if err != nil {
		return err
	}
	walk := removalWalk{mount: mount, protected: protected, writable: true, inspect: true}
	return walk.visit(ctx, root, name, before)
}

type removalWalk struct {
	mount     mountID
	protected []os.FileInfo
	guard     func(os.FileInfo) error
	// inspect walks the tree with every check and removes nothing.
	inspect bool
	// writable gives each directory the walk opened, through its pinned handle, its owner's write bit before its
	// entries go, as Go's own RemoveAll does for the read-only module cache (cmd/go/internal/modfetch/
	// fetch.go:527-541; issue #1472). A symlink is never followed, so nothing outside the tree changes.
	writable bool
}

func (walk removalWalk) visit(ctx context.Context, parent *os.Root, name string, expected os.FileInfo) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if expected != nil && !os.SameFile(expected, info) {
		return fmt.Errorf("entry changed: %s", name)
	}
	if sameIdentity(info, walk.protected) {
		return fmt.Errorf("deletion encountered a protected filesystem identity: %s", filepath.Join(parent.Name(), name))
	}
	if walk.guard != nil {
		if err := walk.guard(info); err != nil {
			return err
		}
	}
	if info.Mode()&os.ModeSymlink == 0 {
		if err := checkMountAt(parent, name, walk.mount); err != nil {
			return err
		}
	}
	if info.IsDir() {
		dir, err := openChild(parent, name)
		if err != nil {
			return err
		}
		defer dir.Close() //nolint:errcheck // directory handle
		opened, err := dir.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return fmt.Errorf("directory changed: %s", name)
		}
		if err := checkMountAt(dir, ".", walk.mount); err != nil {
			return err
		}
		if walk.writable && opened.Mode().Perm()&0o200 == 0 {
			if err := ownerWritable(dir, opened); err != nil {
				return err
			}
		}
		entries, err := fs.ReadDir(dir.FS(), ".")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := walk.visit(ctx, dir, entry.Name(), nil); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	if walk.inspect {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	current, err := parent.Lstat(name)
	if err != nil || !os.SameFile(info, current) {
		return fmt.Errorf("entry changed: %s", name)
	}
	return parent.Remove(name)
}

// ownerWritable adds the owner's write bit to the directory dir holds open, on its own descriptor (fchmod), after
// checking it is still the directory the walk identified. A refused chmod is not an error, as Go's RemoveAll ignores
// it (cmd/go/internal/modfetch/fetch.go:527-541): a directory of another owner that the node may write through its
// group still has its entries removed, and one it may not write fails at their unlink, which the dry run, which
// chmods nothing, judges the same way up to that unlink (issue #1517).
func ownerWritable(dir *os.Root, expected os.FileInfo) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck // directory handle
	info, err := file.Stat()
	if err != nil || !info.IsDir() || !os.SameFile(info, expected) {
		return fmt.Errorf("directory changed: %s", dir.Name())
	}
	_ = file.Chmod(info.Mode().Perm() | 0o200)
	return nil
}

func checkMountAt(root *os.Root, name string, expected mountID) error {
	mount, err := volumeAt(root, name)
	if err != nil {
		return fmt.Errorf("checking mount of %s: %w", filepath.Join(root.Name(), name), err)
	}
	if mount != expected {
		return errMountBoundary
	}
	return nil
}
