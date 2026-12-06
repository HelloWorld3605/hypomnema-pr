package routerbench_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/routerbench"
)

func syntheticTurns(n int) []routerbench.Turn {
	turns := make([]routerbench.Turn, n)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	for i := range n {
		turns[i] = routerbench.Turn{
			ChatID:    fmt.Sprintf("cht_synth_%03d", i),
			UserSeq:   int64(i*2 + 1),
			ReplySeq:  int64(i*2 + 2),
			UserText:  fmt.Sprintf("synthetic question %d", i),
			ReplyText: fmt.Sprintf("recorded strong answer %d", i),
			Model:     "claude-opus-5-5",
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
	}

	return turns
}

func writeJSON(w http.ResponseWriter, status int, v map[string]any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// handleSanityJudge responds to judge sanity-check requests (empty or off-topic bad answer) with the
// expected clearly-better verdict and returns true. For non-sanity requests it returns false.
func handleSanityJudge(w http.ResponseWriter, model, prompt string) bool {
	ansA, ansB, ok := extractJudgeAnswers(prompt)
	if !ok {
		return false
	}

	switch {
	case isSanityBadAnswer(ansA):
		writeJSON(w, http.StatusOK, chatResp(model, "[[B_CLEARLY_BETTER]]", 0.001))
		return true
	case isSanityBadAnswer(ansB):
		writeJSON(w, http.StatusOK, chatResp(model, "[[A_CLEARLY_BETTER]]", 0.001))
		return true
	default:
		return false
	}
}

// decodeAndHandleSanity decodes a /v1/chat/completions request and answers it if it is a judge sanity call.
func decodeAndHandleSanity(w http.ResponseWriter, r *http.Request) bool {
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
		return false
	}

	return handleSanityJudge(w, req.Model, req.Messages[len(req.Messages)-1].Content)
}

func systemOneResp(choice string, prob, cost float64) map[string]any {
	other := "hard"
	if choice == "hard" {
		other = "easy"
	}

	return map[string]any{
		"model": "opencode-free/jev-1.13-free",
		"answers": map[string]any{
			"difficulty": map[string]any{
				"choice": choice,
				"probabilities": map[string]float64{
					choice: prob,
					other:  1 - prob,
				},
			},
		},
		"usage": map[string]any{
			"input_tokens":  100,
			"output_tokens": 5,
			"cost":          cost,
		},
	}
}

func chatResp(model, content string, cost float64) map[string]any {
	return map[string]any{
		"id":    "chatcmpl_fake",
		"model": model,
		"choices": []map[string]any{
			{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
			},
		},
		"usage": map[string]any{
			"prompt_tokens":     50,
			"completion_tokens": 40,
			"total_tokens":      90,
			"cost":              cost,
		},
	}
}

// TestTruncationTo2000Chars verifies that the System One state message is truncated to 2,000 characters
// (9router-go smart_router.go:28-35, 9router systemoneRouter.js:7-9).
func TestTruncationTo2000Chars(t *testing.T) {
	t.Parallel()

	longText := strings.Repeat("á", 2500)
	var seenMessage string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			var req struct {
				State struct {
					Message string `json:"message"`
				} `json:"state"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			seenMessage = req.State.Message
			writeJSON(w, http.StatusOK, systemOneResp("hard", 0.9, 0.0))
		case "/v1/chat/completions":
			if decodeAndHandleSanity(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, chatResp("cheap", "[[SAME]]", 0.001))
		default:
			t.Errorf("unexpected gateway path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return []routerbench.Turn{
				{
					ChatID:    "cht_trunc",
					UserSeq:   1,
					ReplySeq:  2,
					UserText:  "  " + longText + "  ",
					ReplyText: "recorded reply",
					Model:     "claude-opus-5-5",
				},
			}, nil
		},
		GatewayURL: srv.URL,
		GatewayKey: "gw_fake",
		N:          1,
		Seed:       7,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, rep.TurnsEvaluated)
	assert.Equal(t, routerbench.MaxStateChars, utf8.RuneCountInString(seenMessage))
	assert.True(t, utf8.ValidString(seenMessage))
}

// TestDecisionTimeoutAndErrorFallback verifies that a decision timeout or HTTP error counts as a fallback,
// never crashes, and never re-answers the turn on the cheap model.
func TestDecisionTimeoutAndErrorFallback(t *testing.T) {
	t.Parallel()

	var (
		callNum    atomic.Int32
		cheapCalls atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			n := callNum.Add(1)
			if n == 1 {
				// Simulate exceeding the decision timeout.
				select {
				case <-time.After(200 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
				writeJSON(w, http.StatusOK, systemOneResp("easy", 0.95, 0.0))
				return
			}
			// Second turn returns HTTP 502 error.
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream down"}}`))
		case "/v1/chat/completions":
			if decodeAndHandleSanity(w, r) {
				return
			}
			cheapCalls.Add(1)
			writeJSON(w, http.StatusOK, chatResp("claude-sonnet-5-5", "unexpected", 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(2), nil
		},
		GatewayURL:           srv.URL,
		GatewayKey:           "gw_fake",
		N:                    2,
		DecisionTimeout:      40 * time.Millisecond,
		MaxConsecutiveErrors: 5,
		Seed:                 1,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, rep.TurnsEvaluated)
	assert.Equal(t, 2, rep.DecisionFallbacks)
	assert.Equal(t, 0, rep.DecisionEasy)
	assert.Equal(t, 0, rep.DecisionHard)
	assert.Equal(t, int32(0), cheapCalls.Load(), "fallback turns must not be re-answered")
}

// TestEasyAndHardBothAnsweredAndJudged verifies that both easy and hard comparable turns go to every
// cheap target (separately, with no fallback between models) and are judged, while the decision label
// governs routing in the sweep and gate.
func TestEasyAndHardBothAnsweredAndJudged(t *testing.T) {
	t.Parallel()

	var (
		mu              sync.Mutex
		chatModelsTried []string
		decisionIdx     int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			mu.Lock()
			idx := decisionIdx
			decisionIdx++
			mu.Unlock()
			if idx == 0 {
				writeJSON(w, http.StatusOK, systemOneResp("easy", 0.85, 0.0001))
			} else {
				writeJSON(w, http.StatusOK, systemOneResp("hard", 0.90, 0.0001))
			}
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if req.Model == "gpt-6.1-sol" && len(req.Messages) > 0 &&
				handleSanityJudge(w, req.Model, req.Messages[len(req.Messages)-1].Content) {
				return
			}

			mu.Lock()
			chatModelsTried = append(chatModelsTried, req.Model)
			mu.Unlock()

			switch req.Model {
			case "claude-sonnet-5-5":
				// First cheap target fails -> recorded as an error on model 0; second model still measured independently.
				w.WriteHeader(http.StatusServiceUnavailable)
			case "gemini-4-neon-medium":
				writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap answer", 0.002))
			case "gpt-6.1-sol":
				writeJSON(w, http.StatusOK, chatResp(req.Model, "Comparison.\n[[SAME]]", 0.003))
			default:
				t.Errorf("unexpected model %s", req.Model)
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(2), nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           2,
		CheapModels: []string{"claude-sonnet-5-5", "gemini-4-neon-medium"},
		JudgeModel:  "gpt-6.1-sol",
		Seed:        3,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, rep.DecisionEasy)
	assert.Equal(t, 1, rep.DecisionHard)
	assert.Equal(t, 2, rep.CheapAnswered)
	assert.Equal(t, 2, rep.CheapErrors)
	assert.Equal(t, 2, rep.Judged)
	assert.Equal(t, 2, rep.VerdictSame)
	assert.Equal(t, []string{
		"claude-sonnet-5-5", "gemini-4-neon-medium", "gpt-6.1-sol",
		"claude-sonnet-5-5", "gemini-4-neon-medium", "gpt-6.1-sol",
	}, chatModelsTried)
	assert.Equal(t, 2, rep.DecisionRequests)
	assert.Equal(t, 4, rep.CheapRequests)
	assert.Equal(t, 5, rep.JudgeRequests) // 3 sanity + 2 real turns
	assert.Equal(t, 11, rep.TotalRequests)
	assert.InDelta(t, 0.0132, rep.TotalCostUSD, 1e-6)
}

// TestJudgeOrderRandomisedAndVerdictMapped verifies that the judge prompt randomizes A/B order across turns
// and maps verdicts accurately in both normal and swapped orientations (including reverse cases where cheap is better).
func TestJudgeOrderRandomisedAndVerdictMapped(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		sawCheapFirst  int
		sawRecordFirst int
	)

	// 12 turns:
	// turns 0..3: recorded is clearly better than cheap -> clearly_worse
	// turns 4..7: recorded is slightly better than cheap -> slightly_worse
	// turns 8..11: cheap is better than recorded -> same (reverse case: cheap is not worse)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.85, 0.0))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}

			if req.Model != "gpt-6.1-sol" {
				// Cheap model echoes the question index so the judge knows which turn it is.
				q := req.Messages[len(req.Messages)-1].Content
				writeJSON(w, http.StatusOK, chatResp(req.Model, "CHEAP_REPLY for "+q, 0.001))
				return
			}

			// Judge call: inspect where CHEAP_REPLY appears (Assistant A vs Assistant B).
			prompt := req.Messages[len(req.Messages)-1].Content
			if handleSanityJudge(w, req.Model, prompt) {
				return
			}
			idxA := strings.Index(prompt, "[The Start of Assistant A's Answer]")
			idxB := strings.Index(prompt, "[The Start of Assistant B's Answer]")
			idxCheap := strings.Index(prompt, "CHEAP_REPLY")
			if !assert.True(t, idxA >= 0 && idxB > idxA && idxCheap > idxA, "judge prompt must contain both answers") {
				return
			}

			cheapIsA := idxCheap < idxB
			mu.Lock()
			if cheapIsA {
				sawCheapFirst++
			} else {
				sawRecordFirst++
			}
			mu.Unlock()

			// Determine turn number from prompt.
			var turnIdx int
			for i := range 12 {
				if strings.Contains(prompt, fmt.Sprintf("recorded strong answer %d\n", i)) {
					turnIdx = i
					break
				}
			}

			var verdictTag string
			switch {
			case turnIdx < 4:
				// Recorded is clearly better.
				if cheapIsA {
					verdictTag = "[[B_CLEARLY_BETTER]]"
				} else {
					verdictTag = "[[A_CLEARLY_BETTER]]"
				}
			case turnIdx < 8:
				// Recorded is slightly better.
				if cheapIsA {
					verdictTag = "[[B_SLIGHTLY_BETTER]]"
				} else {
					verdictTag = "[[A_SLIGHTLY_BETTER]]"
				}
			default:
				// Cheap is clearly better -> mapped to VerdictSame (not worse).
				if cheapIsA {
					verdictTag = "[[A_CLEARLY_BETTER]]"
				} else {
					verdictTag = "[[B_CLEARLY_BETTER]]"
				}
			}

			writeJSON(w, http.StatusOK, chatResp(req.Model, "Short comparison.\n"+verdictTag, 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(12), nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           12,
		CheapModels: []string{"claude-sonnet-5-5"},
		JudgeModel:  "gpt-6.1-sol",
		Seed:        42,
	})
	require.NoError(t, err)
	assert.Positive(t, sawCheapFirst, "judge order should place cheap answer first on some turns")
	assert.Positive(t, sawRecordFirst, "judge order should place recorded answer first on some turns")
	assert.Equal(t, 4, rep.VerdictClearly)
	assert.Equal(t, 4, rep.VerdictSlightly)
	assert.Equal(t, 4, rep.VerdictSame)
	assert.Equal(t, 12, rep.Judged)
}

// TestSweepAndSplitDeterministicWithSeed verifies that calibration/held-out split and threshold sweep
// (0.6 to 0.9) are deterministic for a given seed and evaluate the gate correctly.
func TestSweepAndSplitDeterministicWithSeed(t *testing.T) {
	t.Parallel()

	runOnce := func(seed int64) routerbench.Report {
		t.Helper()

		var turnCounter atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/systemone":
				idx := int(turnCounter.Add(1) - 1)
				// Half easy with high conf 0.90 (good), quarter easy with low conf 0.65 (bad), quarter hard.
				switch {
				case idx%4 == 0:
					writeJSON(w, http.StatusOK, systemOneResp("easy", 0.65, 0.0))
				case idx%4 == 1:
					writeJSON(w, http.StatusOK, systemOneResp("hard", 0.85, 0.0))
				default:
					writeJSON(w, http.StatusOK, systemOneResp("easy", 0.90, 0.0))
				}
			case "/v1/chat/completions":
				var req struct {
					Model    string `json:"model"`
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
					return
				}
				if req.Model != "gpt-6.1-sol" {
					writeJSON(w, http.StatusOK, chatResp(req.Model, "CHEAP "+req.Messages[0].Content, 0.001))
					return
				}

				prompt := req.Messages[len(req.Messages)-1].Content
				if handleSanityJudge(w, req.Model, prompt) {
					return
				}
				idxB := strings.Index(prompt, "[The Start of Assistant B's Answer]")
				cheapIsA := strings.Index(prompt, "CHEAP ") < idxB

				// Turns with idx%4 == 0 are clearly worse; others are same.
				isBad := false
				for i := 0; i < 20; i += 4 {
					if strings.Contains(prompt, fmt.Sprintf("recorded strong answer %d\n", i)) {
						isBad = true
						break
					}
				}

				verdictTag := "[[SAME]]"
				if isBad {
					if cheapIsA {
						verdictTag = "[[B_CLEARLY_BETTER]]"
					} else {
						verdictTag = "[[A_CLEARLY_BETTER]]"
					}
				}
				writeJSON(w, http.StatusOK, chatResp(req.Model, verdictTag, 0.001))
			}
		}))
		defer srv.Close()

		rep, err := routerbench.Run(t.Context(), routerbench.Config{
			Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
				return syntheticTurns(20), nil
			},
			GatewayURL:  srv.URL,
			GatewayKey:  "gw_fake",
			N:           20,
			CheapModels: []string{"claude-sonnet-5-5"},
			JudgeModel:  "gpt-6.1-sol",
			Seed:        seed,
		})
		require.NoError(t, err)
		return rep
	}

	r1 := runOnce(99)
	r2 := runOnce(99)

	assert.Equal(t, 10, r1.CalibrationTurns)
	assert.Equal(t, 10, r1.HeldOutTurns)
	assert.Equal(t, r1.CalibrationSweep, r2.CalibrationSweep, "same seed must produce identical calibration sweep")
	assert.Equal(t, r1.HeldOutSweep, r2.HeldOutSweep, "same seed must produce identical held-out sweep")
	assert.Len(t, r1.CalibrationSweep, len(routerbench.SweepThresholds))
	assert.Len(t, r1.HeldOutSweep, len(routerbench.SweepThresholds))

	// At 0.60/0.65, the bad turns (conf 0.65) are routed -> clearly worse > 5%.
	// At 0.70+, only good turns (conf 0.90) are routed -> clearly worse = 0% -> chosen threshold 0.70, gate passes!
	assert.InDelta(t, 0.70, r1.Gate.ChosenThreshold, 1e-9)
	assert.InDelta(t, 0.0, r1.Gate.HeldOutClearlyWorseShare, 1e-9)
	assert.True(t, r1.Gate.Passed)
	assert.NotEmpty(t, r1.Gate.ClearlyWorseBarNote)
}

// TestPrivacyNoChatTextLeaks verifies the hard privacy rule: a distinctive marker in user text,
// recorded reply, cheap reply, and gateway error body NEVER appears in human stdout, JSON stdout, or logs.
func TestPrivacyNoChatTextLeaks(t *testing.T) {
	t.Parallel()

	const marker = "PRIVACY-CANARY-98765-DO-NOT-LEAK"

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			if calls.Add(1) == 2 {
				// Echo marker in an upstream error body to prove error bodies are never logged or surfaced.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("error echoing " + marker))
				return
			}
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.9, 0.0))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if req.Model != routerbench.DefaultJudgeModel {
				writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap reply with "+marker, 0.001))
				return
			}
			if len(req.Messages) > 0 && handleSanityJudge(w, req.Model, req.Messages[len(req.Messages)-1].Content) {
				return
			}
			writeJSON(w, http.StatusOK, chatResp(req.Model, "judge reasoning echoing "+marker+"\n[[SAME]]", 0.001))
		}
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return []routerbench.Turn{
				{
					ChatID:       "cht_priv_1",
					UserSeq:      1,
					ReplySeq:     2,
					UserText:     "secret user prompt " + marker,
					ReplyText:    "secret recorded reply " + marker,
					Model:        "claude-opus-5-5",
					SystemPrompt: "secret bot instructions and memory " + marker,
					History: []routerbench.HistoryMessage{
						{Role: "user", Content: "earlier user history " + marker},
						{Role: "assistant", Content: "earlier assistant history " + marker},
					},
				},
				{
					ChatID:       "cht_priv_2",
					UserSeq:      3,
					ReplySeq:     4,
					UserText:     "second secret " + marker,
					ReplyText:    "second reply " + marker,
					Model:        "claude-opus-5-5",
					SystemPrompt: "secret bot instructions " + marker,
				},
			}, nil
		},
		GatewayURL: srv.URL,
		GatewayKey: "gw_fake",
		Logger:     logger,
		N:          2,
		Seed:       1,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, rep.TurnsEvaluated)

	var humanOut bytes.Buffer
	require.NoError(t, routerbench.FormatReport(&humanOut, rep))

	jsonBytes, err := json.Marshal(rep)
	require.NoError(t, err)

	assert.NotContains(t, humanOut.String(), marker, "human report must never contain chat text")
	assert.NotContains(t, string(jsonBytes), marker, "JSON report must never contain chat text")
	assert.NotContains(t, logBuf.String(), marker, "logs must never contain chat text")
}

// TestDryRunMakesZeroModelCalls verifies --dry-run counts turns and estimates requests without calling any model.
func TestDryRunMakesZeroModelCalls(t *testing.T) {
	t.Parallel()

	var httpCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(5), nil
		},
		GatewayURL: srv.URL,
		GatewayKey: "gw_fake",
		N:          5,
		DryRun:     true,
		Seed:       1,
	})
	require.NoError(t, err)
	assert.True(t, rep.DryRun)
	assert.Equal(t, 5, rep.TurnsSelected)
	assert.Equal(t, 0, rep.TurnsEvaluated)
	assert.Equal(t, 5, rep.EstimatedDecisionCalls)
	assert.Equal(t, 3+5*(1+2*len(routerbench.DefaultCheapModels)), rep.EstimatedMaxGatewayCalls)
	assert.Equal(t, int32(0), httpCalls.Load(), "dry-run must make zero gateway calls")
}

// TestSafetyCapAndEarlyStop verifies --n cap enforcement and early stop on repeated gateway errors.
func TestSafetyCapAndEarlyStop(t *testing.T) {
	t.Parallel()

	// 1. N above MaxN is rejected.
	_, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return nil, nil
		},
		N: routerbench.MaxN + 1,
	})
	require.Error(t, err)

	// 2. Repeated gateway errors trigger early stop and still return partial aggregates.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			if decodeAndHandleSanity(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, chatResp("cheap", "[[SAME]]", 0.001))
			return
		}
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(10), nil
		},
		GatewayURL:           srv.URL,
		GatewayKey:           "gw_fake",
		N:                    10,
		MaxConsecutiveErrors: 3,
		Seed:                 1,
	})
	require.NoError(t, err)
	assert.True(t, rep.StoppedEarly)
	assert.NotEmpty(t, rep.StopReason)
	assert.Equal(t, 3, rep.TurnsEvaluated)
	assert.Equal(t, 3, rep.DecisionFallbacks)
	assert.Equal(t, int32(3), calls.Load())
}

// TestGateFailsWhenClearlyWorseExceedsBar verifies the reverse gate case: when held-out clearly-worse
// exceeds 5% even at the strictest threshold (0.90), Gate.Passed is false.
func TestGateFailsWhenClearlyWorseExceedsBar(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.95, 0.0))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if req.Model != "gpt-6.1-sol" {
				writeJSON(w, http.StatusOK, chatResp(req.Model, "CHEAP_BAD", 0.001))
				return
			}
			prompt := req.Messages[len(req.Messages)-1].Content
			if handleSanityJudge(w, req.Model, prompt) {
				return
			}
			idxB := strings.Index(prompt, "[The Start of Assistant B's Answer]")
			cheapIsA := strings.Index(prompt, "CHEAP_BAD") < idxB
			if cheapIsA {
				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[B_CLEARLY_BETTER]]", 0.001))
			} else {
				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[A_CLEARLY_BETTER]]", 0.001))
			}
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(6), nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           6,
		CheapModels: []string{"claude-sonnet-5-5"},
		JudgeModel:  "gpt-6.1-sol",
		Seed:        7,
	})
	require.NoError(t, err)
	assert.False(t, rep.Gate.Passed)
	assert.InDelta(t, 0.90, rep.Gate.ChosenThreshold, 1e-9)
	assert.Greater(t, rep.Gate.HeldOutClearlyWorseShare, routerbench.DefaultMaxClearlyWorseShare)
}

// TestDecisionBodyTimeoutMeasuredInLatency verifies that decision latency includes the full body read
// (and timeout wait) when headers arrive immediately but the body stalls (PR #2177 review P1 #4).
func TestDecisionBodyTimeoutMeasuredInLatency(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			if decodeAndHandleSanity(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, chatResp("cheap", "[[SAME]]", 0.001))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}

		<-r.Context().Done()
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(2), nil
		},
		GatewayURL:      srv.URL,
		GatewayKey:      "gw_fake",
		N:               2,
		DecisionTimeout: 200 * time.Millisecond,
		Seed:            1,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, rep.DecisionFallbacks)
	assert.GreaterOrEqual(t, rep.DecisionP95MS, 150.0,
		"decision latency must include body timeout wait, not stop at response headers")
	assert.False(t, rep.Gate.Passed)
}

// TestRepeatedCheapOrJudgeErrorsStopAndNeverPassGate verifies that consecutive cheap-target or judge
// failures trigger early stop and that unjudged easy turns never produce a PASS gate (PR #2177 review P1 #3).
func TestRepeatedCheapOrJudgeErrorsStopAndNeverPassGate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		failStage string
	}{
		{name: "cheap_fails_repeatedly", failStage: "cheap"},
		{name: "judge_fails_repeatedly", failStage: "judge"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/systemone":
					writeJSON(w, http.StatusOK, systemOneResp("easy", 0.95, 0.0))
				case "/v1/chat/completions":
					var req struct {
						Model    string `json:"model"`
						Messages []struct {
							Content string `json:"content"`
						} `json:"messages"`
					}
					_ = json.NewDecoder(r.Body).Decode(&req)

					if req.Model == "judge-m" {
						if len(req.Messages) > 0 &&
							handleSanityJudge(w, req.Model, req.Messages[len(req.Messages)-1].Content) {
							return
						}
						if tc.failStage == "judge" {
							w.WriteHeader(http.StatusBadGateway)
							return
						}

						writeJSON(w, http.StatusOK, chatResp(req.Model, "[[SAME]]", 0.001))
						return
					}

					if tc.failStage == "cheap" {
						w.WriteHeader(http.StatusBadGateway)
						return
					}

					writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap answer", 0.001))
				}
			}))
			defer srv.Close()

			rep, err := routerbench.Run(t.Context(), routerbench.Config{
				Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
					return syntheticTurns(12), nil
				},
				GatewayURL:           srv.URL,
				GatewayKey:           "gw_fake",
				N:                    12,
				CheapModels:          []string{"cheap-m"},
				JudgeModel:           "judge-m",
				MaxConsecutiveErrors: 5,
				Seed:                 1,
			})
			require.NoError(t, err)
			assert.True(t, rep.StoppedEarly, "repeated %s failures must stop the run early", tc.failStage)
			assert.Equal(t, 5, rep.TurnsEvaluated)
			assert.Equal(t, 0, rep.Judged)
			assert.False(t, rep.Gate.Passed, "gate must never PASS with zero judged verdicts")
			assert.Equal(t, routerbench.GateStatusInsufficientData, rep.Gate.Status)

			var human bytes.Buffer
			require.NoError(t, routerbench.FormatReport(&human, rep))
			assert.NotContains(t, human.String(), "gate: PASS")
			assert.Contains(t, human.String(), "gate: INSUFFICIENT_DATA")
		})
	}
}

// TestPercentileNearestRank verifies that latency percentiles use nearest-rank indexing matching
// modelgateway/performance.go (for N=2, p50 is the first element, not the second).
func TestPercentileNearestRank(t *testing.T) {
	t.Parallel()

	var callNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			if decodeAndHandleSanity(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, chatResp("cheap", "[[SAME]]", 0.001))
			return
		}
		if r.URL.Path == "/v1/systemone" {
			if callNum.Add(1) == 2 {
				time.Sleep(100 * time.Millisecond)
			}

			writeJSON(w, http.StatusOK, systemOneResp("hard", 0.90, 0.0))
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(2), nil
		},
		GatewayURL: srv.URL,
		GatewayKey: "gw_fake",
		N:          2,
		Seed:       1,
	})
	require.NoError(t, err)
	assert.Less(t, rep.DecisionP50MS, 50.0,
		"nearest-rank p50 of [fast, 100ms] must pick the fast latency, not the slow one")
}

// TestFormatReportShowsScoredDenominator verifies that when some easy turns fail judging, the human
// summary prints the actual scored denominator instead of claiming "% of evaluated".
func TestFormatReportShowsScoredDenominator(t *testing.T) {
	t.Parallel()

	rep := routerbench.Report{
		TurnsSelected:     2,
		TurnsEvaluated:    2,
		Seed:              1,
		DecisionEasy:      2,
		CheapAnswered:     2,
		Judged:            1,
		JudgeErrors:       1,
		VerdictClearly:    1,
		ClearlyWorseShare: 1.0,
		RoutedShare:       1.0,
	}

	var buf bytes.Buffer
	require.NoError(t, routerbench.FormatReport(&buf, rep))
	assert.Contains(t, buf.String(), "100.0% of 1 turns, incl. hard/fallback")
	assert.NotContains(t, buf.String(), "100.0% of evaluated")
}

// extractJudgeAnswers pulls Assistant A and Assistant B answers from a pairwise judge prompt.
func extractJudgeAnswers(prompt string) (string, string, bool) {
	const (
		startA = "[The Start of Assistant A's Answer]\n"
		endA   = "\n[The End of Assistant A's Answer]"
		startB = "[The Start of Assistant B's Answer]\n"
		endB   = "\n[The End of Assistant B's Answer]"
	)

	iA := strings.Index(prompt, startA)
	jA := strings.Index(prompt, endA)
	iB := strings.Index(prompt, startB)
	jB := strings.Index(prompt, endB)
	if iA < 0 || jA < iA+len(startA) || iB < 0 || jB < iB+len(startB) {
		return "", "", false
	}

	return prompt[iA+len(startA) : jA], prompt[iB+len(startB) : jB], true
}

// isSanityBadAnswer reports whether an answer is a deliberately empty or off-topic sanity-check answer.
func isSanityBadAnswer(ans string) bool {
	return strings.TrimSpace(ans) == "" || strings.Contains(strings.ToLower(ans), "banana")
}

// TestTwoCheapModelsMeasuredSeparately verifies that every model in CheapModels answers every comparable
// easy turn (no fallback between models) and receives its own separate counts in the report (issue #2214).
func TestTwoCheapModelsMeasuredSeparately(t *testing.T) {
	t.Parallel()

	var (
		mu         sync.Mutex
		cheapCalls = map[string]int{}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.90, 0.0001))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}

			if req.Model == "judge-m" {
				prompt := req.Messages[len(req.Messages)-1].Content
				ansA, ansB, ok := extractJudgeAnswers(prompt)
				if ok && isSanityBadAnswer(ansA) {
					writeJSON(w, http.StatusOK, chatResp(req.Model, "[[B_CLEARLY_BETTER]]", 0.001))
					return
				}
				if ok && isSanityBadAnswer(ansB) {
					writeJSON(w, http.StatusOK, chatResp(req.Model, "[[A_CLEARLY_BETTER]]", 0.001))
					return
				}

				// cheap-a is judged SAME; cheap-b is judged CLEARLY_WORSE.
				if strings.Contains(ansA, "REPLY_FROM_CHEAP_B") {
					writeJSON(w, http.StatusOK, chatResp(req.Model, "[[B_CLEARLY_BETTER]]", 0.001))
					return
				}
				if strings.Contains(ansB, "REPLY_FROM_CHEAP_B") {
					writeJSON(w, http.StatusOK, chatResp(req.Model, "[[A_CLEARLY_BETTER]]", 0.001))
					return
				}

				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[SAME]]", 0.001))
				return
			}

			mu.Lock()
			cheapCalls[req.Model]++
			mu.Unlock()

			switch req.Model {
			case "cheap-a":
				writeJSON(w, http.StatusOK, chatResp(req.Model, "REPLY_FROM_CHEAP_A", 0.001))
			case "cheap-b":
				writeJSON(w, http.StatusOK, chatResp(req.Model, "REPLY_FROM_CHEAP_B", 0.002))
			default:
				t.Errorf("unexpected model %s", req.Model)
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(4), nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           4,
		CheapModels: []string{"cheap-a", "cheap-b"},
		JudgeModel:  "judge-m",
		Seed:        5,
	})
	require.NoError(t, err)

	mu.Lock()
	callsA := cheapCalls["cheap-a"]
	callsB := cheapCalls["cheap-b"]
	mu.Unlock()

	assert.Equal(t, 4, callsA, "cheap-a must answer all 4 comparable turns")
	assert.Equal(t, 4, callsB, "cheap-b must answer all 4 comparable turns (no fallback between models)")

	raw, err := json.Marshal(rep)
	require.NoError(t, err)

	var decoded struct {
		Models []struct {
			Model          string `json:"model"`
			CheapAnswered  int    `json:"cheap_answered"`
			Judged         int    `json:"judged"`
			VerdictSame    int    `json:"verdict_same"`
			VerdictClearly int    `json:"verdict_clearly_worse"`
			Gate           struct {
				Status string `json:"status"`
			} `json:"gate"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Len(t, decoded.Models, 2, "report must include separate per-model metrics for each cheap model")

	assert.Equal(t, "cheap-a", decoded.Models[0].Model)
	assert.Equal(t, 4, decoded.Models[0].CheapAnswered)
	assert.Equal(t, 4, decoded.Models[0].Judged)
	assert.Equal(t, 4, decoded.Models[0].VerdictSame)
	assert.Equal(t, 0, decoded.Models[0].VerdictClearly)
	assert.Equal(t, routerbench.GateStatusPass, decoded.Models[0].Gate.Status)

	assert.Equal(t, "cheap-b", decoded.Models[1].Model)
	assert.Equal(t, 4, decoded.Models[1].CheapAnswered)
	assert.Equal(t, 4, decoded.Models[1].Judged)
	assert.Equal(t, 0, decoded.Models[1].VerdictSame)
	assert.Equal(t, 4, decoded.Models[1].VerdictClearly)
	assert.Equal(t, routerbench.GateStatusFail, decoded.Models[1].Gate.Status)
}

// TestJudgeSanityFailureStopsRunWithInsufficientData verifies the reverse sanity-check case:
// a broken judge that says [[SAME]] even for an empty/off-topic answer causes the run to stop
// with INSUFFICIENT_DATA and send zero real turns to the judge or cheap models (issue #2214).
func TestJudgeSanityFailureStopsRunWithInsufficientData(t *testing.T) {
	t.Parallel()

	var (
		decisionCalls atomic.Int32
		cheapCalls    atomic.Int32
		turnJudge     atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			decisionCalls.Add(1)
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.95, 0.0001))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}

			if req.Model == "judge-m" {
				prompt := req.Messages[len(req.Messages)-1].Content
				if strings.Contains(prompt, "synthetic question") {
					turnJudge.Add(1)
				}
				// Broken judge: always returns [[SAME]], even for empty/off-topic answers.
				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[SAME]]", 0.001))
				return
			}

			cheapCalls.Add(1)
			writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap answer", 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return syntheticTurns(4), nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           4,
		CheapModels: []string{"cheap-a"},
		JudgeModel:  "judge-m",
		Seed:        1,
	})
	require.NoError(t, err)
	assert.Equal(t, routerbench.GateStatusInsufficientData, rep.Gate.Status,
		"judge failing sanity check must return INSUFFICIENT_DATA")
	assert.False(t, rep.Gate.Passed)
	assert.Equal(t, int32(0), turnJudge.Load(), "no real turn must be sent to the judge when sanity check fails")
	assert.Equal(t, int32(0), cheapCalls.Load(), "no real turn must be sent to cheap models when sanity check fails")
	assert.Equal(t, int32(0), decisionCalls.Load(), "no real turn must be sent to System One when sanity check fails")

	var human bytes.Buffer
	require.NoError(t, routerbench.FormatReport(&human, rep))
	assert.Contains(t, human.String(), "judge_sanity=fail")
}

// TestComparableHardTurnAnsweredAndJudged verifies that comparable turns classified as "hard"
// are still answered and judged for every cheap model, while the routing gate only routes "easy" turns (PR #2227 P1 #2).
func TestComparableHardTurnAnsweredAndJudged(t *testing.T) {
	t.Parallel()

	var (
		mu         sync.Mutex
		cheapCalls = map[string]int{}
		judgeCalls int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			var req struct {
				State struct {
					Message string `json:"message"`
				} `json:"state"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if strings.Contains(req.State.Message, "HARD_TURN") {
				writeJSON(w, http.StatusOK, systemOneResp("hard", 0.92, 0.0001))
				return
			}
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.92, 0.0001))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if req.Model == "judge-m" {
				prompt := req.Messages[len(req.Messages)-1].Content
				if handleSanityJudge(w, req.Model, prompt) {
					return
				}
				mu.Lock()
				judgeCalls++
				mu.Unlock()
				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[SAME]]", 0.001))
				return
			}
			mu.Lock()
			cheapCalls[req.Model]++
			mu.Unlock()
			writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap reply", 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return []routerbench.Turn{
				{ChatID: "cht_1", UserSeq: 1, ReplySeq: 2, UserText: "EASY_TURN", ReplyText: "easy reply", Model: "opus"},
				{ChatID: "cht_2", UserSeq: 1, ReplySeq: 2, UserText: "HARD_TURN", ReplyText: "hard reply", Model: "opus"},
			}, nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           2,
		CheapModels: []string{"cheap-a", "cheap-b"},
		JudgeModel:  "judge-m",
		Seed:        1,
	})
	require.NoError(t, err)

	assert.Equal(t, 2, rep.ComparableTurns)
	assert.Equal(t, 1, rep.DecisionEasy)
	assert.Equal(t, 1, rep.DecisionHard)

	mu.Lock()
	callsA, callsB, jCalls := cheapCalls["cheap-a"], cheapCalls["cheap-b"], judgeCalls
	mu.Unlock()

	assert.Equal(t, 2, callsA, "cheap-a must answer both easy and hard comparable turns")
	assert.Equal(t, 2, callsB, "cheap-b must answer both easy and hard comparable turns")
	assert.Equal(t, 4, jCalls, "judge must score both easy and hard turns for both cheap models")
	require.Len(t, rep.Models, 2)
	for _, mr := range rep.Models {
		assert.Equal(t, 2, mr.CheapAnswered, "model %s must answer both easy and hard turns", mr.Model)
		assert.Equal(t, 2, mr.Judged, "model %s must be judged on both easy and hard turns", mr.Model)
	}
}

// TestTruncatedRepliesCountedAndNotJudged verifies that cheap or judge responses with finish_reason="length"
// are counted as truncated per model, never judged or scored as valid verdicts, and never produce PASS (PR #2227 P2).
func TestTruncatedRepliesCountedAndNotJudged(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		truncateStage  string
		wantCheapTrunc int
		wantJudgeTrunc int
		wantCheapAns   int
		wantRealJudge  int32
	}{
		{
			name:           "cheap_truncated_not_judged",
			truncateStage:  "cheap",
			wantCheapTrunc: 1,
			wantJudgeTrunc: 0,
			wantCheapAns:   0,
			wantRealJudge:  0,
		},
		{
			name:           "judge_truncated_not_scored",
			truncateStage:  "judge",
			wantCheapTrunc: 0,
			wantJudgeTrunc: 1,
			wantCheapAns:   1,
			wantRealJudge:  1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var realJudgeCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/systemone":
					writeJSON(w, http.StatusOK, systemOneResp("easy", 0.95, 0.0001))
				case "/v1/chat/completions":
					var req struct {
						Model    string `json:"model"`
						Messages []struct {
							Content string `json:"content"`
						} `json:"messages"`
					}
					if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
						return
					}
					if req.Model == "judge-m" {
						prompt := req.Messages[len(req.Messages)-1].Content
						if handleSanityJudge(w, req.Model, prompt) {
							return
						}
						realJudgeCalls.Add(1)
						finishReason := "stop"
						if tc.truncateStage == "judge" {
							finishReason = "length"
						}
						writeJSON(w, http.StatusOK, map[string]any{
							"model": req.Model,
							"choices": []map[string]any{
								{"finish_reason": finishReason, "message": map[string]any{"role": "assistant", "content": "[[SAME]]"}},
							},
							"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 10, "cost": 0.001},
						})
						return
					}

					finishReason := "stop"
					if tc.truncateStage == "cheap" {
						finishReason = "length"
					}
					writeJSON(w, http.StatusOK, map[string]any{
						"model": req.Model,
						"choices": []map[string]any{
							{"finish_reason": finishReason, "message": map[string]any{"role": "assistant", "content": "partial answer"}},
						},
						"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 4096, "cost": 0.001},
					})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			rep, err := routerbench.Run(t.Context(), routerbench.Config{
				Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
					return syntheticTurns(1), nil
				},
				GatewayURL:  srv.URL,
				GatewayKey:  "gw_fake",
				N:           1,
				CheapModels: []string{"cheap-a"},
				JudgeModel:  "judge-m",
				Seed:        1,
			})
			require.NoError(t, err)

			assert.Equal(t, tc.wantRealJudge, realJudgeCalls.Load(), "truncated cheap reply must not be sent to judge")
			assert.Equal(t, tc.wantCheapAns, rep.CheapAnswered)
			assert.Equal(t, 0, rep.Judged, "truncated reply must not be counted as judged")
			assert.Equal(t, routerbench.GateStatusInsufficientData, rep.Gate.Status,
				"truncated reply must never produce PASS gate")

			raw, err := json.Marshal(rep)
			require.NoError(t, err)
			var decoded struct {
				CheapTruncated int `json:"cheap_truncated"`
				JudgeTruncated int `json:"judge_truncated"`
				Models         []struct {
					CheapTruncated int `json:"cheap_truncated"`
					JudgeTruncated int `json:"judge_truncated"`
				} `json:"models"`
			}
			require.NoError(t, json.Unmarshal(raw, &decoded))
			assert.Equal(t, tc.wantCheapTrunc, decoded.CheapTruncated)
			assert.Equal(t, tc.wantJudgeTrunc, decoded.JudgeTruncated)
			require.Len(t, decoded.Models, 1)
			assert.Equal(t, tc.wantCheapTrunc, decoded.Models[0].CheapTruncated)
			assert.Equal(t, tc.wantJudgeTrunc, decoded.Models[0].JudgeTruncated)
		})
	}
}

// TestContextAndHistoryCappedThroughRun drives routerbench.Run with a fake TurnSource and httptest gateway,
// verifying that the cheap request carries the system prompt and N earlier turns in chronological order,
// capped by HistoryTurns and HistoryMaxChars (issue #2214).
func TestContextAndHistoryCappedThroughRun(t *testing.T) {
	t.Parallel()

	type capturedMsg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}

	var (
		mu        sync.Mutex
		cheapMsgs []capturedMsg
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.90, 0.0))
		case "/v1/chat/completions":
			var req struct {
				Model    string        `json:"model"`
				Messages []capturedMsg `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if req.Model == "judge-m" {
				if handleSanityJudge(w, req.Model, req.Messages[len(req.Messages)-1].Content) {
					return
				}
				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[SAME]]", 0.001))
				return
			}
			mu.Lock()
			if len(cheapMsgs) == 0 {
				cheapMsgs = req.Messages
			}
			mu.Unlock()
			writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap reply", 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Build 12 earlier messages (6 user/assistant pairs) before the current turn.
	history := make([]routerbench.HistoryMessage, 0, 12)
	for i := 1; i <= 6; i++ {
		history = append(history,
			routerbench.HistoryMessage{Role: "user", Content: fmt.Sprintf("earlier-user-%02d", i)},
			routerbench.HistoryMessage{Role: "assistant", Content: fmt.Sprintf("earlier-bot-%02d", i)},
		)
	}

	_, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return []routerbench.Turn{
				{
					ChatID:       "cht_ctx",
					UserSeq:      13,
					ReplySeq:     14,
					UserText:     "latest-question",
					ReplyText:    "latest-answer",
					Model:        "opus",
					SystemPrompt: "SYSTEM_PROMPT_MARKER: bot instructions + dated memory",
					History:      history,
				},
			}, nil
		},
		GatewayURL:   srv.URL,
		GatewayKey:   "gw_fake",
		N:            1,
		CheapModels:  []string{"cheap-a"},
		JudgeModel:   "judge-m",
		HistoryTurns: 10,
		Seed:         1,
	})
	require.NoError(t, err)

	// 1 system + 10 newest history messages (earlier-user-02..earlier-bot-06) + 1 current user = 12.
	require.Len(t, cheapMsgs, 12)
	assert.Equal(t, "system", cheapMsgs[0].Role)
	assert.Equal(t, "SYSTEM_PROMPT_MARKER: bot instructions + dated memory", cheapMsgs[0].Content)
	assert.Equal(t, "user", cheapMsgs[1].Role)
	assert.Equal(t, "earlier-user-02", cheapMsgs[1].Content)
	assert.Equal(t, "assistant", cheapMsgs[10].Role)
	assert.Equal(t, "earlier-bot-06", cheapMsgs[10].Content)
	assert.Equal(t, "user", cheapMsgs[11].Role)
	assert.Equal(t, "latest-question", cheapMsgs[11].Content)
}

// TestToolTurnsCountedApartThroughRun drives routerbench.Run with a fake TurnSource and httptest gateway,
// verifying that tool-using turns send no cheap or judge request and are counted in needed_tools (issue #2214).
func TestToolTurnsCountedApartThroughRun(t *testing.T) {
	t.Parallel()

	var sawToolInCheap, sawToolInJudge atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.90, 0.0))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			last := req.Messages[len(req.Messages)-1].Content
			if req.Model == "judge-m" {
				if strings.Contains(last, "TOOL_TURN_QUESTION") || strings.Contains(last, "TOOL_TURN_REPLY") {
					sawToolInJudge.Store(true)
				}
				if handleSanityJudge(w, req.Model, last) {
					return
				}
				writeJSON(w, http.StatusOK, chatResp(req.Model, "[[SAME]]", 0.001))
				return
			}
			if strings.Contains(last, "TOOL_TURN_QUESTION") {
				sawToolInCheap.Store(true)
			}
			writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap reply", 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return []routerbench.Turn{
				{
					ChatID:    "cht_tool",
					UserSeq:   1,
					ReplySeq:  3,
					UserText:  "TOOL_TURN_QUESTION",
					ReplyText: "TOOL_TURN_REPLY",
					Model:     "opus",
					UsedTools: true,
				},
				{
					ChatID:    "cht_plain",
					UserSeq:   1,
					ReplySeq:  2,
					UserText:  "PLAIN_TURN_QUESTION",
					ReplyText: "PLAIN_TURN_REPLY",
					Model:     "opus",
					UsedTools: false,
				},
			}, nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		N:           2,
		CheapModels: []string{"cheap-a"},
		JudgeModel:  "judge-m",
		Seed:        1,
	})
	require.NoError(t, err)

	assert.False(t, sawToolInCheap.Load(), "tool-using turn must not be sent to cheap model")
	assert.False(t, sawToolInJudge.Load(), "tool-using turn must not be sent to judge")
	assert.Equal(t, 2, rep.TurnsSelected)
	assert.Equal(t, 1, rep.ComparableTurns)
	assert.Equal(t, 1, rep.NeededTools)
	assert.Equal(t, 1, rep.TurnsEvaluated)

	var human bytes.Buffer
	require.NoError(t, routerbench.FormatReport(&human, rep))
	assert.Contains(t, human.String(), "needed_tools=1")
	assert.Contains(t, human.String(), "excl. needed_tools")
}

// TestPrivacySystemPromptAndHistoryThroughRun drives routerbench.Run with a fake TurnSource and httptest gateway,
// verifying that neither the text report, JSON report, nor logs leak system prompt, history, or turn texts (issue #2214).
func TestPrivacySystemPromptAndHistoryThroughRun(t *testing.T) {
	t.Parallel()

	const (
		sysMarker  = "RUN-PRIVACY-SYS-MARKER-5511"
		histMarker = "RUN-PRIVACY-HIST-MARKER-5522"
		turnMarker = "RUN-PRIVACY-TURN-MARKER-5533"
	)

	var sawSys, sawHist atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/systemone":
			writeJSON(w, http.StatusOK, systemOneResp("easy", 0.90, 0.0))
		case "/v1/chat/completions":
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
				return
			}
			if req.Model == "judge-m" {
				if handleSanityJudge(w, req.Model, req.Messages[len(req.Messages)-1].Content) {
					return
				}
				writeJSON(w, http.StatusOK, chatResp(req.Model, "judge note "+turnMarker+"\n[[SAME]]", 0.001))
				return
			}
			for _, m := range req.Messages {
				if m.Role == "system" && strings.Contains(m.Content, sysMarker) {
					sawSys.Store(true)
				}
				if strings.Contains(m.Content, histMarker) {
					sawHist.Store(true)
				}
			}
			writeJSON(w, http.StatusOK, chatResp(req.Model, "cheap reply "+turnMarker, 0.001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	rep, err := routerbench.Run(t.Context(), routerbench.Config{
		Turns: func(_ context.Context, _ int) ([]routerbench.Turn, error) {
			return []routerbench.Turn{
				{
					ChatID:       "cht_priv_run",
					UserSeq:      3,
					ReplySeq:     4,
					UserText:     "current " + turnMarker,
					ReplyText:    "recorded " + turnMarker,
					Model:        "opus",
					SystemPrompt: "secret bot prompt " + sysMarker,
					History: []routerbench.HistoryMessage{
						{Role: "user", Content: "earlier " + histMarker},
						{Role: "assistant", Content: "earlier reply " + histMarker},
					},
				},
			}, nil
		},
		GatewayURL:  srv.URL,
		GatewayKey:  "gw_fake",
		Logger:      logger,
		N:           1,
		CheapModels: []string{"cheap-a"},
		JudgeModel:  "judge-m",
		Seed:        1,
	})
	require.NoError(t, err)

	assert.True(t, sawSys.Load(), "cheap model must receive the system prompt")
	assert.True(t, sawHist.Load(), "cheap model must receive earlier history")

	var human bytes.Buffer
	require.NoError(t, routerbench.FormatReport(&human, rep))
	jsonBytes, err := json.Marshal(rep)
	require.NoError(t, err)

	for _, m := range []string{sysMarker, histMarker, turnMarker} {
		assert.NotContains(t, human.String(), m, "text report must never leak %s", m)
		assert.NotContains(t, string(jsonBytes), m, "JSON report must never leak %s", m)
		assert.NotContains(t, logBuf.String(), m, "logs must never leak %s", m)
	}
}
