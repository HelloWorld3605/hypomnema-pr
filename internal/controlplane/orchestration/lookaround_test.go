package orchestration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Look around (issue #1811): the setting and its defaults, the looks' failures in a row, the facts the control
// plane reads, and the suggestions written to the Inbox.

func TestLookAroundIsOnForTheMainBotAndOffForTheOthers(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	other, err := w.s.PutBot(ctx, Bot{Name: "vmap"})
	require.NoError(t, err)

	main, err := w.s.LookAround(ctx, DefaultBotID)
	require.NoError(t, err)
	assert.Equal(t, LookAround{Bot: DefaultBotID, On: true, Every: LookEvery4h}, main)

	off, err := w.s.LookAround(ctx, other.ID)
	require.NoError(t, err)
	assert.Equal(t, LookAround{Bot: other.ID, Every: LookEvery4h}, off)

	all, err := w.s.LookArounds(ctx)
	require.NoError(t, err)

	on := map[string]bool{}
	for _, l := range all {
		on[l.Bot] = l.On
	}

	assert.Equal(t, map[string]bool{DefaultBotID: true, other.ID: false}, on)

	_, err = w.s.LookAround(ctx, "bot_missing")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestTheOwnerChangesALookAroundPartByPart(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	other, err := w.s.PutBot(ctx, Bot{Name: "vmap"})
	require.NoError(t, err)

	on, every, focus, zone := true, LookEvery2h, "  open pull requests  ", "Asia/Ho_Chi_Minh"
	got, err := w.s.SetLookAround(ctx, other.ID, LookAroundChange{On: &on, Every: &every})
	require.NoError(t, err)
	assert.True(t, got.On)
	assert.True(t, got.Stored)
	assert.Equal(t, LookEvery2h, got.Every)
	assert.Equal(t, w.clock.now, got.Since, "turning it on stamps when, so a slot from before is never caught up")

	w.advance(time.Hour)
	got, err = w.s.SetLookAround(ctx, other.ID, LookAroundChange{Focus: &focus, Zone: &zone})
	require.NoError(t, err)
	assert.Equal(t, "open pull requests", got.Focus)
	assert.Equal(t, zone, got.Zone)
	assert.Equal(t, LookEvery2h, got.Every, "a part not named keeps what it was")
	assert.Equal(t, w.clock.now.Add(-time.Hour), got.Since, "a change that keeps it on keeps since")

	for name, c := range map[string]LookAroundChange{
		"every 3 hours":  {Every: new(3)},
		"a long focus":   {Focus: new(strings.Repeat("x", LookFocusMax+1))},
		"no such zone":   {Zone: new("Mars/Olympus")},
		"a path as zone": {Zone: new("../../etc/passwd")},
	} {
		_, err := w.s.SetLookAround(ctx, other.ID, c)
		require.ErrorIs(t, err, ErrInvalid, name)
	}

	main, err := w.s.SetLookAround(ctx, DefaultBotID, LookAroundChange{Focus: &focus})
	require.NoError(t, err)
	assert.True(t, main.On)
	assert.True(t, main.Since.IsZero(), "the main Bot's default was on all along: its slots before stay owed")
}

func (w *world) look(bot string) LookRun {
	w.t.Helper()

	run, err := w.s.StartLook(w.t.Context(), bot, time.Time{}, LookByHand)
	require.NoError(w.t, err)

	return run
}

func (w *world) endLook(run LookRun, end LookEnd) LookEnded {
	w.t.Helper()

	ended, err := w.s.EndLook(w.t.Context(), run.ID, end)
	require.NoError(w.t, err)

	return ended
}

func TestRepeatedFailuresTellTheOwnerOnceThenTurnTheLookOff(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	failed := LookEnd{State: LookFailed, Error: "the gateway serves no model of the explorer's chain"}

	first := w.endLook(w.look(DefaultBotID), failed)
	assert.Equal(t, LookEnded{Run: first.Run, Failures: 1}, first)

	// A held look and one a restart cut are neither failures nor successes: the streak goes on past them.
	w.endLook(w.look(DefaultBotID), LookEnd{State: LookHeld, HeldUntil: w.clock.now.Add(time.Hour)})
	w.endLook(w.look(DefaultBotID), LookEnd{State: LookFailed, Interrupted: true, Error: "restarted"})

	second := w.endLook(w.look(DefaultBotID), failed)
	assert.Equal(t, 2, second.Failures)
	assert.True(t, second.Alert, "the owner is told at the second failure in a row")

	for n := 3; n < LookStopAfter; n++ {
		got := w.endLook(w.look(DefaultBotID), failed)
		assert.Equal(t, n, got.Failures)
		assert.False(t, got.Alert, "once a streak")
		assert.False(t, got.Stopped)
	}

	last := w.endLook(w.look(DefaultBotID), failed)
	assert.Equal(t, LookStopAfter, last.Failures)
	assert.True(t, last.Stopped)

	setting, err := w.s.LookAround(ctx, DefaultBotID)
	require.NoError(t, err)
	assert.False(t, setting.On)
	assert.Contains(t, setting.StoppedReason, "failed 10 times in a row")

	on := true
	setting, err = w.s.SetLookAround(ctx, DefaultBotID, LookAroundChange{On: &on})
	require.NoError(t, err)
	assert.True(t, setting.On)
	assert.Empty(t, setting.StoppedReason, "switching it on again clears why it stopped")

	// A success ends the streak.
	w.endLook(w.look(DefaultBotID), LookEnd{State: LookSucceeded})
	assert.Equal(t, 1, w.endLook(w.look(DefaultBotID), failed).Failures)
}

func TestALookRunsOnceAtATimeAndEndsOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	run := w.look(DefaultBotID)
	_, err := w.s.StartLook(ctx, DefaultBotID, time.Time{}, LookByHand)
	require.ErrorIs(t, err, ErrConflict)

	running, err := w.s.RunningLooks(ctx)
	require.NoError(t, err)
	assert.Equal(t, []LookRun{run}, running)

	w.endLook(run, LookEnd{State: LookSucceeded, Facts: 3, Suggested: 2, Model: "claude-subscription/x"})
	_, err = w.s.EndLook(ctx, run.ID, LookEnd{State: LookSucceeded})
	require.ErrorIs(t, err, ErrConflict)

	_, err = w.s.EndLook(ctx, run.ID, LookEnd{State: LookHeld})
	require.ErrorIs(t, err, ErrInvalid, "a held look says until when")

	runs, err := w.s.LookRuns(ctx, DefaultBotID, 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, LookSucceeded, runs[0].State)
	assert.Equal(t, 2, runs[0].Suggested)

	w.advance(lookRunsKeptFor + time.Minute)
	require.NoError(t, w.s.PruneLooks(ctx))
	runs, err = w.s.LookRuns(ctx, DefaultBotID, 10)
	require.NoError(t, err)
	assert.Empty(t, runs)
}

func factKinds(facts []LookFact) map[string]string {
	out := map[string]string{}
	for _, f := range facts {
		out[f.ID] = f.Kind
	}

	return out
}

func TestALookFindsWhatWaitsInTheControlPlanesOwnState(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	// A Run whose one Task succeeded, quiet for an hour: it waits on someone.
	idle := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "ship it"})[0]
	w.succeed(idle.ID, "done")

	// A Run whose Task asks the owner, and one whose Task runs and tells nothing.
	asking, err := w.s.CreateRun(ctx, NewRun{Objective: "ask the owner", CreatedBy: "owner"})
	require.NoError(t, err)
	w.run = asking
	askTask := w.tasks(NewTask{Ref: "q", Profile: "implementer", Spec: "ask"})[0]
	_, c := w.start(askTask.ID)
	question := w.ask(c, libraryChoice(AddressOwner))

	stalledRun, err := w.s.CreateRun(ctx, NewRun{Objective: "stall", CreatedBy: "owner"})
	require.NoError(t, err)
	w.run = stalledRun
	stalled := w.tasks(NewTask{Ref: "s", Profile: "implementer", Spec: "stall"})[0]
	w.start(stalled.ID)

	facts, err := w.s.LookFacts(ctx)
	require.NoError(t, err)
	assert.Empty(t, facts, "nothing has waited long enough yet")

	w.advance(LookQuestionAfter)

	facts, err = w.s.LookFacts(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"run:" + newRunID(t, w, idle): FactRunIdle,
		"question:" + question:        FactQuestion,
		"task:" + stalled.ID:          FactTaskStalled,
	}, factKinds(facts), "the asking Task waits on its question, which is its fact, not a stall")

	for _, f := range facts {
		assert.True(t, f.Of(DefaultBotID), "the main Bot reads every fact")
		assert.False(t, f.Of("bot_other"), "another Bot reads only its own")
	}
}

func newRunID(t *testing.T, w *world, task Task) string {
	t.Helper()

	return w.task(task.ID).RunID
}

func TestALookReadsAPullRequestThatWaits(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	ctx := t.Context()

	followed, err := w.s.PullRequestsToFollow(ctx, true)
	require.NoError(t, err)
	require.NotEmpty(t, followed)

	f := followed[0]
	f.Request = githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}

	kindOf := func(st githost.RequestState) string {
		t.Helper()

		fact, waits, err := w.s.LookPullRequestFact(ctx, f, st)
		require.NoError(t, err)

		if !waits {
			return ""
		}

		assert.Equal(t, "https://github.com/kl3inIT/hypomnema/pull/1802", fact.Link)

		return fact.Kind
	}

	open := *p.state
	ended := w.clock.now.Add(-LookReviewAfter).Format(time.RFC3339)

	assert.Equal(t, FactConflict, kindOf(withState(open, func(s *githost.RequestState) { s.Conflict = true })))
	assert.Equal(t, FactChecksFailed, kindOf(withState(open, func(s *githost.RequestState) {
		s.Failing = []string{"Static"}
	})))
	assert.Empty(t, kindOf(withState(open, func(s *githost.RequestState) { s.Pending = []string{"Unit"} })),
		"its checks still run")
	assert.Empty(t, kindOf(withState(open, func(s *githost.RequestState) {
		s.Completed = w.clock.now.Add(-LookReviewAfter / 2).Format(time.RFC3339)
	})), "green for less than the wait: its review is starting")
	assert.Equal(t, FactReviewMissing, kindOf(withState(open, func(s *githost.RequestState) { s.Completed = ended })))
	assert.Empty(t, kindOf(githost.RequestState{Status: githost.RequestMerged}), "merged: nothing waits")

	// A reviewer Task that runs is the review: nothing waits while it goes.
	review := w.tasks(NewTask{Ref: "r", Profile: "reviewer", Spec: "Review pull request: " + f.URL})[0]
	assert.Empty(t, kindOf(withState(open, func(s *githost.RequestState) { s.Completed = ended })))

	_, err = w.db.ExecContext(ctx, `INSERT INTO review_verdicts (task_id, pull_request, head_sha, verdict, created_at)
		VALUES (?, ?, ?, 'incorrect', ?)`, review.ID, "https://github.com/kl3inIT/hypomnema/pull/1802", open.Head,
		w.clock.now.UnixMilli())
	require.NoError(t, err)
	_, err = w.db.ExecContext(ctx, `UPDATE tasks SET status = 'succeeded' WHERE id = ?`, review.ID)
	require.NoError(t, err)

	assert.Equal(t, FactReviewRejected, kindOf(withState(open, func(s *githost.RequestState) { s.Completed = ended })),
		"reviewed incorrect, and no Task fixes it")
}

func withState(st githost.RequestState, change func(*githost.RequestState)) githost.RequestState {
	change(&st)

	return st
}

func (w *world) suggest(bot, look string, replace bool, titles ...string) inboxstore.Suggested {
	w.t.Helper()

	sugs := make([]LookSuggestion, 0, len(titles))
	for _, title := range titles {
		sugs = append(sugs, LookSuggestion{Title: title, Notes: "why\n\nWhat the control plane found:\n- " + title})
	}

	got, err := w.s.PostLookSuggestions(w.t.Context(), bot, look, sugs, replace)
	require.NoError(w.t, err)

	return got
}

func TestALooksSuggestionsAreKeptNotAddedAgainAndCappedAtFive(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	inbox := w.s.Inbox()

	first := w.suggest(DefaultBotID, "lka_1", true, "Review PR #12", "Answer the question of task 4",
		"review   pr #12", "Merge PR 13", "Look at run 7", "Re-enable account work", "One too many")
	assert.Len(t, first.Added, 5, "at most five a look")
	assert.Equal(t, 2, first.Skipped, "a repeat in the same look, and one past the cap")

	item, err := inbox.Get(ctx, first.Added[0])
	require.NoError(t, err)
	assert.Equal(t, inboxstore.Proposed, item.State)
	assert.Equal(t, inboxstore.Source{Kind: inboxstore.FromLook, ID: "lka_1"}, item.Source)
	assert.Equal(t, inboxstore.Actor{Kind: inboxstore.Bot, ID: DefaultBotID}, item.CreatedBy)
	assert.Equal(t, inboxstore.Me, item.Assignee.Kind)

	// The owner drops one and accepts another; the next look repeats three of them in other spacing and case.
	drop := inboxstore.Change{Actor: inboxstore.Actor{Kind: inboxstore.Owner}, ID: first.Added[1], Revision: 1}
	_, err = inbox.Drop(ctx, drop, "not now", nil)
	require.NoError(t, err)

	accept := inboxstore.Change{Actor: inboxstore.Actor{Kind: inboxstore.Owner}, ID: first.Added[2], Revision: 1}
	_, err = inbox.Accept(ctx, accept)
	require.NoError(t, err)

	w.advance(4 * time.Hour)
	second := w.suggest(DefaultBotID, "lka_2", true, "REVIEW PR #12", "Answer the question of task 4", "Fix CI")
	assert.Equal(t, []string{first.Added[0]}, second.Kept, "still true: kept with its id and age")
	assert.Equal(t, 1, second.Skipped, "the owner dropped it: never again for 30 days")
	assert.Len(t, second.Added, 1)
	assert.ElementsMatch(t, []string{first.Added[3], first.Added[4]}, second.Closed,
		"the proposals not repeated close; the one the owner accepted is his and stays")

	listed, dropped, err := w.s.LookHistory(ctx, DefaultBotID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Review PR #12", "Merge PR 13", "Fix CI"}, listed)
	assert.Equal(t, []string{"Answer the question of task 4"}, dropped)

	// A failed look only adds: nothing closes.
	third := w.suggest(DefaultBotID, "lka_3", false, "Something new")
	assert.Empty(t, third.Closed)

	// Another Bot's looks are its own.
	other, err := w.s.PutBot(ctx, Bot{Name: "vmap"})
	require.NoError(t, err)
	assert.Len(t, w.suggest(other.ID, "lka_4", true, "Review PR #12").Added, 1)
}

func TestNothingWaitingClosesTheProposalsAndAddsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := w.suggest(DefaultBotID, "lka_1", true, "Review PR #12")
	none := w.suggest(DefaultBotID, "lka_2", true)
	assert.Empty(t, none.Added)
	assert.Equal(t, first.Added, none.Closed)

	items, err := w.s.Inbox().List(context.Background(), inboxstore.Filter{States: []string{inboxstore.Proposed}}, "", 0)
	require.NoError(t, err)
	assert.Empty(t, items.Items)
}

// Review of PR #1882, round 1, P1: a look's suggestions the owner left untouched for inboxstore.StaleAfter are
// hidden by the Inbox. They are no longer listed: the model is not told they are in his Inbox, they take no slot of
// the cap, and one still true is added again, in sight; the hidden one closes (Orca's OPEN_FOR_MS of 3 days,
// bot-look-around-state.ts:23,104-112: an open suggestion past its age is replaced).
func TestStaleLookSuggestionsAreNotListedAndALaterOneReachesTheOwner(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	first := w.suggest(DefaultBotID, "lka_1", true, "A", "B", "C", "D", "E")
	require.Len(t, first.Added, 5)

	w.advance(inboxstore.StaleAfter + time.Hour)

	listed, _, err := w.s.LookHistory(ctx, DefaultBotID)
	require.NoError(t, err)
	assert.Empty(t, listed, "the Inbox hides them: the model is not told they are still in it")

	second := w.suggest(DefaultBotID, "lka_2", true, "F", "A", "B", "C", "D")
	assert.Empty(t, second.Kept, "a hidden item is not kept")
	assert.Len(t, second.Added, 5, "the new waiting item and the four still true, each in sight")
	assert.ElementsMatch(t, first.Added, second.Closed, "the hidden ones close")

	page, err := w.s.Inbox().List(ctx, inboxstore.Filter{States: []string{inboxstore.Proposed}}, "", 0)
	require.NoError(t, err)

	titles := []string{}
	for _, item := range page.Items {
		titles = append(titles, item.Title)
	}

	assert.ElementsMatch(t, []string{"F", "A", "B", "C", "D"}, titles, "the owner sees what waits now")
}

// Review of PR #1882, round 1, P2: the owner turning a look on again starts its failures in a row from nothing,
// alert included.
func TestTurningALookOnAgainStartsItsFailuresFromNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	failed := LookEnd{State: LookFailed, Error: "the gateway serves no model of the explorer's chain"}

	for range LookStopAfter {
		w.endLook(w.look(DefaultBotID), failed)
	}

	setting, err := w.s.LookAround(t.Context(), DefaultBotID)
	require.NoError(t, err)
	require.False(t, setting.On, "stopped")

	w.advance(time.Minute)

	on := true
	_, err = w.s.SetLookAround(t.Context(), DefaultBotID, LookAroundChange{On: &on})
	require.NoError(t, err)

	w.advance(time.Minute)

	again := w.endLook(w.look(DefaultBotID), failed)
	assert.Equal(t, 1, again.Failures)
	assert.False(t, again.Stopped)

	second := w.endLook(w.look(DefaultBotID), failed)
	assert.Equal(t, 2, second.Failures)
	assert.True(t, second.Alert, "the owner is told of the new streak")
}

// Review of PR #1882, round 1, P2: issue #1811 Design 3 reports Runs with no Task running "and no review stall": a
// Run a review stall holds is the review stall's item, not an idle Run.
func TestARunHeldByAReviewStallIsNoIdleRun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	chat, err := w.s.CreateChat(t.Context(), "", "Review a PR")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(t.Context(), NewRun{Objective: "Review", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewPR + "\n\nReview the change."})[0]
	finishReview(w, review.ID, "**Verdict:** `incorrect`\nMergeable: MERGEABLE\nMerge state: BLOCKED\nChecks: FAILING\n"+
		"Findings: test regression", nil)

	w.advance(LookQuestionAfter)

	facts, err := w.s.LookFacts(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, factKinds(facts), "run:"+w.run.ID)
}
