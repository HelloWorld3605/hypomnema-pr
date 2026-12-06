//go:build !unix

package runner

// syncDir is a no-op on non-Unix platforms (Windows does not support FlushFileBuffers on a directory handle).
func syncDir(string) error { return nil }
