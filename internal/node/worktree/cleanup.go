package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// Clean removes a stopped Dispatch's worktree; its branch stays. It holds the worktree path's lock, and the
// mirror's lock while Git changes the mirror, as Ensure does (issue #868). The cleanup's Git process holds
// both locks too, so they stay held until it exits even if the node dies first.
func (m Maker) Clean(ctx context.Context, path string, hasRepo bool, stopped func() bool) error {
	state, err := m.lockPath("worktree", path)
	if err != nil {
		return err
	}
	worktree, err := openMirrorLock(ctx, state)
	if err != nil {
		return err
	}
	defer func() { _ = worktree.Close() }()

	if err := m.clean(ctx, path, hasRepo, stopped, worktree); err != nil {
		return err
	}
	// A worktree left in place, because its Dispatch was not stopped, keeps its pending marker.
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return removeIfPresent(state + ".pending")
}

func (m Maker) clean(
	ctx context.Context, path string, hasRepo bool, stopped func() bool, worktree *mirrorLock,
) error {
	allowed := filepath.Join(m.Root, "worktrees")
	if err := diskguard.CheckTree(ctx, path); err != nil {
		return err
	}

	if !hasRepo {
		if _, err := os.Lstat(filepath.Join(path, ".git")); !errors.Is(err, os.ErrNotExist) {
			return errors.New("the disposable worktree has a .git entry")
		}

		var refused error
		err := diskguard.RemoveManagedTree(ctx, path, m.Root, allowed, func() bool {
			if !stopped() {
				return false
			}
			if _, err := os.Lstat(filepath.Join(path, ".git")); !errors.Is(err, os.ErrNotExist) {
				refused = errors.New("the disposable worktree has a .git entry")
				return false
			}
			return true
		})
		return errors.Join(err, refused)
	}

	mirror, admin, err := m.managedMirror(path)
	if err != nil {
		return err
	}

	if !diskguard.ScopeAvailable() {
		return errors.New("git worktree cleanup needs filesystem confinement")
	}
	dirs := []string{path, filepath.Dir(path), admin, filepath.Dir(admin)}
	scopes := make([]diskguard.Scope, 0, len(dirs))
	for index, dir := range dirs {
		handle, err := diskguard.OpenDirFile(dir)
		if err != nil {
			return err
		}
		defer handle.Close() //nolint:errcheck // directory handle
		scopes = append(scopes, diskguard.Scope{Dir: handle, OnlyRmdir: index == 1 || index == 3})
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	if !stopped() {
		return diskguard.ErrInUse
	}
	if err := cleanStatus(ctx, gitPath, path); err != nil {
		return err
	}
	if !stopped() {
		return diskguard.ErrInUse
	}
	if err := diskguard.CheckTree(ctx, path); err != nil {
		return err
	}
	if err := diskguard.Protect(ctx, path, m.Root, allowed); err != nil {
		return err
	}
	if err := diskguard.CheckTree(ctx, admin); err != nil {
		return err
	}
	if err := diskguard.Protect(ctx, admin, m.Root, admin); err != nil {
		return err
	}
	if checked, metadata, err := m.managedMirror(path); err != nil || checked != mirror || metadata != admin {
		return errors.New("the worktree or its mirror changed")
	}
	for index, dir := range dirs {
		opened, err := scopes[index].Dir.Stat()
		current, pathErr := os.Lstat(dir)
		if err != nil || pathErr != nil || !diskguard.RealDir(dir) || !os.SameFile(opened, current) {
			return fmt.Errorf("the cleanup directory changed: %s", dir)
		}
	}
	if diskguard.DryRun(ctx) {
		return nil
	}
	// Git unlinks without making a read-only directory writable, so an ignored Go module cache would stop it half
	// way, after the .git file went (issue #1472).
	if err := diskguard.MakeTreeWritable(ctx, path, m.Root, allowed); err != nil {
		return err
	}
	taskID := worktreeTaskID(ctx, gitPath, path)
	lock, err := m.lockMirror(ctx, mirror)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	remove, err := diskguard.ScopedCommand(ctx, scopes, gitPath,
		"-c", "status.showUntrackedFiles=all", "-c", "core.fsmonitor=false", "-C", mirror, "worktree", "remove", "--", path)
	if err != nil {
		return err
	}
	// After the directory handles: the confinement helper reads only those, and Git inherits the locks.
	worktree.inherit(remove)
	lock.inherit(remove)
	if output, err := remove.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w: %s", err, output)
	}
	// Prune hidden turn checkpoints for this Task now that its worktree is gone (issue #1980).
	// From t3code (apps/server/src/vcs/GitVcsDriver.ts:2840-2856).
	if err := deleteTaskCheckpointRefsInRepo(ctx, gitPath, mirror, taskID); err != nil {
		return err
	}
	return nil
}

func worktreeTaskID(ctx context.Context, gitPath, path string) string {
	out, err := runCheckpointGitBin(ctx, gitPath, path, nil, "symbolic-ref", "--short", "-q", "HEAD")
	if err == nil {
		if id, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "hyp/"); ok && id != "" {
			return id
		}
	}
	return filepath.Base(path)
}

func cleanStatus(ctx context.Context, gitPath, path string) error {
	//nolint:gosec // checked worktree
	flags, err := exec.CommandContext(ctx, gitPath, "-C", path, "ls-files", "-v", "-z").Output()
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(string(flags), "\x00") {
		if entry != "" && entry[0] != 'H' {
			return fmt.Errorf("%w: index flags or entries that can hide tracked changes", diskguard.ErrDirty)
		}
	}
	args := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.ignoreStat=false",
		"-c", "core.trustCtime=true", "-c", "core.checkStat=default", "-c", "core.fileMode=true", "-C", path, "status", "--porcelain=v1",
		"--untracked-files=all", "--ignore-submodules=none"}
	status, err := exec.CommandContext(ctx, gitPath, args...).Output() //nolint:gosec // checked worktree
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return fmt.Errorf("%w: tracked or untracked changes", diskguard.ErrDirty)
	}
	return nil
}

func (m Maker) managedMirror(path string) (string, string, error) {
	marker := filepath.Join(path, ".git")
	file, err := readLinkFile(marker)
	if err != nil {
		return "", "", err
	}

	admin, ok := strings.CutPrefix(file, "gitdir: ")
	if ok && !filepath.IsAbs(admin) {
		admin = filepath.Join(filepath.Dir(marker), admin)
	}
	worktrees := filepath.Dir(admin)
	mirror := filepath.Dir(worktrees)
	repos := filepath.Join(m.Root, "repos")
	if !ok || !strings.HasPrefix(mirror, repos+string(filepath.Separator)) || !strings.HasSuffix(mirror, ".git") ||
		filepath.Base(worktrees) != "worktrees" || !diskguard.RealDir(admin) {
		return "", "", errors.New("not a linked worktree of a managed mirror")
	}

	backlink, err := readLinkFile(filepath.Join(admin, "gitdir"))
	if err == nil && !filepath.IsAbs(backlink) {
		backlink = filepath.Join(admin, backlink)
	}
	resolved, resolveErr := filepath.EvalSymlinks(backlink)
	if err != nil || resolveErr != nil || resolved != marker || backlink != marker {
		return "", "", errors.New("the managed mirror does not point back to this worktree")
	}
	if _, err := os.Lstat(filepath.Join(admin, "locked")); !errors.Is(err, os.ErrNotExist) {
		return "", "", errors.New("the Git worktree is locked or its lock could not be checked")
	}

	return mirror, admin, nil
}

func readLinkFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return "", errors.New("missing or invalid Git worktree metadata")
	}

	raw, err := os.ReadFile(path) //nolint:gosec // the checked worktree metadata file
	return strings.TrimSpace(string(raw)), err
}
