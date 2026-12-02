//go:build linux

package memlimit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// adoptWait bounds the wait for systemd to move an adopted worker into its new scope, and then for every process
// the worker forked meanwhile to be moved after it.
const adoptWait = 5 * time.Second

// cgroupOps is how Adopt reads and changes cgroups: the host's, or a test's.
type cgroupOps struct {
	run      func(ctx context.Context, argv ...string) ([]byte, error)
	cgroupOf func(pid int) (string, error)
	// moveInto writes a process into a cgroup's cgroup.procs; freeze writes its cgroup.freeze.
	moveInto func(dir string, pid int) error
	freeze   func(dir string, frozen bool) error
	// wait bounds the whole adoption.
	wait time.Duration
}

var hostCgroups = cgroupOps{
	run: runCommand, cgroupOf: cgroupOf, wait: adoptWait,
	moveInto: func(dir string, pid int) error {
		return os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o600)
	},
	freeze: func(dir string, frozen bool) error {
		value := "0"
		if frozen {
			value = "1"
		}

		return os.WriteFile(filepath.Join(dir, "cgroup.freeze"), []byte(value), 0o600)
	},
}

// Adopt moves a worker an earlier daemon started, the processes tree lists (its shim, everything under it, and the
// holder that keeps its scope until the cleanup proves its stop, Holder), into the Dispatch's own scope in WorkerSlice, as Start
// would have put it (issue #1313, review rounds 1 and 2): a node that updated itself while workers ran keeps them
// under the ceiling. It returns the scope's cgroup directory. If the shim is already in the Dispatch's own scope,
// adoption finishes the move there.
//
// The scope is made for processes that already run with the manager's StartTransientUnit and its PIDs property
// (systemd.scope(5): a scope's processes are started elsewhere and handed to it). A process the worker forked between
// the listing and the move stays behind, and may fork again. The worker shares the daemon's cgroup, which cannot be
// frozen without freezing the daemon, so the destination scope is frozen instead (cgroup.freeze), as runc freezes a
// container's cgroup before it lists its processes so that none forks in between (libcontainer/init_linux.go:699-
// 702): what is moved in after it is frozen as it enters, and can fork no more. The tree is listed again and what is
// outside is moved, until a listing reads every process inside; the scope is thawed then. A process whose cgroup
// cannot be read is not counted inside, and past adoptWait, or when the thaw cannot be written, adoption fails: the
// Supervisor then stops the worker rather than leave it outside the ceiling, or frozen. Memory a process had
// already used stays charged to the cgroup it was in until it is freed (the kernel's cgroup-v2.rst, "Memory
// Ownership"): the ceiling covers what the worker uses after the move.
func (l Limit) Adopt(ctx context.Context, dispatchID string, memoryMax int64, tree func() []int) (string, error) {
	return l.adopt(ctx, hostCgroups, dispatchID, memoryMax, tree)
}

func (l Limit) adopt(ctx context.Context, ops cgroupOps, dispatchID string, memoryMax int64, tree func() []int,
) (dir string, err error) {
	if !l.On() {
		return "", errors.New("the workers' memory is not limited")
	}

	pids := tree()
	if len(pids) == 0 {
		return "", errors.New("the worker has no process left")
	}

	// An earlier daemon may have died with the shim already in the scope and other processes still outside.
	// Reuse that scope and run the same freeze, move and thaw sequence (issue #1348). Only this Dispatch's own scope
	// is reused: another one in the slice, such as the scope of a worker that runs these tests, is never frozen or
	// filled (PR #1404 review round 1).
	if got, err := ops.cgroupOf(pids[0]); err == nil && OwnScope(got, dispatchID) {
		dir = got
	} else {
		callCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()

		if out, err := ops.run(callCtx, l.startScope(dispatchID, memoryMax, pids)...); err != nil {
			return "", fmt.Errorf("making scope %s: %w: %s", ScopeName(dispatchID), err, strings.TrimSpace(string(out)))
		}
	}

	deadline := time.Now().Add(ops.wait)

	// The scope's job moves the processes; wait for the shim to be in it.
	for dir == "" {
		if got, err := ops.cgroupOf(pids[0]); err == nil && OwnScope(got, dispatchID) {
			dir = got

			break
		}

		if time.Now().After(deadline) {
			return "", fmt.Errorf("the shim %d was not moved into %s", pids[0], ScopeName(dispatchID))
		}

		if err := pause(ctx); err != nil {
			return "", err
		}
	}

	if err := ops.freeze(dir, true); err != nil {
		return dir, fmt.Errorf("freezing %s: %w", ScopeName(dispatchID), err)
	}

	// The thaw always runs, and its failure is the adoption's: a worker left frozen is no success.
	defer func() {
		if thawErr := ops.freeze(dir, false); thawErr != nil {
			err = errors.Join(err, fmt.Errorf("thawing %s: %w", ScopeName(dispatchID), thawErr))
		}
	}()

	for {
		// The bound is checked before each listing, so no listing after it can report done.
		if time.Now().After(deadline) {
			return dir, fmt.Errorf("processes of the worker were still outside %s after %s", ScopeName(dispatchID),
				ops.wait)
		}

		// A process whose cgroup cannot be read may have forked and exited since the listing: its child is not in
		// this listing, so it is unsettled, not inside. Only a listing that reads every process inside is done.
		unsettled := 0

		for _, pid := range tree() {
			got, err := ops.cgroupOf(pid)

			switch {
			case err != nil:
				unsettled++
			case got != dir:
				unsettled++

				if err := ops.moveInto(dir, pid); err != nil && !errors.Is(err, syscall.ESRCH) {
					return dir, fmt.Errorf("moving process %d into %s: %w", pid, ScopeName(dispatchID), err)
				}
			}
		}

		if unsettled == 0 {
			return dir, nil
		}
	}
}

// startScope is the busctl call that makes a Dispatch's scope with these processes.
func (l Limit) startScope(dispatchID string, memoryMax int64, pids []int) []string {
	pidsValue := []string{strconv.Itoa(len(pids))}
	for _, pid := range pids {
		pidsValue = append(pidsValue, strconv.Itoa(pid))
	}

	props := [][]string{
		append([]string{"PIDs", "au"}, pidsValue...),
		{"Slice", "s", nodeproto.WorkerSlice},
		{"CollectMode", "s", "inactive-or-failed"},
	}
	if l.OOMPolicy {
		props = append(props, []string{"OOMPolicy", "s", "continue"})
	}
	if memoryMax > 0 {
		props = append(props, []string{"MemoryMax", "t", strconv.FormatInt(memoryMax, 10)})
	}

	argv := []string{
		l.Busctl, "--user", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager", "StartTransientUnit", "ssa(sv)a(sa(sv))", ScopeName(dispatchID), "fail",
		strconv.Itoa(len(props)),
	}
	for _, prop := range props {
		argv = append(argv, prop...)
	}

	return append(argv, "0") // no auxiliary units
}

func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(20 * time.Millisecond):
		return nil
	}
}

// Holder is a process that does nothing, put in an adopted worker's scope so that the scope, and the memory.events
// that counts its kills for memory, outlive the worker until the Supervisor has read them (issue #1313, review round
// 2): a shim an earlier daemon started does not count them itself, and systemd removes a scope with its last process.
// It lives on past the worker's end until the cleanup proves the worker's stop from the scope, where it is then the
// only process left, and stops it, or until a release (issue #1705, I4). It is kept in a file of the worker's run directory, with its start time, so a later daemon stops it and no other
// process that took its pid.
type Holder struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

// holderFile is where a worker's holder is kept, in its run directory.
const holderFile = "scope-holder.json"

// holderScript is the holder's shell: it waits for the daemon's all-clear on its stdin and only then becomes the
// sleep that holds the scope, under the same pid and start time. A daemon that dies before it recorded the holder
// never sends it, and the read ends at the pipe's end, so the holder exits rather than run on unrecorded (issue
// #1465), as runc's init waits for its parent's procRun on the sync pipe before it executes the container's process
// and fails when that pipe ends (libcontainer/init_linux.go syncParentReady, libcontainer/sync.go doReadSync).
const holderScript = `read -r _ || exit 1; exec "$0" infinity </dev/null`

// StartHolder reuses a live holder recorded in dir or starts and records one for the worker. The holder runs on only
// once it is recorded (holderScript).
func StartHolder(dir string) (Holder, error) {
	if h, ok := readHolder(dir); ok {
		return h, nil
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		return Holder{}, err
	}

	sleep, err := exec.LookPath("sleep")
	if err != nil {
		return Holder{}, err
	}

	allClear, send, err := os.Pipe()
	if err != nil {
		return Holder{}, err
	}

	// The all-clear's end is the daemon's alone (os.Pipe opens both ends close-on-exec): closing it unsent, as the
	// kernel does when the daemon dies, ends the holder.
	defer func() { _ = send.Close() }()

	//nolint:noctx,gosec // it outlives the call, stopped by StopHolder
	cmd := exec.Command(sh, "-c", holderScript, sleep)
	cmd.Stdin = allClear
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	err = cmd.Start()
	_ = allClear.Close()

	if err != nil {
		return Holder{}, fmt.Errorf("starting the scope's holder: %w", err)
	}

	go func() { _ = cmd.Wait() }()

	h := Holder{PID: cmd.Process.Pid}
	if h.Start, err = startTime(h.PID); err != nil {
		_ = cmd.Process.Kill()

		return Holder{}, err
	}

	raw, err := json.Marshal(h)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, holderFile), raw, 0o600) //nolint:gosec // the daemon's own run directory
	}

	if err != nil {
		_ = cmd.Process.Kill()

		return Holder{}, fmt.Errorf("recording the scope's holder: %w", err)
	}

	if _, err := send.WriteString("recorded\n"); err != nil {
		_ = cmd.Process.Kill()
		_ = os.Remove(filepath.Join(dir, holderFile)) //nolint:gosec // the daemon's own run directory

		return Holder{}, fmt.Errorf("releasing the scope's holder: %w", err)
	}

	return h, nil
}

// HeldScope is the scope a worker's holder is in, from its run directory; empty when it has none in the slice.
func HeldScope(dir string) string {
	scope, _ := Held(dir)

	return scope
}

// Held is the scope a worker's holder is in and the holder's pid, from its run directory; empty and 0 when it has
// none in the slice. A stop takes the holder for the one process that may be left in the scope of a worker that
// ended (the joint design for issues #1546 and #1548, N3 (b)).
func Held(dir string) (string, int) {
	h, ok := readHolder(dir)
	if !ok {
		return "", 0
	}

	scope, err := cgroupOf(h.PID)
	if err != nil || !inSlice(scope) {
		return "", 0
	}

	return scope, h.PID
}

// StopHolder stops the worker's holder, if it still runs, and forgets it; its scope then goes with its last process.
func StopHolder(dir string) {
	if h, ok := readHolder(dir); ok {
		_ = syscall.Kill(h.PID, syscall.SIGKILL)
	}

	_ = os.Remove(filepath.Join(dir, holderFile))
}

// readHolder is the holder recorded in dir, when that process still runs: the same pid and start time.
func readHolder(dir string) (Holder, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, holderFile)) //nolint:gosec // the daemon's own run directory
	if err != nil {
		return Holder{}, false
	}

	var h Holder
	if json.Unmarshal(raw, &h) != nil || h.PID <= 1 {
		return Holder{}, false
	}

	start, err := startTime(h.PID)
	if err != nil || start != h.Start {
		return Holder{}, false
	}

	return h, true
}

// startTime is a process's start time, in clock ticks since boot (proc(5), /proc/<pid>/stat field 22).
func startTime(pid int) (uint64, error) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}

	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return 0, errors.New("unreadable stat")
	}

	fields := strings.Fields(string(raw)[end+1:])
	if len(fields) < 20 {
		return 0, errors.New("short stat")
	}

	return strconv.ParseUint(fields[19], 10, 64)
}
