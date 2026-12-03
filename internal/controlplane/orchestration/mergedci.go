package orchestration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The CI on a base branch after a Task's pull request merged into it (issue #1780). A run of CI on a push to main
// names no pull request, so the wait for a pull request's checks never hears of it; a coordinator that merged a
// pull request, or saw it merge, and waits for main's CI before its next step was never woken. What a Run waits for
// is what the control plane already keeps: the pull_request escalation that says a Task's pull request merged, with
// the commit its merge made and the branch it merged into, while the Run is open, as OpenClaw's CI waiter pins the
// exact commit it waits on (skills/github/SKILL.md:137). A later commit of that branch that contains the merge
// commit counts as well (owner, 2026-12-03, in the issue), since CI on a busy main may reach the next commit first.
// The coordinator is woken once, with an escalation of kind merged_ci on the Task, when every check and workflow run
// of the commit has ended, as OpenClaw's waiter exits once for all of a commit's checks (SKILL.md:139-171) and
// Hermes's CI watcher notifies once, when it exits (website/docs/user-guide/features/goals.md:177). The wait ends
// with that wake-up or when the Run is no longer open.

// MergedCIWait is a merged pull request whose CI on its base an open Run waits for: the Run's repository, its Task,
// the pull request, the branch it merged into and the commit its merge made there, in lower case.
type MergedCIWait struct {
	Repo        githost.Repo
	RunID       string
	TaskID      string
	DispatchID  string
	PullRequest string
	Base        string
	MergeCommit string
}

// MergedCI is what CI said of a commit of the base that is, or contains, a waited merge commit, once it ended: what
// failed, and what was canceled beside what passed or failed.
type MergedCI struct {
	Commit     string
	Conclusion string
	Failing    []string
	Canceled   []string
	Runs       []githost.WorkflowRun
}

// The conclusions of a commit's CI.
const (
	MergedCIPassed = "passed"
	MergedCIFailed = "failed"
)

// MergedCIWaits lists the merged pull requests of the open Runs of repo whose CI on their base no wake-up has told
// yet, oldest first.
func (s *Service) MergedCIWaits(ctx context.Context, repo githost.Repo) ([]MergedCIWait, error) {
	rows, err := s.read().MergedCIWaits(ctx, store.MergedCIWaitsParams{
		RepoHost: nullString(repo.Host), Repo: repo.Path,
	})
	if err != nil {
		return nil, fmt.Errorf("listing the merged pull requests of %s that open runs wait on: %w", repo.Path, err)
	}

	waits := make([]store.OpenMergedCIWaitsRow, 0, len(rows))
	for _, r := range rows {
		waits = append(waits, store.OpenMergedCIWaitsRow(r))
	}

	return mergedCIWaits(waits), nil
}

// OpenMergedCIWaits lists MergedCIWaits of every repository.
func (s *Service) OpenMergedCIWaits(ctx context.Context) ([]MergedCIWait, error) {
	rows, err := s.read().OpenMergedCIWaits(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the merged pull requests that open runs wait on: %w", err)
	}

	return mergedCIWaits(rows), nil
}

func mergedCIWaits(rows []store.OpenMergedCIWaitsRow) []MergedCIWait {
	out := make([]MergedCIWait, 0, len(rows))

	for _, r := range rows {
		var p struct {
			PullRequest string `json:"pull_request"`
			Base        string `json:"base"`
			MergeCommit string `json:"merge_commit"`
		}

		if json.Unmarshal([]byte(r.Payload), &p) != nil || p.Base == "" || !r.Repo.Valid {
			continue
		}

		out = append(out, MergedCIWait{
			Repo:  githost.Repo{Host: r.RepoHost.String, Path: r.Repo.String},
			RunID: r.RunID.String, TaskID: r.TaskID.String, DispatchID: r.DispatchID.String,
			PullRequest: p.PullRequest, Base: p.Base, MergeCommit: strings.ToLower(p.MergeCommit),
		})
	}

	return out
}

// WakeMergedCI tells the coordinator of w's Run what CI said of a commit that is, or contains, w's merge commit: one
// merged_ci escalation on w's Task, which wakes the Run's chat. It writes nothing, and says false, when the Run is no
// longer open or its Task was told of that merge commit already, so a delivery GitHub sends again, or two that
// arrive together, wake it once.
func (s *Service) WakeMergedCI(ctx context.Context, w MergedCIWait, ci MergedCI) (bool, error) {
	woken := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		run, err := q.GetRun(ctx, w.RunID)
		if err != nil {
			return notFound(err, "run", w.RunID)
		}

		if RunStatus(run.Status) != RunOpen {
			return nil
		}

		told, err := q.MergedCIWakesOf(ctx, store.MergedCIWakesOfParams{
			TaskID: nullString(w.TaskID), MergeCommit: w.MergeCommit,
		})
		if err != nil {
			return fmt.Errorf("reading whether task %s was told of the CI after its merge: %w", w.TaskID, err)
		}

		if told > 0 {
			return nil
		}

		runs := make([]map[string]any, 0, len(ci.Runs))
		for _, r := range ci.Runs {
			runs = append(runs, map[string]any{"name": r.Name, "id": r.ID, "url": r.URL, "conclusion": r.Conclusion})
		}

		payload := map[string]any{
			"kind": string(EscalationMergedCI), "pull_request": w.PullRequest, "base": w.Base,
			"merge_commit": w.MergeCommit, "commit": strings.ToLower(ci.Commit), "conclusion": ci.Conclusion,
			"runs": runs, "reason": fmt.Sprintf("CI on %s %s at %s", w.Base, ci.Conclusion, short(ci.Commit)),
		}

		if len(ci.Failing) > 0 {
			payload["failing"] = ci.Failing
		}

		if len(ci.Canceled) > 0 {
			payload["canceled"] = ci.Canceled
		}

		woken = true

		return emit(ctx, q, now, event{
			kind: EventEscalation, run: w.RunID, task: w.TaskID, dispatch: w.DispatchID, payload: payload,
		})
	})
	if err != nil {
		return false, fmt.Errorf("telling run %s of the CI after its merge: %w", w.RunID, err)
	}

	return woken, nil
}

// mergedCIWakeText is what a merged_ci escalation tells the coordinator: how the CI ended, at which commit, for which
// merged pull request, and each workflow run with its id and page.
func mergedCIWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	var b strings.Builder

	commit, merge := str("commit"), str("merge_commit")

	fmt.Fprintf(&b, "CI on %s %s at %s", str("base"), str("conclusion"), short(commit))

	if commit != merge {
		fmt.Fprintf(&b, ", which contains %s", short(merge))
	}

	fmt.Fprintf(&b, ", the merge of pull request %s of task %s (run %s).", str("pull_request"), e.TaskID.String,
		e.RunID.String)

	for _, list := range []struct{ key, words string }{{"failing", "Failed"}, {"canceled", "Canceled"}} {
		if names, _ := p[list.key].([]any); len(names) > 0 {
			got := make([]string, 0, len(names))
			for _, f := range names {
				if name, ok := f.(string); ok {
					got = append(got, name)
				}
			}

			fmt.Fprintf(&b, " %s: %s.", list.words, strings.Join(got, ", "))
		}
	}

	if runs, _ := p["runs"].([]any); len(runs) > 0 {
		b.WriteString(" Workflow runs:")

		for i, r := range runs {
			run, _ := r.(map[string]any)
			name, _ := run["name"].(string)
			conclusion, _ := run["conclusion"].(string)
			url, _ := run["url"].(string)
			id, _ := run["id"].(float64)

			sep := ";"
			if i == 0 {
				sep = ""
			}

			fmt.Fprintf(&b, "%s %s %s (run %d, %s)", sep, name, strings.ToLower(conclusion), int64(id), url)
		}

		b.WriteString(".")
	}

	fmt.Fprintf(&b, " Go on with what waited for it, then finish the Run if nothing else is left: hypomnema runs "+
		"show %s --json", e.RunID.String)

	return b.String()
}
