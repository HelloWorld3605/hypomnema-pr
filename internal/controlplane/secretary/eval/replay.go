package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/inbox"
)

const defaultDecisionDeadline = 4 * time.Second

// RunTriageClaude wakes a real read-only Routine run on w and runs Claude Code against w's real agentapi server
// via the self-invoked stdio MCP bridge (HYPOMNEMA_EVAL_MCP_BRIDGE=1).
func RunTriageClaude(ctx context.Context, tb testing.TB, w *World, claudeBin, model, checkText string,
) (RunResult, error) {
	tb.Helper()

	if claudeBin == "" {
		claudeBin = "claude"
	}

	piToken, _, prompt, err := w.Wake(ctx, checkText)
	if err != nil {
		return RunResult{}, err
	}

	exe, err := os.Executable()
	if err != nil {
		return RunResult{}, fmt.Errorf("resolving eval executable for MCP bridge: %w", err)
	}

	dir := tb.TempDir()
	mcpPath := filepath.Join(dir, "mcp.json")
	mcpCfg := map[string]any{
		"mcpServers": map[string]any{
			"thuky": map[string]any{
				"command": exe,
				"args":    []string{},
				"env": map[string]string{
					EnvMCPBridge: "1",
					EnvServerURL: w.Server.URL,
					EnvToken:     piToken,
				},
			},
		},
	}

	mcpBytes, err := json.Marshal(mcpCfg)
	if err != nil {
		return RunResult{}, err
	}

	if err := os.WriteFile(mcpPath, mcpBytes, 0o600); err != nil {
		return RunResult{}, err
	}

	args := []string{
		"-p",
		"--strict-mcp-config",
		"--mcp-config", mcpPath,
		"--allowedTools", "mcp__thuky",
		"--disallowedTools", "Bash,Edit,Write,Read,Glob,Grep,WebFetch,WebSearch,Task",
		"--output-format", "json",
		"--append-system-prompt", w.ToolGuide(ctx),
	}
	if model != "" {
		args = append(args, "--model", model)
	}

	runCtx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(runCtx, claudeBin, args...) //nolint:gosec // manual eval invokes configured claude binary
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return RunResult{}, fmt.Errorf("claude failed: %w\nstderr: %s\nstdout: %s", err, stderr.String(), stdout.String())
	}

	var parsed struct {
		Result       string                     `json:"result"`
		TotalCostUSD float64                    `json:"total_cost_usd"`
		ModelUsage   map[string]json.RawMessage `json:"modelUsage"`
	}
	_ = json.Unmarshal(stdout.Bytes(), &parsed)

	models := make([]string, 0, len(parsed.ModelUsage))
	for m := range parsed.ModelUsage {
		models = append(models, m)
	}
	slices.Sort(models)

	items, err := w.Items(ctx)
	if err != nil {
		return RunResult{}, err
	}

	notes, err := w.Notes(ctx)
	if err != nil {
		return RunResult{}, err
	}

	return RunResult{
		Calls:  w.Calls(),
		Items:  items,
		Notes:  notes,
		Answer: parsed.Result,
		Models: models,
		Cost:   parsed.TotalCostUSD,
	}, nil
}

// RunFakeTriage is a deterministic stand-in for Claude Code in CI decision replay tests (replacing triage-fake-claude.mjs):
// it wakes the real read-only Routine run and adds one proposed Inbox item via real agentapi for each "- ..." line.
func RunFakeTriage(ctx context.Context, w *World, checkText string) (RunResult, error) {
	piToken, _, _, err := w.Wake(ctx, checkText)
	if err != nil {
		return RunResult{}, err
	}

	added := 0
	for line := range strings.SplitSeq(checkText, "\n") {
		if !strings.HasPrefix(line, "- ") {
			continue
		}

		title := line[2:]
		if len(title) > 118 {
			title = title[:118]
		}

		_, text, isErr, err := w.CallTool(ctx, piToken, "inbox_add", map[string]any{
			"title": "Look at " + title,
		})
		if err != nil {
			return RunResult{}, err
		}

		if isErr {
			return RunResult{}, fmt.Errorf("fake triage inbox_add refused: %s", text)
		}

		added++
	}

	items, err := w.Items(ctx)
	if err != nil {
		return RunResult{}, err
	}

	notes, err := w.Notes(ctx)
	if err != nil {
		return RunResult{}, err
	}

	return RunResult{
		Calls:  w.Calls(),
		Items:  items,
		Notes:  notes,
		Answer: fmt.Sprintf("Added %d items.", added),
		Models: []string{"fake-triage"},
	}, nil
}

// NoRunResult returns the unchanged world state when the pre-check did not wake the Bot.
func NoRunResult(ctx context.Context, w *World) (RunResult, error) {
	items, err := w.Items(ctx)
	if err != nil {
		return RunResult{}, err
	}

	notes, err := w.Notes(ctx)
	if err != nil {
		return RunResult{}, err
	}

	return RunResult{Items: items, Notes: notes}, nil
}

// GatewayDecide returns an inbox.TriageDecider calling POST /v1/systemone on the model gateway.
func GatewayDecide(gatewayURL, key, model string, client *http.Client) inbox.TriageDecider {
	if client == nil {
		client = &http.Client{}
	}

	endpoint := strings.TrimRight(gatewayURL, "/") + "/v1/systemone"

	return func(ctx context.Context, body []byte) ([]byte, error) {
		payload := body
		if model != "" {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(body, &obj); err != nil {
				return nil, err
			}

			rawModel, err := json.Marshal(model)
			if err != nil {
				return nil, err
			}

			obj["model"] = rawModel
			payload, err = json.Marshal(obj)
			if err != nil {
				return nil, err
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)

		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()

		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			snippet := string(respBody)
			if len(snippet) > 300 {
				snippet = snippet[:300]
			}

			return nil, fmt.Errorf("the gateway answered %d: %s", resp.StatusCode, snippet)
		}

		return respBody, nil
	}
}

// TriageRunner executes one triage run on w given the pre-check output.
type TriageRunner func(ctx context.Context, w *World, checkText string) (RunResult, error)

// ReplayOptions configures ReplayDecisions.
type ReplayOptions struct {
	Decide     inbox.TriageDecider
	Runner     TriageRunner
	Prompt     string
	Layout     string
	Deadline   time.Duration
	Wait       time.Duration
	BeforeCase func(Case)
}

// ReplayAnswer records one System One decision model call during replay.
type ReplayAnswer struct {
	MS          float64 `json:"ms"`
	Model       string  `json:"model,omitempty"`
	Choice      string  `json:"choice,omitempty"`
	P           float64 `json:"p,omitempty"`
	Late        bool    `json:"late,omitempty"`
	Error       string  `json:"error,omitempty"`
	InputTokens int     `json:"inputTokens,omitempty"`
	Cost        float64 `json:"cost,omitempty"`
}

// ReplaySide is one arm (today or decided) of a replayed case.
type ReplaySide struct {
	Run           string   `json:"run"`
	Passed        bool     `json:"passed"`
	Failures      []string `json:"failures,omitempty"`
	Cost          float64  `json:"cost"`
	Conversations int      `json:"conversations"`
}

// ReplayRow is the comparison result for one case in ReplayDecisions.
type ReplayRow struct {
	Name         string         `json:"name"`
	Label        string         `json:"label"`
	Outcome      string         `json:"outcome"`
	Today        ReplaySide     `json:"today"`
	Decided      ReplaySide     `json:"decided"`
	Aside        []string       `json:"aside,omitempty"`
	Answers      []ReplayAnswer `json:"answers,omitempty"`
	InputTokens  int            `json:"inputTokens"`
	DecisionCost float64        `json:"decisionCost"`
	TriageCost   float64        `json:"triageCost"`
}

// ReplaySummary aggregates all rows of a decision replay.
type ReplaySummary struct {
	Cases         int       `json:"cases"`
	Agree         int       `json:"agree"`
	Better        int       `json:"better"`
	Worse         int       `json:"worse"`
	Unscored      int       `json:"unscored"`
	TodayPasses   int       `json:"todayPasses"`
	DecidedPasses int       `json:"decidedPasses"`
	Scored        int       `json:"scored"`
	Asked         int       `json:"asked"`
	Failures      int       `json:"failures"`
	Late          int       `json:"late"`
	Latencies     []float64 `json:"latencies"`
	InputTokens   int       `json:"inputTokens"`
	DecisionCost  float64   `json:"decisionCost"`
	TriageRuns    int       `json:"triageRuns"`
	TriageCost    float64   `json:"triageCost"`
}

// ReplayResult is the output of ReplayDecisions.
type ReplayResult struct {
	Rows    []ReplayRow   `json:"rows"`
	Summary ReplaySummary `json:"summary"`
}

// ReplayDecisions runs every case through today's triage and the decision-filtered triage, comparing outcomes
// case by case (Go port of triage-decision-replay.mjs replay).
func ReplayDecisions(ctx context.Context, tb testing.TB, cases []Case, opts ReplayOptions) (ReplayResult, error) {
	tb.Helper()

	if opts.Layout == "" {
		opts.Layout = LayoutToday
	}

	if opts.Deadline <= 0 {
		opts.Deadline = defaultDecisionDeadline
	}

	if opts.Wait <= 0 {
		opts.Wait = opts.Deadline
	}

	if opts.Runner == nil {
		opts.Runner = RunFakeTriage
	}

	var worldOpts []WorldOption
	if opts.Prompt != "" {
		worldOpts = append(worldOpts, WithPrompt(opts.Prompt))
	}

	runArm := func(c Case, checked inbox.TriageCheckResult) (ReplaySide, error) {
		//nolint:contextcheck // NewWorld uses tb.Context() for test-scoped SQLite lifecycle
		w := NewWorld(tb, c, opts.Layout, worldOpts...)

		var (
			res RunResult
			err error
		)
		if checked.Wake {
			res, err = opts.Runner(ctx, w, checked.Text)
		} else {
			res, err = NoRunResult(ctx, w)
		}

		if err != nil {
			return ReplaySide{}, err
		}

		failures := Judge(c, res, opts.Layout)
		runLabel := "not woken"
		if checked.Wake {
			runLabel = "ran"
		}

		return ReplaySide{
			Run:           runLabel,
			Passed:        len(failures) == 0,
			Failures:      failures,
			Cost:          res.Cost,
			Conversations: len(checked.Conversations),
		}, nil
	}

	rows := make([]ReplayRow, 0, len(cases))
	triageRuns := 0

	for _, c := range cases {
		if opts.BeforeCase != nil {
			opts.BeforeCase(c)
		}

		label := LabelOf(c)

		//nolint:contextcheck // NewWorld uses tb.Context() for test-scoped SQLite lifecycle
		todayWorld := NewWorld(tb, c, opts.Layout, worldOpts...)
		todayCheck, err := todayWorld.RunCheck(ctx, nil, 0)
		if err != nil {
			return ReplayResult{}, fmt.Errorf("case %q today check: %w", c.Name, err)
		}

		todaySide, err := runArm(c, todayCheck)
		if err != nil {
			return ReplayResult{}, fmt.Errorf("case %q today triage: %w", c.Name, err)
		}

		if todaySide.Run == "ran" {
			triageRuns++
		}

		var (
			ansMu   sync.Mutex
			answers []ReplayAnswer
		)

		recorded := func(askCtx context.Context, body []byte) ([]byte, error) {
			started := time.Now()
			raw, err := opts.Decide(askCtx, body)
			ms := float64(time.Since(started)) / float64(time.Millisecond)

			if err != nil {
				msg := err.Error()
				if errors.Is(askCtx.Err(), context.DeadlineExceeded) {
					msg = fmt.Sprintf("no answer in time (%d ms)", opts.Wait.Milliseconds())
				}

				ansMu.Lock()
				answers = append(answers, ReplayAnswer{MS: ms, Error: msg})
				ansMu.Unlock()

				return nil, err
			}

			late := time.Duration(ms*float64(time.Millisecond)) > opts.Deadline

			var meta struct {
				Model string `json:"model"`
				Usage struct {
					InputTokens int     `json:"input_tokens"`
					Cost        float64 `json:"cost"`
				} `json:"usage"`
			}
			_ = json.Unmarshal(raw, &meta)

			ans := ReplayAnswer{
				MS:          ms,
				Model:       meta.Model,
				Late:        late,
				InputTokens: meta.Usage.InputTokens,
				Cost:        meta.Usage.Cost,
			}
			if ch, ok := inbox.ReadTriageChoice(raw); ok {
				ans.Choice = ch.Choice
				ans.P = ch.P
			} else {
				ans.Error = "an answer that does not check out"
			}

			ansMu.Lock()
			answers = append(answers, ans)
			ansMu.Unlock()

			if late {
				return nil, fmt.Errorf("answered after %d ms", opts.Deadline.Milliseconds())
			}

			return raw, nil
		}

		//nolint:contextcheck // NewWorld uses tb.Context() for test-scoped SQLite lifecycle
		decidedWorld := NewWorld(tb, c, opts.Layout, worldOpts...)
		decidedCheck, err := decidedWorld.RunCheck(ctx, recorded, opts.Wait)
		if err != nil {
			return ReplayResult{}, fmt.Errorf("case %q decided check: %w", c.Name, err)
		}

		var decidedSide ReplaySide
		if decidedCheck.Text == todayCheck.Text {
			decidedSide = todaySide
			decidedSide.Run = "same as today's"
			decidedSide.Conversations = len(decidedCheck.Conversations)
		} else {
			decidedSide, err = runArm(c, decidedCheck)
			if err != nil {
				return ReplayResult{}, fmt.Errorf("case %q decided triage: %w", c.Name, err)
			}

			if decidedSide.Run == "ran" {
				triageRuns++
			}
		}

		aside := make([]string, 0)
		for _, conv := range todayCheck.Conversations {
			if !slices.Contains(decidedCheck.Conversations, conv) {
				aside = append(aside, conv)
			}
		}

		outcome := "unscored"
		if label != "either" {
			switch {
			case todaySide.Passed == decidedSide.Passed:
				outcome = "agree"
			case decidedSide.Passed:
				outcome = "better"
			default:
				outcome = "worse"
			}
		}

		inputTokens := 0
		decisionCost := 0.0
		for _, a := range answers {
			inputTokens += a.InputTokens
			decisionCost += a.Cost
		}

		triageCost := todaySide.Cost
		if decidedSide.Run == "ran" {
			triageCost += decidedSide.Cost
		}

		rows = append(rows, ReplayRow{
			Name:         c.Name,
			Label:        label,
			Outcome:      outcome,
			Today:        todaySide,
			Decided:      decidedSide,
			Aside:        aside,
			Answers:      answers,
			InputTokens:  inputTokens,
			DecisionCost: decisionCost,
			TriageCost:   triageCost,
		})
	}

	summary := ReplaySummary{
		Cases:      len(rows),
		TriageRuns: triageRuns,
	}

	for _, r := range rows {
		switch r.Outcome {
		case "agree":
			summary.Agree++
		case "better":
			summary.Better++
		case "worse":
			summary.Worse++
		case "unscored":
			summary.Unscored++
		}

		if r.Outcome != "unscored" {
			summary.Scored++
			if r.Today.Passed {
				summary.TodayPasses++
			}

			if r.Decided.Passed {
				summary.DecidedPasses++
			}
		}

		summary.InputTokens += r.InputTokens
		summary.DecisionCost += r.DecisionCost
		summary.TriageCost += r.TriageCost

		for _, a := range r.Answers {
			summary.Asked++
			if a.Error != "" && !a.Late {
				summary.Failures++
			}

			if a.Late {
				summary.Late++
			}

			summary.Latencies = append(summary.Latencies, a.MS)
		}
	}

	slices.Sort(summary.Latencies)

	return ReplayResult{Rows: rows, Summary: summary}, nil
}

// FormatReplayReport formats a ReplayResult into a human-readable summary report.
func FormatReplayReport(res ReplayResult) string {
	s := res.Summary
	pct := func(p float64) int {
		if len(s.Latencies) == 0 {
			return 0
		}

		idx := min(len(s.Latencies)-1, int(math.Floor(p*float64(len(s.Latencies)))))

		return int(math.Round(s.Latencies[idx]))
	}

	verdict := func(passed bool) string {
		if passed {
			return "passes"
		}

		return "fails"
	}

	said := func(a ReplayAnswer) string {
		if a.Error != "" && !a.Late {
			return "error: " + a.Error
		}

		base := fmt.Sprintf("%s@%g", a.Choice, a.P)
		if a.Late {
			base += fmt.Sprintf(" after %d ms", int(math.Round(a.MS)))
		}

		return base
	}

	lines := []string{
		fmt.Sprintf("triage decisions, replay of %d cases against today's triage: %d agree, %d better, %d worse, %d unscored",
			s.Cases, s.Agree, s.Better, s.Worse, s.Unscored),
		fmt.Sprintf("of %d scored cases, today's triage passes %d, with the decision %d; %d triage runs, $%.4f",
			s.Scored, s.TodayPasses, s.DecidedPasses, s.TriageRuns, s.TriageCost),
		fmt.Sprintf("%d questions, %d failed, %d answered after %.0f s; "+
			"latency p50 %d ms, p95 %d ms; input tokens %d, decision cost $%.6f",
			s.Asked, s.Failures, s.Late, defaultDecisionDeadline.Seconds(), pct(0.5), pct(0.95),
			s.InputTokens, s.DecisionCost),
	}

	for _, r := range res.Rows {
		ansParts := make([]string, 0, len(r.Answers))
		for _, a := range r.Answers {
			ansParts = append(ansParts, said(a))
		}

		ansText := "not asked"
		if len(ansParts) > 0 {
			ansText = strings.Join(ansParts, ", ")
		}

		lines = append(lines, fmt.Sprintf(
			"%s %s [%s] today %s, with the decision %s (%s); %s; %d of %d conversations set aside; decision $%.6f, triage $%.4f",
			strings.ToUpper(r.Outcome), r.Name, r.Label, verdict(r.Today.Passed), verdict(r.Decided.Passed),
			r.Decided.Run, ansText, len(r.Aside), r.Today.Conversations, r.DecisionCost, r.TriageCost))
	}

	for _, r := range res.Rows {
		for _, a := range r.Answers {
			if a.Error != "" && !a.Late {
				lines = append(lines, fmt.Sprintf("FAILED %s: %s", r.Name, a.Error))
			}
		}
	}

	for _, r := range res.Rows {
		if r.Outcome == "worse" {
			lines = append(lines, fmt.Sprintf("  %s: %s", r.Name, strings.Join(r.Decided.Failures, "; ")))
		}
	}

	return strings.Join(lines, "\n")
}
