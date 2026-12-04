//go:build unix

package coordinatorsync

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"strconv"
)

func checkFileMode(info fs.FileInfo, want fs.FileMode) bool {
	return info.Mode().Perm() == want
}

func replaceSymlink(tmp, link string) error {
	return os.Rename(tmp, link)
}

func chownPath(path, ownerName string, skip bool) error {
	if skip || os.Geteuid() != 0 {
		return nil
	}

	uid, gid, err := lookupOwner(ownerName)
	if err != nil {
		return err
	}

	if err := os.Chown(path, uid, gid); err != nil {
		return fmt.Errorf("chown %s to %s: %w", path, ownerName, err)
	}

	return nil
}

func chownTree(root, ownerName string, skip bool) error {
	if skip || os.Geteuid() != 0 {
		return nil
	}

	uid, gid, err := lookupOwner(ownerName)
	if err != nil {
		return err
	}

	return os.Chown(root, uid, gid)
}

func lookupOwner(name string) (int, int, error) {
	if name == "" || name == "root" {
		return 0, 0, nil
	}

	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, fmt.Errorf("looking up user %s: %w", name, err)
	}

	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, fmt.Errorf("parsing uid %q for %s: %w", u.Uid, name, err)
	}

	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return 0, 0, fmt.Errorf("parsing gid %q for %s: %w", u.Gid, name, err)
	}

	return uid, gid, nil
}

func defaultRunAsCoordinator(
	ctx context.Context, coordUser, dir string, env []string, name string, args ...string,
) ([]byte, error) {
	var cmd *exec.Cmd

	if os.Geteuid() == 0 && coordUser != "" && coordUser != "root" {
		// Run as the coordinator user via runuser (same as selfupdate's migrate).
		runArgs := make([]string, 0, len(args)+5)
		runArgs = append(runArgs, "-u", coordUser, "--", "env")
		runArgs = append(runArgs, env...)
		runArgs = append(runArgs, name)
		runArgs = append(runArgs, args...)
		cmd = exec.CommandContext(ctx, "runuser", runArgs...) //nolint:gosec // G204: fixed coordinator command
		cmd.Dir = dir
	} else {
		cmd = exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed coordinator command
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
	}

	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %v: %w (%s)", name, args, err, string(out))
	}

	return out, nil
}
