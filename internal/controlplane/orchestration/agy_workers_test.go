package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// newAgyWorld is a world with a node that runs agy, the given number of Antigravity accounts the control plane keeps,
// and a profile whose agy workers run under them (issue #1956).
func newAgyWorld(t *testing.T, accounts int) (*world, []Account) {
	t.Helper()

	w := newSchedWorld(t)
	w.addNode("node_agy", 8, "agy") // room for more workers than two accounts run

	_, err := w.s.Profiles().ApplyProvider(t.Context(), "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: agy-worker\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: gemini-4-neon-high}\n")
	require.NoError(t, err)

	out := make([]Account, 0, accounts)

	for i := range accounts {
		a, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
			Runtime: "antigravity", ExternalID: string(rune('a' + i)), Email: string(rune('a'+i)) + "@example.com",
		}, func(id string) string { return "vault:account-" + id })
		require.NoError(t, err)

		out = append(out, a)
	}

	return w, out
}

// Scenario: agy Tasks under an Antigravity subscription (issue #1956). Each runs under one of the control plane's
// Antigravity accounts, which no gateway stands in for: the Dispatch names the model as Google does, and the
// Conversation the account. An account runs up to AntigravityWorkersPerAccount agy workers at once, on any node (issue
// #2067), and the gateway reads it as busy meanwhile: a seventh Task waits, as for a cooling account, and says its
// entry is full, until a worker ends, then takes the account it freed.
func TestAnAgyWorkerRunsUnderAnAntigravityAccountOfItsOwn(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 2)
	news := make([]NewTask, 2*AntigravityWorkersPerAccount+1)
	for i := range news {
		ref := string(rune('a' + i))
		news[i] = NewTask{Ref: ref, Profile: "agy-worker", Spec: ref}
	}
	made := w.tasks(news...)

	created := w.schedule().Created
	require.Len(t, created, 2*AntigravityWorkersPerAccount, "two accounts, three workers each")

	under := map[string]int{}

	for _, id := range created {
		d := w.dispatchOf(id)
		assert.Equal(t, "gemini-4-neon-high", d.Model, "no gateway name: agy names the model as Google does")

		conv := w.conversation(d.ConversationID)
		assert.Equal(t, "agy", conv.Runtime)
		under[conv.AccountRef]++
	}

	assert.Equal(t, map[string]int{accounts[0].ID: 3, accounts[1].ID: 3}, under, "three workers an account")

	held, err := w.s.AgyWorkerAccounts(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{accounts[0].ID, accounts[1].ID}, held, "the gateway counts both busy")

	profile, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
	require.NoError(t, err)
	require.NotNil(t, profile.Availability)
	assert.Equal(t, ReasonAccountsCooling, profile.Availability.Reason, "both accounts run as many workers as they may")
	assert.Nil(t, profile.Availability.At, "they free when their workers end, at no known time")

	var waiting []string

	for _, task := range made {
		if w.task(task.ID).Status == TaskReady {
			waiting = append(waiting, w.task(task.ID).WaitingReason)
		}
	}

	assert.Equal(t, []string{"gemini-4-neon-high: 3 of 3 busy on each account"}, waiting,
		"the seventh waits for an account, which frees by itself")

	first := w.dispatchOf(created[0])
	freed := w.conversation(first.ConversationID).AccountRef
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))

	next := w.schedule().Created
	require.Len(t, next, 1)

	d := w.dispatchOf(next[0])
	assert.Empty(t, w.task(d.TaskID).WaitingReason)
	assert.Equal(t, freed, w.conversation(d.ConversationID).AccountRef)

	held, err = w.s.AgyWorkerAccounts(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{accounts[0].ID, accounts[1].ID}, held)
}

// Scenario: an agy worker ends rate_limited with the cooling code agy's words gave (issue #1956). Its account, the
// control plane's Antigravity account, cools under its own runtime, so that the gateway rests it too: a used-up
// quota until the reset it named, a ban for the gateway's day. The next Task runs under the other account. A cooling
// code on any other end is refused.
func TestAnAgyWorkerThatMeetsAQuotaOrABanCoolsItsAccount(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		code   string
		resets *time.Time
		until  time.Time
	}{
		"quota": {code: CoolingUsageLimit, resets: new(t0.Add(3 * time.Hour)), until: t0.Add(3 * time.Hour)},
		"ban":   {code: CoolingAuth, until: t0.Add(SuspendedCooldown)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w, accounts := newAgyWorld(t, 2)
			w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})

			created := w.schedule().Created
			require.Len(t, created, 1)

			d := w.dispatchOf(created[0])
			account := w.conversation(d.ConversationID).AccountRef
			require.Equal(t, accounts[0].ID, account, "the first by position")

			require.NoError(t, w.finish(w.begin(created[0]), Outcome{
				Class: FailureRateLimited, ResetsAt: c.resets,
				Result: Result{Summary: "agy: the account is out of use", CoolingCode: c.code},
			}))

			listed, err := w.s.ListAccounts(t.Context())
			require.NoError(t, err)

			for _, a := range listed {
				if a.ID != account {
					assert.Nil(t, a.CoolingUntil, a.Label)

					continue
				}

				assert.Equal(t, "antigravity", a.Runtime)
				require.NotNil(t, a.CoolingUntil)
				assert.Equal(t, c.until.UnixMilli(), a.CoolingUntil.UnixMilli())
				assert.Equal(t, c.code, a.CoolingCode)
			}

			w.tasks(NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"})

			next := w.schedule().Created
			require.Len(t, next, 1)
			assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next[0]).ConversationID).AccountRef,
				"the cooling account is passed over")
		})
	}

	t.Run("refused", func(t *testing.T) {
		t.Parallel()

		w, _ := newAgyWorld(t, 1)
		w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})

		created := w.schedule().Created
		require.Len(t, created, 1)

		err := w.finish(w.begin(created[0]), Outcome{
			Class: FailureWorkerError, Result: Result{Summary: "x", CoolingCode: CoolingAuth},
		})
		require.ErrorIs(t, err, ErrInvalid)
	})
}

// Scenario: an agy profile names only an Antigravity subscription (issue #1956); the model gateway is not its
// provider.
func TestAnAgyProfileNamesAnAntigravitySubscription(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 0)

	_, err := w.s.Profiles().ApplyProvider(t.Context(), "", "name: gateway\nkind: model_gateway\nmodels: [gpt-sol]\n")
	require.NoError(t, err)

	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: agy-gateway\ndescription: d\nruntime: agy\nmodel: {provider: gateway, name: gpt-sol}\n")
	require.ErrorIs(t, err, ErrInvalid)

	profile, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
	require.NoError(t, err)
	require.NotNil(t, profile.Availability)
	assert.Equal(t, ReasonNoAccount, profile.Availability.Reason,
		"no Antigravity account: the gateway's own accounts do not stand in")

	accounts, ok := profilestore.SignsInWith("agy")
	assert.True(t, ok)
	assert.Equal(t, "antigravity", accounts)
}

// Scenario (issue #2023, gap 7): a resumed agy worker that reports ResumeFailed (lost or poisoned session) closes
// its Conversation without tripping the breaker, and the next scheduled Dispatch opens a fresh Conversation in the
// same worktree with no CLISessionRef, Handoff set, and the follow-up still attached. One that reports
// ContextOverflow closes its Conversation with CloseContextOverflow and opens a fresh Conversation.
func TestAnAgyWorkerReplacesLostOrContextFullSessionsOnNextTurn(t *testing.T) {
	t.Parallel()

	t.Run("resume failed", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 1)
		task := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "implement feature"})[0]

		first := w.schedule().Created
		require.Len(t, first, 1)
		d1 := w.dispatchOf(first[0])
		require.NoError(t, w.finish(w.begin(first[0]), success("initial work")))

		// Queue a follow-up so the next Dispatch resumes d1's Conversation and session.
		_, err := w.s.FollowUpTask(t.Context(), task.ID, AddressCoordinator, "fix edge case")
		require.NoError(t, err)

		second := w.schedule().Created
		require.Len(t, second, 1)
		d2 := w.dispatchOf(second[0])
		assert.Equal(t, d1.ConversationID, d2.ConversationID)

		c2 := w.accept(d2)
		require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c2), "pid:43@2", "sess_1"))
		require.NoError(t, w.finish(c2, Outcome{
			Class:        FailureWorkerError,
			ResumeFailed: true,
			Result:       Result{Summary: "stopped without finish: agy: Session not found", Exit: Exit{Kind: "exit"}},
		}))

		assert.Equal(t, ConversationClosed, w.conversation(d1.ConversationID).Status)
		assert.Equal(t, TaskReady, w.task(task.ID).Status)
		assert.Zero(t, w.task(task.ID).FailureCount)

		third := w.schedule().Created
		require.Len(t, third, 1)
		d3 := w.dispatchOf(third[0])
		assert.NotEqual(t, d1.ConversationID, d3.ConversationID)
		assert.True(t, d3.Handoff)
		assert.NotEmpty(t, d3.FollowUpID)
		assert.Equal(t, w.conversation(d1.ConversationID).Worktree, w.conversation(d3.ConversationID).Worktree)
		assert.Equal(t, accounts[0].ID, w.conversation(d3.ConversationID).AccountRef)

		acc, err := w.s.AcceptDispatch(t.Context(), w.call(d3, 0))
		require.NoError(t, err)
		assert.Empty(t, acc.CLISessionRef, "replacement Conversation starts a fresh session, not a resume")
		assert.Equal(t, "fix edge case", acc.FollowUp)
	})

	t.Run("context overflow", func(t *testing.T) {
		t.Parallel()

		w, _ := newAgyWorld(t, 1)
		task := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "implement feature"})[0]

		first := w.schedule().Created
		require.Len(t, first, 1)
		d1 := w.dispatchOf(first[0])
		require.NoError(t, w.finish(w.begin(first[0]), Outcome{
			Class:           FailureWorkerError,
			ContextOverflow: true,
			Result:          Result{Summary: "stopped without finish: input token count exceeds the maximum"},
		}))

		closed := w.conversation(d1.ConversationID)
		assert.Equal(t, ConversationClosed, closed.Status)
		assert.Equal(t, CloseContextOverflow, closed.CloseReason)
		assert.Equal(t, 1, w.task(task.ID).FailureCount, "context overflow still counts toward the breaker")

		w.advance(BackoffBase)
		w.alive(Node{ID: d1.NodeID})

		second := w.schedule().Created
		require.Len(t, second, 1)
		d2 := w.dispatchOf(second[0])
		assert.NotEqual(t, d1.ConversationID, d2.ConversationID)

		acc, err := w.s.AcceptDispatch(t.Context(), w.call(d2, 0))
		require.NoError(t, err)
		assert.Empty(t, acc.CLISessionRef, "next turn after context overflow opens a fresh session")
	})
}
