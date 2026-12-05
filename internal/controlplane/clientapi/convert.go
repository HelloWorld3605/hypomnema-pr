package clientapi

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Conversions between the orchestration core's types and the API's.

func ptr[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}

	return &v
}

func val[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}

	return *p
}

func toRun(r orchestration.Run) openapi.Run {
	var review *openapi.ReviewStall
	if stall := r.ReviewStall; stall != nil {
		review = &openapi.ReviewStall{
			TaskId: stall.TaskID, PullRequest: stall.PullRequest, Verdict: openapi.ReviewStallVerdict(stall.Verdict),
			MergeState: stall.MergeState, Mergeable: stall.Mergeable, Checks: openapi.ReviewStallChecks(stall.Checks),
			WaitingForOwner: stall.WaitingForOwner,
		}
	}

	return openapi.Run{
		Id: r.ID, Objective: r.Objective, Status: openapi.RunStatus(r.Status), CreatedBy: r.CreatedBy,
		Repo: ptr(r.Repo), RepoHost: ptr(r.RepoHost), Base: ptr(r.Base),
		CoordinatorTokenId: ptr(r.CoordinatorTokenID), ChatId: ptr(r.ChatID), Bot: ptr(r.Bot), Uses: usesOf(r.Uses),
		RoutedBy:  routedBy(r.RoutedBy),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, FinishedAt: r.FinishedAt, ReviewStall: review,
	}
}

func usesOf(uses []string) *[]string {
	if len(uses) == 0 {
		return nil
	}

	return &uses
}

func toTask(t orchestration.Task) openapi.Task {
	var reason *openapi.BlockedReason
	if t.BlockedReason != orchestration.BlockedNone {
		reason = ptr(openapi.BlockedReason(t.BlockedReason))
	}

	return openapi.Task{
		Id: t.ID, RunId: t.RunID, Position: t.Position, Profile: t.Profile, Spec: t.Spec,
		Kind:    openapi.TaskKind(t.Kind),
		Runtime: ptr(t.Runtime), Model: ptr(t.Model), Effort: ptr(t.Effort),
		Status: openapi.TaskStatus(t.Status), BlockedReason: reason, FailureCount: t.FailureCount,
		Result: ptr(t.Result), CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, FinishedAt: t.FinishedAt,
		NotBefore: t.NotBefore, CancelRequestedAt: t.CancelRequestedAt, WaitingReason: ptr(t.WaitingReason),
		Continues: ptr(t.Continues), PushBranch: ptr(t.PushBranch), StartFrom: ptr(t.StartFrom), PrBase: ptr(t.PRBase),
	}
}

func toTaskDetail(t orchestration.Task, d *orchestration.Dispatch, fs []orchestration.FollowUp,
	pr *orchestration.PullRequestState,
) openapi.TaskDetail {
	b := toTask(t)
	out := openapi.TaskDetail{
		Id: b.Id, RunId: b.RunId, Position: b.Position, Profile: b.Profile, Spec: b.Spec, Kind: b.Kind, Runtime: b.Runtime,
		Model: b.Model, Effort: b.Effort, Status: b.Status, BlockedReason: b.BlockedReason,
		FailureCount: b.FailureCount, Result: b.Result, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
		FinishedAt: b.FinishedAt, NotBefore: b.NotBefore, CancelRequestedAt: b.CancelRequestedAt,
		WaitingReason: b.WaitingReason, Continues: b.Continues, PushBranch: b.PushBranch, StartFrom: b.StartFrom,
		PrBase: b.PrBase,
	}

	if d != nil {
		dispatch := toDispatch(*d)
		out.LatestDispatch = &dispatch
	}

	if pr != nil {
		out.PullRequest = toPullRequestState(pr)
	}

	if len(fs) > 0 {
		list := make([]openapi.FollowUp, 0, len(fs))
		for _, f := range fs {
			list = append(list, openapi.FollowUp{
				Id: f.ID, Note: f.Note, AskedBy: openapi.Addressee(f.AskedBy), CreatedAt: f.CreatedAt,
			})
		}

		out.FollowUps = &list
	}

	return out
}

func toTaskMessage(m orchestration.DispatchMessage) openapi.TaskMessage {
	return openapi.TaskMessage{
		Seq:         m.Seq,
		Id:          m.ID,
		TaskId:      m.TaskID,
		DispatchId:  ptr(m.DispatchID),
		SenderKind:  openapi.TaskMessageSenderKind(m.SenderKind),
		SenderId:    ptr(m.SenderID),
		Body:        m.Body,
		Mode:        openapi.TaskMessageMode(m.Mode),
		Status:      openapi.TaskMessageStatus(m.Status),
		ClientMsgId: ptr(m.ClientMsgID),
		FollowUpId:  ptr(m.FollowUpID),
		CreatedAt:   m.CreatedAt,
		AckedAt:     m.AckedAt,
	}
}

func toTaskCheckpoint(c orchestration.Checkpoint) openapi.TaskCheckpoint {
	return openapi.TaskCheckpoint{
		Id:         c.ID,
		TaskId:     c.TaskID,
		DispatchId: c.DispatchID,
		Phase:      openapi.TaskCheckpointPhase(c.Phase),
		RefName:    c.RefName,
		CommitOid:  c.CommitOID,
		HeadOid:    c.HeadOID,
		Status:     openapi.TaskCheckpointStatus(c.Status),
		CreatedAt:  c.CreatedAt,
	}
}

func toTaskCheckpointDiff(fromID, toID int64, d orchestration.CheckpointDiff) openapi.TaskCheckpointDiff {
	files := make([]openapi.TaskCheckpointFile, 0, len(d.Files))
	for _, f := range d.Files {
		files = append(files, openapi.TaskCheckpointFile{
			Path:      f.Path,
			Additions: f.Additions,
			Deletions: f.Deletions,
			Binary:    f.Binary,
		})
	}

	return openapi.TaskCheckpointDiff{
		FromCheckpointId: fromID,
		ToCheckpointId:   toID,
		Patch:            d.Patch,
		Truncated:        d.Truncated,
		Files:            files,
	}
}

func toRewindTaskResponse(r orchestration.RewindResult) openapi.TaskRewindResult {
	return openapi.TaskRewindResult{
		TaskId:           r.TaskID,
		TargetCheckpoint: toTaskCheckpoint(r.TargetCheckpoint),
		UndoCheckpoint:   toTaskCheckpoint(r.UndoCheckpoint),
		AlreadyPushed:    r.AlreadyPushed,
	}
}

func toTaskWorktreeDiff(d orchestration.WorktreeDiff) openapi.TaskWorktreeDiff {
	files := make([]openapi.TaskWorktreeDiffFile, 0, len(d.Files))
	for _, f := range d.Files {
		item := openapi.TaskWorktreeDiffFile{
			Path:       f.Path,
			ChangeType: openapi.TaskWorktreeDiffChangeType(f.ChangeType),
			Additions:  f.Additions,
			Deletions:  f.Deletions,
			Binary:     f.Binary,
		}
		if f.PreviousPath != "" {
			prev := f.PreviousPath
			item.PreviousPath = &prev
		}
		files = append(files, item)
	}

	out := openapi.TaskWorktreeDiff{
		BaseRef:    d.BaseRef,
		HeadRef:    d.HeadRef,
		Patch:      d.Patch,
		Truncated:  d.Truncated,
		Incomplete: d.Incomplete,
		Files:      files,
	}
	if d.MergeBase != "" {
		mb := d.MergeBase
		out.MergeBase = &mb
	}

	return out
}

func toPullRequestState(pr *orchestration.PullRequestState) *openapi.PullRequestState {
	out := &openapi.PullRequestState{
		Url:    pr.URL,
		Status: openapi.PullRequestStatus(pr.Status),
		Checks: openapi.PullRequestChecks(pr.Checks),
		ReadAt: pr.ReadAt,
	}
	if pr.Number > 0 {
		n := pr.Number
		out.Number = &n
	}
	if pr.ReviewDecision != "" {
		rd := openapi.PullRequestReviewDecision(pr.ReviewDecision)
		out.ReviewDecision = &rd
	}

	return out
}

func toDispatch(d orchestration.Dispatch) openapi.Dispatch {
	out := openapi.Dispatch{
		Id: d.ID, TaskId: d.TaskID, NodeId: d.NodeID, Status: openapi.DispatchStatus(d.Status), Epoch: d.Epoch,
		FailureClass: ptr(string(d.FailureClass)), UnknownCause: ptr(string(d.UnknownCause)),
		Model: ptr(d.Model), Effort: ptr(d.Effort), ProfileVersionId: ptr(d.ProfileVersionID),
		ChainEntry: d.ChainEntry, Runtime: ptr(d.Runtime),
		FallbackFor: ptr(d.FallbackFor), FallbackUntil: d.FallbackUntil, Handoff: ptr(d.Handoff),
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
		StartedAt: d.StartedAt, ProgressAt: d.ProgressAt, SettledAt: d.SettledAt, WaitingSince: d.WaitingSince,
		Activity: ptr(d.Activity),
	}

	if d.Result != nil {
		evidence := make([]openapi.Evidence, 0, len(d.Result.Evidence))
		for _, e := range d.Result.Evidence {
			evidence = append(evidence, openapi.Evidence{Kind: e.Kind, Ref: e.Ref})
		}

		res := &openapi.DispatchResult{Summary: d.Result.Summary, Evidence: evidence}
		if d.Result.CoolingCode != "" {
			code := openapi.CoolingCode(d.Result.CoolingCode)
			res.CoolingCode = &code
		}

		out.Result = res
	}

	return out
}

func toQuestion(q orchestration.Question) openapi.Question {
	out := openapi.Question{
		Id: q.ID, DispatchId: q.DispatchID, TaskId: q.TaskID, RunId: q.RunID, Mode: openapi.QuestionMode(q.Mode),
		AddressedTo: openapi.Addressee(q.AddressedTo), Header: ptr(q.Header), Text: q.Text,
		Options: toOptions(q.Options), Summary: ptr(q.Summary),
		Status: openapi.QuestionStatus(q.Status), CancelReason: ptr(q.CancelReason), AnsweredAt: q.AnsweredAt,
		CreatedAt: q.CreatedAt,
	}

	// The more decisions of issue #1219; a question asked before has none, and none is listed.
	if len(q.More) > 0 {
		more := make([]openapi.QuestionPart, 0, len(q.More))
		for _, p := range q.More {
			more = append(more, openapi.QuestionPart{Header: ptr(p.Header), Text: p.Text, Options: toOptions(p.Options)})
		}

		out.More = &more
	}

	if q.AnsweredBy != "" {
		out.AnsweredBy = ptr(openapi.Addressee(q.AnsweredBy))
	}

	if q.Answer != nil {
		out.Answer = &openapi.Answer{Option: q.Answer.Option, Text: ptr(q.Answer.Text)}

		if len(q.Answer.More) > 0 {
			more := make([]openapi.Choice, 0, len(q.Answer.More))
			for _, c := range q.Answer.More {
				more = append(more, openapi.Choice{Option: c.Option, Text: ptr(c.Text)})
			}

			out.Answer.More = &more
		}
	}

	return out
}

func toOptions(given []orchestration.Option) []openapi.Option {
	out := make([]openapi.Option, 0, len(given))
	for _, o := range given {
		out = append(out, openapi.Option{Label: o.Label, Description: ptr(o.Description), AllowsText: ptr(o.AllowsText)})
	}

	return out
}

// answerOf is an answer for orchestration: the first decision's choice, and
// the more's in their order.
func answerOf(a openapi.Answer) orchestration.Answer {
	out := orchestration.Answer{Option: a.Option, Text: val(a.Text)}
	for _, c := range val(a.More) {
		out.More = append(out.More, orchestration.Choice{Option: c.Option, Text: val(c.Text)})
	}

	return out
}

func toEvent(e orchestration.Event) (openapi.Event, error) {
	payload := map[string]any{}
	if len(e.Payload) > 0 {
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			return openapi.Event{}, fmt.Errorf("decoding the payload of event %d: %w", e.Seq, err)
		}
	}

	return openapi.Event{
		Seq: e.Seq, Kind: string(e.Kind), RunId: ptr(e.RunID), TaskId: ptr(e.TaskID),
		DispatchId: ptr(e.DispatchID), QuestionId: ptr(e.QuestionID), NodeId: ptr(e.NodeID),
		Payload: payload, CreatedAt: e.CreatedAt,
	}, nil
}

func toNode(n orchestration.Node) openapi.Node {
	runtimes := make([]openapi.Runtime, 0, len(n.Runtimes))
	for _, r := range n.Runtimes {
		runtimes = append(runtimes, openapi.Runtime{
			Runtime: r.Runtime, Path: r.Path, Version: r.Version, Managed: ptr(r.Managed),
		})
	}

	return openapi.Node{
		Id: n.ID, Name: n.Name, Status: openapi.NodeStatus(n.Status), MaxDispatches: ptr(n.MaxDispatches),
		Reserved: toResources(n.Reserved), Allocatable: toResources(n.Allocatable), Requested: toResources(n.Requested),
		WorktreeRoot: ptr(n.WorktreeRoot), Runtimes: runtimes, System: toNodeSystem(n.System),
		Stats: toNodeStats(n.Stats), Disk: toNodeDisk(n.Disk), Machine: toNodeMachine(n.Machine), LastSeenAt: n.LastSeenAt,
		UnavailableAt: n.UnavailableAt, Connected: n.Connected, Active: n.Active, CreatedAt: n.CreatedAt,
		Terminal: ptr(n.Terminal), Device: ptr(openapi.NodeDevice(n.Device)), Kvm: ptr(n.KVM),
		GitHosts: gitHostsOf(n.GitHosts), Tools: nodeToolsOf(n.Tools), TempIsolation: toNodeTempIsolation(n.TempIsolation),
		MemoryLimit: toNodeMemoryLimit(n.MemoryLimit),
	}
}

func toNodeMemoryLimit(m *orchestration.MemoryLimit) *openapi.NodeMemoryLimit {
	if m == nil {
		return nil
	}

	out := &openapi.NodeMemoryLimit{On: m.On}
	if m.Reason != "" {
		out.Reason = &m.Reason
	}

	return out
}

func toNodeTempIsolation(t *orchestration.TempIsolation) *openapi.NodeTempIsolation {
	if t == nil {
		return nil
	}

	out := &openapi.NodeTempIsolation{On: t.On}
	if t.Reason != "" {
		out.Reason = &t.Reason
	}

	return out
}

func toNodeDisk(d *orchestration.DiskStatus) *openapi.NodeDisk {
	if d == nil {
		return nil
	}

	return &openapi.NodeDisk{
		FreeBytes: d.FreeBytes, FloorBytes: d.FloorBytes, TrimBytes: d.TrimBytes, At: d.At, AgeMs: d.AgeMS,
	}
}

func toResources(r orchestration.Resources) openapi.Resources {
	return openapi.Resources{CpuMillis: r.CPUMillis, MemoryBytes: r.MemoryBytes}
}

// gitHostsOf is nil for a node that has not said which hosts it reaches, and
// a list, empty or not, for one that has.
func nodeToolsOf(tools []orchestration.NodeTool) *[]openapi.NodeTool {
	if tools == nil {
		return nil
	}

	out := make([]openapi.NodeTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, openapi.NodeTool{
			Name: t.Name, Version: ptr(t.Version), Error: ptr(t.Error), Wanted: ptr(t.Wanted), Tries: ptr(t.Tries),
			RetryAt: t.RetryAt,
		})
	}

	return &out
}

func gitHostsOf(hosts []string) *[]string {
	if hosts == nil {
		return nil
	}

	return &hosts
}

// toNodeSystem is nil until the node has said what it is.
func toNodeSystem(s orchestration.SystemInfo) *openapi.NodeSystem {
	if s == (orchestration.SystemInfo{}) {
		return nil
	}

	return &openapi.NodeSystem{
		DaemonVersion: ptr(s.DaemonVersion), Os: ptr(s.OS), Arch: ptr(s.Arch), Cpus: ptr(s.CPUs),
		MemoryBytes: ptr(s.MemoryBytes), DiskBytes: ptr(s.DiskBytes),
	}
}

// toNodeMachine is nil for a node the owner installed.
func toNodeMachine(m *orchestration.Machine) *openapi.NodeMachine {
	if m == nil {
		return nil
	}

	return &openapi.NodeMachine{
		ProviderId: m.ProviderID, ResourceId: ptr(m.ResourceID), Region: m.Region, Size: m.Size,
		State: openapi.NodeMachineState(m.State), Power: ptr(openapi.NodeMachinePower(m.Power)),
		Error: ptr(m.Error),
	}
}

func toNodeStats(s *orchestration.SystemStats) *openapi.NodeStats {
	if s == nil {
		return nil
	}

	out := &openapi.NodeStats{
		CpuPercent: float32(s.CPUPercent), MemoryUsedBytes: s.MemoryUsedBytes, DiskUsedBytes: s.DiskUsedBytes,
		Load1: float32(s.Load1), At: s.At,
	}

	if len(s.GPUs) > 0 {
		gpus := make([]openapi.NodeGPU, 0, len(s.GPUs))
		for _, g := range s.GPUs {
			gpus = append(gpus, openapi.NodeGPU{
				Index: g.Index, Name: g.Name, UsagePercent: float32(g.UsagePercent),
				MemoryUsedBytes: g.MemoryUsedBytes, MemoryTotalBytes: g.MemoryTotalBytes,
				TemperatureCelsius: float32Ptr(g.TemperatureCelsius), PowerWatts: float32Ptr(g.PowerWatts),
			})
		}

		out.Gpus = &gpus
	}

	return out
}

func float32Ptr(v *float64) *float32 {
	if v == nil {
		return nil
	}

	f := float32(*v)

	return &f
}

func fromNewTask(t openapi.NewTask) orchestration.NewTask {
	return orchestration.NewTask{
		Ref: t.Ref, Profile: val(t.Profile), Spec: t.Spec, Runtime: val(t.Runtime), Model: val(t.Model),
		Kind: string(val(t.Kind)), ReviewOf: val(t.ReviewOf),
		Effort:    val(t.Effort),
		DependsOn: val(t.DependsOn),
		Continues: val(t.Continues), StartFrom: val(t.StartFrom), PRBase: string(val(t.PrBase)),
	}
}

// A Run cursor is opaque to clients: the last Run's creation time in Unix
// milliseconds and its id.
func encodeCursor(c *orchestration.RunCursor) *string {
	if c == nil {
		return nil
	}

	s := strconv.FormatInt(c.CreatedAt.UnixMilli(), 10) + "." + c.ID

	return &s
}

func decodeCursor(s *string) (*orchestration.RunCursor, error) {
	if s == nil {
		return nil, nil //nolint:nilnil // No cursor is the first page, not an error.
	}

	ms, id, ok := strings.Cut(*s, ".")

	at, err := strconv.ParseInt(ms, 10, 64)
	if !ok || err != nil || id == "" {
		return nil, fmt.Errorf("%w: cursor %q is not one this API gave", orchestration.ErrInvalid, *s)
	}

	return &orchestration.RunCursor{CreatedAt: time.UnixMilli(at).UTC(), ID: id}, nil
}

// toWorkUsage is what a Task's or a Run's Dispatches used (issue #856).
func toWorkUsage(u orchestration.WorkUsage) openapi.WorkUsage {
	out := openapi.WorkUsage{
		Dispatches: u.Dispatches, GatewayDispatches: u.Gateway, Requests: u.Requests, PromptTokens: u.Prompt,
		CompletionTokens: u.Completion, CachedTokens: u.Cached, ReasoningTokens: u.Reasoning,
		CacheWriteTokens: u.CacheWrite, CostMicros: u.CostMicros, Unpriced: u.Unpriced,
	}

	out.Reported.Input, out.Reported.Output = u.Reported.Input, u.Reported.Output
	out.Reported.CacheRead, out.Reported.CacheWrite = u.Reported.CacheRead, u.Reported.CacheWrite
	if u.Reported.Reasoning > 0 {
		out.Reported.Reasoning = &u.Reported.Reasoning
	}

	return out
}

// routedBy is why a Run went to its chat (issue #1334); absent for a Run made before, or without a chat.
func routedBy(r orchestration.RoutedBy) *openapi.RoutedBy {
	if r == "" {
		return nil
	}

	return new(openapi.RoutedBy(r))
}
