package agy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// WorkerMinimumVersion is the oldest agy a native worker runs on: releases older than 1.5.15 end the turn while
// subagents are still running, and releases before 1.5.10 do not keep session/prompt open for backgrounded commands
// (Orca's ANTIGRAVITY_ACP_DIALECT.outdatedBelow, src/main/acp/acp-dialects/antigravity-dialect.ts:253-256). The
// gateway keeps MinimumVersion (1.5.5), which only needs --gemini-dir home isolation for single-turn chat relay.
const WorkerMinimumVersion = "1.5.15"

const (
	// workerVersionTimeout bounds `agy --version` before a worker turn starts (matches node.go's versionTimeout).
	workerVersionTimeout = 10 * time.Second
	// maxVersionOutput caps what `agy --version` may print so a broken binary cannot exhaust memory.
	maxVersionOutput = 4 << 10
	// maxVersionShown bounds how much of an unparseable version line goes into an error message.
	maxVersionShown = 80
)

// The native agy worker (issue #1956): agy's own agent loop, driven over ACP by internal/node/acp as omp and opencode
// are, on a home of its Conversation's own. What it shares with the gateway's turns is here: the launch on a home,
// the token files, the version check, how agy's fault lines read, and the deferred-status matcher and nudge.

// DeferredStatusNudgePrompt is the prompt sent on the same session when agy ends a turn with only a deferred-status
// line ("checking … in the background") and no answer (turn.go nudgePrompt; 9router-go internal/acp/agy/turn.go:230).
const DeferredStatusNudgePrompt = nudgePrompt

// MaxDeferredStatusNudges is the maximum number of nudges sent on the same session for status-only turns before
// failing with ErrStall (turn.go streamPrompt; 9router-go internal/acp/agy/turn.go:235-248: 1 initial prompt + up to
// 2 nudges).
const MaxDeferredStatusNudges = 2

// IsDeferredStatus reports whether a finished turn's text is only one of agy's "checking … in the background" status
// lines, reusing the gateway's matcher (isDeferredStatus in turn.go).
func IsDeferredStatus(text string) bool { return isDeferredStatus(text) }

// CheckWorkerVersion runs `bin --version` once offline and refuses a binary older than WorkerMinimumVersion or one
// whose version does not parse, reusing the gateway's version parser (parseVersion, versionAtLeast; fail-closed as
// Orca's isCompatibleAntigravityHostAcp and hasReachedAppVersion). Errors wrap ErrBinary.
func CheckWorkerVersion(ctx context.Context, bin string, env []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	vctx, cancel := context.WithTimeout(ctx, workerVersionTimeout)
	defer cancel()

	var stdout bytes.Buffer

	cmd := exec.CommandContext(vctx, bin, "--version")
	cmd.Stdout = &capped{w: &stdout, left: maxVersionOutput}
	cmd.WaitDelay = time.Second

	base := env
	if len(base) == 0 {
		base = os.Environ()
	}

	cmd.Env = append(slices.Clone(base), "AGY_CLI_DISABLE_AUTO_UPDATE=true", "BROWSER="+noBrowser())

	if runErr := cmd.Run(); runErr != nil {
		if err := ctx.Err(); err != nil {
			return err
		}

		var exit *exec.ExitError

		switch {
		case errors.Is(vctx.Err(), context.DeadlineExceeded):
			return fmt.Errorf("%w: agy --version did not answer within %s", ErrBinary, workerVersionTimeout)
		case errors.As(runErr, &exit):
			return fmt.Errorf("%w: agy --version exited with %s", ErrBinary, exit.ProcessState)
		default:
			return fmt.Errorf("%w: running agy --version: %w", ErrBinary, runErr)
		}
	}

	version := strings.TrimSpace(firstLine(stdout.String()))
	if _, ok := parseVersion(version); !ok {
		shown := version
		if runes := []rune(shown); len(runes) > maxVersionShown {
			shown = string(runes[:maxVersionShown]) + "…"
		}

		return fmt.Errorf("%w: agy --version returned unparseable version %q (need at least %s)",
			ErrBinary, shown, WorkerMinimumVersion)
	}

	if !versionAtLeast(version, WorkerMinimumVersion) {
		return fmt.Errorf("%w: agy %s is older than %s", ErrBinary, version, WorkerMinimumVersion)
	}

	return nil
}

// WorkerHome readies an agy worker's home: the account's token pair written into it, which agy refreshes there for
// the worker's life, and the arguments and variables of `agy acp` on it (without a custom `--agent`, so agy runs
// its own agent loop as Orca's antigravity-acp-launch-spec.ts does), to set over the worker's own clean environment.
// Each worker has a home of its own, as Orca gives each chat its own `--gemini-dir`
// (antigravity-agy-orca-home.ts), since agy processes on one store crash-recover each other
// (antigravity-acp-launch-spec.ts).
func WorkerHome(home string, creds Credentials, now time.Time) (args, env []string, err error) {
	dir, err := NewAccountDir(home)
	if err != nil {
		return nil, nil, err
	}

	if err := dir.WriteCredentials(creds, now); err != nil {
		return nil, nil, err
	}

	return acpArgs(dir.Root, ""), homeEnv(dir.Root), nil
}

// SkillsDir is where agy on a home reads skills from: the `skills` folder of its .gemini (Orca's
// AGY_HOME_SKILL_FOLDERS, antigravity-chat-user-skills.ts).
func SkillsDir(home string) string { return filepath.Join(home, ".gemini", "skills") }

// ChunkFailure classifies one reply chunk of a native agy worker against the anchored notice rules (the gateway's
// quota and provider-failure "⚠" rules, anchored single-line "⚠" account/auth/ban banners, plus Orca's and Hermes's
// non-"⚠" vendor fault lines), using the gateway's classifyError and failure mapping. Returns nil for ordinary text.
func ChunkFailure(chunk string) *nodeproto.AgyError {
	if !isReplyNotice(chunk) {
		return nil
	}

	return failure(classifyError(fmt.Errorf("agy: %s", strings.TrimSpace(chunk))))
}

// WorkerFailure is what an agy worker's turn ended with, when it ended without finish: refused is the words of an
// error answer agy gave, said its last message. agy reports a used-up quota, a refused sign-in, a banned account or
// a vendor fault line as a reply chunk and ends the turn as any other (streamPromptOnce; Orca's
// acpReplyNoticeFailure); nil when neither is one of agy's faults.
func WorkerFailure(refused, said string) *nodeproto.AgyError {
	if refused != "" {
		return failure(classifyError(errors.New(refused)))
	}

	return ChunkFailure(said)
}
