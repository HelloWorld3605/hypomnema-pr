package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// WorktreeDiffScopeBranch diffs merge-base(baseRef, HEAD) against the current working tree
	// (committed branch changes + staged + unstaged + untracked files).
	// From t3code (packages/contracts/src/review.ts:62-66, GitVcsDriverCore.ts:5719-5749).
	WorktreeDiffScopeBranch = "branch"

	// WorktreeDiffScopeWorkingTree diffs HEAD against the current working tree (uncommitted changes only).
	WorktreeDiffScopeWorkingTree = "working_tree"

	// DefaultWorktreeDiffMaxBytes caps unified patch output returned by DiffWorktree.
	// From Hypomnema internal/node/worktree/checkpoint.go:22.
	DefaultWorktreeDiffMaxBytes = DefaultCheckpointDiffMaxBytes

	// DefaultUntrackedMaxFiles and DefaultUntrackedMaxBytes bound untracked file staging in the scratch index.
	// From t3code (apps/server/src/vcs/GitVcsDriverCore.ts:94-98).
	DefaultUntrackedMaxFiles = 5_000
	DefaultUntrackedMaxBytes = 256 << 20

	// emptyTreeOID is Git's well-known SHA-1 empty tree object, used when HEAD is unborn.
	emptyTreeOID = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

// Change type constants matching t3code ReviewDiffChangeType (packages/contracts/src/review.ts:11-18).
const (
	WorktreeDiffChangeModified      = "change"
	WorktreeDiffChangeNew           = "new"
	WorktreeDiffChangeDeleted       = "deleted"
	WorktreeDiffChangeRenamePure    = "rename-pure"
	WorktreeDiffChangeRenameChanged = "rename-changed"
)

// ErrInvalidDiffOption reports an invalid DiffWorktree scope or relative file path.
var ErrInvalidDiffOption = errors.New("invalid worktree diff option")

// WorktreeDiffOptions configures Maker.DiffWorktree.
type WorktreeDiffOptions struct {
	Scope             string
	Path              string
	MetadataOnly      bool
	MaxBytes          int
	UntrackedMaxFiles int
	UntrackedMaxBytes int64
}

// WorktreeDiffFile summarizes one changed path in a worktree diff.
type WorktreeDiffFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	ChangeType   string `json:"change_type"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Binary       bool   `json:"binary,omitempty"`
}

// WorktreeDiff is the per-file summary and optional unified patch of a worktree.
type WorktreeDiff struct {
	BaseRef    string
	HeadRef    string
	MergeBase  string
	Patch      string
	Truncated  bool
	Incomplete bool
	Files      []WorktreeDiffFile
}

// DiffWorktree returns the changed file summary and (unless MetadataOnly is set) bounded unified patch for the
// worktree at worktreePath. For scope="branch" (default), it compares merge-base(baseRef, HEAD) against the
// working tree so committed branch changes, staged edits, unstaged edits, and non-ignored untracked files are
// all included without mutating the real Git index. For scope="working_tree", it compares HEAD against the
// working tree.
// From t3code (apps/server/src/vcs/GitVcsDriverCore.ts:5028-5140, 5644-5749) and checkpoint.go:307-336.
func (m Maker) DiffWorktree(
	ctx context.Context, worktreePath, baseRef string, opts WorktreeDiffOptions,
) (WorktreeDiff, error) {
	if !filepath.IsAbs(worktreePath) {
		return WorktreeDiff{}, fmt.Errorf("%w: worktree %q is not absolute", ErrInvalidDiffOption, worktreePath)
	}

	scope := opts.Scope
	if scope == "" {
		scope = WorktreeDiffScopeBranch
	}
	if scope != WorktreeDiffScopeBranch && scope != WorktreeDiffScopeWorkingTree {
		return WorktreeDiff{}, fmt.Errorf("%w: unknown diff scope %q", ErrInvalidDiffOption, scope)
	}

	relPath := ""
	if opts.Path != "" {
		var err error
		relPath, err = validateRelativeDiffPath(opts.Path)
		if err != nil {
			return WorktreeDiff{}, err
		}
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultWorktreeDiffMaxBytes
	}
	untrackedMaxFiles := opts.UntrackedMaxFiles
	if untrackedMaxFiles <= 0 {
		untrackedMaxFiles = DefaultUntrackedMaxFiles
	}
	untrackedMaxBytes := opts.UntrackedMaxBytes
	if untrackedMaxBytes <= 0 {
		untrackedMaxBytes = DefaultUntrackedMaxBytes
	}

	unlock, err := m.lockWorktree(ctx, worktreePath)
	if err != nil {
		return WorktreeDiff{}, err
	}
	defer unlock()

	headOID, err := resolveCommitRef(ctx, worktreePath, "HEAD")
	if err != nil {
		return WorktreeDiff{}, err
	}
	headRef := currentBranchOrHead(ctx, worktreePath)

	diffRef, resolvedBase, mergeBase, err := resolveDiffBase(ctx, worktreePath, scope, baseRef, headOID)
	if err != nil {
		return WorktreeDiff{}, err
	}

	pathspec := []string{"."}
	if relPath != "" {
		pathspec = []string{relPath}
	}

	readEnv := []string{"GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1", "LC_ALL=C"}
	diffEnv := readEnv
	incomplete := false

	untrackedEnv, untrackedIncomplete, cleanupIndex, err := prepareUntrackedDiffIndex(
		ctx, worktreePath, pathspec, untrackedMaxFiles, untrackedMaxBytes,
	)
	if err != nil {
		return WorktreeDiff{}, err
	}
	defer cleanupIndex()
	if untrackedIncomplete {
		incomplete = true
	} else if len(untrackedEnv) > 0 {
		diffEnv = append(append([]string{}, readEnv...), untrackedEnv...)
	}

	statArgs := append([]string{
		"--no-optional-locks", "-c", "core.quotepath=off",
		"diff", "--raw", "--numstat", "-z", "-M", diffRef, "--",
	}, pathspec...)
	statOut, err := runCheckpointGit(ctx, worktreePath, diffEnv, statArgs...)
	if err != nil {
		return WorktreeDiff{}, fmt.Errorf("reading worktree diff stats: %w", err)
	}

	files := parseWorktreeDiffStats(statOut)

	out := WorktreeDiff{
		BaseRef:    resolvedBase,
		HeadRef:    headRef,
		MergeBase:  mergeBase,
		Incomplete: incomplete,
		Files:      files,
	}

	if opts.MetadataOnly || len(files) == 0 {
		return out, nil
	}

	// When a single requested file is binary, omit text patch output.
	if relPath != "" && len(files) == 1 && files[0].Binary {
		return out, nil
	}

	patchArgs := append([]string{
		"--no-optional-locks", "-c", "core.quotepath=off",
		"diff", "--no-ext-diff", "--no-color", "-M", "--patch", diffRef, "--",
	}, pathspec...)
	patchBuf := &limitedBuffer{limit: maxBytes}
	if err := runCheckpointGitToWriter(ctx, worktreePath, diffEnv, patchBuf, patchArgs...); err != nil {
		return WorktreeDiff{}, fmt.Errorf("reading worktree diff patch: %w", err)
	}

	patchBytes := patchBuf.buf.Bytes()
	if bytes.IndexByte(patchBytes, 0) >= 0 {
		// NUL-byte fallback for binary content not flagged by numstat.
		if relPath != "" && len(files) == 1 {
			out.Files[0].Binary = true
			return out, nil
		}
	}

	out.Patch = string(patchBytes)
	out.Truncated = patchBuf.truncated
	return out, nil
}

func validateRelativeDiffPath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("%w: invalid path %q", ErrInvalidDiffOption, raw)
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "-") {
		return "", fmt.Errorf("%w: path %q must be relative", ErrInvalidDiffOption, raw)
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") ||
		strings.HasPrefix(cleaned, "-") ||
		cleaned == ".git" || strings.HasPrefix(cleaned, ".git/") {
		return "", fmt.Errorf("%w: path %q escapes worktree", ErrInvalidDiffOption, raw)
	}
	return cleaned, nil
}

func currentBranchOrHead(ctx context.Context, dir string) string {
	out, err := runCheckpointGit(ctx, dir, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"},
		"--no-optional-locks", "symbolic-ref", "--short", "--quiet", "HEAD")
	if err != nil {
		return "HEAD"
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" {
		return "HEAD"
	}
	return branch
}

func resolveDiffBase(
	ctx context.Context, dir, scope, baseRef, headOID string,
) (diffRef, resolvedBase, mergeBase string, err error) {
	if scope == WorktreeDiffScopeWorkingTree {
		if headOID == "" {
			return emptyTreeOID, "HEAD", "", nil
		}
		return "HEAD", "HEAD", headOID, nil
	}

	baseRef = strings.TrimSpace(baseRef)
	if baseRef != "" && headOID != "" {
		comparisonRef := resolveComparisonBaseRef(ctx, dir, baseRef)
		if comparisonRef != "" {
			mbOut, mbErr := runCheckpointGit(ctx, dir, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"},
				"--no-optional-locks", "merge-base", "--end-of-options", comparisonRef, "HEAD")
			if mbErr == nil {
				mb := strings.TrimSpace(string(mbOut))
				if mb != "" {
					return mb, baseRef, mb, nil
				}
			}
		}
	}

	if headOID == "" {
		return emptyTreeOID, baseRef, "", nil
	}
	return "HEAD", baseRef, headOID, nil
}

func resolveComparisonBaseRef(ctx context.Context, dir, baseRef string) string {
	candidates := []string{baseRef}
	if !strings.HasPrefix(baseRef, "refs/") {
		candidates = []string{
			"refs/remotes/origin/" + baseRef,
			"refs/heads/" + baseRef,
			baseRef,
		}
	}
	for _, ref := range candidates {
		oid, err := resolveCommitRef(ctx, dir, ref)
		if err == nil && oid != "" {
			return ref
		}
	}
	return ""
}

func prepareUntrackedDiffIndex(
	ctx context.Context, worktreePath string, pathspec []string, maxFiles int, maxBytes int64,
) (env []string, incomplete bool, cleanup func(), err error) {
	noop := func() {}
	readEnv := []string{"GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1", "LC_ALL=C"}

	lsArgs := append([]string{
		"--no-optional-locks", "-c", "core.quotepath=off",
		"ls-files", "--others", "--exclude-standard", "-z", "--",
	}, pathspec...)
	rawUntracked, err := runCheckpointGit(ctx, worktreePath, readEnv, lsArgs...)
	if err != nil {
		return nil, false, noop, fmt.Errorf("listing untracked files: %w", err)
	}

	var untracked []string
	var totalBytes int64
	for entry := range strings.SplitSeq(string(rawUntracked), "\x00") {
		if entry == "" {
			continue
		}
		if len(untracked) >= maxFiles {
			return nil, true, noop, nil
		}
		info, statErr := os.Lstat(filepath.Join(worktreePath, filepath.FromSlash(entry)))
		if statErr != nil {
			continue
		}
		if info.Mode().IsRegular() {
			totalBytes += info.Size()
			if totalBytes > maxBytes {
				return nil, true, noop, nil
			}
		}
		untracked = append(untracked, entry)
	}
	if len(untracked) == 0 {
		return nil, false, noop, nil
	}

	commonDirRaw, err := runCheckpointGit(ctx, worktreePath, readEnv,
		"--no-optional-locks", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, false, noop, fmt.Errorf("resolving git common dir: %w", err)
	}
	commonDir := filepath.FromSlash(strings.TrimSpace(string(commonDirRaw)))

	realIndexRaw, err := runCheckpointGit(ctx, worktreePath, readEnv,
		"--no-optional-locks", "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return nil, false, noop, fmt.Errorf("resolving git index path: %w", err)
	}
	realIndex := filepath.FromSlash(strings.TrimSpace(string(realIndexRaw)))

	indexID, err := randomHex(16)
	if err != nil {
		return nil, false, noop, fmt.Errorf("naming diff scratch index: %w", err)
	}
	tempIndex := filepath.Join(commonDir, "hyp-diff-index-"+indexID)
	cleanupFn := func() {
		_ = os.Remove(tempIndex)
		_ = os.Remove(tempIndex + ".lock")
	}

	if err := copyFileIfExists(realIndex, tempIndex); err != nil {
		cleanupFn()
		return nil, false, noop, fmt.Errorf("copying index to scratch file: %w", err)
	}

	idxEnv := []string{"GIT_INDEX_FILE=" + tempIndex, "LC_ALL=C"}
	addArgs := append(append([]string{}, checkpointIndexConfig...),
		"add", "-N", "--pathspec-from-file=-", "--pathspec-file-nul")
	stdinData := []byte(strings.Join(untracked, "\x00") + "\x00")
	if err := runCheckpointGitWithStdin(ctx, worktreePath, idxEnv, stdinData, addArgs...); err != nil {
		cleanupFn()
		return nil, false, noop, fmt.Errorf("staging untracked paths in scratch index: %w", err)
	}

	return []string{"GIT_INDEX_FILE=" + tempIndex}, false, cleanupFn, nil
}

func copyFileIfExists(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // validated git index path
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // temp scratch index
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func runCheckpointGitWithStdin(
	ctx context.Context, dir string, env []string, stdin []byte, args ...string,
) error {
	fullArgs := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...) //nolint:gosec // fixed git command with validated args
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// parseWorktreeDiffStats parses combined `git diff --raw --numstat -z -M` output.
// Git emits all --raw records first (each header starting with ':'), followed by all --numstat records.
func parseWorktreeDiffStats(raw []byte) []WorktreeDiffFile {
	if len(raw) == 0 {
		return []WorktreeDiffFile{}
	}

	tokens := strings.Split(string(raw), "\x00")
	files := []WorktreeDiffFile{}
	byPath := map[string]int{}

	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "" {
			i++
			continue
		}
		if strings.HasPrefix(tok, ":") {
			// Raw record: ":oldmode newmode oldsha newsha STATUS" followed by 1 or 2 NUL-separated paths.
			fields := strings.Fields(tok)
			if len(fields) < 5 || i+1 >= len(tokens) {
				i++
				continue
			}
			status := fields[4]
			switch {
			case strings.HasPrefix(status, "R"), strings.HasPrefix(status, "C"):
				if i+2 >= len(tokens) {
					i = len(tokens)
					continue
				}
				oldPath := tokens[i+1]
				newPath := tokens[i+2]
				changeType := WorktreeDiffChangeRenameChanged
				if status == "R100" {
					changeType = WorktreeDiffChangeRenamePure
				}
				byPath[newPath] = len(files)
				files = append(files, WorktreeDiffFile{
					Path:         newPath,
					PreviousPath: oldPath,
					ChangeType:   changeType,
				})
				i += 3
			default:
				filePath := tokens[i+1]
				changeType := mapRawStatusToChangeType(status)
				byPath[filePath] = len(files)
				files = append(files, WorktreeDiffFile{
					Path:       filePath,
					ChangeType: changeType,
				})
				i += 2
			}
			continue
		}

		// Numstat record:
		//   normal: "adds\tdels\tpath"
		//   rename: "adds\tdels\t" followed by NUL-separated oldPath, newPath
		addStr, rest, ok := strings.Cut(tok, "\t")
		if !ok {
			i++
			continue
		}
		delStr, filePath, ok := strings.Cut(rest, "\t")
		if !ok {
			i++
			continue
		}

		var prevPath string
		if filePath == "" {
			if i+2 >= len(tokens) {
				break
			}
			prevPath = tokens[i+1]
			filePath = tokens[i+2]
			i += 3
		} else {
			i++
		}

		binary := addStr == "-" && delStr == "-"
		var adds, dels int
		if !binary {
			adds, _ = strconv.Atoi(addStr)
			dels, _ = strconv.Atoi(delStr)
		}

		if idx, exists := byPath[filePath]; exists {
			files[idx].Additions = adds
			files[idx].Deletions = dels
			files[idx].Binary = binary
			if files[idx].PreviousPath == "" && prevPath != "" {
				files[idx].PreviousPath = prevPath
			}
		} else {
			byPath[filePath] = len(files)
			files = append(files, WorktreeDiffFile{
				Path:         filePath,
				PreviousPath: prevPath,
				ChangeType:   WorktreeDiffChangeModified,
				Additions:    adds,
				Deletions:    dels,
				Binary:       binary,
			})
		}
	}

	return files
}

func mapRawStatusToChangeType(status string) string {
	if status == "" {
		return WorktreeDiffChangeModified
	}
	switch status[0] {
	case 'A':
		return WorktreeDiffChangeNew
	case 'D':
		return WorktreeDiffChangeDeleted
	case 'R':
		if status == "R100" {
			return WorktreeDiffChangeRenamePure
		}
		return WorktreeDiffChangeRenameChanged
	default:
		return WorktreeDiffChangeModified
	}
}
