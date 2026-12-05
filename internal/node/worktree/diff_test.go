package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiffWorktreeBranchAndWorkingTree(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	maker, wt, mirror := setupCheckpointWorktree(t, "tsk_diff1")

	// 1. Committed changes on hyp/tsk_diff1.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "committed.txt"), []byte("from branch commit\n"), 0o600))
	run(t, wt, "rm", "drop.txt")
	run(t, wt, "mv", "keep.txt", "renamed.txt")
	run(t, wt, "add", "-A")
	run(t, wt, "commit", "-q", "-m", "branch work")

	// 2. Staged change.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "staged.txt"), []byte("staged line\n"), 0o600))
	run(t, wt, "add", "staged.txt")

	// 3. Unstaged edit.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "README.md"), []byte("second-bite-edited\n"), 0o600))

	// 4. Untracked file (must be included without mutating real git index).
	require.NoError(t, os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("brand new\n"), 0o600))

	indexPath := filepath.FromSlash(run(t, wt, "rev-parse", "--path-format=absolute", "--git-path", "index"))
	indexBefore, err := os.ReadFile(indexPath) //nolint:gosec // test git index path
	require.NoError(t, err)

	branchDiff, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{})
	require.NoError(t, err)

	assert.Equal(t, "main", branchDiff.BaseRef)
	assert.Equal(t, "hyp/tsk_diff1", branchDiff.HeadRef)
	assert.NotEmpty(t, branchDiff.MergeBase)
	assert.False(t, branchDiff.Incomplete)
	assert.False(t, branchDiff.Truncated)

	byPath := map[string]WorktreeDiffFile{}
	for _, f := range branchDiff.Files {
		byPath[f.Path] = f
	}

	for _, want := range []struct {
		path       string
		changeType string
		prevPath   string
		adds, dels int
	}{
		{"committed.txt", WorktreeDiffChangeNew, "", 1, 0},
		{"drop.txt", WorktreeDiffChangeDeleted, "", 0, 1},
		{"renamed.txt", WorktreeDiffChangeRenamePure, "keep.txt", 0, 0},
		{"staged.txt", WorktreeDiffChangeNew, "", 1, 0},
		{"README.md", WorktreeDiffChangeModified, "", 1, 1},
		{"untracked.txt", WorktreeDiffChangeNew, "", 1, 0},
	} {
		got, ok := byPath[want.path]
		require.True(t, ok, "missing file %q in branch diff (got %+v)", want.path, branchDiff.Files)
		assert.Equal(t, want.changeType, got.ChangeType, "changeType for %s", want.path)
		assert.Equal(t, want.prevPath, got.PreviousPath, "previousPath for %s", want.path)
		assert.Equal(t, want.adds, got.Additions, "additions for %s", want.path)
		assert.Equal(t, want.dels, got.Deletions, "deletions for %s", want.path)
	}

	assert.Contains(t, branchDiff.Patch, "+brand new")
	assert.Contains(t, branchDiff.Patch, "+from branch commit")

	// Verify real index was untouched and no scratch index leaked in the bare mirror.
	indexAfter, err := os.ReadFile(indexPath) //nolint:gosec // test git index path
	require.NoError(t, err)
	assert.Equal(t, indexBefore, indexAfter, "real git index must not be mutated")
	leaked, _ := filepath.Glob(filepath.Join(mirror, "hyp-diff-index-*"))
	assert.Empty(t, leaked, "scratch index files must be cleaned up")

	// Working-tree scope excludes committed.txt, drop.txt, renamed.txt.
	wtDiff, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{
		Scope: WorktreeDiffScopeWorkingTree,
	})
	require.NoError(t, err)
	assert.Equal(t, "HEAD", wtDiff.BaseRef)
	assert.Len(t, wtDiff.Files, 3)
	for _, f := range wtDiff.Files {
		assert.NotContains(t, []string{"committed.txt", "renamed.txt", "drop.txt"}, f.Path)
	}
}

func TestDiffWorktreeMetadataSingleFileBinaryAndLimits(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	maker, wt, _ := setupCheckpointWorktree(t, "tsk_diff2")

	require.NoError(t, os.WriteFile(filepath.Join(wt, "README.md"), []byte(strings.Repeat("changed line\n", 20)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "img.bin"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0x02}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "u1.txt"), []byte("one\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "u2.txt"), []byte("two\n"), 0o600))

	// MetadataOnly returns files with empty patch.
	meta, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{MetadataOnly: true})
	require.NoError(t, err)
	assert.Empty(t, meta.Patch)
	assert.False(t, meta.Truncated)
	assert.Len(t, meta.Files, 4)

	// Single-file binary returns Binary=true and empty patch.
	binDiff, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{Path: "img.bin"})
	require.NoError(t, err)
	require.Len(t, binDiff.Files, 1)
	assert.True(t, binDiff.Files[0].Binary)
	assert.Empty(t, binDiff.Patch)

	// Single-file text with tiny MaxBytes triggers Truncated=true.
	truncDiff, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{
		Path:     "README.md",
		MaxBytes: 32,
	})
	require.NoError(t, err)
	assert.True(t, truncDiff.Truncated)
	assert.Len(t, truncDiff.Patch, 32)

	// UntrackedMaxFiles exceeded sets Incomplete=true.
	incFiles, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{UntrackedMaxFiles: 1})
	require.NoError(t, err)
	assert.True(t, incFiles.Incomplete)

	// UntrackedMaxBytes exceeded sets Incomplete=true.
	incBytes, err := maker.DiffWorktree(ctx, wt, "main", WorktreeDiffOptions{UntrackedMaxBytes: 2})
	require.NoError(t, err)
	assert.True(t, incBytes.Incomplete)

	// Missing baseRef falls back to HEAD without failing.
	fallback, err := maker.DiffWorktree(ctx, wt, "nonexistent-base", WorktreeDiffOptions{MetadataOnly: true})
	require.NoError(t, err)
	assert.Len(t, fallback.Files, 4)
}

func TestDiffWorktreeValidation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	maker, wt, _ := setupCheckpointWorktree(t, "tsk_diff3")

	cases := []struct {
		name string
		path string
		opts WorktreeDiffOptions
	}{
		{"relative worktree", "relative/wt", WorktreeDiffOptions{}},
		{"bad scope", wt, WorktreeDiffOptions{Scope: "bogus"}},
		{"parent traversal", wt, WorktreeDiffOptions{Path: "../secret"}},
		{"nested traversal", wt, WorktreeDiffOptions{Path: "a/../../secret"}},
		{"absolute path", wt, WorktreeDiffOptions{Path: "/etc/passwd"}},
		{"dotgit", wt, WorktreeDiffOptions{Path: ".git/config"}},
		{"leading dash", wt, WorktreeDiffOptions{Path: "--cached"}},
		{"backslash", wt, WorktreeDiffOptions{Path: `a\b`}},
		{"nul byte", wt, WorktreeDiffOptions{Path: "a\x00b"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := maker.DiffWorktree(ctx, tc.path, "main", tc.opts)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrInvalidDiffOption)
		})
	}
}
