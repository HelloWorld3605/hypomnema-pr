package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// processesUsing says whether a process names dir in its command line or environment, or has its working
// directory or an open file inside it: a Conversation's CLI runs with its home in CODEX_HOME and its files open
// (Hermes' live check, hermes_cli/worktree_sweep.py:208; issue #1472). A process of another user, whose
// environment and files cannot be read, is judged by its command line. known is false when /proc cannot be read.
func processesUsing(dir string) (inUse, known bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, false
	}
	self := strconv.Itoa(os.Getpid())
	needle := []byte(dir)
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil || entry.Name() == self {
			continue
		}
		proc := filepath.Join("/proc", entry.Name())
		for _, name := range []string{"cmdline", "environ"} {
			raw, err := os.ReadFile(filepath.Join(proc, name)) //nolint:gosec // a process's own record
			if err == nil && bytes.Contains(raw, needle) {
				return true, true
			}
		}
		if inside(dir, proc, "cwd") {
			return true, true
		}
		files, err := os.ReadDir(filepath.Join(proc, "fd"))
		if err != nil {
			continue
		}
		for _, file := range files {
			if inside(dir, proc, filepath.Join("fd", file.Name())) {
				return true, true
			}
		}
	}
	return false, true
}

func inside(dir, proc, link string) bool {
	target, err := os.Readlink(filepath.Join(proc, link))
	return err == nil && (target == dir || strings.HasPrefix(target, dir+string(filepath.Separator)))
}
