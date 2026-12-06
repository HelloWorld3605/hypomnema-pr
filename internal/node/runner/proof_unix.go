//go:build unix

package runner

import "os"

// syncDir fsyncs dir so a rename or removal inside it outlives a crash (issue #2112).
func syncDir(dir string) error {
	handle, err := os.Open(dir) //nolint:gosec // the runner's own directory
	if err != nil {
		return err
	}

	err = handle.Sync()
	if closeErr := handle.Close(); err == nil {
		err = closeErr
	}

	return err
}
