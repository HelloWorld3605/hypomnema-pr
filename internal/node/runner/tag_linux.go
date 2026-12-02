package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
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
