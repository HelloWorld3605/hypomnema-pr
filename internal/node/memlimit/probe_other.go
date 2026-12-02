//go:build !linux

package memlimit

import (
	"context"
	"errors"
)

// Probe says the limit is off: systemd and cgroup v2 are Linux's. A worker on macOS runs without a ceiling, as
// before (issue #1313).
func Probe(context.Context) Limit {
	return Limit{Reason: "the machine is not Linux: there is no systemd slice to limit the workers' memory"}
}

// OwnOOMKills is never asked off Linux, where no worker runs in a scope.
func OwnOOMKills() (int64, error) { return 0, errors.New("cgroups are Linux's") }

// Adopt is never asked off Linux, where the limit is off.
func (Limit) Adopt(context.Context, string, int64, func() []int) (string, error) {
	return "", errors.New("cgroups are Linux's")
}

// ScopeOf is never asked off Linux.
func ScopeOf(int) (string, error) { return "", errors.New("cgroups are Linux's") }

// ScopeOOMKills is never asked off Linux.
func ScopeOOMKills(string) (int64, error) { return 0, errors.New("cgroups are Linux's") }

// Holder is never started off Linux.
type Holder struct {
	PID   int
	Start uint64
}

// StartHolder is never asked off Linux.
func StartHolder(string) (Holder, error) { return Holder{}, errors.New("cgroups are Linux's") }

// HeldScope is never asked off Linux.
func HeldScope(string) string { return "" }

// StopHolder has no holder to stop off Linux.
func StopHolder(string) {}

// OwnCgroup is never asked off Linux.
func OwnCgroup() (string, error) { return "", errors.New("cgroups are Linux's") }

// ScopeDir is never asked off Linux, where the limit is off.
func (Limit) ScopeDir(context.Context, string) (string, error) {
	return "", errors.New("cgroups are Linux's")
}

// KillScope is never asked off Linux.
func KillScope(string) error { return errors.New("cgroups are Linux's") }

// Held is never asked off Linux.
func Held(string) (string, int) { return "", 0 }
