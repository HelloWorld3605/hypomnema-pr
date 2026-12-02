// Package memlimit puts one memory ceiling over every worker of a node
// (issue #1313). On 2026-11-27 a node's workers filled all the memory of a
// machine without swap that also ran production services; the kernel kept
// reclaiming page cache, never killed anything, and the machine hung until a
// hard reboot.
//
// Every worker, its shim and everything it spawns, runs in a transient
// systemd user scope of its own, hypomnema-worker-<dispatch>.scope, inside
// one slice, nodeproto.WorkerSlice; the node daemon stays outside it, so a
// kill inside the slice never takes the daemon down. This is Buildkite's
// Elastic CI Stack, which runs its agent's jobs in buildkite-agent.slice
// with MemoryHigh, MemoryMax and MemorySwapMax
// (packer/linux/stack/conf/bin/bk-install-elastic-stack.sh:732-777), with
// the slice's MemoryMax set to the node's allocatable memory, which the
// control plane computes (Kubernetes' allocatable, issue #731) and sends at
// hello and with each heartbeat's acknowledgement. MemoryHigh is the same
// value, as Buildkite's defaults give both the same (templates/aws-stack.yml:
// 477-494): a live check found that with MemoryHigh at 90% a worker growing
// past it stays throttled between the two for 15 minutes and more, never
// killed, while with both equal the kernel kills it within a second (the
// owner chose that, 2026-11-28). MemorySwapMax is 0. A worker's own scope gets a MemoryMax
// only when its profile sets limits.memory, as a Kubernetes or Coder
// container's limits are optional (Coder
// examples/templates/kubernetes/main.tf:298-306).
//
// The shim reads its scope's memory.events when its worker exits: an
// oom_kill there is a process of this worker the kernel killed for memory,
// whichever limit it went over, and the Dispatch says oom_killed, as
// Kubernetes says OOMKilled (containerd internal/cri/server/events.go:194-236
// reads the container's memory.events oom_kill the same way). The scope
// keeps OOMPolicy=continue, so systemd does not stop the shim with the
// process the kernel killed, and the shim reads the count before its scope
// is collected (containerd's note 3 there: a scope's cgroup goes with its
// last process).
//
// A worker an earlier daemon started outside the slice is moved into its own
// scope there when the new daemon adopts it (Adopt), so no worker runs outside
// the ceiling after the node updates itself. A ceiling of 0 from the control
// plane never lifts the one applied.
//
// Without systemd, or where the user manager does not delegate the memory
// controller, the node runs its workers as before, says so once in its log
// and at each hello, and the Machines page shows "Memory not limited".
package memlimit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Limit is whether the node's workers run in WorkerSlice, and how.
type Limit struct {
	// SystemdRun starts a worker's scope and Systemctl sets the slice's properties; empty SystemdRun: off.
	SystemdRun string
	Systemctl  string
	// Busctl starts the scope of a worker an earlier daemon started (Adopt), with the processes it already has.
	Busctl string
	// OOMPolicy says the user manager takes OOMPolicy= for a scope (systemd 253 and later); an earlier one has
	// no OOM policy for scopes, and leaves a scope running after a kill in it anyway.
	OOMPolicy bool
	// Reason says why it is off.
	Reason string
}

// On says the workers run in WorkerSlice.
func (l Limit) On() bool { return l.SystemdRun != "" }

// Hello is what the node says of it at its hello.
func (l Limit) Hello() *nodeproto.MemoryLimit {
	if l.On() {
		return &nodeproto.MemoryLimit{On: true}
	}

	return &nodeproto.MemoryLimit{Reason: l.Reason}
}

// ScopeName is the transient scope a Dispatch's worker runs in.
func ScopeName(dispatchID string) string { return "hypomnema-worker-" + dispatchID + ".scope" }

// OwnScope reports whether dir is the Dispatch's own scope in WorkerSlice: the only cgroup a stop may kill or take
// as proof that a worker ended (the joint design for issues #1546 and #1548, N3 and N4).
func OwnScope(dir, dispatchID string) bool {
	return inSlice(dir) && filepath.Base(dir) == ScopeName(dispatchID)
}

// inSlice says a cgroup directory is a scope inside WorkerSlice.
func inSlice(dir string) bool {
	return strings.Contains(dir, "/"+nodeproto.WorkerSlice+"/")
}

// ScopeEmpty says no live process is left in a scope's cgroup and every cgroup under it, but holder, when more than
// 0: its cgroup.events reads "populated 0", which the kernel writes only when no live process is in the cgroup and its
// descendants (Documentation/admin-guide/cgroup-v2.rst, "populated"); or the scope is gone, as systemd removes a
// scope with its last process; or every cgroup.procs of the subtree lists only holder, the process that keeps an
// adopted worker's scope until the cleanup proves its stop (Holder). This is the one check of "only the holder is
// left, over the whole tree" that a stop's proof, the wait after a scope's kill and the cleanup's proof (D3 (b2) of
// issue #1705) all use. What cannot be read is not taken for empty.
func ScopeEmpty(dir string, holder int) (bool, error) {
	events, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) //nolint:gosec // the kernel's file
	if errors.Is(err, fs.ErrNotExist) {
		if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
			return true, nil
		}
	}

	if err != nil {
		return false, err
	}

	populated, err := eventCount(events, "populated")
	if err != nil {
		return false, err
	}

	if populated == 0 {
		return true, nil
	}

	if holder <= 0 {
		return false, nil
	}

	others := false
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}

		procs, err := os.ReadFile(filepath.Join(path, "cgroup.procs")) //nolint:gosec // the kernel's file
		if err != nil {
			return err
		}

		for _, field := range strings.Fields(string(procs)) {
			if field != strconv.Itoa(holder) {
				others = true

				return filepath.SkipAll
			}
		}

		return nil
	})

	return err == nil && !others, err
}

// ScopeProcs lists every process of a scope's cgroup and every cgroup under it, from each one's cgroup.procs, each
// pid once: what a kill of the scope (cgroup.kill) would kill (Documentation/admin-guide/cgroup-v2.rst, "cgroup.kill":
// the cgroup and all its descendants). A scope that is gone holds none; what cannot be read is an error.
func ScopeProcs(dir string) ([]int, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	seen := map[int]bool{}

	var pids []int
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}

		procs, err := os.ReadFile(filepath.Join(path, "cgroup.procs")) //nolint:gosec // the kernel's file
		if err != nil {
			return err
		}

		for _, field := range strings.Fields(string(procs)) {
			pid, err := strconv.Atoi(field)
			if err != nil || pid <= 0 {
				return fmt.Errorf("cgroup.procs lists %q", field)
			}

			if !seen[pid] {
				seen[pid] = true
				pids = append(pids, pid)
			}
		}

		return nil
	})
	if err != nil {
		// systemd removes a scope with its last process, which may be while it is read.
		if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil
		}

		return nil, err
	}

	return pids, nil
}

// Scope is the command that runs the argv after it in the Dispatch's scope inside WorkerSlice: systemd-run moves
// itself into the new scope and then executes the argv, which keeps its pid. memoryMax, when more than 0, is the
// worker's own MemoryMax, from its profile's limits.memory. Nil when the limit is off.
func (l Limit) Scope(dispatchID string, memoryMax int64) []string {
	if !l.On() {
		return nil
	}

	args := []string{
		l.SystemdRun, "--user", "--scope", "--quiet", "--collect",
		"--slice=" + nodeproto.WorkerSlice, "--unit=" + ScopeName(dispatchID),
	}
	if l.OOMPolicy {
		args = append(args, "--property=OOMPolicy=continue")
	}
	if memoryMax > 0 {
		args = append(args, "--property=MemoryMax="+strconv.FormatInt(memoryMax, 10))
	}

	return append(args, "--")
}

// SliceProperties are WorkerSlice's memory properties for a ceiling of memoryMax bytes: MemoryMax and MemoryHigh at
// it, so a worker over it is killed rather than throttled without end, and no swap. A ceiling of 0 or less has none:
// it is never applied, so it never lifts the ceiling the slice has (issue #1313, review round 1).
func SliceProperties(memoryMax int64) []string {
	if memoryMax <= 0 {
		return nil
	}

	ceiling := strconv.FormatInt(memoryMax, 10)

	return []string{"MemoryMax=" + ceiling, "MemoryHigh=" + ceiling, "MemorySwapMax=0"}
}

// OOMKills is the oom_kill count of a cgroup's memory.events: how many of its processes, and its descendants',
// any OOM killer killed (the kernel's Documentation/admin-guide/cgroup-v2.rst).
func OOMKills(events []byte) (int64, error) {
	n, err := eventCount(events, "oom_kill")
	if err != nil {
		return 0, fmt.Errorf("memory.events: %w", err)
	}

	return n, nil
}

// eventCount is the count of a key of a cgroup's flat-keyed events file, such as memory.events or cgroup.events.
func eventCount(events []byte, key string) (int64, error) {
	sc := bufio.NewScanner(bytes.NewReader(events))
	for sc.Scan() {
		name, value, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if !ok || name != key {
			continue
		}

		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s is %q", key, value)
		}

		return n, nil
	}

	if err := sc.Err(); err != nil {
		return 0, err
	}

	return 0, fmt.Errorf("no %s", key)
}

// Ceiling applies the control plane's ceiling to WorkerSlice, once each time it changes.
type Ceiling struct {
	Limit  Limit
	Logger *slog.Logger
	// Run runs a command and returns its combined output; nil: run (exec).
	Run func(ctx context.Context, argv ...string) ([]byte, error)

	mu      sync.Mutex
	applied bool
	max     int64
	// zeroSaid: a ceiling of 0 was logged, once until a real one comes again.
	zeroSaid bool
}

// Apply makes memoryMax WorkerSlice's ceiling, with `systemctl --user set-property`, which applies it to the
// running slice at once and keeps it in a drop-in for the next start (systemctl(1)). A ceiling already applied is
// not applied again; a failure is logged and tried again at the next call. A ceiling of 0 or less, the Allocatable
// of a node whose owner reserved all its memory or that never said its size, is not applied: the slice keeps the
// last ceiling it had, never infinity, and running workers stay under it (issue #1313, review round 1).
func (c *Ceiling) Apply(ctx context.Context, memoryMax int64) {
	if c == nil || !c.Limit.On() {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if memoryMax <= 0 {
		if !c.zeroSaid {
			c.zeroSaid = true
			c.logger().WarnContext(ctx, "the control plane says no memory is allocatable; the workers' ceiling stays",
				slog.String("event", "node.memory_limit_kept"), slog.Int64("memory_max", c.max))
		}

		return
	}

	c.zeroSaid = false

	if c.applied && c.max == memoryMax {
		return
	}

	run := c.Run
	if run == nil {
		run = runCommand
	}

	argv := append([]string{c.Limit.Systemctl, "--user", "set-property", nodeproto.WorkerSlice},
		SliceProperties(memoryMax)...)

	if out, err := run(ctx, argv...); err != nil {
		c.logger().WarnContext(ctx, "could not set the workers' memory ceiling",
			slog.String("event", "node.memory_limit_failed"), slog.Int64("memory_max", memoryMax),
			slog.String("error", strings.TrimSpace(err.Error()+": "+string(out))))

		return
	}

	c.applied, c.max = true, memoryMax

	c.logger().InfoContext(ctx, "set the workers' memory ceiling",
		slog.String("event", "node.memory_limit"), slog.String("slice", nodeproto.WorkerSlice),
		slog.Int64("memory_max", memoryMax))
}

func (c *Ceiling) logger() *slog.Logger {
	if c.Logger == nil {
		return slog.Default()
	}

	return c.Logger
}

func runCommand(ctx context.Context, argv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // systemd's own tools, found on PATH
	cmd.WaitDelay = time.Second

	return cmd.CombinedOutput()
}
