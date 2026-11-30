package agentcli

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// receiptFile says a version's folder was published whole: written after the checks and before the rename, so a
// folder without it was never finished (Orca's RUNTIME_RELEASE_RECEIPT).
const receiptFile = ".install-complete.json"

// receipt is what an install checked: the release, its command and the size of each file it needs, so that a
// launch can tell a whole copy without hashing it again (Orca's receipt members).
type receipt struct {
	Release string `json:"release"`
	Version string `json:"version"`
	Command string `json:"command"`
	Files   []file `json:"files"`
}

type file struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

func writeReceipt(folder string, tool nodeproto.Tool) error {
	r := receipt{Release: releaseID(tool), Version: tool.Version, Command: command(tool)}

	for _, p := range append([]string{r.Command}, tool.Requires...) {
		info, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(p)))
		if err != nil {
			return err
		}

		r.Files = append(r.Files, file{Path: p, Bytes: info.Size()})
	}

	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}

	return writeFileAtomic(filepath.Join(folder, receiptFile), raw)
}

func readReceipt(folder string) (receipt, bool) {
	var r receipt

	if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
		return r, false
	}

	raw, err := readSmall(filepath.Join(folder, receiptFile))
	if err != nil || json.Unmarshal(raw, &r) != nil || len(r.Files) == 0 || r.Files[0].Path != r.Command {
		return receipt{}, false
	}

	return r, true
}

// whole says every file the receipt names is in the folder, a command its owner can run, of the size it had.
func (r receipt) whole(folder string) bool {
	for _, f := range r.Files {
		if f.Path == "" || path.Clean(f.Path) != f.Path || path.IsAbs(f.Path) || f.Path == ".." ||
			len(f.Path) > 2 && f.Path[:3] == "../" {
			return false
		}

		info, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(f.Path)))
		if err != nil || !info.Mode().IsRegular() || info.Size() != f.Bytes || info.Mode().Perm()&0o100 == 0 {
			return false
		}
	}

	return true
}
