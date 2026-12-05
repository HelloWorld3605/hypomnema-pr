package routines_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
)

// TestEventRunnerFlushesDebouncedEventsOnTime verifies that Runner.Run wakes up via Subscribe when a debounced
// event is enqueued, waits until flush_at, and starts the coalesced Routine run without busy polling (issue #1983).
func TestEventRunnerFlushesDebouncedEventsOnTime(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	r, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot:      orchestration.DefaultBotID,
		Name:     "debounced-ci",
		Kind:     routinestore.RoutinePrompt,
		Prompt:   "Inspect CI failure.",
		Announce: true,
		Triggers: []routinestore.EventTrigger{{
			Source:          routinestore.EventSourceGitHub,
			Kind:            routinestore.GitHubEventCIFailed,
			In:              []string{"kl3inIT/hypomnema"},
			DebounceSeconds: 1,
			MaxWaitSeconds:  5,
		}},
	}, owner)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- w.runner.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})

	// Enqueue a debounced event: should not start immediately.
	w.clock.add(time.Second)
	res, err := w.svc.TriggerRoutineEvent(t.Context(), routinestore.IncomingEvent{
		Source:     routinestore.EventSourceGitHub,
		Kind:       routinestore.GitHubEventCIFailed,
		Key:        "github:del-deb-1",
		Subject:    "kl3inIT/hypomnema#77",
		Place:      "kl3inIT/hypomnema",
		Actor:      "alice",
		Text:       "CI failed on #77",
		OccurredAt: w.clock.Now(),
	})
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, orchestration.EventOutcomeDebounced, res[0].Outcome)

	// Advance clock past the 1s debounce window and trigger a wake (or wait for the 1s timer).
	w.clock.add(2 * time.Second)

	require.Eventually(t, func() bool {
		runs, err := w.svc.Routines().ListRoutineRuns(t.Context(), r.ID, 5)

		return err == nil && len(runs) == 1
	}, eventual, every, "runner should flush the debounced event and start the run")

	runs, err := w.svc.Routines().ListRoutineRuns(t.Context(), r.ID, 5)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, routinestore.StartedByEvent, runs[0].StartedBy)
	require.NotNil(t, runs[0].Event)
	assert.Equal(t, "github:del-deb-1", runs[0].Event.Key)
}

// TestScriptRoutineReceivesEventPayloadFileAndCleansUp verifies that an event-triggered script Routine receives
// HYPOMNEMA_EVENT_FILE (containing the normalized IncomingEvent JSON) and metadata env vars, and that the temp
// file is removed after the script completes (issue #1983).
func TestScriptRoutineReceivesEventPayloadFileAndCleansUp(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	var (
		mu          sync.Mutex
		gotEnv      map[string]string
		gotPayload  routinestore.IncomingEvent
		eventPath   string
		payloadRead error
	)

	w.script.then(func(ctx context.Context) (string, int, error) {
		envMap := map[string]string{}
		for _, kv := range routines.ExecEnv(ctx) {
			if k, v, ok := strings.Cut(kv, "="); ok {
				envMap[k] = v
			}
		}

		path := envMap[routines.EnvEventFile]
		var ev routinestore.IncomingEvent
		var readErr error
		if raw, err := os.ReadFile(path); err != nil { //nolint:gosec // test reads temp file created by Runner
			readErr = err
		} else {
			readErr = json.Unmarshal(raw, &ev)
		}

		mu.Lock()
		gotEnv = envMap
		eventPath = path
		gotPayload = ev
		payloadRead = readErr
		mu.Unlock()

		return "handled event\n", 0, nil
	})

	r, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot:        orchestration.DefaultBotID,
		Name:       "event-script",
		Kind:       routinestore.RoutineScript,
		Script:     "handle.sh",
		ScriptText: "#!/bin/sh\ncat \"$HYPOMNEMA_EVENT_FILE\"\n",
		Announce:   true,
		Triggers: []routinestore.EventTrigger{{
			Source: routinestore.EventSourceGitHub,
			Kind:   routinestore.GitHubEventIssueOpened,
			In:     []string{"kl3inIT/hypomnema"},
		}},
	}, owner)
	require.NoError(t, err)

	w.clock.add(time.Second)
	res, err := w.svc.TriggerRoutineEvent(t.Context(), routinestore.IncomingEvent{
		Source:     routinestore.EventSourceGitHub,
		Kind:       routinestore.GitHubEventIssueOpened,
		Key:        "github:del-script-1",
		Subject:    "kl3inIT/hypomnema#123",
		Place:      "kl3inIT/hypomnema",
		Actor:      "alice",
		URL:        "https://github.com/kl3inIT/hypomnema/issues/123",
		Text:       "New issue body",
		OccurredAt: w.clock.Now(),
	})
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, orchestration.EventOutcomeStarted, res[0].Outcome)

	// Follow picks up the event-started script run and launches it once.
	w.runner.Follow(t.Context())

	require.Eventually(t, func() bool {
		runs, err := w.svc.Routines().ListRoutineRuns(t.Context(), r.ID, 5)

		return err == nil && len(runs) == 1 && runs[0].State == routinestore.RunSucceeded
	}, eventual, every, "event-triggered script routine should run and succeed")

	mu.Lock()
	defer mu.Unlock()

	require.NoError(t, payloadRead)
	assert.NotEmpty(t, eventPath)
	assert.Equal(t, routinestore.EventSourceGitHub, gotEnv[routines.EnvEventSource])
	assert.Equal(t, routinestore.GitHubEventIssueOpened, gotEnv[routines.EnvEventKind])
	assert.Equal(t, "github:del-script-1", gotEnv[routines.EnvEventKey])
	assert.Equal(t, "kl3inIT/hypomnema#123", gotPayload.Subject)
	assert.Equal(t, "New issue body", gotPayload.Text)

	// Temp file must be cleaned up after the run completes.
	_, statErr := os.Stat(eventPath)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "event payload temp file must be removed after run")
}
