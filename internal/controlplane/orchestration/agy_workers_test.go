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
	w.addNode("node_agy", 4, "agy")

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
// Conversation the account. An account runs at most 3 agy workers at once, on any node (owner, 2026-12-05; #2067),
// and the gateway reads it as busy meanwhile: a fourth Task waits, as for a cooling account, until a worker ends,
// then takes the account it freed.
func TestAnAgyWorkerRunsUnderAnAntigravityAccountOfItsOwn(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 1)
	made := w.tasks(
		NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
		NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"},
		NewTask{Ref: "d", Profile: "agy-worker", Spec: "d"},
	)

	created := w.schedule().Created
	require.Len(t, created, 3, "one account, three workers")

	for _, id := range created {
		d := w.dispatchOf(id)
		assert.Equal(t, "gemini-4-neon-high", d.Model, "no gateway name: agy names the model as Google does")

		conv := w.conversation(d.ConversationID)
		assert.Equal(t, "agy", conv.Runtime)
		assert.Equal(t, accounts[0].ID, conv.AccountRef)
	}

	held, err := w.s.AgyWorkerAccounts(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{accounts[0].ID}, held, "the gateway counts the account busy, once")

	profile, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
	require.NoError(t, err)
	require.NotNil(t, profile.Availability)
	assert.Equal(t, ReasonAccountsCooling, profile.Availability.Reason, "the account runs its 3 workers")
	assert.Nil(t, profile.Availability.At, "it frees when a worker ends, at no known time")

	var waiting []string

	for _, task := range made {
		if w.task(task.ID).Status == TaskReady {
			waiting = append(waiting, w.task(task.ID).WaitingReason)
		}
	}

	assert.Equal(t, []string{"gemini-4-neon-high: 3 of 3 busy on each account"}, waiting,
		"the fourth waits for a slot, which frees by itself, and says its entry is full (issue #2067)")

	require.NoError(t, w.finish(w.begin(created[0]), success("done")))

	next := w.schedule().Created
	require.Len(t, next, 1)

	d := w.dispatchOf(next[0])
	assert.Empty(t, w.task(d.TaskID).WaitingReason)
	assert.Equal(t, accounts[0].ID, w.conversation(d.ConversationID).AccountRef)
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

// Scenario (issue #2027): an agy Task waiting while another account is busy running native workers does not report
// "usage_limit", whereas once every agy account rests on usage_limit the waiting Task reports "usage_limit".
func TestAgyWaitingReasonDistinguishesUsageLimitFromBusyAccounts(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 2)
	first := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)

	// First account hits usage_limit; then agyWorkersPerAccount workers fill the second account and an extra Task
	// waits for a free slot on that busy account (not on a usage limit).
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	batch := make([]NewTask, agyWorkersPerAccount+1)
	for i := range batch {
		batch[i] = NewTask{Ref: string(rune('b' + i)), Profile: "agy-worker", Spec: string(rune('b' + i))}
	}
	more := w.tasks(batch...)

	busyCreated := w.schedule().Created
	require.Len(t, busyCreated, agyWorkersPerAccount)

	var waiter Task
	for _, task := range more {
		if w.task(task.ID).Status == TaskReady {
			waiter = w.task(task.ID)
		}
	}
	require.NotEmpty(t, waiter.ID)
	assert.NotEqual(t, ReasonUsageLimit, waiter.WaitingReason,
		"one busy account still frees on its own")
	assert.Equal(t, "gemini-4-neon-high: 3 of 3 busy on 1 account, 1 cooling", waiter.WaitingReason)

	// Once the second account also rests on usage_limit, every agy account is out of quota.
	require.NoError(t, w.finish(w.begin(busyCreated[0]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	w.schedule()
	assert.Equal(t, ReasonUsageLimit, w.task(waiter.ID).WaitingReason,
		"all accounts resting on usage_limit reports usage_limit")
	assert.Equal(t, ReasonUsageLimit, w.task(first.ID).WaitingReason,
		"held Task whose account rests on usage_limit also reports usage_limit")
}

// Scenario (issue #2027, review round 2): two native agy workers run on two accounts. Worker A hits an ordinary
// rate limit (1-minute retry on its own account) while worker B hits a 3-hour usage limit on the other account.
// A must not be marked usage_limit (nor should a fresh Task C when A's account recovers from its rate_limit),
// while B reports usage_limit because its own account is out of quota.
func TestReviewHeldTaskWithOrdinaryThrottleIgnoresUnrelatedQuota(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 2)

	// Worker A runs on account 0 and hits an ordinary rate limit (1-minute RateLimitCooldown).
	taskA := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})[0]
	createdA := w.schedule().Created
	require.Len(t, createdA, 1)
	require.NoError(t, w.finish(w.begin(createdA[0]), Outcome{Class: FailureRateLimited}))

	// Worker B is placed on account 1 (account 0 is cooling) and hits a 3-hour usage limit.
	taskB := w.tasks(NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"})[0]
	createdB := w.schedule().Created
	require.Len(t, createdB, 1)
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(createdB[0]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	// Fresh Task C waits while account 0 is on ordinary rate_limit and account 1 is on usage_limit.
	taskC := w.tasks(NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"})[0]

	w.schedule()
	assert.Empty(t, w.task(taskA.ID).WaitingReason,
		"worker A is held on a 1-minute ordinary throttle on its own account, not usage_limit")
	assert.Equal(t, ReasonUsageLimit, w.task(taskB.ID).WaitingReason,
		"worker B is held on a 3-hour usage limit on its own account")
	assert.Equal(t, ReasonAccountsCooling, w.task(taskC.ID).WaitingReason,
		"fresh task C will run once account A's ordinary throttle ends, not usage_limit")
}

// Scenario (issue #2027, review round 2 P2): a native agy Task hits a 3-hour usage limit and is held on its own
// account while a second account is still free. Because the Task must continue on its own account, it reports
// usage_limit even though the other account is usable.
func TestReviewQuotaOnOwnAccountWithAnotherUsableAccount(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 2)
	made := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})

	created := w.schedule().Created
	require.Len(t, created, 1)

	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	w.schedule()
	assert.Equal(t, ReasonUsageLimit, w.task(made[0].ID).WaitingReason,
		"held Task waits on its own account's 3-hour usage limit even when another account is free")
}

// Scenario (issue #2027, review round 3 / #2040): a genuine usage_limit stays counted until its reset passes,
// including during the final 45 s of a 3-hour quota and when agy reports a 45 s reset from the start.
func TestReviewGenuineQuotaUntilReset(t *testing.T) {
	t.Parallel()

	t.Run("last 45s of a 3h quota", func(t *testing.T) {
		t.Parallel()

		w, _ := newAgyWorld(t, 1)
		taskA := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)

		resets := t0.Add(3 * time.Hour)
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
		}))

		taskB := w.tasks(NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"})[0]

		require.Empty(t, w.schedule().Created)
		require.Equal(t, ReasonUsageLimit, w.task(taskA.ID).WaitingReason)
		require.Equal(t, ReasonUsageLimit, w.task(taskB.ID).WaitingReason)

		w.advance(3*time.Hour - 45*time.Second)
		require.NoError(t, w.s.NodeHeartbeat(t.Context(), mustNode(t, w, "node_agy")))

		require.Empty(t, w.schedule().Created, "quota is still active with 45s remaining")
		assert.Equal(t, ReasonUsageLimit, w.task(taskA.ID).WaitingReason,
			"held Task keeps usage_limit in the last 45s of a 3h quota")
		assert.Equal(t, ReasonUsageLimit, w.task(taskB.ID).WaitingReason,
			"fresh Task keeps usage_limit in the last 45s of a 3h quota")
	})

	t.Run("45s quota from the start", func(t *testing.T) {
		t.Parallel()

		w, _ := newAgyWorld(t, 1)
		taskA := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)

		resets := t0.Add(45 * time.Second)
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
		}))

		taskB := w.tasks(NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"})[0]

		require.Empty(t, w.schedule().Created, "45s quota is active")
		assert.Equal(t, ReasonUsageLimit, w.task(taskA.ID).WaitingReason,
			"held Task reports usage_limit for a genuine 45s quota")
		assert.Equal(t, ReasonUsageLimit, w.task(taskB.ID).WaitingReason,
			"fresh Task reports usage_limit for a genuine 45s quota")
	})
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
