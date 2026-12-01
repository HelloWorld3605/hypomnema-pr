package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ProcessesUsing says whether a process names dir in its command line or environment, or has its working
// directory or an open file inside it: a Conversation's CLI runs with its home in CODEX_HOME and its files open
// (Hermes' live check, hermes_cli/worktree_sweep.py:208; issue #1472). A process of another user, whose
// environment and files cannot be read, is judged by its command line. known is false when /proc cannot be read.
//
// The scan holds syscall.ForkLock for reading, so no child of the node is between its fork and its exec while it
// runs: such a child holds a copy of the node's own descriptors, which name the folder the node is checking, and
// made a free Conversation look in use (issue #1528). Go forks holding the lock for writing and, with vfork, lets
// it go only once the child has exec'd (syscall/exec_unix.go, forkExec; exec_linux.go, CLONE_VFORK); a child is
// then judged by what it runs, its own working directory and the descriptors exec left it. That holds only while
// no start sets CLONE_NEWUSER in Cloneflags or Unshareflags: Go then forks without vfork (exec_linux.go:308) and
// lets the lock go when StartProcess returns, before the child's exec. The node sets neither today; a start that
// does must find another way to keep such a child out of the scan (issue #1555).
//
// An agent CLI's old version is judged the same way (issue #919), and by the file a process runs.
func ProcessesUsing(dir string) (inUse, known bool) {
	used, known := ProcessesUsingAny([]string{dir})
	return used[dir], known
}

// ProcessesUsingAny is ProcessesUsing for several directories in one scan of /proc, which a cleanup pass takes
// once for all its Conversations rather than once each (issue #1517). inUse holds the directories in use.
func ProcessesUsingAny(dirs []string) (inUse map[string]bool, known bool) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	self := strconv.Itoa(os.Getpid())
	inUse = make(map[string]bool, len(dirs))
	for _, entry := range entries {
		if len(inUse) == len(dirs) {
			break
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil || entry.Name() == self {
			continue
		}
		processUses(filepath.Join("/proc", entry.Name()), dirs, inUse)
	}
	return inUse, true
}

// processUses marks in inUse each of dirs the process at proc uses.
func processUses(proc string, dirs []string, inUse map[string]bool) {
	var records [][]byte
	for _, name := range []string{"cmdline", "environ"} {
		if raw, err := os.ReadFile(filepath.Join(proc, name)); err == nil { //nolint:gosec // a process's own record
			records = append(records, raw)
		}
	}
	links := []string{"cwd", "exe"}
	if files, err := os.ReadDir(filepath.Join(proc, "fd")); err == nil {
		for _, file := range files {
			links = append(links, filepath.Join("fd", file.Name()))
		}
	}
	targets := make([]string, 0, len(links))
	for _, link := range links {
		if target, err := os.Readlink(filepath.Join(proc, link)); err == nil {
			targets = append(targets, target)
		}
	}
	for _, dir := range dirs {
		if inUse[dir] {
			continue
		}
		needle := []byte(dir)
		for _, raw := range records {
			if bytes.Contains(raw, needle) {
				inUse[dir] = true
			}
		}
		for _, target := range targets {
			if inside(dir, target) {
				inUse[dir] = true
			}
		}
	}
}

func inside(dir, target string) bool {
	return target == dir || strings.HasPrefix(target, dir+string(filepath.Separator))
}
