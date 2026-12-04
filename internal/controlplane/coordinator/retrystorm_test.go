package coordinator

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// fakePiRetry simulates the two pi RPC behaviors that caused the production retry storm (issue #1965):
//
//   - "slow-prepare": on the first prompt, sets isStreaming=true immediately (as pi's _startRun does before
//     awaiting _prepareRun/_checkCompaction) and waits until `<dir>/release` appears before emitting either
//     the late `started` response + turn completion (default) or a late `success: false` refusal (when
//     `<dir>/fail` exists, as when _prepareRun throws without emitting agent_settled). Meanwhile it still
//     answers get_state immediately and rejects any raw prompt without streamingBehavior with
//     "Agent is already processing...".
//   - "already-processing": starts with isStreaming=true while the supervisor thinks pi is idle. Rejects raw
//     prompts without streamingBehavior with "Agent is already processing...", accepts steers as queued, and
//     finishes the in-flight turn (emitting agent_settled, plus reading any queued steers) once `<dir>/release`
//     appears.
//
// Every received prompt command is appended to `<dir>/prompts` as "<streamingBehavior|raw> <first-line>".
func fakePiRetry() int {
	if len(os.Args) < 4 {
		return 2
	}

	mode, dir := os.Args[2], os.Args[3]
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)

	var (
		mu          sync.Mutex
		isStreaming = mode == "already-processing"
		steered     []string
		outMu       sync.Mutex
	)

	send := func(v map[string]any) {
		outMu.Lock()
		defer outMu.Unlock()

		emit(out, v)
	}

	recordPrompt := func(behavior, text string) {
		if behavior == "" {
			behavior = "raw"
		}

		first, _, _ := strings.Cut(text, "\n")

		//nolint:gosec // the test's own directory
		f, err := os.OpenFile(filepath.Join(dir, "prompts"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}

		_, _ = fmt.Fprintf(f, "%s %s\n", behavior, first)
		_ = f.Close()
	}

	waitRelease := func() {
		releasePath := filepath.Join(dir, "release")
		for {
			if _, err := os.Stat(releasePath); err == nil { //nolint:gosec // the test's own directory
				return
			}

			time.Sleep(10 * time.Millisecond)
		}
	}

	if mode == "already-processing" {
		go func() {
			waitRelease()

			mu.Lock()
			queued := append([]string(nil), steered...)
			steered = nil
			isStreaming = false
			mu.Unlock()

			for _, m := range queued {
				user := map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": m}}}
				send(map[string]any{"type": "message_start", "message": user})
				send(map[string]any{"type": "message_end", "message": user})
			}

			reply := "busy turn done"
			if len(queued) > 0 {
				reply = "steered: " + strings.Join(queued, " | ")
			}

			for _, rec := range turn(reply)[1:] {
				send(rec)
			}
		}()
	}

	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return 0
		}

		var cmd map[string]any
		if json.Unmarshal(line, &cmd) != nil {
			continue
		}

		cmdType, _ := cmd["type"].(string)
		reply := map[string]any{"type": "response", "id": cmd["id"], "command": cmdType, "success": true}

		switch cmdType {
		case "set_auto_retry", "set_model", "set_thinking_level", "clear_queue":
			send(reply)
		case "get_session_stats":
			reply["data"] = map[string]any{}
			send(reply)
		case "get_state":
			mu.Lock()
			streaming := isStreaming
			mu.Unlock()

			reply["data"] = map[string]any{"isStreaming": streaming, "isCompacting": false}
			send(reply)
		case "prompt":
			text, _ := cmd["message"].(string)
			behavior, _ := cmd["streamingBehavior"].(string)
			recordPrompt(behavior, text)

			mu.Lock()
			streaming := isStreaming
			if streaming {
				if behavior == "" {
					mu.Unlock()
					send(map[string]any{
						"type": "response", "id": cmd["id"], "command": "prompt", "success": false,
						"error": "Agent is already processing. Specify streamingBehavior ('steer' or 'followUp') to queue the message.",
					})

					continue
				}

				first, _, _ := strings.Cut(text, "\n")
				steered = append(steered, first)
				mu.Unlock()

				reply["data"] = map[string]any{"disposition": "queued"}
				send(reply)

				continue
			}

			if mode == "slow-prepare" && strings.Contains(text, "slow-prepare") {
				isStreaming = true
				mu.Unlock()

				id := cmd["id"]
				go func() {
					waitRelease()

					if _, err := os.Stat(filepath.Join(dir, "fail")); err == nil { //nolint:gosec // the test's own directory
						_ = os.Remove(filepath.Join(dir, "fail")) //nolint:gosec // the test's own directory

						mu.Lock()
						isStreaming = false
						mu.Unlock()

						send(map[string]any{
							"type": "response", "id": id, "command": "prompt", "success": false,
							"error": "compaction failed",
						})

						return
					}

					send(map[string]any{
						"type": "response", "id": id, "command": "prompt", "success": true,
						"data": map[string]any{"disposition": "started"},
					})

					for _, rec := range turn("slow-prepare done") {
						send(rec)
					}

					mu.Lock()
					isStreaming = false
					mu.Unlock()
				}()

				continue
			}

			isStreaming = true
			mu.Unlock()

			reply["data"] = map[string]any{"disposition": "started"}
			send(reply)

			first, _, _ := strings.Cut(text, "\n")
			for _, rec := range turn("echo: " + first) {
				send(rec)
			}

			mu.Lock()
			isStreaming = false
			mu.Unlock()
		default:
			send(reply)
		}
	}
}

type countErrorHandler struct {
	mu           sync.Mutex
	errors       []string
	reconcileLog int
}

func (h *countErrorHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *countErrorHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if r.Level >= slog.LevelError {
		h.errors = append(h.errors, r.Message)
	}

	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "event" && a.Value.String() == "coordinator.working_reconciled" {
			h.reconcileLog++
		}

		return true
	})

	return nil
}

func (h *countErrorHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countErrorHandler) WithGroup(string) slog.Handler      { return h }

func (h *countErrorHandler) errorMessages() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]string(nil), h.errors...)
}

func (h *countErrorHandler) reconciliations() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.reconcileLog
}

func readPromptLog(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, "prompts")) //nolint:gosec // the test's own directory
	if err != nil {
		return nil
	}

	raw := strings.TrimSpace(string(b))
	if raw == "" {
		return nil
	}

	return strings.Split(raw, "\n")
}

func TestPromptTimeoutWhilePiWorkingReconcilesWithoutRetryStorm(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	logs := &countErrorHandler{}

	svc, _ := newStore(t)
	sup := New(svc, Config{
		Command: []string{os.Args[0], "fake-pi-retry", "slow-prepare", dir},
		Logger:  slog.New(logs),
	})
	sup.promptWait = 150 * time.Millisecond

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- sup.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})

	chat, err := svc.CreateChat(ctx, "", "slow-prepare")
	require.NoError(t, err)

	_, err = svc.AddChatMessages(ctx, chat.ID, orchestration.NewChatMessage{
		Role: orchestration.ChatOwner, Text: "slow-prepare message",
	})
	require.NoError(t, err)

	// Wait for prompt timeout -> get_state probe -> working reconciled.
	require.Eventually(t, func() bool {
		return sup.Working(chat.ID) && logs.reconciliations() == 1
	}, 5*time.Second, 20*time.Millisecond)

	// Simulate rapid orchestration DB commit wakes while pi is still in _prepareRun.
	for range 10 {
		sup.pass(runCtx)
		time.Sleep(15 * time.Millisecond)
	}

	assert.Empty(t, logs.errorMessages(), "no deliver_failed errors while pi is working")
	assert.Equal(t, []string{"raw slow-prepare message"}, readPromptLog(dir),
		"prompt must not be retried or duplicated as a steer while pi is preparing it")

	// Release pi so it emits the late started response and completes the turn.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), []byte("ok"), 0o600))

	require.Eventually(t, func() bool {
		if sup.Working(chat.ID) {
			return false
		}

		undelivered, err := svc.Undelivered(ctx, chat.ID)
		if err != nil || len(undelivered) != 0 {
			return false
		}

		msgs, err := svc.ListChatMessages(ctx, chat.ID, 0, 50)
		if err != nil {
			return false
		}

		for _, m := range msgs {
			if m.Role == orchestration.ChatCoordinator && m.Text == "slow-prepare done" {
				return true
			}
		}

		return false
	}, 5*time.Second, 20*time.Millisecond)

	assert.Empty(t, logs.errorMessages())
	assert.Equal(t, []string{"raw slow-prepare message"}, readPromptLog(dir))
}

func TestAlreadyProcessingRefusalReconcilesWithoutRetryStorm(t *testing.T) {
	t.Run("non-owner wake waits for agent_settled", func(t *testing.T) {
		ctx := t.Context()
		dir := t.TempDir()
		logs := &countErrorHandler{}

		svc, _ := newStore(t)
		sup := New(svc, Config{
			Command: []string{os.Args[0], "fake-pi-retry", "already-processing", dir},
			Logger:  slog.New(logs),
		})

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- sup.Run(runCtx) }()
		t.Cleanup(func() {
			cancel()
			assert.NoError(t, <-done)
		})

		chatID, err := svc.WakeMainChat(ctx, orchestration.DefaultBotID, "wake up for task")
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			return sup.Working(chatID) && logs.reconciliations() == 1
		}, 5*time.Second, 20*time.Millisecond)

		// Rapid passes while pi is still busy must not retry raw prompt.
		for range 10 {
			sup.pass(runCtx)
			time.Sleep(15 * time.Millisecond)
		}

		assert.Empty(t, logs.errorMessages(), "no deliver_failed errors after reconciling already-processing")
		assert.Len(t, readPromptLog(dir), 1, "only the initial refused raw prompt before reconciliation")

		// Release the in-flight turn; once agent_settled fires, the wake message is delivered cleanly.
		require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), []byte("ok"), 0o600))

		require.Eventually(t, func() bool {
			undelivered, err := svc.Undelivered(ctx, chatID)
			if err != nil || len(undelivered) != 0 {
				return false
			}

			msgs, err := svc.ListChatMessages(ctx, chatID, 0, 50)
			if err != nil {
				return false
			}

			for _, m := range msgs {
				if m.Role == orchestration.ChatCoordinator && strings.Contains(m.Text, "echo: ") {
					return true
				}
			}

			return false
		}, 5*time.Second, 20*time.Millisecond)

		assert.Empty(t, logs.errorMessages())
		assert.Len(t, readPromptLog(dir), 2, "one refused raw prompt plus one delivered prompt after settle")
	})

	t.Run("owner message switches to steer without storm", func(t *testing.T) {
		ctx := t.Context()
		dir := t.TempDir()
		logs := &countErrorHandler{}

		svc, _ := newStore(t)
		sup := New(svc, Config{
			Command: []string{os.Args[0], "fake-pi-retry", "already-processing", dir},
			Logger:  slog.New(logs),
		})

		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- sup.Run(runCtx) }()
		t.Cleanup(func() {
			cancel()
			assert.NoError(t, <-done)
		})

		chat, err := svc.CreateChat(ctx, "", "already-busy-owner")
		require.NoError(t, err)

		_, err = svc.AddChatMessages(ctx, chat.ID, orchestration.NewChatMessage{
			Role: orchestration.ChatOwner, Text: "hello while busy",
		})
		require.NoError(t, err)

		// First raw prompt gets "Agent is already processing", reconciles working=true, kicks once,
		// and the follow-up pass sends it as a steer.
		require.Eventually(t, func() bool {
			return len(readPromptLog(dir)) == 2
		}, 5*time.Second, 20*time.Millisecond)

		for range 10 {
			sup.pass(runCtx)
			time.Sleep(15 * time.Millisecond)
		}

		assert.Empty(t, logs.errorMessages())
		assert.Equal(t, []string{"raw hello while busy", "steer hello while busy"}, readPromptLog(dir))

		require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), []byte("ok"), 0o600))

		require.Eventually(t, func() bool {
			undelivered, err := svc.Undelivered(ctx, chat.ID)
			if err != nil || len(undelivered) != 0 {
				return false
			}

			msgs, err := svc.ListChatMessages(ctx, chat.ID, 0, 50)
			if err != nil {
				return false
			}

			for _, m := range msgs {
				if m.Role == orchestration.ChatCoordinator && m.Text == "steered: hello while busy" {
					return true
				}
			}

			return false
		}, 5*time.Second, 20*time.Millisecond)

		assert.Empty(t, logs.errorMessages())
	})
}

func TestPromptTimeoutLateFailureClearsWorking(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	logs := &countErrorHandler{}

	svc, _ := newStore(t)
	sup := New(svc, Config{
		Command: []string{os.Args[0], "fake-pi-retry", "slow-prepare", dir},
		Logger:  slog.New(logs),
	})
	sup.promptWait = 150 * time.Millisecond

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- sup.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})

	chat, err := svc.CreateChat(ctx, "", "slow-prepare-fail")
	require.NoError(t, err)

	_, err = svc.AddChatMessages(ctx, chat.ID, orchestration.NewChatMessage{
		Role: orchestration.ChatOwner, Text: "slow-prepare then fail",
	})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sup.Working(chat.ID) && logs.reconciliations() == 1
	}, 5*time.Second, 20*time.Millisecond)

	// Make _prepareRun fail once without emitting agent_settled, then release.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail"), []byte("1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), []byte("ok"), 0o600))

	// Working clears so the message is not permanently wedged, and the automatic retry succeeds.
	require.Eventually(t, func() bool {
		undelivered, err := svc.Undelivered(ctx, chat.ID)

		return err == nil && len(undelivered) == 0 && !sup.Working(chat.ID) && len(readPromptLog(dir)) >= 2
	}, 5*time.Second, 20*time.Millisecond)
}
