package routines_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
)

type preCheckFunc func(ctx context.Context, run routinestore.StartedRun) (string, bool, error)

func (f preCheckFunc) Run(ctx context.Context, run routinestore.StartedRun) (string, bool, error) {
	return f(ctx, run)
}

func TestBuiltinPreCheckWakesOrFinishesQuietly(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)
	svc := w.svc

	wake := false
	checkErr := error(nil)
	done := make(chan struct{}, 4)

	runner := routines.New(svc, svc.Routines(), routines.Config{
		Coordinator: w.pi,
		PreChecks: map[string]routines.PreCheck{
			routinestore.BuiltinCheckInboxTriage: preCheckFunc(
				func(_ context.Context, _ routinestore.StartedRun) (string, bool, error) {
					defer func() { done <- struct{}{} }()
					if checkErr != nil {
						return "", false, checkErr
					}

					if !wake {
						return `{"wakeAgent":false}`, false, nil
					}

					return "- zalo:main chat \"Ops\" (id g_ops): 1 new from Lan", true, nil
				},
			),
		},
	})

	rtn, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "triage", Kind: routinestore.RoutinePrompt,
		Prompt: "Triage now.", BuiltinCheck: routinestore.BuiltinCheckInboxTriage,
		EveryMinutes: 15, TimeoutSeconds: 60, Access: routinestore.AccessRead,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	// 1. Quiet no-wake run: finishes succeeded with no chat opened.
	run1, err := runner.RunNow(ctx, rtn.ID)
	require.NoError(t, err)
	assert.Empty(t, run1.ChatID)
	<-done

	require.Eventually(t, func() bool {
		runs, err := svc.Routines().ListRoutineRuns(ctx, rtn.ID, 5)
		return err == nil && len(runs) == 1 && runs[0].State == routinestore.RunSucceeded
	}, 2*time.Second, 10*time.Millisecond)

	runs, err := svc.Routines().ListRoutineRuns(ctx, rtn.ID, 5)
	require.NoError(t, err)
	assert.Empty(t, runs[0].ChatID)

	// 2. Wake run: opens a chat with check output before the prompt.
	wake = true
	run2, err := runner.RunNow(ctx, rtn.ID)
	require.NoError(t, err)
	<-done

	var chatID string
	require.Eventually(t, func() bool {
		r, err := svc.Routines().GetRoutineRun(ctx, run2.ID)
		if err != nil || r.ChatID == "" {
			return false
		}

		chatID = r.ChatID

		return true
	}, 2*time.Second, 10*time.Millisecond)

	msgs, err := svc.ListChatMessages(ctx, chatID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Contains(t, msgs[0].Text, `zalo:main chat "Ops" (id g_ops): 1 new from Lan`)
	assert.Contains(t, msgs[0].Text, "Triage now.")

	// Finish run2 so we can run error test.
	_, err = svc.FinishRoutineRun(ctx, run2.ID, routinestore.RunResult{State: routinestore.RunSucceeded, Output: "done"})
	require.NoError(t, err)

	// 3. Error run: finishes failed with error message.
	checkErr = errors.New("boom")
	run3, err := runner.RunNow(ctx, rtn.ID)
	require.NoError(t, err)
	<-done

	require.Eventually(t, func() bool {
		r, err := svc.Routines().GetRoutineRun(ctx, run3.ID)
		return err == nil && r.State == routinestore.RunFailed
	}, 2*time.Second, 10*time.Millisecond)

	r3, err := svc.Routines().GetRoutineRun(ctx, run3.ID)
	require.NoError(t, err)
	assert.Contains(t, r3.Error, "boom")
}
