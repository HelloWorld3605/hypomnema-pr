//go:build !unix

package doctor

import "context"

func checkSudoersFile(_ context.Context, _ string) Check {
	return okCheck("coordinator", "coordinator.sudoers", "sudoers check skipped on non-Unix host")
}
