package clientcli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

func createTasks(ctx context.Context, e *env, runID string, tasks []openapi.NewTask, idempotencyKey *string,
) ([]openapi.Task, error) {
	resp, err := e.api.CreateTasksWithResponse(ctx, runID, &openapi.CreateTasksParams{IdempotencyKey: idempotencyKey},
		openapi.NewTasks{Tasks: tasks})
	if err != nil {
		return nil, fmt.Errorf("creating tasks got no answer (%w); they may exist: "+
			"run the same command again with --key %s, which returns them instead of creating more", err,
			val(idempotencyKey))
	}

	if resp.JSON201 == nil {
		return nil, apiError("creating tasks", resp.StatusCode(), resp.JSONDefault)
	}

	return resp.JSON201.Data, nil
}

// tasksCreate adds Tasks from a JSON file ({"tasks": [...]}), or one Task
// from flags. Several Tasks with dependencies go in one call.
func tasksCreate(ctx context.Context, e *env, fs *flag.FlagSet) error {
	var tasks []openapi.NewTask

	if str(fs, "file") != "" {
		raw, err := e.read(str(fs, "file"))
		if err != nil {
			return err
		}

		var body openapi.NewTasks

		dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
		dec.DisallowUnknownFields()

		if err := dec.Decode(&body); err != nil {
			return fmt.Errorf("%w: the file is not {\"tasks\": [...]}: %w", ErrUsage, err)
		}

		tasks = body.Tasks
	} else {
		spec, err := e.text(fs, "spec")
		if err != nil {
			return err
		}

		if strings.TrimSpace(spec) == "" {
			return fmt.Errorf("%w: hypomnema tasks create <run_id> --file <tasks.json> or --spec-file <file>", ErrUsage)
		}

		t := openapi.NewTask{
			Ref: str(fs, "ref"), Profile: optional(fs, "profile"), Spec: spec, Runtime: optional(fs, "runtime"),
			Model: optional(fs, "model"), Effort: optional(fs, "effort"),
			ReviewOf:  optional(fs, "review-of"),
			Continues: optional(fs, "continues"), StartFrom: optional(fs, "start-from"),
		}
		if base := str(fs, "pr-base"); base != "" {
			value := openapi.NewTaskPrBase(base)
			t.PrBase = &value
		}
		if kind := str(fs, "kind"); kind != "" {
			value := openapi.TaskKind(kind)
			t.Kind = &value
		}

		if deps := str(fs, "depends-on"); deps != "" {
			list := strings.Split(deps, ",")
			for i := range list {
				list[i] = strings.TrimSpace(list[i])
			}

			t.DependsOn = &list
		}

		tasks = []openapi.NewTask{t}
	}

	created, err := createTasks(ctx, e, fs.Arg(0), tasks, key(fs))
	if err != nil {
		return err
	}

	return e.print(fs, openapi.TaskList{Data: created}, func() {
		for _, t := range created {
			e.printf("%s\t%s\t%s\n", t.Id, t.Status, firstLine(t.Spec))
		}
	})
}

func getTask(ctx context.Context, e *env, id string) (openapi.TaskDetail, error) {
	resp, err := e.api.GetTaskWithResponse(ctx, id)
	if err != nil {
		return openapi.TaskDetail{}, fmt.Errorf("reading task %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return openapi.TaskDetail{}, apiError("reading task "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return *resp.JSON200, nil
}

func tasksShow(ctx context.Context, e *env, fs *flag.FlagSet) error {
	t, err := getTask(ctx, e, fs.Arg(0))
	if err != nil {
		return err
	}

	return e.print(fs, t, func() {
		e.printf("task %s (%s), run %s, %d failed attempts\n%s\n", t.Id, taskState(t.Status, t.BlockedReason), t.RunId,
			t.FailureCount, t.Spec)

		if w := val(t.WaitingReason); w != "" {
			e.printf("waiting: %s\n", waitingLine(w, "  "))
		}

		if t.Usage != nil {
			e.printf("used: %s\n", usageLine(*t.Usage))
		}

		if t.PullRequest != nil {
			e.printf("pull request: %s %s\n", pullRequestLine(*t.PullRequest), t.PullRequest.Url)
		}

		if d := t.LatestDispatch; d != nil {
			e.printf("latest dispatch %s on %s: %s\n", d.Id, d.NodeId, d.Status)

			if d.Result != nil {
				e.printf("%s\n", d.Result.Summary)

				for _, ev := range d.Result.Evidence {
					e.printf("  %s %s\n", ev.Kind, ev.Ref)
				}
			}
		}
	})
}

func tasksCancel(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.CancelTaskWithResponse(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("canceling the task: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("canceling the task", resp.StatusCode(), resp.JSONDefault)
	}

	t := resp.JSON200

	return e.print(fs, t, func() {
		if t.CancelRequestedAt != nil && t.Status != openapi.TaskStatusCanceled {
			e.printf("task %s: the worker is being stopped; it is canceled once the stop is confirmed\n", t.Id)

			return
		}

		e.printf("task %s is %s\n", t.Id, t.Status)
	})
}

// tasksEndStop is the owner's word on a Task whose worker's stop could not be confirmed (issue #1548): it ends
// canceled, and is not tried again.
func tasksEndStop(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.EndUnconfirmedStopWithResponse(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("ending the task's unconfirmed stop: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("ending the task's unconfirmed stop", resp.StatusCode(), resp.JSONDefault)
	}

	t := resp.JSON200

	return e.print(fs, t, func() {
		e.printf("task %s is %s; its worker may still run on its node\n", t.Id, t.Status)
	})
}

func tasksReopen(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ReopenTaskWithResponse(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("reopening the task: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("reopening the task", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("task %s is %s\n", resp.JSON200.Id, resp.JSON200.Status) })
}

// tasksFollowUp asks more of the worker of a Task that succeeded or waits at a
// Gate (issues #666, #714), as the
// token's holder: the owner, or the Run's coordinator.
func tasksFollowUp(ctx context.Context, e *env, fs *flag.FlagSet) error {
	note := strings.Join(fs.Args()[1:], " ")

	if str(fs, "note-file") != "" {
		var err error
		if note, err = e.text(fs, "note"); err != nil {
			return err
		}
	}

	if strings.TrimSpace(note) == "" {
		return fmt.Errorf("%w: hypomnema tasks follow-up <task_id> <note> or --note-file <file>", ErrUsage)
	}

	resp, err := e.api.FollowUpTaskWithResponse(ctx, fs.Arg(0), openapi.NewFollowUp{Note: note})
	if err != nil {
		return fmt.Errorf("sending the follow-up: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("sending the follow-up", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		e.printf("task %s is %s; its worker continues with the note\n", resp.JSON200.Id, resp.JSON200.Status)
	})
}

// tasksSend sends a durable message to a Task's worker (issue #688), steering
// a running worker live or queuing/promoting a follow-up.
func tasksSend(ctx context.Context, e *env, fs *flag.FlagSet) error {
	var body string

	switch {
	case str(fs, "message-file") != "":
		var err error
		if body, err = e.text(fs, "message"); err != nil {
			return err
		}
	case len(fs.Args()) == 2 && fs.Arg(1) == "-":
		var err error
		if body, err = e.read("-"); err != nil {
			return err
		}
	default:
		body = strings.Join(fs.Args()[1:], " ")
	}

	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("%w: hypomnema tasks send <task_id> <message> or --message-file <file>", ErrUsage)
	}

	req := openapi.SendTaskMessageRequest{
		Body:        body,
		ClientMsgId: optional(fs, "client-msg-id"),
	}
	if mode := str(fs, "mode"); mode != "" {
		value := openapi.TaskMessageMode(mode)
		req.Mode = &value
	}

	resp, err := e.api.SendTaskMessageWithResponse(ctx, fs.Arg(0), req)
	if err != nil {
		return fmt.Errorf("sending the message: %w", err)
	}

	if resp.JSON201 == nil {
		return apiError("sending the message", resp.StatusCode(), resp.JSONDefault)
	}

	msg := resp.JSON201

	return e.print(fs, msg, func() {
		if msg.Status == openapi.TaskMessagePromotedFollowUp && val(msg.FollowUpId) != "" {
			e.printf("message %s sent to task %s (%s, follow-up %s)\n", msg.Id, msg.TaskId, msg.Status, val(msg.FollowUpId))

			return
		}

		e.printf("message %s sent to task %s (%s, mode %s)\n", msg.Id, msg.TaskId, msg.Status, msg.Mode)
	})
}

// tasksCheckpoints prints the turn-level hidden Git checkpoints of a Task (issue #1980).
func tasksCheckpoints(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListTaskCheckpointsWithResponse(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("listing task checkpoints: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing task checkpoints", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, cp := range resp.JSON200.Data {
			e.printf("%d\t%s\t%s\t%s\t%s\t%s\n",
				cp.Id, cp.Phase, cp.Status, shortOID(cp.CommitOid), cp.DispatchId, cp.CreatedAt.Format(time.RFC3339))
		}
	})
}

// tasksRewind safely restores a repo-backed Task's worktree to a captured checkpoint (issue #1980).
func tasksRewind(ctx context.Context, e *env, fs *flag.FlagSet) error {
	cpID, err := strconv.ParseInt(fs.Arg(1), 10, 64)
	if err != nil || cpID < 1 {
		return fmt.Errorf("%w: checkpoint_id must be a positive integer", ErrUsage)
	}

	resp, err := e.api.RewindTaskWithResponse(ctx, fs.Arg(0), openapi.RewindTaskRequest{CheckpointId: cpID})
	if err != nil {
		return fmt.Errorf("rewinding the task: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("rewinding the task", resp.StatusCode(), resp.JSONDefault)
	}

	res := resp.JSON200

	return e.print(fs, res, func() {
		line := fmt.Sprintf("rewound task %s to checkpoint #%d (%s, %s); undo checkpoint #%d saved",
			res.TaskId, res.TargetCheckpoint.Id, res.TargetCheckpoint.Phase,
			shortOID(res.TargetCheckpoint.CommitOid), res.UndoCheckpoint.Id)
		if res.AlreadyPushed {
			line += " (commits were already pushed; HEAD is unchanged, no force-push needed)"
		}
		e.printf("%s\n", line)
	})
}

func shortOID(oid string) string {
	if len(oid) > 8 {
		return oid[:8]
	}

	return oid
}

// tasksList prints the board: GET /tasks.
func tasksList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	params := &openapi.ListTasksParams{}

	if d, _ := time.ParseDuration(str(fs, "since")); d > 0 {
		since := time.Now().Add(-d)
		params.Since = &since
	}

	if n := number(fs, "limit"); n > 0 {
		params.Limit = &n
	}

	resp, err := e.api.ListTasksWithResponse(ctx, params)
	if err != nil {
		return fmt.Errorf("listing tasks: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing tasks", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, t := range resp.JSON200.Data {
			e.printf("%s\t%s\t%s\t%s\n", t.Id, taskState(t.Status, t.BlockedReason), t.RunId, taskLine(t))
		}
	})
}

// taskLine is what a card says of a Task: what its worker does now, else its result, else its spec, with its pull
// request state when known.
func taskLine(t openapi.TaskDetail) string {
	var line string

	if d := t.LatestDispatch; d != nil {
		if t.Status == openapi.TaskStatusRunning && val(d.Activity) != "" {
			line = firstLine(val(d.Activity))
		} else if d.Result != nil {
			line = firstLine(d.Result.Summary)
			for _, ev := range d.Result.Evidence {
				line += "  " + ev.Ref
			}
		}
	}

	if line == "" {
		line = firstLine(t.Spec)
	}

	if t.PullRequest != nil {
		line += "  " + pullRequestLine(*t.PullRequest)
	}

	return line
}

// pullRequestLine formats a Task's pull request state for CLI output (issue #1887):
// e.g. "PR #78 (open, checks failing, changes requested)" or "PR #78 (merged)".
func pullRequestLine(pr openapi.PullRequestState) string {
	label := "PR"
	if n := val(pr.Number); n > 0 {
		label = fmt.Sprintf("PR #%d", n)
	}

	parts := []string{string(pr.Status)}
	if pr.Status == openapi.PullRequestStatusOpen || pr.Status == openapi.PullRequestStatusDraft {
		if pr.Checks != "" && pr.Checks != openapi.PullRequestChecksNone {
			parts = append(parts, "checks "+string(pr.Checks))
		}

		if rd := val(pr.ReviewDecision); rd != "" {
			parts = append(parts, strings.ReplaceAll(string(rd), "_", " "))
		}
	}

	return fmt.Sprintf("%s (%s)", label, strings.Join(parts, ", "))
}

// followWait is how long one request waits for the next item of a transcript,
// in seconds. It is short because the wait does not end when the worker does:
// the end is seen at the next round.
const followWait = 5

// tasksTranscript prints the transcript of a Task's latest Dispatch, a line an
// item, and with --follow keeps going until the worker has ended and nothing
// more comes. With --json it prints one item a line.
func tasksTranscript(ctx context.Context, e *env, fs *flag.FlagSet) error {
	t, err := getTask(ctx, e, fs.Arg(0))
	if err != nil {
		return err
	}

	if t.LatestDispatch == nil {
		return fmt.Errorf("task %s has not started: it has no transcript yet", t.Id)
	}

	id := t.LatestDispatch.Id
	after, _ := strconv.ParseInt(str(fs, "after"), 10, 64)
	follow := boolean(fs, "follow")

	for {
		params := &openapi.ListDispatchItemsParams{After: &after}

		ended := !follow
		if follow {
			// Read the status before the items: an empty page after a settled Dispatch is then the end.
			now, err := getTask(ctx, e, t.Id)
			if err != nil {
				return err
			}

			ended = now.LatestDispatch == nil || now.LatestDispatch.Id != id || now.LatestDispatch.SettledAt != nil
			if !ended {
				wait := followWait
				params.Wait = &wait
			}
		}

		resp, err := e.api.ListDispatchItemsWithResponse(ctx, id, params)
		if err != nil {
			return fmt.Errorf("reading the transcript: %w", err)
		}

		if resp.JSON200 == nil {
			return apiError("reading the transcript", resp.StatusCode(), resp.JSONDefault)
		}

		for _, it := range resp.JSON200.Data {
			after = it.Seq

			if err := e.print(fs, it, func() { e.printf("%s\n", itemLine(it)) }); err != nil {
				return err
			}
		}

		if resp.JSON200.HasMore {
			continue
		}

		if ended && len(resp.JSON200.Data) == 0 || !follow {
			return nil
		}
	}
}

// plain makes text from a worker safe to print on a terminal: a control
// character other than a newline or a tab is shown as its escape (`\x1b`), so
// a worker's output cannot move the cursor, recolour or rewrite what the
// owner reads. So are the characters that are not seen but change what is
// read: format characters (the direction overrides, zero-width marks) and the
// Unicode line and paragraph separators. JSON output needs none of this: it
// escapes them itself.
func plain(s string) string {
	var b strings.Builder

	for _, r := range s {
		hidden := unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
		if r != '\n' && r != '\t' && hidden {
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))

			continue
		}

		b.WriteRune(r)
	}

	return b.String()
}

// itemHints are the inputs that say what a tool call is about, in the order tried.
var itemHints = []string{"command", "file_path", "path", "pattern", "url", "query", "description", "summary", "text"}

// itemLine is one item of a transcript in one line: what the worker said, the
// tool it called and on what, or the start of what the tool answered.
func itemLine(it openapi.TranscriptItem) string {
	switch it.Kind {
	case openapi.TranscriptItemKindToolCall:
		line := "> " + val(it.Tool)

		for _, key := range itemHints {
			if hint, ok := val(it.Input)[key].(string); ok && strings.TrimSpace(hint) != "" {
				return line + ": " + firstLine(hint)
			}
		}

		return line
	case openapi.TranscriptItemKindToolResult:
		line := "  = " + firstLine(val(it.Text))
		if val(it.Failed) {
			line += " [failed]"
		}

		return line
	case openapi.TranscriptItemKindReasoning:
		return "(thinking) " + firstLine(val(it.Text))
	case openapi.TranscriptItemKindNotice:
		return "! " + continued(val(it.Text))
	case openapi.TranscriptItemKindMessage:
		return continued(val(it.Text))
	default:
		return continued(val(it.Text))
	}
}

// continued marks every line of a text after its first, so a line a worker
// wrote inside a message cannot pass for an item of its own (a call, a result).
func continued(s string) string {
	return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n| ")
}

// usageLine says what a Task's or a Run's Dispatches used (issue #856): the gateway's requests, tokens and cost,
// and the tokens the runtimes reported of the Dispatches that did not go through the gateway.
func usageLine(u openapi.WorkUsage) string {
	parts := []string{fmt.Sprintf("%d dispatches", u.Dispatches)}

	if u.Requests > 0 {
		cost := fmt.Sprintf("$%.4f", float64(u.CostMicros)/1e6)
		if u.Unpriced > 0 {
			cost += fmt.Sprintf(" (%d requests without a price)", u.Unpriced)
		}

		parts = append(parts, fmt.Sprintf("gateway %d requests, in %d (cached %d) out %d (reasoning %d), API cost %s",
			u.Requests, u.PromptTokens, u.CachedTokens, u.CompletionTokens, u.ReasoningTokens, cost))
	}

	if r := u.Reported; r.Input+r.Output+r.CacheRead+r.CacheWrite > 0 {
		out := fmt.Sprintf("out %d", r.Output)
		if r.Reasoning != nil && *r.Reasoning > 0 {
			out += fmt.Sprintf(" (reasoning %d)", *r.Reasoning)
		}

		parts = append(parts, fmt.Sprintf("reported by the runtime: in %d, cache read %d, cache write %d, %s, no cost",
			r.Input, r.CacheRead, r.CacheWrite, out))
	}

	return strings.Join(parts, "; ")
}

func tasksCommands() []command {
	return []command{
		{
			name: "tasks create", args: "<run_id>", min: 1, max: 1,
			summary: "add Tasks to a Run, from a file of {\"tasks\": [...]} or one Task from flags",
			flags: func(fs *flag.FlagSet) {
				fs.String("file", "", `a JSON file {"tasks": [...]}, or - for standard input`)
				fs.String("ref", "task", "the Task's name within this request")
				fs.String("profile", "", "the Task's profile (default implementer)")
				fs.String("spec", "", "the Task's spec")
				fs.String("spec-file", "", "read the spec from this file, or - for standard input")
				fs.String("depends-on", "", "comma-separated refs or Task ids it depends on")
				fs.String("kind", "", "broad (default), narrow or quick")
				fs.String("review-of", "", "id of the succeeded Task whose work this reviewer checks")
				fs.String("continues", "", "id of a Task whose branch and pull request this Task continues")
				fs.String("start-from", "", "branch the worktree starts from instead of the Run's base")
				fs.String("pr-base", "", "with --start-from: start_from (default, stacked) or run_base")
				fs.String("runtime", "", "runtime, instead of the profile's")
				fs.String("model", "", "model as <provider>/<model>, such as opencode-go/deepseek-v4-pro, instead of "+
					"the profile's")
				fs.String("effort", "", "effort, instead of the profile's")
				fs.String("key", "", "idempotency key; repeat a create whose result was lost with the same key")
				jsonFlag(fs)
			},
			run: tasksCreate,
		},
		{
			name: "tasks list", summary: "the Tasks in flight, as the board shows them: every open Run's, and those just ended",
			flags: func(fs *flag.FlagSet) {
				fs.Duration("since", 0, "how far back ended Tasks of other Runs go (default 24h)")
				fs.Int("limit", 0, "how many (default 200)")
				jsonFlag(fs)
			},
			run: tasksList,
		},
		{
			name: "tasks show", args: "<task_id>", min: 1, max: 1, summary: "a Task with its latest Dispatch and result",
			flags: jsonFlag, run: tasksShow,
		},
		{
			name: "tasks transcript", args: "<task_id>", min: 1, max: 1,
			summary: "what the Task's worker said and did in its latest attempt",
			flags: func(fs *flag.FlagSet) {
				fs.Int64("after", 0, "only the items after this seq")
				fs.Bool("follow", false, "keep printing items as the worker goes on, until it ends")
				jsonFlag(fs)
			},
			run: tasksTranscript,
		},
		{
			name: "tasks cancel", args: "<task_id>", min: 1, max: 1,
			summary: "cancel a Task; a running worker is stopped first", flags: jsonFlag, run: tasksCancel,
		},
		{
			name: "tasks end-stop", args: "<task_id>", min: 1, max: 1,
			summary: "end, as canceled, a Task whose worker's stop could not be confirmed; never retried (owner)",
			flags:   jsonFlag, run: tasksEndStop,
		},
		{
			name: "tasks reopen", args: "<task_id>", min: 1, max: 1,
			summary: "give a failed Task, or one waiting for a login, a new start", flags: jsonFlag, run: tasksReopen,
		},
		{
			name: "tasks follow-up", args: "<task_id> [note]", min: 1, max: -1,
			summary: "ask more of a succeeded Task's worker; it continues its own conversation, branch and pull request",
			flags: func(fs *flag.FlagSet) {
				fs.String("note-file", "", "read the note from this file, or - for standard input")
				jsonFlag(fs)
			},
			run: tasksFollowUp,
		},
		{
			name: "tasks send", args: "<task_id> [message]", min: 1, max: -1,
			summary: "send a message to a Task's worker: steer it live while running or queue a follow-up",
			flags: func(fs *flag.FlagSet) {
				fs.String("mode", "", "auto (default), steer, follow_up or restart")
				fs.String("message-file", "", "read the message from this file, or - for standard input")
				fs.String("client-msg-id", "", "idempotency id; repeating a send with the same id returns the existing message")
				jsonFlag(fs)
			},
			run: tasksSend,
		},
		{
			name: "tasks checkpoints", args: "<task_id>", min: 1, max: 1,
			summary: "list turn-level hidden Git checkpoints captured for a Task",
			flags:   jsonFlag,
			run:     tasksCheckpoints,
		},
		{
			name: "tasks rewind", args: "<task_id> <checkpoint_id>", min: 2, max: 2,
			summary: "safely rewind a Task's worktree to a captured checkpoint without rewriting HEAD",
			flags:   jsonFlag,
			run:     tasksRewind,
		},
	}
}
