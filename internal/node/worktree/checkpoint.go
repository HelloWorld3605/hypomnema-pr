package worktree

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// CheckpointRefPrefix is the hidden Git ref namespace for turn-level worktree checkpoints.
	// From t3code (apps/server/src/orchestration-v2/CheckpointService.ts:37).
	CheckpointRefPrefix = "refs/hypomnema/checkpoints/"

	// DefaultCheckpointDiffMaxBytes caps unified diff output returned by DiffCheckpoints.
	DefaultCheckpointDiffMaxBytes = 512 << 10

	maxCleanPasses = 4
)

var (
	// ErrCheckpointNotFound reports that a requested checkpoint ref does not exist in the worktree's repository.
	ErrCheckpointNotFound = errors.New("checkpoint ref not found")

	// checkpointIndexConfig disables fsmonitor, split-index, and ignorestat on the scratch index so checkpoint
	// captures never expire sharedindex files or hide edits from `git add -A`.
	// From t3code (apps/server/src/vcs/GitVcsDriver.ts:1289-1302).
	checkpointIndexConfig = []string{
		"-c", "core.fsmonitor=false",
		"-c", "sparse.expectFilesOutsideOfPatterns=false",
		"-c", "core.splitIndex=false",
		"-c", "splitIndex.sharedIndexExpire=never",
		"-c", "core.ignorestat=false",
	}

	checkpointLongPaths = []string{"-c", "core.longpaths=true"}
)

// Checkpoint is a hidden Git commit snapshot of a worktree's filesystem state.
type Checkpoint struct {
	Ref       string
	CommitOID string
	HeadSHA   string
}

// CheckpointFile summarizes one changed path between two checkpoints.
type CheckpointFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
}

// CheckpointDiff is the file summary and unified patch between two checkpoints.
type CheckpointDiff struct {
	Patch     string
	Truncated bool
	Files     []CheckpointFile
}

// RestoreResult describes a completed RestoreCheckpoint operation, including the pre-rewind snapshot ref that
// allows undoing the rewind.
type RestoreResult struct {
	TargetCommitOID string
	PreRewindRef    string
	PreRewindOID    string
}

// CheckpointRef builds a hidden checkpoint ref under CheckpointRefPrefix for a Task, Dispatch, and phase
// (e.g., "pre", "post", or "pre-rewind-<id>").
func CheckpointRef(taskID, dispatchID, phase string) string {
	return CheckpointRefPrefix + taskID + "/" + dispatchID + "/" + phase
}

// TaskCheckpointPrefix returns the hidden ref prefix for all checkpoints belonging to taskID.
func TaskCheckpointPrefix(taskID string) string {
	return CheckpointRefPrefix + taskID + "/"
}

// CaptureCheckpoint snapshots the worktree at path (tracked edits, staged edits, deletions, and non-ignored
// untracked files) to the hidden ref without modifying HEAD, the Task branch, or the real Git index.
// From t3code (apps/server/src/vcs/GitVcsDriver.ts:1280-1433, 1720-2111).
func (m Maker) CaptureCheckpoint(ctx context.Context, path, ref string) (Checkpoint, error) {
	if !filepath.IsAbs(path) {
		return Checkpoint{}, fmt.Errorf("the worktree %q is not absolute", path)
	}
	if err := validateCheckpointRef(ref); err != nil {
		return Checkpoint{}, err
	}

	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return Checkpoint{}, err
	}
	defer unlock()

	return m.captureCheckpointLocked(ctx, path, ref)
}

// RestoreCheckpoint rewinds the worktree at path to the filesystem state recorded at targetRef without rewriting
// HEAD or branch commit history. Before mutating the worktree, it captures the current state to preRewindRef so
// the caller can undo the rewind and so a mid-flight failure rolls back cleanly.
// From t3code (apps/server/src/vcs/GitVcsDriver.ts:2270-2475), OpenCode (packages/core/src/session/revert.ts:33,
// 58-73), and Cline (sdk/packages/core/src/session/checkpoint-restore.ts:50-154).
func (m Maker) RestoreCheckpoint(ctx context.Context, path, targetRef, preRewindRef string) (RestoreResult, error) {
	if !filepath.IsAbs(path) {
		return RestoreResult{}, fmt.Errorf("the worktree %q is not absolute", path)
	}
	if err := validateCheckpointRef(targetRef); err != nil {
		return RestoreResult{}, fmt.Errorf("invalid target ref: %w", err)
	}
	if err := validateCheckpointRef(preRewindRef); err != nil {
		return RestoreResult{}, fmt.Errorf("invalid pre-rewind ref: %w", err)
	}
	if targetRef == preRewindRef {
		return RestoreResult{}, errors.New("target and pre-rewind checkpoint refs must differ")
	}

	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return RestoreResult{}, err
	}
	defer unlock()

	targetOID, err := resolveCommitRef(ctx, path, targetRef)
	if err != nil {
		return RestoreResult{}, err
	}
	if targetOID == "" {
		return RestoreResult{}, fmt.Errorf("%w: %s", ErrCheckpointNotFound, targetRef)
	}

	preRewind, err := m.captureCheckpointLocked(ctx, path, preRewindRef)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("capturing pre-rewind checkpoint: %w", err)
	}

	if err := m.applyCheckpointTree(ctx, path, targetOID); err != nil {
		rollbackErr := m.applyCheckpointTree(ctx, path, preRewind.CommitOID)
		if rollbackErr != nil {
			return RestoreResult{}, errors.Join(
				fmt.Errorf("restoring checkpoint %s: %w", targetRef, err),
				fmt.Errorf("rolling back to pre-rewind %s: %w", preRewindRef, rollbackErr),
			)
		}
		return RestoreResult{}, fmt.Errorf("restoring checkpoint %s (rolled back worktree): %w", targetRef, err)
	}

	return RestoreResult{
		TargetCommitOID: targetOID,
		PreRewindRef:    preRewind.Ref,
		PreRewindOID:    preRewind.CommitOID,
	}, nil
}

// DiffCheckpoints returns the per-file numstat summary and unified patch between fromRef and toRef, capping
// the patch at maxBytes (or DefaultCheckpointDiffMaxBytes when maxBytes <= 0).
// From t3code (apps/server/src/checkpointing/CheckpointDiffQuery.ts:64-116, GitVcsDriver.ts:2505).
func (m Maker) DiffCheckpoints(
	ctx context.Context, path, fromRef, toRef string, maxBytes int,
) (CheckpointDiff, error) {
	if !filepath.IsAbs(path) {
		return CheckpointDiff{}, fmt.Errorf("the worktree %q is not absolute", path)
	}
	if err := validateCheckpointRef(fromRef); err != nil {
		return CheckpointDiff{}, fmt.Errorf("invalid from ref: %w", err)
	}
	if err := validateCheckpointRef(toRef); err != nil {
		return CheckpointDiff{}, fmt.Errorf("invalid to ref: %w", err)
	}
	if maxBytes <= 0 {
		maxBytes = DefaultCheckpointDiffMaxBytes
	}

	fromOID, err := resolveCommitRef(ctx, path, fromRef)
	if err != nil {
		return CheckpointDiff{}, err
	}
	if fromOID == "" {
		return CheckpointDiff{}, fmt.Errorf("%w: %s", ErrCheckpointNotFound, fromRef)
	}
	toOID, err := resolveCommitRef(ctx, path, toRef)
	if err != nil {
		return CheckpointDiff{}, err
	}
	if toOID == "" {
		return CheckpointDiff{}, fmt.Errorf("%w: %s", ErrCheckpointNotFound, toRef)
	}

	readEnv := []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"}
	numstatOut, err := runCheckpointGit(ctx, path, readEnv,
		"--no-optional-locks", "-c", "core.quotepath=off",
		"diff", "--numstat", "-z", "--no-renames", fromOID, toOID, "--", ".")
	if err != nil {
		return CheckpointDiff{}, fmt.Errorf("reading checkpoint numstat: %w", err)
	}

	patchBuf := &limitedBuffer{limit: maxBytes}
	if err := runCheckpointGitToWriter(ctx, path, readEnv, patchBuf,
		"--no-optional-locks", "-c", "core.quotepath=off",
		"diff", "--no-ext-diff", "--no-color", fromOID, toOID, "--", "."); err != nil {
		return CheckpointDiff{}, fmt.Errorf("reading checkpoint diff: %w", err)
	}

	return CheckpointDiff{
		Patch:     patchBuf.buf.String(),
		Truncated: patchBuf.truncated,
		Files:     parseCheckpointNumstat(numstatOut),
	}, nil
}

// DeleteCheckpointRefs removes the named hidden checkpoint refs from the repository at path.
// Already-absent refs are ignored.
// From t3code (apps/server/src/vcs/GitVcsDriver.ts:2840-2856).
func (m Maker) DeleteCheckpointRefs(ctx context.Context, path string, refs []string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("the worktree %q is not absolute", path)
	}
	if len(refs) == 0 {
		return nil
	}
	for _, ref := range refs {
		if err := validateCheckpointRef(ref); err != nil {
			return err
		}
	}

	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()

	for _, ref := range refs {
		if _, err := runCheckpointGit(ctx, path, nil, "update-ref", "-d", ref); err != nil {
			return fmt.Errorf("deleting checkpoint ref %s: %w", ref, err)
		}
	}
	return nil
}

// DeleteTaskCheckpointRefs deletes every hidden checkpoint ref belonging to taskID in gitDir (a worktree or
// bare mirror).
func (m Maker) DeleteTaskCheckpointRefs(ctx context.Context, gitDir, taskID string) error {
	if !filepath.IsAbs(gitDir) {
		return fmt.Errorf("the git directory %q is not absolute", gitDir)
	}
	if err := validateRefSegment(taskID); err != nil {
		return fmt.Errorf("invalid task id %q: %w", taskID, err)
	}

	unlock, err := m.lockWorktree(ctx, gitDir)
	if err != nil {
		return err
	}
	defer unlock()

	return deleteTaskCheckpointRefsInRepo(ctx, "git", gitDir, taskID)
}

func deleteTaskCheckpointRefsInRepo(ctx context.Context, gitPath, repoDir, taskID string) error {
	if err := validateRefSegment(taskID); err != nil {
		return nil
	}
	prefix := TaskCheckpointPrefix(taskID)
	out, err := runCheckpointGitBin(ctx, gitPath, repoDir, nil,
		"for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return fmt.Errorf("listing checkpoint refs for %s: %w", taskID, err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		ref := strings.TrimSpace(line)
		if ref == "" || !strings.HasPrefix(ref, prefix) {
			continue
		}
		if _, err := runCheckpointGitBin(ctx, gitPath, repoDir, nil, "update-ref", "-d", ref); err != nil {
			return fmt.Errorf("deleting checkpoint ref %s: %w", ref, err)
		}
	}
	return nil
}

func (m Maker) captureCheckpointLocked(ctx context.Context, path, ref string) (Checkpoint, error) {
	commonDirRaw, err := runCheckpointGit(ctx, path, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return Checkpoint{}, fmt.Errorf("resolving git common dir: %w", err)
	}
	commonDir := filepath.FromSlash(strings.TrimSpace(string(commonDirRaw)))

	headSHA, err := resolveCommitRef(ctx, path, "HEAD")
	if err != nil {
		return Checkpoint{}, err
	}

	indexID, err := randomHex(16)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("naming checkpoint index: %w", err)
	}
	tempIndex := filepath.Join(commonDir, "hyp-checkpoint-index-"+indexID)
	defer func() {
		_ = os.Remove(tempIndex)
		_ = os.Remove(tempIndex + ".lock")
	}()

	commitEnv := []string{
		"GIT_INDEX_FILE=" + tempIndex,
		"GIT_AUTHOR_NAME=Hypomnema",
		"GIT_AUTHOR_EMAIL=hypomnema@users.noreply.github.com",
		"GIT_COMMITTER_NAME=Hypomnema",
		"GIT_COMMITTER_EMAIL=hypomnema@users.noreply.github.com",
		"LC_ALL=C",
	}

	if headSHA != "" {
		args := append(append([]string{}, checkpointIndexConfig...), "read-tree", headSHA)
		if _, err := runCheckpointGit(ctx, path, commitEnv, args...); err != nil {
			return Checkpoint{}, fmt.Errorf("seeding checkpoint index from HEAD: %w", err)
		}
	}

	addArgs := append(append([]string{}, checkpointIndexConfig...), "add", "-A", "--", ".")
	if _, err := runCheckpointGit(ctx, path, commitEnv, addArgs...); err != nil {
		return Checkpoint{}, fmt.Errorf("staging worktree into checkpoint index: %w", err)
	}

	writeTreeArgs := append(append([]string{}, checkpointIndexConfig...), "write-tree")
	treeOut, err := runCheckpointGit(ctx, path, commitEnv, writeTreeArgs...)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("writing checkpoint tree: %w", err)
	}
	treeOID := strings.TrimSpace(string(treeOut))
	if treeOID == "" {
		return Checkpoint{}, errors.New("git write-tree returned an empty tree oid")
	}

	commitArgs := []string{"commit-tree", treeOID}
	if headSHA != "" {
		commitArgs = append(commitArgs, "-p", headSHA)
	}
	commitArgs = append(commitArgs, "-m", "hypomnema checkpoint "+ref)
	commitOut, err := runCheckpointGit(ctx, path, commitEnv, commitArgs...)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("creating checkpoint commit: %w", err)
	}
	commitOID := strings.TrimSpace(string(commitOut))
	if commitOID == "" {
		return Checkpoint{}, errors.New("git commit-tree returned an empty commit oid")
	}

	if _, err := runCheckpointGit(ctx, path, nil, "update-ref", ref, commitOID); err != nil {
		return Checkpoint{}, fmt.Errorf("updating checkpoint ref %s: %w", ref, err)
	}

	return Checkpoint{
		Ref:       ref,
		CommitOID: commitOID,
		HeadSHA:   headSHA,
	}, nil
}

func (m Maker) applyCheckpointTree(ctx context.Context, path, commitOID string) error {
	tracked, err := runCheckpointGit(ctx, path, nil,
		"ls-files", "--cached", "--with-tree="+commitOID, "-z", "--", ".")
	if err != nil {
		return fmt.Errorf("listing tracked files for restore: %w", err)
	}

	if len(tracked) > 0 {
		args := append(append([]string{}, checkpointLongPaths...),
			"restore", "--source", commitOID, "--worktree", "--staged", "--ignore-skip-worktree-bits", "--", ".")
		if _, err := runCheckpointGit(ctx, path, nil, args...); err != nil {
			return fmt.Errorf("restoring tracked files: %w", err)
		}
	}

	if m.testRestoreHook != nil {
		if err := m.testRestoreHook("after-restore"); err != nil {
			return err
		}
	}

	// Clean untracked files; repeat up to maxCleanPasses because removing a .gitignore can unmask new files.
	// From t3code (apps/server/src/vcs/GitVcsDriver.ts:2417-2453).
	cleanArgs := append(append([]string{}, checkpointLongPaths...), "clean", "-fd", "--", ".")
	var cleanOut []byte
	for pass := range maxCleanPasses {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("ensuring worktree directory: %w", err)
		}
		cleanOut, err = runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, cleanArgs...)
		if err != nil {
			_ = resetCheckpointIndex(ctx, path)
			return fmt.Errorf("cleaning untracked files: %w", err)
		}
		if !hasLinePrefix(string(cleanOut), "Removing ") {
			break
		}
		if pass == maxCleanPasses-1 {
			dryArgs := append(append([]string{}, checkpointLongPaths...), "clean", "-dn", "--", ".")
			remaining, dryErr := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, dryArgs...)
			if dryErr != nil {
				_ = resetCheckpointIndex(ctx, path)
				return fmt.Errorf("checking remaining untracked files: %w", dryErr)
			}
			if hasLinePrefix(string(remaining), "Would remove ") {
				_ = resetCheckpointIndex(ctx, path)
				return errors.New("could not clean checkpoint workspace: untracked files remain")
			}
		}
	}

	return resetCheckpointIndex(ctx, path)
}

func resetCheckpointIndex(ctx context.Context, path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("ensuring worktree directory: %w", err)
	}
	headSHA, err := resolveCommitRef(ctx, path, "HEAD")
	if err != nil {
		return err
	}
	if headSHA == "" {
		args := append(append([]string{}, checkpointLongPaths...),
			"rm", "-r", "--cached", "--quiet", "--ignore-unmatch", "--", ".")
		if _, err := runCheckpointGit(ctx, path, nil, args...); err != nil {
			return fmt.Errorf("clearing checkpoint index: %w", err)
		}
		return nil
	}
	args := append(append([]string{}, checkpointLongPaths...), "reset", "--quiet", "--", ".")
	if _, err := runCheckpointGit(ctx, path, nil, args...); err != nil {
		return fmt.Errorf("resetting checkpoint index: %w", err)
	}
	return nil
}

func (m Maker) lockWorktree(ctx context.Context, path string) (func(), error) {
	if m.Root == "" {
		return func() {}, nil
	}
	state, err := m.lockPath("worktree", path)
	if err != nil {
		return nil, err
	}
	lock, err := openMirrorLock(ctx, state)
	if err != nil {
		return nil, err
	}
	return func() { _ = lock.Close() }, nil
}

func resolveCommitRef(ctx context.Context, dir, ref string) (string, error) {
	out, err := runCheckpointGit(ctx, dir, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 && ctx.Err() == nil {
			return "", nil
		}
		return "", fmt.Errorf("resolving %s: %w", ref, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func runCheckpointGit(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return runCheckpointGitBin(ctx, "git", dir, env, args...)
}

func runCheckpointGitBin(ctx context.Context, gitPath, dir string, env []string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, gitPath, fullArgs...) //nolint:gosec // fixed git command with validated args
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return stdout.Bytes(), fmt.Errorf("%w: %s", err, msg)
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func runCheckpointGitToWriter(
	ctx context.Context, dir string, env []string, dst *limitedBuffer, args ...string,
) error {
	fullArgs := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...) //nolint:gosec // fixed git command with validated args
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	var stderr bytes.Buffer
	cmd.Stdout = dst
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

type limitedBuffer struct {
	limit     int
	buf       bytes.Buffer
	truncated bool
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := w.limit - w.buf.Len()
	if remaining <= 0 {
		if n > 0 {
			w.truncated = true
		}
		return n, nil
	}
	if n > remaining {
		_, _ = w.buf.Write(p[:remaining])
		w.truncated = true
		return n, nil
	}
	_, _ = w.buf.Write(p)
	return n, nil
}

func parseCheckpointNumstat(raw []byte) []CheckpointFile {
	if len(raw) == 0 {
		return []CheckpointFile{}
	}
	files := []CheckpointFile{}
	for entry := range strings.SplitSeq(string(raw), "\x00") {
		if entry == "" {
			continue
		}
		addStr, rest, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		delStr, filePath, ok := strings.Cut(rest, "\t")
		if !ok || filePath == "" {
			continue
		}
		if addStr == "-" && delStr == "-" {
			files = append(files, CheckpointFile{Path: filePath, Binary: true})
			continue
		}
		adds, errAdd := strconv.Atoi(addStr)
		dels, errDel := strconv.Atoi(delStr)
		if errAdd != nil || errDel != nil {
			continue
		}
		files = append(files, CheckpointFile{Path: filePath, Additions: adds, Deletions: dels})
	}
	return files
}

func hasLinePrefix(text, prefix string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func validateCheckpointRef(ref string) error {
	rest, ok := strings.CutPrefix(ref, CheckpointRefPrefix)
	if !ok || rest == "" {
		return fmt.Errorf("checkpoint ref %q must start with %s", ref, CheckpointRefPrefix)
	}
	if strings.HasSuffix(rest, "/") || strings.Contains(rest, "//") || strings.Contains(rest, "..") ||
		strings.Contains(rest, "@{") || strings.HasSuffix(rest, ".lock") {
		return fmt.Errorf("checkpoint ref %q is not a valid ref name", ref)
	}
	for segment := range strings.SplitSeq(rest, "/") {
		if err := validateRefSegment(segment); err != nil {
			return fmt.Errorf("checkpoint ref %q: %w", ref, err)
		}
	}
	return nil
}

func validateRefSegment(segment string) error {
	if segment == "" || strings.HasPrefix(segment, ".") || strings.HasSuffix(segment, ".") ||
		strings.HasSuffix(segment, ".lock") {
		return fmt.Errorf("invalid ref segment %q", segment)
	}
	for _, r := range segment {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune("~^:?*[\\/", r) {
			return fmt.Errorf("invalid character %q in ref segment %q", r, segment)
		}
	}
	return nil
}

func randomHex(nBytes int) (string, error) {
	raw := make([]byte, nBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
