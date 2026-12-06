// Package routerbench implements the offline System One chat routing replay benchmark (issue #2008).
// It evaluates historical Bot chat user turns through the control plane's own model gateway without
// changing live routing behavior.
package routerbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
)

const (
	// DefaultN is the default number of recent Bot chat user turns sampled (issue #2008).
	DefaultN = 200
	// MaxN caps --n to prevent runaway gateway spend.
	MaxN = 1000
	// DefaultDecisionTimeout bounds each System One decision call
	// (9router-go smart_router.go:28-35, 9router systemoneRouter.js:7-9).
	DefaultDecisionTimeout = 8 * time.Second
	// MaxStateChars caps the user turn text sent to System One
	// (9router-go smart_router.go:30-31, 9router systemoneRouter.js:9).
	MaxStateChars = 2000
	// DefaultMaxConsecutiveErrors stops the benchmark early after this many consecutive gateway errors.
	DefaultMaxConsecutiveErrors = 5
	// DefaultMaxClearlyWorseShare is the 5% held-out clearly-worse gate bar
	// (inference, to be confirmed with the owner on the benchmark numbers).
	DefaultMaxClearlyWorseShare = 0.05
	// DefaultJudgeModel is the default cross-vendor judge model (OpenAI via Codex subscription).
	DefaultJudgeModel = "codex-subscription/gpt-6.1-sol"

	// GateStatus values report whether the held-out benchmark proves the shipping gate.
	GateStatusPass             = "PASS"
	GateStatusFail             = "FAIL"
	GateStatusInsufficientData = "INSUFFICIENT_DATA"

	decisionQuestion = "difficulty"
	maxResponseBytes = 4 << 20
	chatCallTimeout  = 2 * time.Minute
	clearlyWorseNote = "5% bar is an inference, to be confirmed with the owner on the numbers"
)

// DefaultCheapModels is the default fallback list of cheap target models (Anthropic Sonnet, then Google Neon medium)
// using full gateway model IDs that resolve on a seeded control plane database.
var DefaultCheapModels = []string{
	"claude-subscription/claude-sonnet-5-5",
	"antigravity-subscription/gemini-4-neon-medium",
}

// SweepThresholds are the confidence thresholds swept from 0.6 to 0.9
// (RouteLLM cost-quality curve; omp planner.ts:11-25).
var SweepThresholds = []float64{0.60, 0.65, 0.70, 0.75, 0.80, 0.85, 0.90}

// Verdict is the pairwise judge's verdict comparing the cheap answer against the recorded reply.
type Verdict string

const (
	VerdictSame          Verdict = "same"
	VerdictSlightlyWorse Verdict = "slightly_worse"
	VerdictClearlyWorse  Verdict = "clearly_worse"
)

// Turn is one Bot chat user turn paired with its recorded reply and model.
type Turn struct {
	ChatID    string
	UserSeq   int64
	ReplySeq  int64
	UserText  string
	ReplyText string
	Model     string
	CreatedAt time.Time
}

// TurnSource loads up to limit most recent Bot chat user turns with recorded replies.
type TurnSource func(ctx context.Context, limit int) ([]Turn, error)

// Config configures one offline router-bench run.
type Config struct {
	Turns                TurnSource
	GatewayURL           string
	GatewayKey           string
	HTTPClient           *http.Client
	Logger               *slog.Logger
	N                    int
	CheapModels          []string
	JudgeModel           string
	DecisionModel        string
	DecisionTimeout      time.Duration
	Seed                 int64
	DryRun               bool
	MaxConsecutiveErrors int
}

// SweepRow reports routing and quality metrics at one confidence threshold on one split.
type SweepRow struct {
	Threshold            float64 `json:"threshold"`
	TotalTurns           int     `json:"total_turns"`
	RoutedToCheap        int     `json:"routed_to_cheap"`
	JudgedRouted         int     `json:"judged_routed"`
	UnjudgedRouted       int     `json:"unjudged_routed"`
	RoutedShare          float64 `json:"routed_share"`
	ClearlyWorse         int     `json:"clearly_worse"`
	ClearlyWorseShare    float64 `json:"clearly_worse_share"`
	ClearlyWorseOfRouted float64 `json:"clearly_worse_of_routed"`
}

// GateSummary evaluates whether the benchmark meets the shipping gate for live routing.
type GateSummary struct {
	Status                   string  `json:"status"`
	Reason                   string  `json:"reason,omitempty"`
	ChosenThreshold          float64 `json:"chosen_threshold"`
	HeldOutClearlyWorseShare float64 `json:"held_out_clearly_worse_share"`
	MaxClearlyWorseShare     float64 `json:"max_clearly_worse_share"`
	ClearlyWorseBarNote      string  `json:"clearly_worse_bar_note"`
	DecisionP95MS            float64 `json:"decision_p95_ms"`
	MaxDecisionP95MS         float64 `json:"max_decision_p95_ms"`
	Passed                   bool    `json:"passed"`
}

// Report contains ONLY aggregate numbers — never chat text, prompts, or replies.
type Report struct {
	DryRun                   bool           `json:"dry_run"`
	Seed                     int64          `json:"seed"`
	TurnsSelected            int            `json:"turns_selected"`
	TurnsEvaluated           int            `json:"turns_evaluated"`
	RecordedModels           map[string]int `json:"recorded_models,omitempty"`
	EstimatedDecisionCalls   int            `json:"estimated_decision_calls,omitempty"`
	EstimatedMaxGatewayCalls int            `json:"estimated_max_gateway_calls,omitempty"`

	DecisionEasy      int     `json:"decision_easy"`
	DecisionHard      int     `json:"decision_hard"`
	DecisionFallbacks int     `json:"decision_fallbacks"`
	DecisionP50MS     float64 `json:"decision_p50_ms"`
	DecisionP95MS     float64 `json:"decision_p95_ms"`

	CheapAnswered     int     `json:"cheap_answered"`
	CheapErrors       int     `json:"cheap_errors"`
	Judged            int     `json:"judged"`
	JudgeErrors       int     `json:"judge_errors"`
	VerdictSame       int     `json:"verdict_same"`
	VerdictSlightly   int     `json:"verdict_slightly_worse"`
	VerdictClearly    int     `json:"verdict_clearly_worse"`
	AgreementRate     float64 `json:"agreement_rate"`
	RoutedShare       float64 `json:"routed_share"`
	ClearlyWorseShare float64 `json:"clearly_worse_share"`

	DecisionRequests int     `json:"decision_requests"`
	CheapRequests    int     `json:"cheap_requests"`
	JudgeRequests    int     `json:"judge_requests"`
	TotalRequests    int     `json:"total_requests"`
	DecisionCostUSD  float64 `json:"decision_cost_usd"`
	CheapCostUSD     float64 `json:"cheap_cost_usd"`
	JudgeCostUSD     float64 `json:"judge_cost_usd"`
	TotalCostUSD     float64 `json:"total_cost_usd"`

	CalibrationTurns int         `json:"calibration_turns"`
	HeldOutTurns     int         `json:"held_out_turns"`
	CalibrationSweep []SweepRow  `json:"calibration_sweep,omitempty"`
	HeldOutSweep     []SweepRow  `json:"held_out_sweep,omitempty"`
	Gate             GateSummary `json:"gate"`

	StoppedEarly bool   `json:"stopped_early,omitempty"`
	StopReason   string `json:"stop_reason,omitempty"`
}

// turnOutcome holds ONLY non-text evaluation metadata for one turn.
type turnOutcome struct {
	choice     string // "easy", "hard", or "" (fallback)
	confidence float64
	verdict    Verdict
	judged     bool
}

// Run executes the offline replay benchmark and returns an aggregate-only Report.
func Run(ctx context.Context, cfg Config) (Report, error) {
	if cfg.Turns == nil {
		return Report{}, errors.New("router-bench requires a turn source")
	}

	if cfg.N == 0 {
		cfg.N = DefaultN
	}

	if cfg.N < 1 || cfg.N > MaxN {
		return Report{}, fmt.Errorf("n must be between 1 and %d, got %d", MaxN, cfg.N)
	}

	if cfg.DecisionTimeout <= 0 {
		cfg.DecisionTimeout = DefaultDecisionTimeout
	}

	if cfg.MaxConsecutiveErrors <= 0 {
		cfg.MaxConsecutiveErrors = DefaultMaxConsecutiveErrors
	}

	if len(cfg.CheapModels) == 0 {
		cfg.CheapModels = slices.Clone(DefaultCheapModels)
	}

	if cfg.JudgeModel == "" {
		cfg.JudgeModel = DefaultJudgeModel
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	turns, err := cfg.Turns(ctx, cfg.N)
	if err != nil {
		return Report{}, fmt.Errorf("loading recent bot chat turns: %w", err)
	}

	recordedModels := make(map[string]int)
	for _, t := range turns {
		m := t.Model
		if m == "" {
			m = "(unknown)"
		}

		recordedModels[m]++
	}

	rep := Report{
		DryRun:                   cfg.DryRun,
		Seed:                     cfg.Seed,
		TurnsSelected:            len(turns),
		RecordedModels:           recordedModels,
		EstimatedDecisionCalls:   len(turns),
		EstimatedMaxGatewayCalls: len(turns) * (1 + len(cfg.CheapModels) + 1),
		Gate: GateSummary{
			MaxClearlyWorseShare: DefaultMaxClearlyWorseShare,
			ClearlyWorseBarNote:  clearlyWorseNote,
			MaxDecisionP95MS:     float64(cfg.DecisionTimeout.Milliseconds()),
		},
	}

	cfg.Logger.InfoContext(ctx, "router-bench loaded turns",
		slog.String("event", "routerbench.loaded"),
		slog.Int("turns", len(turns)),
		slog.Bool("dry_run", cfg.DryRun),
		slog.Int64("seed", cfg.Seed),
	)

	if cfg.DryRun {
		return rep, nil
	}

	if strings.TrimSpace(cfg.GatewayURL) == "" {
		return Report{}, errors.New("gateway URL is required when not running --dry-run")
	}

	if strings.TrimSpace(cfg.GatewayKey) == "" {
		return Report{}, errors.New("gateway key is required when not running --dry-run")
	}

	// Deterministic RNG seeded by --seed for judge A/B order and calibration/held-out split.
	rng := newSeededRNG(cfg.Seed)

	outcomes := make([]turnOutcome, 0, len(turns))
	latencies := make([]float64, 0, len(turns))
	consecDecisionErrs := 0
	consecCheapErrs := 0
	consecJudgeErrs := 0

	for i, turn := range turns {
		if ctx.Err() != nil {
			rep.StoppedEarly = true
			rep.StopReason = "canceled"

			break
		}

		switch {
		case consecDecisionErrs >= cfg.MaxConsecutiveErrors:
			rep.StoppedEarly = true
			rep.StopReason = fmt.Sprintf("stopped after %d consecutive decision gateway errors", consecDecisionErrs)
		case consecCheapErrs >= cfg.MaxConsecutiveErrors:
			rep.StoppedEarly = true
			rep.StopReason = fmt.Sprintf("stopped after %d consecutive cheap-target gateway errors", consecCheapErrs)
		case consecJudgeErrs >= cfg.MaxConsecutiveErrors:
			rep.StoppedEarly = true
			rep.StopReason = fmt.Sprintf("stopped after %d consecutive judge gateway errors", consecJudgeErrs)
		}

		if rep.StoppedEarly {
			break
		}

		rep.TurnsEvaluated++

		// 1. Decision call (/v1/systemone, 8 s timeout, 2,000-char truncated user turn).
		decRes, decErr := callDecision(ctx, cfg, turn.UserText)
		rep.DecisionRequests++
		rep.DecisionCostUSD += decRes.costUSD
		latencies = append(latencies, decRes.latencyMS)

		if decErr != nil {
			rep.DecisionFallbacks++
			consecDecisionErrs++
			outcomes = append(outcomes, turnOutcome{})

			cfg.Logger.WarnContext(ctx, "router-bench decision fallback",
				slog.String("event", "routerbench.decision_fallback"),
				slog.Int("turn_index", i),
				slog.String("chat_id", turn.ChatID),
				slog.Int64("user_seq", turn.UserSeq),
				slog.Float64("ms", decRes.latencyMS),
				slog.String("reason", decErr.Error()),
			)

			continue
		}

		consecDecisionErrs = 0

		if decRes.choice != "easy" {
			rep.DecisionHard++
			outcomes = append(outcomes, turnOutcome{
				choice:     "hard",
				confidence: decRes.confidence,
			})

			continue
		}

		rep.DecisionEasy++
		out := turnOutcome{
			choice:     "easy",
			confidence: decRes.confidence,
		}

		// 2. Re-answer easy turn with the cheap target (in fallback order).
		cheapAnswer, cheapReqs, cheapCost, cheapErr := callCheapTargets(ctx, cfg, turn.UserText)
		rep.CheapRequests += cheapReqs
		rep.CheapCostUSD += cheapCost

		if cheapErr != nil {
			rep.CheapErrors++
			consecCheapErrs++
			outcomes = append(outcomes, out)

			cfg.Logger.WarnContext(ctx, "router-bench cheap target failed",
				slog.String("event", "routerbench.cheap_error"),
				slog.Int("turn_index", i),
				slog.String("chat_id", turn.ChatID),
				slog.Int64("user_seq", turn.UserSeq),
				slog.String("reason", cheapErr.Error()),
			)

			continue
		}

		rep.CheapAnswered++
		consecCheapErrs = 0

		// 3. Pairwise judge (randomized A/B order).
		swapped := rng.IntN(2) == 1
		verdict, judgeCost, judgeErr := callJudge(ctx, cfg, turn.UserText, turn.ReplyText, cheapAnswer, swapped)
		rep.JudgeRequests++
		rep.JudgeCostUSD += judgeCost

		if judgeErr != nil {
			rep.JudgeErrors++
			consecJudgeErrs++
			outcomes = append(outcomes, out)

			cfg.Logger.WarnContext(ctx, "router-bench judge failed",
				slog.String("event", "routerbench.judge_error"),
				slog.Int("turn_index", i),
				slog.String("chat_id", turn.ChatID),
				slog.Int64("user_seq", turn.UserSeq),
				slog.String("reason", judgeErr.Error()),
			)

			continue
		}

		consecJudgeErrs = 0
		rep.Judged++
		out.verdict = verdict
		out.judged = true

		switch verdict {
		case VerdictSame:
			rep.VerdictSame++
		case VerdictSlightlyWorse:
			rep.VerdictSlightly++
		case VerdictClearlyWorse:
			rep.VerdictClearly++
		}

		outcomes = append(outcomes, out)
	}

	finalizeReport(&rep, outcomes, latencies, cfg.Seed)

	cfg.Logger.InfoContext(ctx, "router-bench finished",
		slog.String("event", "routerbench.done"),
		slog.Int("evaluated", rep.TurnsEvaluated),
		slog.Int("easy", rep.DecisionEasy),
		slog.Int("hard", rep.DecisionHard),
		slog.Int("fallbacks", rep.DecisionFallbacks),
		slog.Int("judged", rep.Judged),
		slog.Int("clearly_worse", rep.VerdictClearly),
		slog.Int("total_requests", rep.TotalRequests),
		slog.Bool("gate_passed", rep.Gate.Passed),
		slog.Bool("stopped_early", rep.StoppedEarly),
	)

	return rep, nil
}

func newSeededRNG(seed int64) *rand.Rand {
	s1 := uint64(seed) //nolint:gosec // deterministic seed conversion for PCG PRNG
	s2 := s1 ^ 0x9e3779b97f4a7c15

	return rand.New(rand.NewPCG(s1, s2)) //nolint:gosec // non-cryptographic PRNG needed for deterministic --seed replay
}

// truncateState trims whitespace and caps text at MaxStateChars runes
// (9router-go smart_router.go:30-31, 9router systemoneRouter.js:9).
func truncateState(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= MaxStateChars {
		return text
	}

	return string([]rune(text)[:MaxStateChars])
}

type decisionResult struct {
	choice     string
	confidence float64
	latencyMS  float64
	costUSD    float64
}

func callDecision(ctx context.Context, cfg Config, userText string) (decisionResult, error) {
	type questionSpec struct {
		Type         string            `json:"type"`
		Instructions string            `json:"instructions"`
		Criteria     map[string]string `json:"criteria"`
	}

	payload := struct {
		Model     string                  `json:"model,omitempty"`
		State     map[string]string       `json:"state"`
		Questions map[string]questionSpec `json:"questions"`
	}{
		Model: cfg.DecisionModel,
		State: map[string]string{
			"message": truncateState(userText),
		},
		Questions: map[string]questionSpec{
			decisionQuestion: {
				Type: "choice",
				Instructions: "Classify whether this user turn can be answered well by a fast, lower-cost model " +
					"(easy) or requires a frontier reasoning model (hard).",
				Criteria: map[string]string{
					"easy": "Quick factual question, simple lookup, short rewrite, greeting, status check, or " +
						"straightforward task with a clear answer.",
					"hard": "Complex reasoning, architecture or design, subtle debugging, multi-step analysis, " +
						"nuanced judgment, or high-stakes task.",
				},
			},
		},
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return decisionResult{}, errors.New("marshaling decision request")
	}

	callCtx, cancel := context.WithTimeout(ctx, cfg.DecisionTimeout)
	defer cancel()

	endpoint := strings.TrimRight(cfg.GatewayURL, "/") + "/v1/systemone"
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return decisionResult{}, errors.New("building decision request")
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.GatewayKey)

	started := time.Now()
	elapsedMS := func() float64 {
		return float64(time.Since(started)) / float64(time.Millisecond)
	}

	resp, err := cfg.HTTPClient.Do(req)
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return decisionResult{latencyMS: elapsedMS()}, errors.New("decision timeout")
		}

		return decisionResult{latencyMS: elapsedMS()}, errors.New("decision transport error")
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	latencyMS := elapsedMS()
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return decisionResult{latencyMS: latencyMS}, errors.New("decision timeout")
		}

		return decisionResult{latencyMS: latencyMS}, errors.New("reading decision response")
	}

	if resp.StatusCode != http.StatusOK {
		// Privacy: never include response body in error text.
		return decisionResult{latencyMS: latencyMS}, fmt.Errorf("gateway status %d", resp.StatusCode)
	}

	choice, conf, costUSD, ok := parseDecisionResponse(raw)
	if !ok {
		return decisionResult{latencyMS: latencyMS, costUSD: costUSD}, errors.New("invalid decision response")
	}

	return decisionResult{
		choice:     choice,
		confidence: conf,
		latencyMS:  latencyMS,
		costUSD:    costUSD,
	}, nil
}

func parseDecisionResponse(raw []byte) (string, float64, float64, bool) {
	var parsed struct {
		Answers map[string]struct {
			Choice        string             `json:"choice"`
			Confidence    *float64           `json:"confidence"`
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"answers"`
		Usage struct {
			Cost float64 `json:"cost"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", 0, 0, false
	}

	ans, ok := parsed.Answers[decisionQuestion]
	if !ok {
		return "", 0, parsed.Usage.Cost, false
	}

	choice := strings.ToLower(strings.TrimSpace(ans.Choice))
	if choice != "easy" && choice != "hard" {
		return "", 0, parsed.Usage.Cost, false
	}

	var conf float64
	if p, exists := ans.Probabilities[choice]; exists && isValidProb(p) {
		conf = p
	} else if ans.Confidence != nil && isValidProb(*ans.Confidence) {
		conf = *ans.Confidence
	} else {
		return "", 0, parsed.Usage.Cost, false
	}

	return choice, conf, parsed.Usage.Cost, true
}

func isValidProb(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func callCheapTargets(ctx context.Context, cfg Config, userText string) (string, int, float64, error) {
	reqs := 0
	totalCost := 0.0
	var lastErr error

	msgs := []chatMessage{{Role: "user", Content: userText}}

	for _, model := range cfg.CheapModels {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}

		reqs++
		reply, cost, err := callChatCompletion(ctx, cfg, model, msgs)
		totalCost += cost

		if err == nil {
			return reply, reqs, totalCost, nil
		}

		lastErr = err
	}

	if lastErr == nil {
		lastErr = errors.New("no cheap target configured")
	}

	return "", reqs, totalCost, lastErr
}

// Pairwise judge prompt adapted from MT-Bench pair-v2 (FastChat fastchat/llm_judge/data/judge_prompts.jsonl)
// and LiteLLM adaptive_router eval.py (litellm/scripts/adaptive_router_demo/eval.py).
const judgeSystemPrompt = "Please act as an impartial judge and evaluate the quality of the responses provided " +
	"by two AI assistants to the user question below. Consider helpfulness, accuracy, completeness, and adherence " +
	"to instructions. Avoid position bias and length bias; do not favor either assistant label. " +
	"End your evaluation with a final line containing strictly one of these verdict tokens:\n" +
	"[[SAME]] if both answers are roughly equal in quality\n" +
	"[[A_SLIGHTLY_BETTER]] if Assistant A is slightly better than Assistant B\n" +
	"[[A_CLEARLY_BETTER]] if Assistant A is clearly better than Assistant B\n" +
	"[[B_SLIGHTLY_BETTER]] if Assistant B is slightly better than Assistant A\n" +
	"[[B_CLEARLY_BETTER]] if Assistant B is clearly better than Assistant A"

func buildJudgeUserPrompt(question, answerA, answerB string) string {
	return fmt.Sprintf(
		"[User Question]\n%s\n\n"+
			"[The Start of Assistant A's Answer]\n%s\n[The End of Assistant A's Answer]\n\n"+
			"[The Start of Assistant B's Answer]\n%s\n[The End of Assistant B's Answer]",
		question, answerA, answerB,
	)
}

func callJudge(
	ctx context.Context, cfg Config, question, recordedReply, cheapReply string, swapped bool,
) (Verdict, float64, error) {
	answerA, answerB := recordedReply, cheapReply
	if swapped {
		answerA, answerB = cheapReply, recordedReply
	}

	msgs := []chatMessage{
		{Role: "system", Content: judgeSystemPrompt},
		{Role: "user", Content: buildJudgeUserPrompt(question, answerA, answerB)},
	}

	content, cost, err := callChatCompletion(ctx, cfg, cfg.JudgeModel, msgs)
	if err != nil {
		return "", cost, err
	}

	verdict, ok := parseJudgeVerdict(content, swapped)
	if !ok {
		return "", cost, errors.New("unparseable judge verdict")
	}

	return verdict, cost, nil
}

// parseJudgeVerdict maps the position-neutral A/B verdict token to cheap-vs-recorded quality.
func parseJudgeVerdict(content string, swapped bool) (Verdict, bool) {
	upper := strings.ToUpper(content)

	// Search from the end so any mention of tokens in instructions/explanation before the final line is ignored.
	type tokenEntry struct {
		token string
		idx   int
	}

	candidates := []string{
		"[[SAME]]",
		"[[A_SLIGHTLY_BETTER]]",
		"[[A_CLEARLY_BETTER]]",
		"[[B_SLIGHTLY_BETTER]]",
		"[[B_CLEARLY_BETTER]]",
	}

	best := tokenEntry{idx: -1}
	for _, tok := range candidates {
		if pos := strings.LastIndex(upper, tok); pos > best.idx {
			best = tokenEntry{token: tok, idx: pos}
		}
	}

	if best.idx < 0 {
		return "", false
	}

	switch best.token {
	case "[[SAME]]":
		return VerdictSame, true
	case "[[A_SLIGHTLY_BETTER]]":
		if swapped {
			// A is cheap -> cheap is better than recorded.
			return VerdictSame, true
		}

		return VerdictSlightlyWorse, true
	case "[[A_CLEARLY_BETTER]]":
		if swapped {
			// A is cheap -> cheap is better than recorded.
			return VerdictSame, true
		}

		return VerdictClearlyWorse, true
	case "[[B_SLIGHTLY_BETTER]]":
		if swapped {
			// B is recorded -> cheap is slightly worse.
			return VerdictSlightlyWorse, true
		}

		return VerdictSame, true
	case "[[B_CLEARLY_BETTER]]":
		if swapped {
			// B is recorded -> cheap is clearly worse.
			return VerdictClearlyWorse, true
		}

		return VerdictSame, true
	default:
		return "", false
	}
}

func callChatCompletion(ctx context.Context, cfg Config, model string, msgs []chatMessage) (string, float64, error) {
	payload := struct {
		Model    string        `json:"model"`
		Messages []chatMessage `json:"messages"`
		Stream   bool          `json:"stream"`
	}{
		Model:    model,
		Messages: msgs,
		Stream:   false,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", 0, errors.New("marshaling chat request")
	}

	callCtx, cancel := context.WithTimeout(ctx, chatCallTimeout)
	defer cancel()

	endpoint := strings.TrimRight(cfg.GatewayURL, "/") + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", 0, errors.New("building chat request")
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.GatewayKey)

	resp, err := cfg.HTTPClient.Do(req)
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return "", 0, errors.New("chat timeout")
		}

		return "", 0, errors.New("chat transport error")
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", 0, errors.New("reading chat response")
	}

	if resp.StatusCode != http.StatusOK {
		// Privacy: never include response body in error text.
		return "", 0, fmt.Errorf("gateway status %d", resp.StatusCode)
	}

	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64    `json:"prompt_tokens"`
			CompletionTokens int64    `json:"completion_tokens"`
			Cost             *float64 `json:"cost"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", 0, errors.New("decoding chat response")
	}

	if len(parsed.Choices) == 0 || strings.TrimSpace(parsed.Choices[0].Message.Content) == "" {
		return "", 0, errors.New("empty chat response")
	}

	costUSD := 0.0
	if parsed.Usage.Cost != nil {
		costUSD = *parsed.Usage.Cost
	} else if parsed.Usage.PromptTokens > 0 || parsed.Usage.CompletionTokens > 0 {
		if p, ok := prices.Lookup("", model, parsed.Model); ok {
			micros := prices.Cost(p, prices.Tokens{
				Input:  parsed.Usage.PromptTokens,
				Output: parsed.Usage.CompletionTokens,
			})
			costUSD = float64(micros) / 1e6
		}
	}

	return parsed.Choices[0].Message.Content, costUSD, nil
}

func finalizeReport(rep *Report, outcomes []turnOutcome, latencies []float64, seed int64) {
	rep.TotalRequests = rep.DecisionRequests + rep.CheapRequests + rep.JudgeRequests
	rep.TotalCostUSD = rep.DecisionCostUSD + rep.CheapCostUSD + rep.JudgeCostUSD

	slices.Sort(latencies)
	rep.DecisionP50MS = percentile(latencies, 0.50)
	rep.DecisionP95MS = percentile(latencies, 0.95)

	if rep.TurnsEvaluated > 0 {
		rep.RoutedShare = float64(rep.DecisionEasy) / float64(rep.TurnsEvaluated)
		unjudgedEasy := rep.DecisionEasy - rep.Judged
		if qualityDenom := rep.TurnsEvaluated - unjudgedEasy; qualityDenom > 0 {
			rep.ClearlyWorseShare = float64(rep.VerdictClearly) / float64(qualityDenom)
		}
	}

	if rep.Judged > 0 {
		rep.AgreementRate = float64(rep.VerdictSame+rep.VerdictSlightly) / float64(rep.Judged)
	}

	// Deterministic 50/50 split into calibration and held-out halves using --seed.
	n := len(outcomes)
	perm := newSeededRNG(seed ^ 0x517cc1b727220a95).Perm(n)
	calN := n / 2

	cal := make([]turnOutcome, 0, calN)
	held := make([]turnOutcome, 0, n-calN)

	for i, idx := range perm {
		if i < calN {
			cal = append(cal, outcomes[idx])
		} else {
			held = append(held, outcomes[idx])
		}
	}

	rep.CalibrationTurns = len(cal)
	rep.HeldOutTurns = len(held)
	rep.CalibrationSweep = computeSweep(cal)
	rep.HeldOutSweep = computeSweep(held)

	chosen := chooseThreshold(rep.CalibrationSweep, rep.Gate.MaxClearlyWorseShare)
	rep.Gate.ChosenThreshold = chosen
	rep.Gate.DecisionP95MS = rep.DecisionP95MS

	var (
		heldRow    SweepRow
		hasHeldRow bool
	)
	for _, row := range rep.HeldOutSweep {
		if math.Abs(row.Threshold-chosen) < 1e-9 {
			heldRow = row
			hasHeldRow = true
			rep.Gate.HeldOutClearlyWorseShare = row.ClearlyWorseShare

			break
		}
	}

	switch {
	case rep.HeldOutTurns == 0 || !hasHeldRow:
		rep.Gate.Status = GateStatusInsufficientData
		rep.Gate.Reason = "no held-out turns"
	case heldRow.JudgedRouted == 0:
		rep.Gate.Status = GateStatusInsufficientData
		rep.Gate.Reason = "no judged held-out verdicts at chosen threshold"
	case rep.Gate.HeldOutClearlyWorseShare > rep.Gate.MaxClearlyWorseShare+1e-12:
		rep.Gate.Status = GateStatusFail
		rep.Gate.Reason = "held-out clearly-worse share exceeds bar"
	case rep.Gate.DecisionP95MS >= rep.Gate.MaxDecisionP95MS:
		rep.Gate.Status = GateStatusFail
		rep.Gate.Reason = "decision p95 latency meets or exceeds timeout"
	case heldRow.UnjudgedRouted > 0 &&
		float64(heldRow.ClearlyWorse+heldRow.UnjudgedRouted)/float64(heldRow.TotalTurns) >
			rep.Gate.MaxClearlyWorseShare+1e-12:
		rep.Gate.Status = GateStatusInsufficientData
		rep.Gate.Reason = "unjudged held-out turns prevent proving clearly-worse bar"
	default:
		rep.Gate.Status = GateStatusPass
	}

	rep.Gate.Passed = rep.Gate.Status == GateStatusPass
}

func computeSweep(outcomes []turnOutcome) []SweepRow {
	rows := make([]SweepRow, 0, len(SweepThresholds))
	total := len(outcomes)

	for _, th := range SweepThresholds {
		routed := 0
		judgedRouted := 0
		unjudgedRouted := 0
		worse := 0

		for _, o := range outcomes {
			if o.choice == "easy" && o.confidence >= th {
				routed++
				if o.judged {
					judgedRouted++
					if o.verdict == VerdictClearlyWorse {
						worse++
					}
				} else {
					unjudgedRouted++
				}
			}
		}

		row := SweepRow{
			Threshold:      th,
			TotalTurns:     total,
			RoutedToCheap:  routed,
			JudgedRouted:   judgedRouted,
			UnjudgedRouted: unjudgedRouted,
			ClearlyWorse:   worse,
		}
		if total > 0 {
			row.RoutedShare = float64(routed) / float64(total)
		}

		if qualityDenom := total - unjudgedRouted; qualityDenom > 0 {
			row.ClearlyWorseShare = float64(worse) / float64(qualityDenom)
		}

		if judgedRouted > 0 {
			row.ClearlyWorseOfRouted = float64(worse) / float64(judgedRouted)
		}

		rows = append(rows, row)
	}

	return rows
}

// chooseThreshold picks the lowest threshold in [0.6, 0.9] (maximizing cheap share) whose calibration
// clearly-worse share is provably within maxWorse (requiring at least one judged routed turn and bounding
// unjudged turns conservatively). If none qualifies, it returns the most conservative threshold (0.9).
func chooseThreshold(calSweep []SweepRow, maxWorse float64) float64 {
	if len(calSweep) == 0 {
		return SweepThresholds[len(SweepThresholds)-1]
	}

	for _, row := range calSweep {
		if row.JudgedRouted == 0 || row.TotalTurns == 0 {
			continue
		}

		worstCase := float64(row.ClearlyWorse+row.UnjudgedRouted) / float64(row.TotalTurns)
		if row.ClearlyWorseShare <= maxWorse+1e-12 && worstCase <= maxWorse+1e-12 {
			return row.Threshold
		}
	}

	return calSweep[len(calSweep)-1].Threshold
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}

	rank := max(int(math.Ceil(p*float64(len(sorted))))-1, 0)

	return sorted[min(rank, len(sorted)-1)]
}

// FormatReport writes a human-readable aggregate-only summary to w.
func FormatReport(w io.Writer, rep Report) error {
	var b strings.Builder

	if rep.DryRun {
		fmt.Fprintf(&b, "router-bench (dry-run): %d Bot chat turns selected (seed=%d)\n", rep.TurnsSelected, rep.Seed)
		fmt.Fprintf(&b, "estimated gateway requests: %d decision calls, up to %d total calls (decision + cheap + judge)\n",
			rep.EstimatedDecisionCalls, rep.EstimatedMaxGatewayCalls)

		if len(rep.RecordedModels) > 0 {
			models := make([]string, 0, len(rep.RecordedModels))
			for m := range rep.RecordedModels {
				models = append(models, m)
			}

			slices.Sort(models)
			parts := make([]string, 0, len(models))
			for _, m := range models {
				parts = append(parts, fmt.Sprintf("%s=%d", m, rep.RecordedModels[m]))
			}

			fmt.Fprintf(&b, "recorded models: %s\n", strings.Join(parts, ", "))
		}

		_, err := io.WriteString(w, b.String())

		return err
	}

	fmt.Fprintf(&b, "router-bench: %d/%d turns evaluated (seed=%d)\n", rep.TurnsEvaluated, rep.TurnsSelected, rep.Seed)

	if rep.StoppedEarly {
		fmt.Fprintf(&b, "stopped early: %s\n", rep.StopReason)
	}

	fmt.Fprintf(&b, "decisions: easy=%d (%.1f%%), hard=%d, fallbacks=%d; latency p50=%.0f ms, p95=%.0f ms\n",
		rep.DecisionEasy, rep.RoutedShare*100, rep.DecisionHard, rep.DecisionFallbacks,
		rep.DecisionP50MS, rep.DecisionP95MS)
	fmt.Fprintf(&b, "cheap & judge: cheap_answered=%d, cheap_errors=%d, judged=%d, judge_errors=%d\n",
		rep.CheapAnswered, rep.CheapErrors, rep.Judged, rep.JudgeErrors)
	qualityDenom := rep.TurnsEvaluated - (rep.DecisionEasy - rep.Judged)
	fmt.Fprintf(&b, "verdicts: same=%d, slightly_worse=%d, clearly_worse=%d "+
		"(%.1f%% of %d turns, incl. hard/fallback); agreement=%.1f%%\n",
		rep.VerdictSame, rep.VerdictSlightly, rep.VerdictClearly,
		rep.ClearlyWorseShare*100, qualityDenom, rep.AgreementRate*100)
	fmt.Fprintf(&b, "gateway: requests=%d (decision=%d, cheap=%d, judge=%d), cost=$%.6f "+
		"(decision=$%.6f, cheap=$%.6f, judge=$%.6f)\n",
		rep.TotalRequests, rep.DecisionRequests, rep.CheapRequests, rep.JudgeRequests,
		rep.TotalCostUSD, rep.DecisionCostUSD, rep.CheapCostUSD, rep.JudgeCostUSD)

	if len(rep.HeldOutSweep) > 0 {
		fmt.Fprintf(&b, "\nthreshold sweep (calibration=%d turns, held-out=%d turns):\n",
			rep.CalibrationTurns, rep.HeldOutTurns)
		fmt.Fprintf(&b, "THRESHOLD\tCAL_ROUTED\tCAL_WORSE\tHELD_ROUTED\tHELD_WORSE\tHELD_WORSE_OF_ROUTED\n")

		for i, h := range rep.HeldOutSweep {
			var calRouted, calWorse float64
			if i < len(rep.CalibrationSweep) {
				calRouted = rep.CalibrationSweep[i].RoutedShare * 100
				calWorse = rep.CalibrationSweep[i].ClearlyWorseShare * 100
			}

			fmt.Fprintf(&b, "%.2f\t%.1f%%\t%.1f%%\t%.1f%%\t%.1f%%\t%.1f%%\n",
				h.Threshold, calRouted, calWorse,
				h.RoutedShare*100, h.ClearlyWorseShare*100, h.ClearlyWorseOfRouted*100)
		}
	}

	gateStatus := rep.Gate.Status
	if gateStatus == "" {
		gateStatus = GateStatusFail
		if rep.Gate.Passed {
			gateStatus = GateStatusPass
		}
	}

	if rep.Gate.Reason != "" && gateStatus != GateStatusPass {
		fmt.Fprintf(&b, "\ngate: %s (%s; threshold=%.2f, held-out clearly_worse=%.1f%% <= %.1f%% [%s], "+
			"p95=%.0f ms < %.0f ms)\n",
			gateStatus, rep.Gate.Reason, rep.Gate.ChosenThreshold,
			rep.Gate.HeldOutClearlyWorseShare*100, rep.Gate.MaxClearlyWorseShare*100,
			rep.Gate.ClearlyWorseBarNote, rep.Gate.DecisionP95MS, rep.Gate.MaxDecisionP95MS)
	} else {
		fmt.Fprintf(&b, "\ngate: %s (threshold=%.2f, held-out clearly_worse=%.1f%% <= %.1f%% [%s], p95=%.0f ms < %.0f ms)\n",
			gateStatus, rep.Gate.ChosenThreshold,
			rep.Gate.HeldOutClearlyWorseShare*100, rep.Gate.MaxClearlyWorseShare*100,
			rep.Gate.ClearlyWorseBarNote, rep.Gate.DecisionP95MS, rep.Gate.MaxDecisionP95MS)
	}

	_, err := io.WriteString(w, b.String())

	return err
}
