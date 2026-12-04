//go:build !unix

package coordinatorsync

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
)

func checkFileMode(_ fs.FileInfo, _ fs.FileMode) bool {
	return true
}

func replaceSymlink(tmp, link string) error {
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(link)

		return os.Rename(tmp, link)
	}

	return nil
}

func chownPath(_, _ string, _ bool) error { return nil }

func chownTree(_, _ string, _ bool) error { return nil }

func defaultRunAsCoordinator(
	ctx context.Context, _, dir string, env []string, name string, args ...string,
) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed coordinator command
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %v: %w (%s)", name, args, err, string(out))
	}

	return out, nil
}
