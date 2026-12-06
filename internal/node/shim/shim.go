// Package shim keeps one worker process alive across restarts of the node
// daemon (issue #32; spike 1b in
// docs/research/2026-11-08-worker-survival-and-long-tool-calls.md). The
// daemon starts `hypomnema-node shim --dir D` in its own session, as
// Omnara's runner (internal/machinedaemon/runner_subprocess.go at 0ef1711).
// The shim runs the command in D/spec.json, appends every line the worker
// writes on stdout to D/journal.jsonl with an fsync, and writes to the
// worker's stdin what clients send on the unix socket D/in.sock. A line
// {"type":"shim_close"} closes the worker's stdin. When the worker exits the
// shim kills and reaps what is left of its tree, completes the journal, then
// writes D/exit.json and exits.
package shim

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
)

// File names inside a shim's directory.
const (
	SpecFile      = "spec.json"
	JournalFile   = "journal.jsonl"
	SocketFile    = "in.sock"
	ExitFile      = "exit.json"
	PIDFile       = "shim.pid"
	StderrFile    = "stderr.log"
	PreparingFile = "preparing"
	LaunchingFile = "launching"
	ClaimedFile   = "launch-claimed"
	// TrimmedFile marks a run directory the node's GC freed after proving its worker stopped (issue #2099): it
	// stands for the proof the removed files held.
	TrimmedFile = "trimmed"
	// WorktreeFile records the worker's directory beside SpecFile and survives shim.Main, which removes SpecFile
	// because it holds credentials (issue #2112).
	WorktreeFile = "worktree"
)

// Trimmed is the record CleanRunDir writes to TrimmedFile after proving a Dispatch's worker stopped
// (issues #2099, #2112).
type Trimmed struct {
	DispatchID string `json:"dispatch_id"`
	BootID     string `json:"boot_id,omitempty"`
}

// ReadTrimmed reads and validates a regular TrimmedFile in dir for dispatchID. Symlinks, empty files, malformed JSON,
// and records naming another Dispatch are rejected (issue #2112).
func ReadTrimmed(dir, dispatchID string) (Trimmed, bool) {
	if dispatchID == "" {
		return Trimmed{}, false
	}
	path := filepath.Join(dir, TrimmedFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Trimmed{}, false
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the node's own run directory
	if err != nil {
		return Trimmed{}, false
	}
	var record Trimmed
	if err := json.Unmarshal(raw, &record); err != nil || record.DispatchID != dispatchID {
		return Trimmed{}, false
	}
	return record, true
}

// CloseLine is the line that closes the worker's stdin.
const CloseLine = `{"type":"shim_close"}`

type stopRequest struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

type onceRequest struct {
	Type string `json:"type"`
	Key  string `json:"key"`
	Line string `json:"line"`
}

// maxLine bounds one journal line (a stream-JSON event).
const maxLine = 16 << 20

// Spec is the worker to run.
type Spec struct {
	Argv []string `json:"argv"`
	// Env is the worker's whole environment; nothing is inherited.
	Env []string `json:"env"`
	Dir string   `json:"dir"`
	// Bwrap says Argv starts bubblewrap (internal/node/tempns, issue #895),
	// which ends with 128+n when the worker was killed by signal n
	// (bubblewrap.c, propagate_exit_status, as bash reports it); the shim
	// reports that signal, as it would for a worker it ran itself.
	Bwrap bool `json:"bwrap,omitempty"`
	// MemoryScope says the shim runs in a systemd scope of its own (internal/node/memlimit, issue #1313): it then
	// says in its exit how many of its worker's processes the kernel killed for memory meanwhile.
	MemoryScope bool `json:"memory_scope,omitempty"`
}

// Exit is how the worker ended.
type Exit struct {
	Code        int    `json:"code"`
	Signal      string `json:"signal,omitempty"`
	Error       string `json:"error,omitempty"`
	Unconfirmed bool   `json:"unconfirmed,omitempty"`
	// OOMKills is how many processes of the worker the kernel killed for memory while it ran, from its scope's
	// memory.events (issue #1313); 0 outside a scope.
	OOMKills int64 `json:"oom_kills,omitempty"`
	// Reaped says the shim, its worker's subreaper on Linux, killed and reaped what was left of the worker's tree
	// until the kernel said it had no child left (ECHILD) before it wrote this record (issue #1705, D1). It is a
	// diagnostic only: it proves nothing about a process that left the shim's tree.
	Reaped bool `json:"reaped,omitempty"`
}

// WriteSpec writes the spec a shim will run into dir, private to the owner.
func WriteSpec(dir string, s Spec) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("making %s: %w", dir, err)
	}

	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encoding the spec: %w", err)
	}

	if err := os.WriteFile(filepath.Join(dir, SpecFile), raw, 0o600); err != nil {
		return err
	}
	if s.Dir != "" {
		if err := os.WriteFile(filepath.Join(dir, WorktreeFile), []byte(s.Dir), 0o600); err != nil {
			return err
		}
	}

	return nil
}

// Main runs the shim over dir until its worker exits.
func Main(ctx context.Context, socketDir string) error {
	dir, err := realShimDir(socketDir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	if err := recordPID(root); err != nil {
		return fmt.Errorf("writing the pid file: %w", err)
	}
	if _, err := root.Lstat(PreparingFile); err == nil {
		if err := root.Rename(LaunchingFile, ClaimedFile); err != nil {
			return fmt.Errorf("claiming permission to start the worker: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := root.ReadFile(SpecFile)
	if err != nil {
		return fmt.Errorf("reading the spec: %w", err)
	}

	var spec Spec
	if err := json.Unmarshal(raw, &spec); err != nil || len(spec.Argv) == 0 {
		return fmt.Errorf("decoding the spec: %w", errors.Join(err, errors.New("argv is required")))
	}

	// The spec holds the worker's environment, credentials included; it is
	// not needed once the worker runs.
	if err := root.Remove(SpecFile); err != nil {
		return fmt.Errorf("removing the spec: %w", err)
	}

	journal, err := root.OpenFile(JournalFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening the journal: %w", err)
	}
	defer journal.Close() //nolint:errcheck // every line was synced when written

	stderr, err := root.OpenFile(StderrFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening the stderr log: %w", err)
	}
	defer stderr.Close() //nolint:errcheck // nothing is left to report it to

	_ = root.Remove(SocketFile)

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(socketDir, SocketFile), Net: "unix"})
	if err != nil {
		return fmt.Errorf("listening on the input socket: %w", err)
	}
	ln.SetUnlinkOnClose(false)
	defer func() {
		_ = ln.Close()
		_ = root.Remove(SocketFile)
	}()

	cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...) //nolint:gosec // the daemon's own spec
	cmd.Env, cmd.Dir, cmd.Stderr = spec.Env, spec.Dir, stderr
	out, err := newOutput(cmd, journal)
	if err != nil {
		return err
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}

	if _, err := root.Stat(ExitFile); err == nil {
		return nil
	}
	stop, err := startWorker(cmd)
	out.started()
	if err != nil {
		return writeExit(root, Exit{Code: -1, Error: err.Error()}.with(out.finish()))
	}
	defer stop.close()
	if err := recordWorker(root, cmd.Process.Pid); err != nil {
		_, _ = stop.kill()
		_ = cmd.Wait()
		exit := Exit{Code: -1, Error: err.Error(), Reaped: stop.drain()}
		return writeExit(root, exit.with(out.finish()))
	}
	stopReaping := reapOrphans(cmd.Process.Pid)
	defer stopReaping()
	oom := countOOM(spec.MemoryScope)

	in := &input{w: stdin}
	stopping := make(chan string, 1)
	go accept(ln, in, stopping)
	finished := make(chan Exit, 1)
	go func() { finished <- ended(cmd, spec.Bwrap, oom, stop, out) }()

	select {
	case exit := <-finished:
		return writeExit(root, exit)
	case reason := <-stopping:
		signaled, err := stop.kill()
		exit := Exit{Code: -1, Error: reason}
		if signaled {
			exit.Signal = killSignal()
		}
		if err != nil {
			exit.Error = errors.Join(errors.New(reason), err).Error()
		}
		// The stop's record, too, waits for the drain: nothing the worker started outlives it.
		actual := <-finished
		exit.Code, exit.Reaped = actual.Code, actual.Reaped
		if actual.Signal != "" {
			exit.Signal = actual.Signal
		}
		return writeExit(root, exit)
	}
}

// outputWait bounds how long the shim goes on copying the worker's stdout once its tree is drained, while a process
// that left the tree still holds the pipe. Gitea waits 10 s (treekill.go:20); this is shorter, as issue #1705's
// acceptance check 1 wants the exit recorded within 3 s.
const outputWait = time.Second

// ended waits for the worker's exit and makes its record (issue #1705, D1): the kills for memory are read first, as
// runc reads them before it kills (process_linux.go:802-805 at 7403426c0f95); then what is left of the worker's tree
// is killed and reaped to ECHILD, so no process the worker started still writes to its stdout, and the journal gets
// all that is left in the pipe and is synced. Only then may the record be written: the reader reads one more batch
// after it.
func ended(cmd *exec.Cmd, bwrap bool, oom oomCount, stop workerStop, out *output) Exit {
	exit := exitOf(cmd, bwrap, cmd.Wait())
	exit.OOMKills = oom.since()
	exit.Reaped = stop.drain()
	return exit.with(out.finish())
}

// output carries the worker's stdout to the journal, apart from its exit: the worker writes to a pipe the shim made,
// so Wait returns when the worker exits, even when a process it left holds the pipe (t3code #21299 observes the exit
// apart from stdio). The copy runs on its own, as slowly as the journal syncs. Once the worker's tree is drained, the
// copy gets one total bound, outputWait, as Gitea's WaitDelay bounds the pipes after the exit (act_runner
// treekill.go:16-20,57 at ff4f626): then it copies what the pipe holds at that moment, which is all the worker wrote
// that was not yet copied, and stops, however a process that left the tree goes on writing.
type output struct {
	read, write *os.File
	journal     *journalWriter
	copied      chan error
}

// newOutput gives cmd a pipe for its stdout; call it before the worker starts.
func newOutput(cmd *exec.Cmd, journal syncWriter) (*output, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("making the output pipe: %w", err)
	}
	cmd.Stdout = write
	return &output{read: read, write: write, journal: &journalWriter{file: journal}, copied: make(chan error, 1)}, nil
}

// started closes the shim's copy of the worker's end, so the pipe ends with the last process that holds it, and
// starts the copy; it is called once the worker was started, or failed to start. The copy closes the pipe as soon as
// it stops, so a writer gets an error, not a full pipe, when the journal fails.
func (o *output) started() {
	_ = o.write.Close()
	go func() {
		err := o.copy()
		_ = o.read.Close()
		o.copied <- err
	}()
}

func (o *output) copy() error {
	buf := make([]byte, 32<<10)
	for {
		n, err := o.read.Read(buf)
		if n > 0 {
			if _, werr := o.journal.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case errors.Is(err, os.ErrDeadlineExceeded):
			return o.copyReady(buf)
		case err != nil:
			return fmt.Errorf("reading the worker's output: %w", err)
		}
	}
}

// copyReady copies what the pipe holds now that its bound has passed: a read that comes after the deadline fails
// before it looks at the pipe, and by then the pipe holds the rest of what the worker wrote.
func (o *output) copyReady(buf []byte) error {
	if err := o.read.SetReadDeadline(time.Time{}); err != nil {
		return nil //nolint:nilerr // a pipe that cannot take a deadline never had one
	}
	for left := readyBytes(o.read); left > 0; {
		n, err := o.read.Read(buf[:min(left, len(buf))])
		if n > 0 {
			if _, werr := o.journal.Write(buf[:n]); werr != nil {
				return werr
			}
			left -= n
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the worker's output: %w", err)
		}
	}
	return nil
}

// finish copies the rest of the pipe, until it ends or for outputWait at most, then ends the journal and syncs it;
// it is called once the worker was waited for and its tree drained.
func (o *output) finish() error {
	_ = o.read.SetReadDeadline(time.Now().Add(outputWait))
	err := <-o.copied
	return errors.Join(err, o.journal.close())
}

// with is e with err added to its error.
func (e Exit) with(err error) Exit {
	switch {
	case err == nil:
	case e.Error == "":
		e.Error = err.Error()
	default:
		e.Error = errors.Join(errors.New(e.Error), err).Error()
	}
	return e
}

// oomCount is the shim's scope's oom_kill count when its worker started, to tell the kills of this worker's run.
type oomCount struct {
	on   bool
	base int64
}

// countOOM reads the count now, in a scope of the shim's own; outside one, or when it cannot be read, nothing is
// counted.
func countOOM(scope bool) oomCount {
	if !scope {
		return oomCount{}
	}

	n, err := memlimit.OwnOOMKills()
	if err != nil {
		return oomCount{}
	}

	return oomCount{on: true, base: n}
}

// since is the kills since the count was taken, read before the shim exits: its scope, and the cgroup that holds the
// count, go with its last process (containerd internal/cri/server/events.go:211-225).
func (c oomCount) since() int64 {
	if !c.on {
		return 0
	}

	if n, err := memlimit.OwnOOMKills(); err == nil && n > c.base {
		return n - c.base
	}

	return 0
}

// input serializes writes to the worker's stdin from every client and deduplicates keyed lines sent with SendOnce
// across daemon restarts (issue #2137).
type input struct {
	mu     sync.Mutex
	w      io.WriteCloser
	closed bool
	seen   map[string]struct{}
}

func (in *input) line(b []byte) {
	in.mu.Lock()
	defer in.mu.Unlock()

	if in.closed {
		return
	}

	if string(b) == CloseLine {
		in.closed = true
		_ = in.w.Close()

		return
	}

	_, _ = in.w.Write(append(b, '\n'))
}

func (in *input) lineOnce(key string, b []byte) {
	in.mu.Lock()
	defer in.mu.Unlock()

	if in.closed {
		return
	}

	if key != "" {
		if in.seen == nil {
			in.seen = map[string]struct{}{}
		}
		if _, ok := in.seen[key]; ok {
			return
		}
		in.seen[key] = struct{}{}
	}

	_, _ = in.w.Write(append(b, '\n'))
}

func accept(ln net.Listener, in *input, stopping chan<- string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}

		go func() {
			defer conn.Close() //nolint:errcheck // the client is done

			sc := bufio.NewScanner(conn)
			sc.Buffer(make([]byte, 64<<10), maxLine)

			for sc.Scan() {
				raw := sc.Bytes()
				var control struct {
					Type   string `json:"type"`
					Reason string `json:"reason"`
					Key    string `json:"key"`
					Line   string `json:"line"`
				}
				if json.Unmarshal(raw, &control) == nil {
					switch control.Type {
					case "shim_stop":
						select {
						case stopping <- control.Reason:
						default:
						}
						return
					case "shim_once":
						in.lineOnce(control.Key, []byte(control.Line))
						continue
					}
				}
				in.line(append([]byte(nil), raw...))
			}
		}()
	}
}

// syncWriter is the journal's file: what is written to it is on disk once it is synced.
type syncWriter interface {
	io.Writer
	Sync() error
}

// journalWriter appends each whole line the worker writes on stdout to the journal and syncs it, so a line the
// daemon reads is on disk. Wait's copy calls Write; close, once Wait has returned, ends a last line that has no
// newline and syncs the journal.
type journalWriter struct {
	file    syncWriter
	partial []byte
	err     error
}

func (j *journalWriter) Write(p []byte) (int, error) {
	if j.err != nil {
		return 0, j.err
	}
	j.partial = append(j.partial, p...)
	end := bytes.LastIndexByte(j.partial, '\n')
	if end < 0 {
		return len(p), nil
	}
	j.err = j.append(j.partial[:end+1])
	j.partial = append(j.partial[:0], j.partial[end+1:]...)
	if j.err != nil {
		return 0, j.err
	}
	return len(p), nil
}

func (j *journalWriter) append(lines []byte) error {
	if _, err := j.file.Write(lines); err != nil {
		return fmt.Errorf("writing the journal: %w", err)
	}
	if err := j.file.Sync(); err != nil {
		return fmt.Errorf("syncing the journal: %w", err)
	}
	return nil
}

func (j *journalWriter) close() error {
	if j.err != nil {
		return j.err
	}
	if len(j.partial) > 0 {
		j.err = j.append(append(j.partial, '\n'))
		j.partial = nil
		return j.err
	}
	if err := j.file.Sync(); err != nil {
		j.err = fmt.Errorf("syncing the journal: %w", err)
	}
	return j.err
}

func exitOf(cmd *exec.Cmd, bwrap bool, err error) Exit {
	out := Exit{}
	if cmd.ProcessState != nil {
		out.Code = cmd.ProcessState.ExitCode()
		out.Signal = signalOf(cmd.ProcessState)
	}

	// A signal is reported as os.ProcessState reports one: with the code -1.
	if bwrap && out.Signal == "" {
		if signal := codeSignal(out.Code); signal != "" {
			out.Code, out.Signal = -1, signal
		}
	}

	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		out.Error = err.Error()
	}

	return out
}

func writeExit(root *os.Root, e Exit) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}

	const tmp = ExitFile + ".tmp"
	if err := root.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("writing the exit file: %w", err)
	}

	return root.Rename(tmp, ExitFile)
}

// ReadExit returns the worker's exit, if it has exited.
func ReadExit(dir string) (Exit, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ExitFile)) //nolint:gosec // the daemon's own directory
	if errors.Is(err, os.ErrNotExist) {
		return Exit{}, false, nil
	}

	if err != nil {
		return Exit{}, false, err
	}

	var e Exit
	if err := json.Unmarshal(raw, &e); err != nil {
		return Exit{}, false, fmt.Errorf("decoding the exit file: %w", err)
	}

	return e, true, nil
}

// Scope is what a stop may take as proof from the Dispatch's scope that its worker ended (the joint design for issues
// #1546 and #1548, N3 (b)).
type Scope struct {
	// On says the node runs its workers in scopes of the workers' slice (memlimit.Limit.On). Off, only a changed boot
	// or no recorded PID confirms a stop: the owner's strict rule of 2026-12-02.
	On bool
	// Dir is the verified scope of an adopted worker, the one its holder is in (memlimit.Held), and Holder the
	// holder's pid, the one process that may be left in it. Empty: the scope the shim recorded in its identity.
	Dir    string
	Holder int
	// Adopted says the worker is not provably a fresh start that no daemon adopted: only Dir, its holder's scope, may
	// prove (b), never the scope the shim recorded at its launch, which an adoption reuses and may not hold all it
	// moved (the design of issue #1705, Diff 1 of its extra round; review rounds 1 and 2 of PR #1735).
	Adopted bool
}

// proofWait bounds how long a stop waits, after its kill, for the proof that what it killed is gone.
const proofWait = 2 * time.Second

// Stop is StopWith on a node without scopes.
func Stop(ctx context.Context, socketDir, reason string) error {
	return StopWith(ctx, socketDir, reason, Scope{})
}

// StopWith asks the shim at this Dispatch's socket to kill its own worker and waits for its exit record. A shim that
// cannot be reached is killed with what it recorded, and the record says the exit is confirmed only on proof that
// the worker ended (N3 of the joint design for issues #1546 and #1548): the shim's own record; a launch revoked before
// the shim claimed it; no PID recorded, as the shim records its PID before it may claim its launch; a boot other than
// the one the shim recorded; or, with a scope, the shim, its group and its session gone and the Dispatch's scope
// empty. An unconfirmed record is no end: a later stop goes on past it. socketDir is the path the shim was started
// with; its files are in the real directory it names.
func StopWith(ctx context.Context, socketDir, reason string, scope Scope) error {
	dir, err := realShimDir(socketDir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	identity, err := root.Stat(".")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	// A shim that has not claimed its launch never starts the worker once the claim is gone.
	revoked := true
	if err := root.Remove(LaunchingFile); errors.Is(err, os.ErrNotExist) {
		revoked = false
	} else if err != nil {
		return err
	}
	if confirmedExit(root) {
		return nil
	}
	if revoked {
		return replaceExit(root, Exit{Code: -1, Error: reason + ": the launch was revoked before the worker started"})
	}
	line, err := json.Marshal(stopRequest{Type: "shim_stop", Reason: reason})
	if err != nil {
		return err
	}
	sendErr := send(ctx, socketDir, identity, line)
	for sendErr == nil {
		if confirmedExit(root) {
			return nil
		}
		select {
		case <-time.After(25 * time.Millisecond):
			continue
		case <-ctx.Done():
			sendErr = ctx.Err()
		}
	}
	if confirmedExit(root) {
		return nil
	}
	// A shim that cannot be reached is killed with its group only if its recorded identity still matches; what
	// it started in another session may survive, so the exit is confirmed only on proof.
	if err := KillRecorded(dir); err != nil {
		sendErr = errors.Join(sendErr, err)
	}
	if confirmedExit(root) {
		return nil
	}
	exit := Exit{Code: -1, Error: errors.Join(errors.New(reason), sendErr).Error(), Unconfirmed: true}
	if proven(dir, scope) {
		exit.Unconfirmed = false
		return replaceExit(root, exit)
	}
	return linkExit(root, exit)
}

// confirmedExit says the directory holds an exit record that is not unconfirmed.
func confirmedExit(root *os.Root) bool {
	raw, err := root.ReadFile(ExitFile)
	if err != nil {
		return false
	}
	var e Exit
	return json.Unmarshal(raw, &e) == nil && !e.Unconfirmed
}

// proven says, within proofWait, that the worker of the shim recorded in dir ended (N3 of the joint design for issues
// #1546 and #1548): (c) no PID was recorded; (a) the shim was recorded in another boot; (b) with a scope, the shim,
// its group and its session are gone and the Dispatch's scope holds no live process over its subtree.
func proven(dir string, scope Scope) bool {
	deadline := time.Now().Add(proofWait)
	for {
		ok, final := prove(dir, scope)
		if ok || final || !time.Now().Before(deadline) {
			return ok
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// prove is one look for the proof; final says another look cannot find it.
func prove(dir string, scope Scope) (ok, final bool) {
	ok, final, _ = look(dir, scope, false)
	return ok, final
}

// StrictReason is why a node without scopes keeps every Dispatch that started, but on another boot: nothing else
// proves its worker gone (the owner's strict rule, 2026-12-02).
const StrictReason = "no memory scope: a stop cannot be proven (strict rule)"

// Proof says, reading only and at once, whether the worker of the shim recorded in the run directory dir ended, by
// N3 of the joint design for issues #1546 and #1548 as issue #1705's D3 states it, and why not: (c) no PID recorded;
// (a) the shim recorded in another boot; on a node with scopes only, (b) the shim's pid dead, its group gone, no live
// process of its session, and the Dispatch's verified scope holding no live process over its subtree. That scope is
// an adopted worker's holder's (scope.Dir, with only scope.Holder left in any cgroup.procs of the subtree: (b2)), else
// the one the shim recorded in its identity, empty or gone ((b1)). It never writes and never signals. The reasons name
// no file.
func Proof(dir string, scope Scope) (bool, string) {
	dir, err := realShimDir(dir)
	if err != nil {
		return false, "the run directory cannot be resolved"
	}
	ok, _, why := look(dir, scope, true)
	return ok, why
}

// look is one look for N3's proof, and why it is not there; final says another look cannot find it. group asks for
// the shim's group to be gone too, apart from the scan of its session.
func look(dir string, scope Scope, group bool) (ok, final bool, why string) {
	if _, err := os.Lstat(filepath.Join(dir, PIDFile)); errors.Is(err, os.ErrNotExist) {
		return true, true, ""
	}
	identity, err := recordedIdentity(dir)
	if err != nil || identity.PID <= 1 {
		return false, true, "the shim's recorded identity cannot be read"
	}
	if rebooted(identity) {
		return true, true, ""
	}
	// The owner's strict rule (2026-12-02): without a scope nothing else proves a worker gone.
	if !scope.On {
		return false, true, StrictReason
	}
	cgroup, holder := scope.Dir, scope.Holder
	if cgroup == "" && scope.Adopted {
		return false, true, "no verified scope: the Dispatch's worker was adopted, or launched before its launch was " +
			"marked, no live holder keeps its scope, and no stop record proves its stop"
	}
	if cgroup == "" {
		cgroup, holder = identity.Cgroup, 0
	}
	if cgroup == "" || !memlimit.OwnScope(cgroup, filepath.Base(dir)) {
		return false, true, "no verified scope: the shim recorded no scope of the Dispatch, and no live holder " +
			"keeps one"
	}
	if (group && !GroupGone(identity.PID)) || !sessionGone(identity) {
		return false, false, "the shim, its group or its session still has a live process"
	}
	empty, err := memlimit.ScopeEmpty(cgroup, holder)
	switch {
	case err != nil:
		return false, false, "the Dispatch's scope cannot be read"
	case !empty:
		return false, false, "the Dispatch's scope still holds a process other than its holder"
	}
	return true, false, ""
}

// replaceExit records an exit a stop proved, in place of an unconfirmed one, through a temporary file of its own.
func replaceExit(root *os.Root, exit Exit) error {
	raw, err := json.Marshal(exit)
	if err != nil {
		return err
	}
	temp := ExitFile + "." + rand.Text()
	if err := root.WriteFile(temp, raw, 0o600); err != nil {
		return err
	}
	if err := root.Rename(temp, ExitFile); err != nil {
		_ = root.Remove(temp)
		return err
	}
	return nil
}

// linkExit records an exit the shim did not write, without replacing one it did.
func linkExit(root *os.Root, exit Exit) error {
	raw, err := json.Marshal(exit)
	if err != nil {
		return err
	}
	temp := ExitFile + "." + rand.Text()
	if err := root.WriteFile(temp, raw, 0o600); err != nil {
		return err
	}
	defer func() { _ = root.Remove(temp) }()
	if err := root.Link(temp, ExitFile); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// Send writes lines to a running shim's worker.
func Send(ctx context.Context, dir string, lines ...[]byte) error {
	return send(ctx, dir, nil, lines...)
}

// SendOnce writes line to a running shim's worker at most once per key for the lifetime of the shim (issue #2137).
// A restarted daemon that replays the same key after adopting the shim is deduplicated by the shim itself.
func SendOnce(ctx context.Context, dir, key string, line []byte) error {
	if key == "" {
		return send(ctx, dir, nil, line)
	}
	raw, err := json.Marshal(onceRequest{Type: "shim_once", Key: key, Line: string(line)})
	if err != nil {
		return fmt.Errorf("encoding shim_once request: %w", err)
	}
	return send(ctx, dir, nil, raw)
}

func send(ctx context.Context, dir string, identity os.FileInfo, lines ...[]byte) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, SocketFile))
	if err != nil {
		return fmt.Errorf("connecting to the shim: %w", err)
	}
	defer conn.Close() //nolint:errcheck // written lines are already sent
	if identity != nil {
		current, err := os.Stat(dir)
		if err != nil || !os.SameFile(identity, current) {
			return errors.New("the shim's directory changed while connecting")
		}
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetWriteDeadline(deadline)
	}

	for _, l := range lines {
		if _, err := conn.Write(append(append([]byte(nil), l...), '\n')); err != nil {
			return fmt.Errorf("writing to the shim: %w", err)
		}
	}

	return nil
}

// PID returns the shim's process id from its pid file.
func PID(dir string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(dir, PIDFile)) //nolint:gosec // the daemon's own directory
	if err != nil {
		return 0, err
	}

	return strconv.Atoi(string(raw))
}

const identityFile = "shim.identity"

// BootID is the machine's boot ID, the one a shim's identity is checked with: the kernel's on Linux, empty on a
// system without one. The node says it at hello (issue #1608).
func BootID() (string, error) { return bootID() }

// ProofBootID is the boot a stop's proof is kept with and compared to: the kernel's boot ID on Linux, the boot session
// UUID on macOS, empty elsewhere (issue #1705).
func ProofBootID() (string, error) { return proofBoot() }

// bootOrEmpty is the boot read reads, or empty when it cannot be read: a shim whose boot cannot be read still starts,
// and its stop is then proven only by a never-written pid (review round 2 of PR #1735).
func bootOrEmpty(read func() (string, error)) string {
	boot, err := read()
	if err != nil {
		return ""
	}
	return boot
}

// rebootedFrom says the identity was recorded in another boot than the current one: by its BootID against boot, or,
// without one, by its ProofBoot against proof. A boot that cannot be read, recorded or current, proves nothing.
func rebootedFrom(identity processIdentity, boot, proof string) bool {
	if identity.BootID != "" {
		return boot != "" && boot != identity.BootID
	}
	return identity.ProofBoot != "" && proof != "" && proof != identity.ProofBoot
}

// rebooted is rebootedFrom with the machine's current boot.
func rebooted(identity processIdentity) bool {
	boot, err := bootID()
	if err != nil {
		boot = ""
	}
	proof, err := proofBoot()
	if err != nil {
		proof = ""
	}
	return rebootedFrom(identity, boot, proof)
}

type processIdentity struct {
	PID     int
	Started int64
	Dir     string
	BootID  string `json:",omitempty"`
	Group   int64  `json:",omitempty"`
	Session int64  `json:",omitempty"`
	// ProofBoot is the boot the shim was recorded in where the system has no BootID, macOS's boot session UUID
	// (proofBoot): a stop's proof (a) compares it, and nothing else reads it (issue #1705, review round 1 of PR #1735).
	ProofBoot string `json:",omitempty"`
	// Cgroup is the shim's cgroup when it is its Dispatch's own scope in the workers' slice (memlimit.OwnScope); a
	// stop takes it as proof once it is empty (N3 (b) of the joint design for issues #1546 and #1548).
	Cgroup string `json:",omitempty"`
}

func wallStart(pid int) (int64, error) {
	proc, err := process.NewProcess(int32(pid)) //nolint:gosec // an operating-system process id fits int32
	if err != nil {
		return 0, err
	}
	return proc.CreateTime()
}

func recordPID(root *os.Root) error {
	pid := os.Getpid()
	identity, err := identifyShim(pid, root.Name())
	if err != nil {
		return err
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	if err := root.WriteFile(identityFile, raw, 0o600); err != nil {
		return err
	}
	return root.WriteFile(PIDFile, []byte(strconv.Itoa(pid)), 0o600)
}

func KillRecorded(dir string) error {
	dir, err := realShimDir(dir)
	if err != nil {
		return err
	}
	identity, err := recordedIdentity(dir)
	if err != nil || identity.PID <= 1 {
		return err
	}
	pid := identity.PID
	if identity.BootID != "" {
		boot, err := bootID()
		if err != nil {
			return err
		}
		if boot != identity.BootID {
			return errors.New("shim process identity is from another boot")
		}
	}
	started, err := identityStart(pid, identity.BootID)
	if identity.BootID != "" && errors.Is(err, os.ErrNotExist) {
		return killOrphanedGroup(dir, identity)
	}
	if err != nil {
		return err
	}
	if started != identity.Started {
		return errors.New("shim process identity does not match")
	}
	return Kill(pid)
}

// SessionGone says, reading only, that the shim recorded in the run directory dir, its process group and its session
// have no live process left: the shim's pid is dead, its group is gone, and no process started since the shim is in
// its session (N3 (b) of the joint design for issues #1546 and #1548). A shim whose identity cannot be read, or was
// not recorded as its group's and session's leader, is not taken for gone.
func SessionGone(dir string) bool {
	dir, err := realShimDir(dir)
	if err != nil {
		return false
	}
	identity, err := recordedIdentity(dir)
	if err != nil || identity.PID <= 1 {
		return false
	}
	return GroupGone(identity.PID) && sessionGone(identity)
}

// recordedIdentity is the identity the shim of the real directory dir recorded, when it matches its PID file and dir.
func recordedIdentity(dir string) (processIdentity, error) {
	pid, err := PID(dir)
	if err != nil || pid <= 1 {
		return processIdentity{PID: pid}, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, identityFile)) //nolint:gosec // the daemon's own directory
	if err != nil {
		return processIdentity{}, err
	}
	var identity processIdentity
	if err := json.Unmarshal(raw, &identity); err != nil {
		return processIdentity{}, err
	}
	identityDir, pathErr := realShimDir(identity.Dir)
	if pid != identity.PID || pathErr != nil || identityDir != dir || identity.Started <= 0 {
		return processIdentity{}, errors.New("shim process identity does not match")
	}
	return identity, nil
}

func RevokeLaunch(dir string) error {
	dir, err := realShimDir(dir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	if err := root.Remove(LaunchingFile); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return KillRecorded(dir)
}

func realShimDir(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if filepath.Base(filepath.Dir(dir)) == "run" {
		home, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(dir)))
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, "run", filepath.Base(dir))
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return "", errors.New("the shim directory is not a real path")
	}
	return dir, nil
}

// Start starts `exe shim --dir dir` detached from the caller, with no stdio,
// and returns its pid. The spec must already be in dir. A scope, when given,
// is the command that runs the shim in a systemd scope of its own
// (internal/node/memlimit, issue #1313): it executes the shim in its own
// process, so the pid is the shim's, and what it says when it cannot goes to
// the run directory's stderr log, which a start that failed reports.
func Start(exe, dir string, scope ...string) (int, error) {
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer devnull.Close() //nolint:errcheck // the child has its own copy

	argv := append(append([]string(nil), scope...), exe, "shim", "--dir", dir)

	//nolint:noctx // the shim must outlive every context of the daemon
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // the node's own binary, in systemd's scope
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, devnull, devnull
	detach(cmd)

	if len(scope) > 0 {
		if runDir, err := realShimDir(dir); err == nil {
			const flags = os.O_CREATE | os.O_APPEND | os.O_WRONLY
			//nolint:gosec // the daemon's own run directory
			if log, err := os.OpenFile(filepath.Join(runDir, StderrFile), flags, 0o600); err == nil {
				defer log.Close() //nolint:errcheck // the child has its own copy
				cmd.Stderr = log
			}
		}
	}

	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("starting the shim: %w", err)
	}

	pid := cmd.Process.Pid

	// The shim is not our child to wait for in the long run; reap it if it exits while we run.
	go func() { _ = cmd.Wait() }()

	return pid, nil
}
