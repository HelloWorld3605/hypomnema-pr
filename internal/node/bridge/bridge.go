// Package bridge is the mailbox between a worker's tools and the node
// daemon (issue #32): a directory beside the worker's journal, as
// Omnigent's `serve-mcp --bridge-dir` (omnigent/harnesses/claude_native/
// bridge.py at cf1021e). The worker's MCP server writes a question to
// asks/<n>.json and waits for answers/<n>.json, or for the control plane's
// refusal of the question (issue #1518); it writes its final report
// to finish.json. Files survive a daemon restart, so a question asked
// before the restart is still answered after it.
package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Dir is the bridge directory inside a worker's run directory.
func Dir(runDir string) string { return filepath.Join(runDir, "bridge") }

// Question is one question the worker asked.
type Question struct {
	Seq int           `json:"seq"`
	Ask nodeproto.Ask `json:"ask"`
}

// Final is the worker's final report through its finish tool.
type Final struct {
	Summary  string               `json:"summary"`
	Evidence []nodeproto.Evidence `json:"evidence,omitempty"`
	Gate     *nodeproto.Ask       `json:"gate,omitempty"`
}

func asks(dir string) string    { return filepath.Join(dir, "asks") }
func answers(dir string) string { return filepath.Join(dir, "answers") }

// Ask records a question and returns its sequence number.
func Ask(dir string, a nodeproto.Ask) (int, error) {
	if err := os.MkdirAll(asks(dir), 0o700); err != nil {
		return 0, err
	}

	raw, err := json.Marshal(a)
	if err != nil {
		return 0, err
	}

	for seq := int(time.Now().UnixNano() % 1e12); ; seq++ {
		f, err := os.OpenFile(filepath.Join(asks(dir), strconv.Itoa(seq)+".json"),
			os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}

		if err != nil {
			return 0, err
		}

		_, werr := f.Write(raw)

		return seq, errors.Join(werr, f.Close())
	}
}

// Questions lists the questions asked, oldest first.
func Questions(dir string) ([]Question, error) {
	entries, err := os.ReadDir(asks(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	var out []Question

	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}

		seq, err := strconv.Atoi(name)
		if err != nil {
			continue
		}

		raw, err := os.ReadFile(filepath.Join(asks(dir), e.Name()))
		if err != nil {
			return nil, err
		}

		q := Question{Seq: seq}
		if err := json.Unmarshal(raw, &q.Ask); err != nil {
			return nil, fmt.Errorf("decoding question %d: %w", seq, err)
		}

		out = append(out, q)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })

	return out, nil
}

// Answer records the answer to a question, written whole.
func Answer(dir string, seq int, text string) error {
	return writeFile(answers(dir), strconv.Itoa(seq)+".json", map[string]string{"answer": text})
}

// Answered returns a question's answer once there is one.
func Answered(dir string, seq int) (string, bool, error) {
	raw, err := os.ReadFile(filepath.Join(answers(dir), strconv.Itoa(seq)+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}

	if err != nil {
		return "", false, err
	}

	var a struct {
		Answer string `json:"answer"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", false, err
	}

	return a.Answer, true, nil
}

// Mark records a fact about a question (its report id, its question id), so
// a restarted daemon does not ask it twice.
func Mark(dir string, seq int, key, value string) error {
	return writeAtomic(filepath.Join(asks(dir), fmt.Sprintf("%d.%s", seq, key)), []byte(value))
}

// writeAtomic writes a file by write-and-rename so a reader never sees it half written or empty (issue #2058).
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}

	_, werr := tmp.Write(data)
	cerr := tmp.Close()

	if err := errors.Join(werr, cerr, os.Chmod(tmp.Name(), 0o600)); err != nil {
		_ = os.Remove(tmp.Name())

		return err
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())

		return err
	}

	return nil
}

// Marked returns a fact recorded with Mark.
func Marked(dir string, seq int, key string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(asks(dir), fmt.Sprintf("%d.%s", seq, key)))
	if err != nil {
		return "", false
	}

	return string(raw), true
}

func acks(dir string) string { return filepath.Join(dir, "acks") }

// Acknowledge records the control plane's question id for the question sent
// with a report id. It may come before the sender has marked the question
// with that report id (issue #1506): the sender reads it with Acknowledged
// after its mark, so one of the two sees the other.
func Acknowledge(dir, reportID, questionID string) error {
	if !filepath.IsLocal(reportID) || filepath.Base(reportID) != reportID {
		return fmt.Errorf("report id %q is not a file name", reportID)
	}

	if err := os.MkdirAll(acks(dir), 0o700); err != nil {
		return err
	}

	tmp := filepath.Join(acks(dir), "."+reportID+".tmp")
	if err := os.WriteFile(tmp, []byte(questionID), 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, filepath.Join(acks(dir), reportID))
}

// Acknowledged returns the question id recorded with Acknowledge.
func Acknowledged(dir, reportID string) (string, bool) {
	if !filepath.IsLocal(reportID) || filepath.Base(reportID) != reportID {
		return "", false
	}

	raw, err := os.ReadFile(filepath.Join(acks(dir), reportID)) //nolint:gosec // a local file name, checked above
	if err != nil {
		return "", false
	}

	return string(raw), true
}

// refusedSuffix names the file Reject keeps a refusal in, beside the
// acknowledgements of acks/.
const refusedSuffix = ".refused"

// Reject records that the control plane refused for good the question sent
// with a report id, and its reason (issue #1518). It is kept by report id, as
// Acknowledge keeps an id, so it does not matter whether the sender has marked
// the question with that report id yet: Refused reads it after the mark.
func Reject(dir, reportID, reason string) error {
	if !filepath.IsLocal(reportID) || filepath.Base(reportID) != reportID {
		return fmt.Errorf("report id %q is not a file name", reportID)
	}

	if err := os.MkdirAll(acks(dir), 0o700); err != nil {
		return err
	}

	tmp := filepath.Join(acks(dir), "."+reportID+refusedSuffix+".tmp")
	if err := os.WriteFile(tmp, []byte(reason), 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, filepath.Join(acks(dir), reportID+refusedSuffix))
}

// Refused returns the control plane's reason for refusing a question, once
// the question was sent and refused: the waiting ask then ends with it rather
// than waiting for an answer that cannot come (issue #1518).
func Refused(dir string, seq int) (string, bool) {
	reportID, sent := Marked(dir, seq, "report")
	if !sent {
		return "", false
	}

	return RefusedReport(dir, reportID)
}

// RefusedReport returns the reason Reject kept for the question sent with a report id.
func RefusedReport(dir, reportID string) (string, bool) {
	if !filepath.IsLocal(reportID) || filepath.Base(reportID) != reportID {
		return "", false
	}

	name := filepath.Join(acks(dir), reportID+refusedSuffix)

	raw, err := os.ReadFile(name) //nolint:gosec // a local file name, checked above
	if err != nil {
		return "", false
	}

	return string(raw), true
}

// Finish records the worker's final report; a second call replaces the first.
func Finish(dir string, f Final) error { return writeFile(dir, "finish.json", f) }

// RecoverFinish records a fallback that never replaces a report written by the tool.
func RecoverFinish(dir string, f Final) error { return writeFile(dir, "finish-recovered.json", f) }

// Finished returns the final report, if the worker made one.
func Finished(dir string) (Final, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "finish.json")) //nolint:gosec // the bridge's own file
	if errors.Is(err, os.ErrNotExist) {
		raw, err = os.ReadFile(filepath.Join(dir, "finish-recovered.json")) //nolint:gosec // the bridge's own file
	}

	if errors.Is(err, os.ErrNotExist) {
		return Final{}, false, nil
	}

	if err != nil {
		return Final{}, false, err
	}

	var f Final
	if err := json.Unmarshal(raw, &f); err != nil {
		return Final{}, false, fmt.Errorf("decoding the final report: %w", err)
	}

	return f, true, nil
}

// Agent is where a worker's tools server reaches the control plane's agent
// API, and the Dispatch's own key to it (issue #212). The runner writes it
// before the worker starts. It is a file and not the server's environment so
// that every CLI gets it the same way and the key is on no command line.
type Agent struct {
	URL string `json:"url"`
	Key string `json:"key"`
	// Worktree is the folder the worker works in, where show_artifact reads
	// the path it names (issue #536): the server's own working folder is
	// whatever its CLI starts it in, which no CLI promises.
	Worktree string `json:"worktree,omitempty"`
}

// SetAgent records the agent API of a Dispatch.
func SetAgent(dir string, a Agent) error { return writeFile(dir, "agent.json", a) }

// AgentOf returns the agent API of a Dispatch, if its runner recorded one.
func AgentOf(dir string) (Agent, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "agent.json")) //nolint:gosec // the bridge's own file
	if errors.Is(err, os.ErrNotExist) {
		return Agent{}, false, nil
	}

	if err != nil {
		return Agent{}, false, err
	}

	var a Agent
	if err := json.Unmarshal(raw, &a); err != nil {
		return Agent{}, false, fmt.Errorf("decoding the agent API's address: %w", err)
	}

	return a, true, nil
}

func writeFile(dir, name string, v any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}

	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, filepath.Join(dir, name))
}

// withdrawnKey is the mark of a question whose ask was canceled before an answer came (issue #1553, Q4).
const withdrawnKey = "withdrawn"

// Withdraw records that the worker's ask of a question was canceled: the daemon never sends it, and takes it out of
// its outbox if it waits there (issue #1553, Q4; the owner's rule on that issue).
func Withdraw(dir string, seq int) error { return Mark(dir, seq, withdrawnKey, "") }

// Withdrawn says the worker's ask of a question was canceled.
func Withdrawn(dir string, seq int) bool {
	_, ok := Marked(dir, seq, withdrawnKey)

	return ok
}
