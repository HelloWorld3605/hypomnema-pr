package orchestration

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The facts a look reads (issue #1811, Design 3): what waits on the owner, read from the control plane's own state,
// never asked of a model, so they are exact and cost nothing. Orca's look asks the model to find them with read-only
// commands (bot-look-around-prompt.ts:41-47) and lists its idle items from its own state
// (lookAroundIdleItemFacts, :20-28); here every check is the control plane's, and the model only groups, ranks and
// words them (lookaround package). How long each thing waits before it counts is this project's own choice
// (inference), from Orca's hour of grace (LOOK_RECENT_MS, bot-look-around-schedule.ts:16-17; the cleanup grace of
// autofinish.go) and the owner's report of 2026-12-03 on the issue.
const (
	// LookRunIdleAfter: an open Run whose Tasks all ended, quiet this long, waits on someone; autofinish.go closes
	// one that waits on nothing after autoFinishAfter.
	LookRunIdleAfter = time.Hour
	// LookReviewAfter: a green pull request with no verdict at its head, this long after its CI ended; the
	// control plane starts its review at once (reviewstart.go, issue #1801).
	LookReviewAfter = time.Hour
	// LookQuestionAfter: a question to the owner open this long.
	LookQuestionAfter = 4 * time.Hour
	// LookStalledAfter: a running Dispatch that told no progress this long, and an Inbox item in progress whose
	// chat said nothing this long.
	LookStalledAfter = 2 * time.Hour
	// LookAccountOffFor: an account taken out of use this long ago, still off.
	LookAccountOffFor = 24 * time.Hour
)

// The kinds of a fact.
const (
	FactRunIdle        = "run_idle"
	FactReviewMissing  = "pull_request_unreviewed"
	FactChecksFailed   = "pull_request_red"
	FactConflict       = "pull_request_conflict"
	FactReviewRejected = "pull_request_incorrect"
	FactQuestion       = "question_waiting"
	FactTaskStalled    = "task_stalled"
	FactItemIdle       = "item_idle"
	FactAccountOff     = "account_off"
)

// LookFact is one thing that waits on the owner.
type LookFact struct {
	// ID names it, stable from one look to the next: the kind and what it is about.
	ID   string
	Kind string
	// Bot is the Bot whose work it is: the Run's Bot, the item's; empty for the owner's own (his accounts, a Run of
	// no Bot), which the main Bot's look reads.
	Bot string
	// Text says what waits, with its ids and how long; Link is its pull request, when it has one.
	Text string
	Link string
	// Since is when it began to wait.
	Since time.Time
}

// Of says whether the fact is the Bot's to look at: the main Bot reads every fact, another Bot only its own.
func (f LookFact) Of(bot string) bool { return bot == DefaultBotID || f.Bot == bot }

func age(now int64, since int64) string {
	d := time.Duration(now-since) * time.Millisecond
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}

	if d < 48*time.Hour {
		return fmt.Sprintf("%d h", int(d.Hours()))
	}

	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

func lookLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")

	return truncateRunes(s, n)
}

// LookFacts reads what waits now in the control plane's own state: open Runs with nothing going, questions to the
// owner, stalled Dispatches, Inbox items in progress with nothing going, and accounts taken out of use. The pull
// requests, read at their host, are LookPullRequestFact's.
func (s *Service) LookFacts(ctx context.Context) ([]LookFact, error) {
	q := s.read()
	now := s.clock.Now().UnixMilli()
	botOfRun := runBots(ctx, q)

	var facts []LookFact

	runs, err := s.lookIdleRuns(ctx, q, now, botOfRun)
	if err != nil {
		return nil, err
	}

	facts = append(facts, runs...)

	questions, err := q.LookOwnerQuestions(ctx, now-LookQuestionAfter.Milliseconds())
	if err != nil {
		return nil, fmt.Errorf("reading the questions to the owner: %w", err)
	}

	for _, r := range questions {
		facts = append(facts, LookFact{
			ID: "question:" + r.ID, Kind: FactQuestion, Bot: botOfRun(r.RunID), Since: time.UnixMilli(r.CreatedAt).UTC(),
			Text: fmt.Sprintf("Question %s of task %s (run %s) has waited for the owner's answer for %s: %q", r.ID,
				r.TaskID, r.RunID, age(now, r.CreatedAt), lookLine(r.Text, 300)),
		})
	}

	stalled, err := q.LookStalledDispatches(ctx, nullInt64(now-LookStalledAfter.Milliseconds()))
	if err != nil {
		return nil, fmt.Errorf("reading the stalled dispatches: %w", err)
	}

	for _, r := range stalled {
		facts = append(facts, LookFact{
			ID: "task:" + r.TaskID, Kind: FactTaskStalled, Bot: botOfRun(r.RunID),
			Since: time.UnixMilli(r.LastProgress).UTC(),
			Text: fmt.Sprintf("Task %s (run %s) runs, but its dispatch %s has told no progress for %s.", r.TaskID,
				r.RunID, r.ID, age(now, r.LastProgress)),
		})
	}

	items, err := q.LookDoingTodos(ctx, nullInt64(now-LookStalledAfter.Milliseconds()))
	if err != nil {
		return nil, fmt.Errorf("reading the inbox items in progress: %w", err)
	}

	for _, r := range items {
		if f, ok := idleItem(now, r); ok {
			facts = append(facts, f)
		}
	}

	accounts, err := q.LookAccountsOff(ctx, nullInt64(now-LookAccountOffFor.Milliseconds()))
	if err != nil {
		return nil, fmt.Errorf("reading the accounts taken out of use: %w", err)
	}

	for _, r := range accounts {
		facts = append(facts, LookFact{
			ID: "account:" + r.ID, Kind: FactAccountOff, Since: time.UnixMilli(r.OffAt).UTC(),
			Text: fmt.Sprintf("The %s account %q (%s) has been out of use for %s: %s %s", r.Runtime, r.Label, r.ID,
				age(now, r.OffAt), r.OffCode, lookLine(r.OffReason, 200)),
		})
	}

	return facts, nil
}

func nullInt64(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: true} }

// idleItem is an Inbox item in progress with nothing going: its Run ended, or its chat said nothing for
// LookStalledAfter (Orca's "In progress with nothing running", bot-look-around-prompt.ts:20-28).
func idleItem(now int64, r store.LookDoingTodosRow) (LookFact, bool) {
	var why string

	switch r.WorkKind {
	case "run":
		if r.RunStatus == string(RunOpen) {
			return LookFact{}, false
		}

		why = fmt.Sprintf("its run %s is %s", r.WorkID, cmpOr(r.RunStatus, "gone"))
	case "chat":
		last := max(r.LastMessageAt, r.WorkStartedAt)
		if now-last < LookStalledAfter.Milliseconds() {
			return LookFact{}, false
		}

		why = fmt.Sprintf("its chat %s has said nothing for %s", r.WorkID, age(now, last))
	default:
		return LookFact{}, false
	}

	return LookFact{
		ID: "item:" + r.ID, Kind: FactItemIdle, Bot: r.WorkBot, Since: time.UnixMilli(r.WorkStartedAt).UTC(),
		Text: fmt.Sprintf("Inbox item %s %q is in progress with bot %s since %s ago, but %s.", r.ID,
			lookLine(r.Title, 120), r.WorkBot, age(now, r.WorkStartedAt), why),
	}, true
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}

	return s
}

// runBots returns what tells the Bot of a Run: its own, else its chat's; empty for a Run of no Bot, or one that
// cannot be read.
func runBots(ctx context.Context, q *store.Queries) func(runID string) string {
	known := map[string]string{}

	return func(runID string) string {
		if bot, ok := known[runID]; ok {
			return bot
		}

		bot := ""

		if run, err := q.GetRun(ctx, runID); err == nil {
			bot = run.BotID.String
			if bot == "" && run.ChatID.String != "" {
				if chat, err := q.GetChat(ctx, run.ChatID.String); err == nil {
					bot = chat.BotID
				}
			}
		}

		known[runID] = bot

		return bot
	}
}

// lookIdleRuns are the open Runs whose Tasks have all ended, that no review stall holds, and that had no event for
// LookRunIdleAfter: what they wait for is someone (an open pull request, a question), else autofinish.go finished
// them.
func (s *Service) lookIdleRuns(ctx context.Context, q *store.Queries, now int64, botOfRun func(string) string,
) ([]LookFact, error) {
	ids, err := q.ListOpenRunIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the open runs: %w", err)
	}

	var facts []LookFact

	for _, id := range ids {
		last, err := q.LastEventAtOfRun(ctx, nullString(id))
		if err != nil {
			return nil, fmt.Errorf("reading the last event of run %s: %w", id, err)
		}

		if now-last < LookRunIdleAfter.Milliseconds() {
			continue
		}

		tasks, err := q.ListTasksByRun(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("listing the tasks of run %s: %w", id, err)
		}

		if live := liveTasks(tasks); live > 0 {
			continue
		}

		// A Run a review stall holds is the review stall's Inbox item, not an idle Run (issue #1811 Design 3, as
		// autofinish.go's runSettled keeps such a Run open).
		stall, err := activeReviewStall(ctx, q, id)
		if err != nil {
			return nil, err
		}

		if stall != nil {
			continue
		}

		run, err := q.GetRun(ctx, id)
		if err != nil {
			return nil, notFound(err, "run", id)
		}

		facts = append(facts, LookFact{
			ID: "run:" + id, Kind: FactRunIdle, Bot: botOfRun(id), Since: time.UnixMilli(last).UTC(),
			Text: fmt.Sprintf("Run %s %q is open, all its %d tasks ended, and nothing happened in it for %s.", id,
				lookLine(run.Objective, 120), len(tasks), age(now, last)),
		})
	}

	return facts, nil
}

func liveTasks(tasks []store.Task) int {
	n := 0

	for _, t := range tasks {
		if !TaskStatus(t.Status).terminal() {
			n++
		}
	}

	return n
}

// LookPullRequestFact says what waits on a followed pull request (PullRequestsToFollow), as its host read it: a
// conflict or failed checks, a verdict incorrect at its head, or a green head with no verdict LookReviewAfter after
// its CI ended; in each case only while no Task of its Run is going, since one going is the fix or the review.
// waits is false when nothing waits.
func (s *Service) LookPullRequestFact(ctx context.Context, f FollowedRequest, st githost.RequestState,
) (fact LookFact, waits bool, err error) {
	if f.URL == "" {
		f.URL = requestURL(f.Kind, f.Request)
	}

	if st.Status != githost.RequestOpen || f.URL == "" {
		return LookFact{}, false, nil
	}

	q := s.read()
	now := s.clock.Now().UnixMilli()

	tasks, err := q.ListTasksByRun(ctx, f.RunID)
	if err != nil {
		return LookFact{}, false, fmt.Errorf("listing the tasks of run %s: %w", f.RunID, err)
	}

	if liveTasks(tasks) > 0 {
		return LookFact{}, false, nil
	}

	head := strings.ToLower(st.Head)
	fact = LookFact{
		ID: "pull_request:" + strings.ToLower(f.URL), Bot: runBots(ctx, q)(f.RunID), Link: f.URL,
		Since: time.UnixMilli(now).UTC(),
	}
	where := fmt.Sprintf("Pull request %s (run %s, head %s)", f.URL, f.RunID, short(head))

	switch {
	case st.Conflict:
		fact.Kind, fact.Text = FactConflict, where+" conflicts with its base, and no task of its run is going."

		return fact, true, nil
	case len(st.Failing) > 0 || len(st.Failed) > 0:
		failing := st.Failing
		if len(failing) == 0 {
			failing = st.Failed
		}

		fact.Kind = FactChecksFailed
		fact.Text = fmt.Sprintf("%s has failed checks (%s), and no task of its run is going.", where,
			lookLine(strings.Join(failing, ", "), 200))

		return fact, true, nil
	}

	verdicts, err := q.ListReviewVerdicts(ctx, f.URL)
	if err != nil {
		return LookFact{}, false, fmt.Errorf("reading the verdicts of %s: %w", f.URL, err)
	}

	for _, v := range verdicts {
		if head == "" || !sameCommit(strings.ToLower(v.HeadSha), head) {
			continue
		}

		if v.Verdict != "incorrect" {
			return LookFact{}, false, nil
		}

		fact.Kind, fact.Since = FactReviewRejected, time.UnixMilli(v.CreatedAt).UTC()
		fact.Text = fmt.Sprintf("%s was reviewed incorrect by task %s %s ago, and no task of its run is fixing it.",
			where, v.TaskID, age(now, v.CreatedAt))

		return fact, true, nil
	}

	if len(st.Pending) > 0 || st.Completed == "" {
		return LookFact{}, false, nil
	}

	// A time GitHub did not write as RFC 3339 says nothing of how long it has been green: no fact.
	if ended, perr := time.Parse(time.RFC3339, st.Completed); perr == nil &&
		now-ended.UnixMilli() >= LookReviewAfter.Milliseconds() {
		fact.Kind, fact.Since = FactReviewMissing, ended.UTC()
		fact.Text = fmt.Sprintf("%s is green since %s ago, with no review verdict at its head and no task of its "+
			"run going.", where, age(now, ended.UnixMilli()))

		return fact, true, nil
	}

	return LookFact{}, false, nil
}
