package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TaggedProcesses lists, for each of ids, the live processes that carry its tag (DispatchTag) in their environment,
// read once from each process's /proc/<pid>/environ (proc(5)): the environment the process started with. A process
// whose environment cannot be read, another user's, a zombie or a kernel thread, carries none that can be seen.
func TaggedProcesses(ids map[string]bool) map[string][]int {
	entries, err := os.ReadDir("/proc")
	if err != nil || len(ids) == 0 {
		return nil
	}

	prefix := []byte(DispatchTag + "=")
	found := map[string][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 {
			continue
		}

		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil {
			continue
		}

		for kv := range bytes.SplitSeq(raw, []byte{0}) {
			if id, ok := bytes.CutPrefix(kv, prefix); ok && ids[string(id)] {
				found[string(id)] = append(found[string(id)], pid)

				break
			}
		}
	}

	return found
}

// kernelName is the kernel's name of a process, /proc/<pid>/comm (proc(5): at most 15 bytes, the start of its
// executable's file name, or what it set with prctl(PR_SET_NAME)); empty when it cannot be read. It is never read from
// the process's arguments, which may hold a token, as gopsutil's Name does for a name 15 bytes long (review round 1 of
// PR #1743).
func kernelName(pid int) string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}

	return strings.TrimSuffix(string(raw), "\n")
}
