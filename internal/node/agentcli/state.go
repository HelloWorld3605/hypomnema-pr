package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// maxRecordBytes bounds the record and a receipt read back (Orca's RECORD_MAX_BYTES and RECEIPT_MAX_BYTES).
const maxRecordBytes = 64 << 10

// state is a CLI's record: the version new Dispatches use, the one before it, and the tries of the release the
// control plane named last while it is not installed. It outlives the node's process, so a node that restarts
// keeps its version and does not fetch a failing release again (Orca's auto-update record).
type state struct {
	Current  string   `json:"current,omitempty"`
	Previous string   `json:"previous,omitempty"`
	Try      *attempt `json:"try,omitempty"`
}

// attempt is the tries of one release: its checksum, and the retry a person asked for.
type attempt struct {
	Release string    `json:"release"`
	Retry   int       `json:"retry,omitempty"`
	Tries   int       `json:"tries"`
	Last    time.Time `json:"last"`
	Error   string    `json:"error,omitempty"`
}

func (a attempt) same(b attempt) bool { return a.Release == b.Release && a.Retry == b.Retry }

// due is when the next try may start: an hour after the first, two after the second.
func (a attempt) due() time.Time { return a.Last.Add(retryAfter << max(a.Tries-1, 0)) }

// report is what the node says of a release it has not installed: the version it keeps using, and the release's
// tries. reason, when given, says why it waits now.
func (st state) report(tool nodeproto.Tool, reason string) nodeproto.ToolState {
	out := nodeproto.ToolState{Name: tool.Name, Version: st.Current, Wanted: tool.Version}

	if t := st.Try; t != nil && t.same(attempt{Release: releaseID(tool), Retry: tool.Retry}) {
		out.Tries, out.Error = t.Tries, t.Error
		if t.Tries < MaxTries {
			out.RetryAt = t.due()
		}
	}

	if reason != "" {
		out.Error = reason
	}

	return out
}

// readState reads a CLI's record; a missing one is an empty record.
func readState(dir string) (state, error) {
	var st state

	raw, err := readSmall(filepath.Join(dir, stateFile))

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return st, nil
	case err != nil:
		return st, err
	}

	if err := json.Unmarshal(raw, &st); err != nil {
		return state{}, fmt.Errorf("reading %s: %w", stateFile, err)
	}

	for _, v := range []string{st.Current, st.Previous} {
		if v != "" && !versionPattern.MatchString(v) {
			return state{}, fmt.Errorf("%s names %q, which is not a version", stateFile, v)
		}
	}

	return st, nil
}

func writeState(dir string, st state) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}

	return writeFileAtomic(filepath.Join(dir, stateFile), raw)
}

// readSmall reads a regular file of at most maxRecordBytes, never through a link.
func readSmall(file string) ([]byte, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() || info.Size() > maxRecordBytes {
		return nil, fmt.Errorf("%s is not a small file", file)
	}

	in, err := os.Open(file) //nolint:gosec // a record under the node's own tools
	if err != nil {
		return nil, err
	}
	defer in.Close() //nolint:errcheck // Read only.

	return io.ReadAll(io.LimitReader(in, maxRecordBytes))
}
