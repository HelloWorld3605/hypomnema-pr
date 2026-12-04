package agy

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The native agy worker (issue #1956): agy's own agent loop, driven over ACP by internal/node/acp as omp and opencode
// are, on a home of its Conversation's own. What it shares with the gateway's turns is here: the launch on a home,
// the token files, and how agy's fault lines read.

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

// WorkerFailure is what an agy worker's turn ended with, when it ended without finish: refused is the words of an
// error answer agy gave, said its last message. agy reports a used-up quota, a refused sign-in or a banned account as
// a line after "⚠" and ends the turn as any other (streamPromptOnce); nil when neither is one of agy's faults.
func WorkerFailure(refused, said string) *nodeproto.AgyError {
	var err error

	switch {
	case refused != "":
		err = classifyError(errors.New(refused))
	case isAgentDiagnostic(said):
		err = classifyError(fmt.Errorf("agy: %s", said))
	default:
		return nil
	}

	return failure(err)
}
