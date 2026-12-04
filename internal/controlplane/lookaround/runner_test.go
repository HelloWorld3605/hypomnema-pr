package lookaround

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// A look's run (issue #1811), against a fake store and a fake gateway: no model is called and no message is sent.

const other = "bot_other"

// fakeStore keeps what a look reads and records what it writes.
type fakeStore struct {
	mu       sync.Mutex
	settings map[string]orchestration.LookAround
	runs     []orchestration.LookRun
	facts    []orchestration.LookFact
	followed []orchestration.FollowedRequest
	models   []string
	posted   []posted
	ended    map[string]orchestration.LookEnd
	// endWith is what EndLook says its end did, such as an alert.
	endWith orchestration.LookEnded
	// writes are the store's writes, by name: a look writes only its record and the Inbox.
	writes []string
	// now is the store's clock.
	now func() time.Time
}

type posted struct {
	bot, look string
	sugs      []orchestration.LookSuggestion
	replace   bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		settings: map[string]orchestration.LookAround{orchestration.DefaultBotID: on},
		models:   []string{"claude-subscription/claude-sonnet-5-5", "opencode-go/glm-5.3-flash"},
		ended:    map[string]orchestration.LookEnd{},
		now:      time.Now,
	}
}

func (f *fakeStore) GetBot(_ context.Context, id string) (orchestration.Bot, error) {
	return orchestration.Bot{ID: id, Name: "Hypo"}, nil
}

func (f *fakeStore) LookArounds(context.Context) ([]orchestration.LookAround, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := []orchestration.LookAround{}
	for _, s := range f.settings {
		out = append(out, s)
	}

	return out, nil
}

func (f *fakeStore) LookAround(_ context.Context, bot string) (orchestration.LookAround, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.settings[bot], nil
}

func (f *fakeStore) LookRunsSince(_ context.Context, bot string, since time.Time) ([]orchestration.LookRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []orchestration.LookRun

	for _, r := range f.runs {
		if r.Bot == bot && !r.StartedAt.Before(since) {
			out = append(out, r)
		}
	}

	return out, nil
}

func (f *fakeStore) StartLook(_ context.Context, bot string, slot time.Time, by string) (orchestration.LookRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, r := range f.runs {
		if r.Bot == bot && r.State == orchestration.LookRunning {
			return orchestration.LookRun{}, orchestration.ErrConflict
		}
	}

	run := orchestration.LookRun{
		ID: fmt.Sprintf("lka_%d", len(f.runs)+1), Bot: bot, Slot: slot, StartedBy: by,
		State: orchestration.LookRunning, StartedAt: f.now(),
	}
	f.runs = append(f.runs, run)
	f.writes = append(f.writes, "StartLook")

	return run, nil
}

func (f *fakeStore) EndLook(_ context.Context, id string, end orchestration.LookEnd) (orchestration.LookEnded, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.writes = append(f.writes, "EndLook")
	f.ended[id] = end

	for i, r := range f.runs {
		if r.ID == id {
			f.runs[i].State, f.runs[i].HeldUntil, f.runs[i].Interrupted = end.State, end.HeldUntil, end.Interrupted
		}
	}

	return f.endWith, nil
}

func (f *fakeStore) RunningLooks(context.Context) ([]orchestration.LookRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []orchestration.LookRun

	for _, r := range f.runs {
		if r.State == orchestration.LookRunning {
			out = append(out, r)
		}
	}

	return out, nil
}

func (f *fakeStore) PruneLooks(context.Context) error { return nil }

func (f *fakeStore) LookFacts(context.Context) ([]orchestration.LookFact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]orchestration.LookFact(nil), f.facts...), nil
}

func (f *fakeStore) PullRequestsToFollow(context.Context, bool) ([]orchestration.FollowedRequest, error) {
	return f.followed, nil
}

func (f *fakeStore) LookPullRequestFact(_ context.Context, r orchestration.FollowedRequest, st githost.RequestState,
) (orchestration.LookFact, bool, error) {
	return orchestration.LookFact{
		ID: "pull_request:" + r.URL, Kind: orchestration.FactConflict, Text: "conflicts", Link: r.URL,
	}, st.Conflict, nil
}

func (f *fakeStore) LookModels(context.Context) ([]string, error) { return f.models, nil }

func (f *fakeStore) LookHistory(context.Context, string) ([]string, []string, error) {
	return []string{"Review PR #12"}, []string{"Rename the bot"}, nil
}

func (f *fakeStore) PostLookSuggestions(_ context.Context, bot, look string, sugs []orchestration.LookSuggestion,
	replace bool,
) (inboxstore.Suggested, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.writes = append(f.writes, "PostLookSuggestions")
	f.posted = append(f.posted, posted{bot: bot, look: look, sugs: sugs, replace: replace})

	out := inboxstore.Suggested{}
	for i := range sugs {
		out.Added = append(out.Added, fmt.Sprintf("tdo_%d", i))
	}

	return out, nil
}

// fakeModels is the gateway: each model answers as answer says, and every request is kept.
type fakeModels struct {
	mu       sync.Mutex
	requests []map[string]any
	answer   func(ctx context.Context, model string) ([]byte, error)
}

func (m *fakeModels) CompleteWithOptionalSchema(ctx context.Context, key string, body []byte) ([]byte, error) {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}

	req["key"] = key

	m.mu.Lock()
	m.requests = append(m.requests, req)
	m.mu.Unlock()

	model, _ := req["model"].(string)

	return m.answer(ctx, model)
}

func (m *fakeModels) LookAroundKey(context.Context) (string, error) { return "gwk_look", nil }

func completion(t *testing.T, sugs ...suggestion) []byte {
	t.Helper()

	content, err := json.Marshal(map[string]any{"suggestions": sugs})
	require.NoError(t, err)

	out, err := json.Marshal(map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": string(content)}}},
	})
	require.NoError(t, err)

	return out
}

type told struct{ bot, title, text string }

type fakeOwner struct {
	mu   sync.Mutex
	told []told
}

func (o *fakeOwner) TellOwner(_ context.Context, bot, _, title, text string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.told = append(o.told, told{bot: bot, title: title, text: text})
}

type rig struct {
	store  *fakeStore
	models *fakeModels
	owner  *fakeOwner
	runner *Runner
}

func newRig(answer func(ctx context.Context, model string) ([]byte, error)) *rig {
	r := &rig{store: newFakeStore(), models: &fakeModels{answer: answer}, owner: &fakeOwner{}}
	r.runner = New(r.store, Config{
		Models: r.models, Keys: r.models, Owner: r.owner, Zone: hanoi,
		Read: func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
			return githost.Request{}, githost.RequestState{Status: githost.RequestOpen, Conflict: true}, nil
		},
	})

	return r
}

// lookNow looks by hand and waits for the look to end.
func (r *rig) lookNow(t *testing.T, bot string) orchestration.LookEnd {
	t.Helper()

	run, err := r.runner.LookNow(t.Context(), bot)
	require.NoError(t, err)
	r.runner.Wait()

	r.store.mu.Lock()
	defer r.store.mu.Unlock()

	return r.store.ended[run.ID]
}

var waiting = []orchestration.LookFact{
	{ID: "run:run_1", Kind: orchestration.FactRunIdle, Text: "Run run_1 is open with nothing going."},
	{ID: "question:qst_1", Kind: orchestration.FactQuestion, Text: "Question qst_1 waits for 5 h.", Bot: other},
}

func TestNothingWaitingAsksNoModelAndPostsNothing(t *testing.T) {
	t.Parallel()

	r := newRig(func(context.Context, string) ([]byte, error) { panic("no model is asked") })
	r.store.followed = nil

	end := r.lookNow(t, orchestration.DefaultBotID)
	assert.Equal(t, orchestration.LookEnd{State: orchestration.LookSucceeded}, end)
	assert.Empty(t, r.models.requests)
	require.Len(t, r.store.posted, 1, "the proposals no longer true are closed")
	assert.Empty(t, r.store.posted[0].sugs)
	assert.True(t, r.store.posted[0].replace)
}

func TestALookAsksTheExplorerChainWithNoToolAndWritesOnlyItsSuggestions(t *testing.T) {
	t.Parallel()

	r := newRig(func(_ context.Context, model string) ([]byte, error) {
		if model == "claude-subscription/claude-sonnet-5-5" {
			return nil, &modelgateway.CompletionError{Status: http.StatusBadGateway, Message: "upstream down"}
		}

		return completion(t,
			suggestion{Title: "Merge or close run_1", Why: "It waits.", Ask: "Finish run_1.", Facts: []string{"run:run_1"}},
			suggestion{Title: "Made up", Why: "?", Ask: "?", Facts: []string{"run:run_404"}},
			suggestion{Title: "Resolve the conflict", Why: "It cannot merge.", Ask: "Merge main into it.",
				Facts: []string{"pull_request:https://github.com/example/repo/pull/7"}},
		), nil
	})
	r.store.facts = waiting
	r.store.followed = []orchestration.FollowedRequest{{URL: "https://github.com/example/repo/pull/7"}}

	end := r.lookNow(t, orchestration.DefaultBotID)
	assert.Equal(t, orchestration.LookSucceeded, end.State, end.Error)
	assert.Equal(t, 3, end.Facts, "the main Bot reads every fact, its pull request's too")
	assert.Equal(t, "opencode-go/glm-5.3-flash", end.Model, "the next entry of the chain answered")
	assert.Equal(t, 2, end.Suggested)

	require.Len(t, r.models.requests, 2)

	for _, req := range r.models.requests {
		assert.NotContains(t, req, "tools", "the run has no tool")
		assert.NotContains(t, req, "tool_choice")
		assert.Equal(t, "gwk_look", req["key"], "recorded on the looks' own key")
	}

	var sent struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}

	raw, err := json.Marshal(r.models.requests[1])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &sent))
	require.Len(t, sent.Messages, 2)

	system := sent.Messages[0].Content
	assert.Contains(t, system, "You have no tools")
	assert.Contains(t, system, "Still listed in his Inbox (suggest again with the same title only if still true):\n"+
		"- Review PR #12")
	assert.Contains(t, system, "never suggest them again, in any wording:\n- Rename the bot")
	assert.Contains(t, system, "Look for: Anything waiting on the owner")
	assert.Contains(t, sent.Messages[1].Content, `"id":"question:qst_1"`)

	assert.Equal(t, []string{"StartLook", "PostLookSuggestions", "EndLook"}, r.store.writes,
		"a look writes its record and the Inbox, nothing else")

	require.Len(t, r.store.posted, 1)
	got := r.store.posted[0]
	assert.True(t, got.replace)
	require.Len(t, got.sugs, 2, "a suggestion naming no fact found is left out")
	assert.Equal(t, "Merge or close run_1", got.sugs[0].Title)
	assert.Equal(t, "It waits.\n\nStart it, and the bot is asked: Finish run_1.\n\nWhat the control plane found:\n"+
		"- Run run_1 is open with nothing going.", got.sugs[0].Notes, "the evidence is the control plane's words")
	assert.Contains(t, got.sugs[1].Notes, "- conflicts https://github.com/example/repo/pull/7")
}

func TestAnotherBotLooksOnlyAtItsOwnWork(t *testing.T) {
	t.Parallel()

	r := newRig(func(context.Context, string) ([]byte, error) {
		return completion(t, suggestion{Title: "Answer qst_1", Facts: []string{"question:qst_1", "run:run_1"}}), nil
	})
	r.store.facts = waiting
	r.store.settings[other] = withSince(on, time.Now())

	end := r.lookNow(t, other)
	assert.Equal(t, 1, end.Facts, "the main Bot's run is not its work; the unowned pull request neither")
	require.Len(t, r.store.posted, 1)
	assert.NotContains(t, r.store.posted[0].sugs[0].Notes, "run_1")
}

func TestAUsedUpLimitHoldsTheLookAndAnyOtherFailureFailsIt(t *testing.T) {
	t.Parallel()

	limited := newRig(func(context.Context, string) ([]byte, error) {
		return nil, &modelgateway.CompletionError{Status: http.StatusTooManyRequests, Message: "every account rests"}
	})
	limited.store.facts = waiting

	before := time.Now()
	end := limited.lookNow(t, orchestration.DefaultBotID)
	assert.Equal(t, orchestration.LookHeld, end.State)
	assert.WithinDuration(t, before.Add(HoldUnknown), end.HeldUntil, time.Minute)
	assert.Empty(t, limited.store.posted, "a held look posts nothing and closes nothing")

	broken := newRig(func(context.Context, string) ([]byte, error) {
		return []byte(`{"choices":[{"message":{"content":"no JSON here"}}]}`), nil
	})
	broken.store.facts = waiting

	end = broken.lookNow(t, orchestration.DefaultBotID)
	assert.Equal(t, orchestration.LookFailed, end.State)
	assert.Contains(t, end.Error, "not the suggestions asked for")
	assert.Empty(t, broken.store.posted)

	none := newRig(nil)
	none.store.facts = waiting
	none.store.models = nil
	assert.Contains(t, none.lookNow(t, orchestration.DefaultBotID).Error, "serves no model of the explorer's chain")
}

func TestALookStopsAtItsTimeLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := newRig(func(ctx context.Context, _ string) ([]byte, error) {
			<-ctx.Done()

			return nil, ctx.Err()
		})
		r.store.facts = waiting

		start := time.Now()
		end := r.lookNow(t, orchestration.DefaultBotID)
		assert.Equal(t, orchestration.LookFailed, end.State)
		assert.Equal(t, "stopped at its limit of 10m0s", end.Error)
		assert.Equal(t, Limit, time.Since(start))
	})
}

func TestTheOwnerIsToldOfFailuresInARowAndOfALookTurnedOff(t *testing.T) {
	t.Parallel()

	r := newRig(nil)
	r.store.facts = waiting
	r.store.models = nil

	r.store.endWith = orchestration.LookEnded{Failures: 2, Alert: true}
	r.lookNow(t, orchestration.DefaultBotID)

	r.store.endWith = orchestration.LookEnded{Failures: 3}
	r.lookNow(t, orchestration.DefaultBotID)

	r.store.endWith = orchestration.LookEnded{Failures: 10, Stopped: true}
	r.lookNow(t, orchestration.DefaultBotID)

	require.Len(t, r.owner.told, 2, "once a streak, and when it turns off")
	assert.Equal(t, "Look around keeps failing", r.owner.told[0].title)
	assert.Contains(t, r.owner.told[0].text, "Hypo failed 2 times in a row")
	assert.Equal(t, "Look around was turned off", r.owner.told[1].title)
	assert.Contains(t, r.owner.told[1].text, "hypomnema bots set Hypo --look-around on")
}

func TestARestartEndsTheLooksItCutAndTheTickStartsWhatIsDue(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := newRig(func(context.Context, string) ([]byte, error) { return completion(t), nil })
		r.store.runs = []orchestration.LookRun{{
			ID: "lka_cut", Bot: orchestration.DefaultBotID, State: orchestration.LookRunning, StartedAt: at(4, 12, 0),
		}}
		r.runner.cfg.Now = func() time.Time { return at(4, 12, 30) }
		r.store.now = r.runner.cfg.Now

		r.runner.Interrupted(t.Context())
		assert.Equal(t, orchestration.LookEnd{
			State: orchestration.LookFailed, Interrupted: true, Error: "the control plane restarted while it looked",
		}, r.store.ended["lka_cut"])

		r.runner.CatchUp(t.Context())
		r.runner.Wait()
		require.Len(t, r.store.runs, 2, "noon is owed")
		assert.True(t, r.store.runs[1].Slot.Equal(at(4, 12, 0)))
		assert.Equal(t, orchestration.LookBySchedule, r.store.runs[1].StartedBy)

		r.runner.Tick(t.Context())
		r.runner.Wait()
		assert.Len(t, r.store.runs, 2, "once")

		next, err := r.runner.NextLook(t.Context(), orchestration.DefaultBotID)
		require.NoError(t, err)
		assert.True(t, next.Equal(at(4, 16, 0)))
	})
}
