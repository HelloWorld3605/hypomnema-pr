//go:build !linux

package runner

// TaggedProcesses finds none off Linux, where another process's environment is not read: the tag only keeps and
// counts, so a tag that cannot be seen proves nothing either way (issue #1705, D4).
func TaggedProcesses(map[string]bool) map[string][]int { return nil }

// kernelName is empty off Linux: the name those systems give reads the process's arguments when it is long (gopsutil's
// Name on macOS), and a leftover's arguments may hold a token.
func kernelName(int) string { return "" }
