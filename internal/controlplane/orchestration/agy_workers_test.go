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
// Conversation the account. An account runs one agy worker at a time, on any node, and the gateway reads it as busy
// meanwhile: a third Task waits, as for a cooling account, until a worker ends, then takes the account it freed.
func TestAnAgyWorkerRunsUnderAnAntigravityAccountOfItsOwn(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 2)
	made := w.tasks(
		NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
		NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"},
	)

	created := w.schedule().Created
	require.Len(t, created, 2, "two accounts, two workers")

	under := map[string]string{}

	for _, id := range created {
		d := w.dispatchOf(id)
		assert.Equal(t, "gemini-4-neon-high", d.Model, "no gateway name: agy names the model as Google does")

		conv := w.conversation(d.ConversationID)
		assert.Equal(t, "agy", conv.Runtime)
		under[conv.AccountRef] = w.task(d.TaskID).Spec
	}

	assert.Len(t, under, 2, "one worker an account")
	assert.Contains(t, under, accounts[0].ID)
	assert.Contains(t, under, accounts[1].ID)

	held, err := w.s.AgyWorkerAccounts(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{accounts[0].ID, accounts[1].ID}, held, "the gateway counts both busy")

	profile, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
	require.NoError(t, err)
	require.NotNil(t, profile.Availability)
	assert.Equal(t, ReasonAccountsCooling, profile.Availability.Reason, "both accounts run a worker")
	assert.Nil(t, profile.Availability.At, "they free when their workers end, at no known time")

	var waiting []string

	for _, task := range made {
		if w.task(task.ID).Status == TaskReady {
			waiting = append(waiting, w.task(task.ID).WaitingReason)
		}
	}

	assert.Equal(t, []string{ReasonAccountsCooling}, waiting, "the third waits for an account, which frees by itself")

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

// Scenario (issue #2027): an agy Task waiting while an account is busy running another native worker keeps
// waiting_reason "accounts_cooling" (not a usage limit), whereas once every agy account rests on usage_limit
// the waiting Task reports "usage_limit".
func TestAgyWaitingReasonDistinguishesUsageLimitFromBusyAccounts(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 2)
	made := w.tasks(
		NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
		NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"},
	)

	created := w.schedule().Created
	require.Len(t, created, 2)

	// One account hits usage_limit while the second is still busy running its native worker: the third Task waits
	// on an account that will free on its own, not on a usage limit.
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	w.schedule()
	assert.Equal(t, ReasonAccountsCooling, w.task(made[2].ID).WaitingReason,
		"one busy account still frees on its own")

	// Once the second account also rests on usage_limit, every agy account is out of quota.
	require.NoError(t, w.finish(w.begin(created[1]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	w.schedule()
	assert.Equal(t, ReasonUsageLimit, w.task(made[2].ID).WaitingReason,
		"all accounts resting on usage_limit reports usage_limit")
	assert.Equal(t, ReasonUsageLimit, w.task(made[0].ID).WaitingReason,
		"held Task whose runtime rests on usage_limit also reports usage_limit")
}

// Scenario (issue #2027, review round 2): two native agy workers run on two accounts. Worker A hits an ordinary
// rate limit (1-minute retry on its own account) while worker B hits a 3-hour usage limit on the other account.
// A must not be marked usage_limit (nor should a fresh Task C when A's account recovers in 1 minute), while B
// reports usage_limit because its own account is out of quota for 3 hours.
func TestReviewHeldTaskWithOrdinaryThrottleIgnoresUnrelatedQuota(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 2)
	made := w.tasks(
		NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
		NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"},
	)

	created := w.schedule().Created
	require.Len(t, created, 2)

	// Worker A: ordinary rate limit with 1-minute retry (default RateLimitCooldown).
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureRateLimited}))

	// Worker B: out of quota for 3 hours.
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[1]), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	w.schedule()
	assert.Empty(t, w.task(made[0].ID).WaitingReason,
		"worker A is held on a 1-minute ordinary throttle on its own account, not usage_limit")
	assert.Equal(t, ReasonUsageLimit, w.task(made[1].ID).WaitingReason,
		"worker B is held on a 3-hour usage limit on its own account")
	assert.Equal(t, ReasonAccountsCooling, w.task(made[2].ID).WaitingReason,
		"fresh task C will run once account A's 1-minute retry ends, not usage_limit")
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
		made := w.tasks(
			NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
			NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		)

		created := w.schedule().Created
		require.Len(t, created, 1)

		resets := t0.Add(3 * time.Hour)
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
		}))

		require.Empty(t, w.schedule().Created)
		require.Equal(t, ReasonUsageLimit, w.task(made[0].ID).WaitingReason)
		require.Equal(t, ReasonUsageLimit, w.task(made[1].ID).WaitingReason)

		w.advance(3*time.Hour - 45*time.Second)
		require.NoError(t, w.s.NodeHeartbeat(t.Context(), mustNode(t, w, "node_agy")))

		require.Empty(t, w.schedule().Created, "quota is still active with 45s remaining")
		assert.Equal(t, ReasonUsageLimit, w.task(made[0].ID).WaitingReason,
			"held Task keeps usage_limit in the last 45s of a 3h quota")
		assert.Equal(t, ReasonUsageLimit, w.task(made[1].ID).WaitingReason,
			"fresh Task keeps usage_limit in the last 45s of a 3h quota")
	})

	t.Run("45s quota from the start", func(t *testing.T) {
		t.Parallel()

		w, _ := newAgyWorld(t, 1)
		made := w.tasks(
			NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
			NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		)

		created := w.schedule().Created
		require.Len(t, created, 1)

		resets := t0.Add(45 * time.Second)
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
		}))

		require.Empty(t, w.schedule().Created, "45s quota is active")
		assert.Equal(t, ReasonUsageLimit, w.task(made[0].ID).WaitingReason,
			"held Task reports usage_limit for a genuine 45s quota")
		assert.Equal(t, ReasonUsageLimit, w.task(made[1].ID).WaitingReason,
			"fresh Task reports usage_limit for a genuine 45s quota")
	})
}
