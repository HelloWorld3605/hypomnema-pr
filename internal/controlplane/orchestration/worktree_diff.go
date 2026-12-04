package orchestration

import (
	"context"
	"fmt"
	"strings"
)

// WorktreeDiffScope selects what baseline a Task's worktree is diffed against (issue #1981).
type WorktreeDiffScope string

// Worktree diff scopes.
const (
	WorktreeDiffScopeBranch      WorktreeDiffScope = "branch"
	WorktreeDiffScopeWorkingTree WorktreeDiffScope = "working_tree"
)

// WorktreeDiffChangeType classifies a changed file in a Task worktree diff.
type WorktreeDiffChangeType string

// Worktree diff file change types (matching t3code ReviewDiffChangeType).
const (
	WorktreeDiffChangeModified      WorktreeDiffChangeType = "change"
	WorktreeDiffChangeNew           WorktreeDiffChangeType = "new"
	WorktreeDiffChangeDeleted       WorktreeDiffChangeType = "deleted"
	WorktreeDiffChangeRenamePure    WorktreeDiffChangeType = "rename-pure"
	WorktreeDiffChangeRenameChanged WorktreeDiffChangeType = "rename-changed"
)

// WorktreeDiffFile summarizes one changed path in a Task worktree diff.
type WorktreeDiffFile struct {
	Path         string
	PreviousPath string
	ChangeType   WorktreeDiffChangeType
	Additions    int
	Deletions    int
	Binary       bool
}

// WorktreeDiffOptions configures Service.DiffTaskWorktree and WorktreeDiffRPC.DiffWorktree.
type WorktreeDiffOptions struct {
	Scope        WorktreeDiffScope
	Path         string
	MetadataOnly bool
	MaxBytes     int
}

// WorktreeDiff is the per-file summary and optional bounded unified patch of a Task's worktree.
type WorktreeDiff struct {
	BaseRef    string
	HeadRef    string
	MergeBase  string
	Patch      string
	Truncated  bool
	Incomplete bool
	Files      []WorktreeDiffFile
}

// WorktreeDiffRPC asks a connected node for a Task worktree's changed files and unified patch (issue #1981).
type WorktreeDiffRPC interface {
	DiffWorktree(
		ctx context.Context, nodeID, worktree, baseRef string, opts WorktreeDiffOptions,
	) (WorktreeDiff, error)
}

// WithWorktreeDiffRPC wires the node RPC client used by DiffTaskWorktree.
func (s *Service) WithWorktreeDiffRPC(rpc WorktreeDiffRPC) *Service {
	s.worktreeDiffRPC = rpc

	return s
}

// DiffTaskWorktree asks the Task's node for the changed-file summary and optional unified patch of its managed
// worktree against the Task's base branch (default) or HEAD (scope=working_tree).
func (s *Service) DiffTaskWorktree(
	ctx context.Context, taskID string, opts WorktreeDiffOptions,
) (WorktreeDiff, error) {
	if s.worktreeDiffRPC == nil {
		return WorktreeDiff{}, fmt.Errorf("%w: worktree diff RPC is not configured", ErrUnavailable)
	}

	if opts.Scope == "" {
		opts.Scope = WorktreeDiffScopeBranch
	}
	if opts.Scope != WorktreeDiffScopeBranch && opts.Scope != WorktreeDiffScopeWorkingTree {
		return WorktreeDiff{}, fmt.Errorf("%w: unknown diff scope %q", ErrInvalid, opts.Scope)
	}

	opts.Path = strings.TrimSpace(opts.Path)

	q := s.read()
	task, run, conv, err := loadCheckpointWorktree(ctx, q, taskID)
	if err != nil {
		return WorktreeDiff{}, err
	}

	baseRef := or(task.PrBase.String, run.Base.String)

	return s.worktreeDiffRPC.DiffWorktree(ctx, conv.NodeID, conv.Worktree, baseRef, opts)
}
