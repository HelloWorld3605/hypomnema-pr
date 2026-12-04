//go:build unix

package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

func checkSudoersFile(_ context.Context, path string) Check {
	const (
		sec = "coordinator"
		id  = "coordinator.sudoers"
		fix = "run deploy/coordinator/setup-coordinator.sh"
	)

	_, err := os.Stat(path)
	if err == nil {
		return okCheck(sec, id, fmt.Sprintf("sudoers rule present at %s", path))
	}

	if errors.Is(err, fs.ErrPermission) {
		return warnCheck(sec, id, fmt.Sprintf("cannot inspect %s without root", path), "")
	}

	if errors.Is(err, fs.ErrNotExist) {
		return failCheck(sec, id, fmt.Sprintf("sudoers rule missing at %s", path), fix)
	}

	return warnCheck(sec, id, fmt.Sprintf("could not check %s: %v", path, err), fix)
}
