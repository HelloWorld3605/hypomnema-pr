package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Default thresholds for live tool-call loop detection (issue #1989).
//
// From hermes-agent/agent/tool_guardrails.py:
//   - STALL_GUARD_IDENTICAL_CALL_THRESHOLD = 3 (line 30): warn after 3 consecutive identical calls or cycle laps.
//   - no_progress_block_after = 5 (line 121, 471, 485): halt after 5 on unattended/non-interactive platforms
//     (non_interactive_hard_stop_enabled = True, lines 115, 134-135).
//   - exact_failure_warn_after = 2, exact_failure_block_after = 5 (lines 116-117).
//   - _STALL_GUARD_MAX_CYCLE_PERIOD = 4, _STALL_GUARD_CYCLE_HISTORY = 64 (lines 37, 39; port of oh-my-pi#10521).
//
// From openclaw/packages/agent-core/src/tool-repeat-guard.ts:
//   - TOOL_REPEAT_NOTE_AT = 3, TOOL_REPEAT_STOP_AT = 20 (lines 15-16): arguments-only consecutive repeat guard.
const (
	DefaultIdenticalCallWarnAfter = 3
	DefaultIdenticalCallHaltAfter = 5
	DefaultExactFailureWarnAfter  = 2
	DefaultExactFailureHaltAfter  = 5
	DefaultArgsRepeatWarnAfter    = 3
	DefaultArgsRepeatHaltAfter    = 20

	maxCyclePeriod   = 4
	cycleHistorySize = 64
	maxPendingCalls  = 256
)

// LoopAction is the outcome of observing one transcript item.
type LoopAction string

const (
	// LoopActionAllow means no loop threshold was tripped.
	LoopActionAllow LoopAction = "allow"
	// LoopActionWarn means a repetitive pattern crossed the warning threshold (observational notice only).
	LoopActionWarn LoopAction = "warn"
	// LoopActionHalt means a repetitive loop crossed the hard-stop threshold; the supervisor stops the worker.
	LoopActionHalt LoopAction = "halt"
)

// LoopCode identifies which detector triggered a LoopDecision.
const (
	LoopCodeAllow               = "allow"
	LoopCodeIdenticalCallStreak = "identical_call_streak"
	LoopCodeIdenticalCallHalt   = "identical_call_streak_halt"
	LoopCodeIdenticalCycle      = "identical_cycle"
	LoopCodeIdenticalCycleHalt  = "identical_cycle_halt"
	LoopCodeExactFailureWarn    = "repeated_exact_failure_warning"
	LoopCodeExactFailureHalt    = "repeated_exact_failure_block"
	LoopCodeArgsRepeatWarn      = "tool_repeat_warn"
	LoopCodeArgsRepeatHalt      = "tool_repeat_limit"
)

// LoopGuardConfig configures the per-turn tool-loop detector thresholds.
// Zero values fall back to the reference defaults.
type LoopGuardConfig struct {
	IdenticalCallWarnAfter int
	IdenticalCallHaltAfter int
	ExactFailureWarnAfter  int
	ExactFailureHaltAfter  int
	ArgsRepeatWarnAfter    int
	ArgsRepeatHaltAfter    int
}

func (c LoopGuardConfig) withDefaults() LoopGuardConfig {
	if c.IdenticalCallWarnAfter <= 0 {
		c.IdenticalCallWarnAfter = DefaultIdenticalCallWarnAfter
	}
	if c.IdenticalCallHaltAfter <= 0 {
		c.IdenticalCallHaltAfter = DefaultIdenticalCallHaltAfter
	}
	if c.ExactFailureWarnAfter <= 0 {
		c.ExactFailureWarnAfter = DefaultExactFailureWarnAfter
	}
	if c.ExactFailureHaltAfter <= 0 {
		c.ExactFailureHaltAfter = DefaultExactFailureHaltAfter
	}
	if c.ArgsRepeatWarnAfter <= 0 {
		c.ArgsRepeatWarnAfter = DefaultArgsRepeatWarnAfter
	}
	if c.ArgsRepeatHaltAfter <= 0 {
		c.ArgsRepeatHaltAfter = DefaultArgsRepeatHaltAfter
	}
	return c
}

// LoopDecision is the verdict returned by LoopGuard.ObserveItem.
type LoopDecision struct {
	Action  LoopAction
	Code    string
	Tool    string
	Count   int
	Period  int
	Message string
}

// Notice turns a warn or halt decision into a transcript ItemNotice.
func (d LoopDecision) Notice() nodeproto.Item {
	return nodeproto.Item{Kind: nodeproto.ItemNotice, Text: d.Message}
}

// toolCallSig is the stable identity of a tool name plus canonicalized arguments hash
// (hermes-agent/agent/tool_guardrails.py:157-166).
type toolCallSig struct {
	tool     string
	argsHash string
}

type pendingCall struct {
	sig        toolCallSig
	repeatable bool
}

type cycleEntry struct {
	sig        toolCallSig
	resultHash string
	repeatable bool
}

// repeatableTools and repeatableSuffixes exempt legitimate polling tools from the identical-call streak
// (hermes-agent/agent/tool_guardrails.py:27-28, 80-82).
var repeatableTools = map[string]bool{
	"process_manage": true,
}

var repeatableSuffixes = []string{"_get_result", "_poll"}

// progressResetTools marks tools whose successful execution counts as genuine progress for any
// previously failing signature (hermes-agent/agent/tool_guardrails.py:54-58, 422-424, mapped to
// Hypomnema's runtime tool names).
var progressResetTools = map[string]bool{
	"write_file":       true,
	"patch":            true,
	"terminal":         true,
	"execute_code":     true,
	"browser_click":    true,
	"browser_type":     true,
	"browser_press":    true,
	"browser_navigate": true,
	"process_manage":   true,
	"process":          true,
	"delegate_task":    true,
	"send_message":     true,
	"cronjob":          true,
	"cronjob_manage":   true,
	"todo":             true,
	"todo_list":        true,
	"memory":           true,
	"skill_manage":     true,
	// Runtime-native equivalents emitted by Claude, Codex, and ACP decoders.
	"write":        true,
	"edit":         true,
	"multiedit":    true,
	"notebookedit": true,
	"bash":         true,
	"shell":        true,
	"apply_patch":  true,
	"exec_command": true,
}

// isRepeatableTool reports whether toolName is a polling tool exempt from identical-call streaks
// (hermes-agent/agent/tool_guardrails.py:80-82).
func isRepeatableTool(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if repeatableTools[lower] {
		return true
	}
	for _, suffix := range repeatableSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func isProgressResetTool(toolName string) bool {
	return progressResetTools[strings.ToLower(strings.TrimSpace(toolName))]
}

// LoopGuard is a pure per-turn detector for repetitive tool-call loops.
// Callers serialize calls to ObserveItem and Reset (the Supervisor holds Worker.loopMu).
type LoopGuard struct {
	cfg LoopGuardConfig

	// pending maps ItemToolCall.CallID to its normalized call metadata until ItemToolResult arrives.
	pending      map[string]pendingCall
	pendingOrder []string
	// hasResults records whether this turn has observed at least one matched ItemToolResult.
	hasResults bool

	// Consecutive identical (tool, args_hash, result_hash) streak
	// (hermes-agent/agent/tool_guardrails.py:323-326, 455-472).
	streakSig        toolCallSig
	streakResultHash string
	streakCount      int

	// Sliding window for repeating multi-call cycles of period 2..4
	// (hermes-agent/agent/tool_guardrails.py:327-330, 480-525; port of oh-my-pi#10521).
	history []cycleEntry

	// Exact repeated failure tracking per (tool, args_hash) with progress-reset support
	// (hermes-agent/agent/tool_guardrails.py:310-313, 380-424).
	exactFailureCounts  map[toolCallSig]int
	progressSinceFailed map[toolCallSig]bool

	// Arguments-only consecutive repeat streak (openclaw/packages/agent-core/src/tool-repeat-guard.ts:19, 71-95).
	argsStreakSig   toolCallSig
	argsStreakCount int

	halted bool
}

// NewLoopGuard creates a per-turn LoopGuard with the given configuration (zero fields use defaults).
func NewLoopGuard(cfg LoopGuardConfig) *LoopGuard {
	g := &LoopGuard{cfg: cfg.withDefaults()}
	g.Reset()
	return g
}

// Reset clears all per-turn loop-detection state (hermes-agent/agent/tool_guardrails.py:309-334;
// openclaw/packages/agent-core/src/tool-repeat-guard.ts:32-35).
func (g *LoopGuard) Reset() {
	g.pending = map[string]pendingCall{}
	g.pendingOrder = nil
	g.hasResults = false
	g.streakSig = toolCallSig{}
	g.streakResultHash = ""
	g.streakCount = 0
	g.history = g.history[:0]
	g.exactFailureCounts = map[toolCallSig]int{}
	g.progressSinceFailed = map[toolCallSig]bool{}
	g.argsStreakSig = toolCallSig{}
	g.argsStreakCount = 0
	g.halted = false
}

// ObserveItem inspects a single decoded transcript item and returns a LoopDecision.
func (g *LoopGuard) ObserveItem(item nodeproto.Item) LoopDecision {
	if g.halted {
		return LoopDecision{Action: LoopActionAllow, Code: LoopCodeAllow}
	}

	switch item.Kind {
	case nodeproto.ItemToolCall:
		return g.observeCall(item)
	case nodeproto.ItemToolResult:
		return g.observeResult(item)
	default:
		return LoopDecision{Action: LoopActionAllow, Code: LoopCodeAllow}
	}
}

func (g *LoopGuard) observeCall(item nodeproto.Item) LoopDecision {
	sig := makeToolCallSig(item.Tool, item.Input)
	repeatable := isRepeatableTool(item.Tool)

	if item.CallID != "" {
		g.rememberPending(item.CallID, pendingCall{sig: sig, repeatable: repeatable})
	}

	// Arguments-only consecutive repeat check (openclaw/packages/agent-core/src/tool-repeat-guard.ts:76-94).
	if repeatable {
		g.argsStreakSig = toolCallSig{}
		g.argsStreakCount = 0
		return LoopDecision{Action: LoopActionAllow, Code: LoopCodeAllow}
	}

	if g.argsStreakSig == sig {
		g.argsStreakCount++
	} else {
		g.argsStreakSig = sig
		g.argsStreakCount = 1
	}

	if g.argsStreakCount >= g.cfg.ArgsRepeatHaltAfter {
		g.halted = true
		return LoopDecision{
			Action: LoopActionHalt,
			Code:   LoopCodeArgsRepeatHalt,
			Tool:   sig.tool,
			Count:  g.argsStreakCount,
			Message: fmt.Sprintf(
				"Stopped worker: %s was called with identical arguments %d times in a row.",
				toolLabel(sig.tool), g.argsStreakCount,
			),
		}
	}

	// Only emit the arguments-only warning when no tool results have been observed; when results are present,
	// observeResult emits the tighter result-aware warning at IdenticalCallWarnAfter without double-warning.
	if !g.hasResults && g.argsStreakCount == g.cfg.ArgsRepeatWarnAfter {
		return LoopDecision{
			Action: LoopActionWarn,
			Code:   LoopCodeArgsRepeatWarn,
			Tool:   sig.tool,
			Count:  g.argsStreakCount,
			Message: fmt.Sprintf(
				"Tool loop warning: %s was called with identical arguments %d times in a row.",
				toolLabel(sig.tool), g.argsStreakCount,
			),
		}
	}

	return LoopDecision{Action: LoopActionAllow, Code: LoopCodeAllow}
}

func (g *LoopGuard) observeResult(item nodeproto.Item) LoopDecision {
	call, ok := g.takePending(item.CallID)
	if !ok {
		return LoopDecision{Action: LoopActionAllow, Code: LoopCodeAllow}
	}
	g.hasResults = true

	resHash := hashToolResult(item.Text)
	sig := call.sig

	// 1. Consecutive identical (tool, args_hash, result_hash) streak
	// (hermes-agent/agent/tool_guardrails.py:455-472).
	if g.streakSig == sig && g.streakResultHash == resHash {
		g.streakCount++
	} else {
		g.streakSig = sig
		g.streakResultHash = resHash
		g.streakCount = 1
	}

	// 2. Append to bounded cycle history (hermes-agent/agent/tool_guardrails.py:476-477).
	g.appendHistory(cycleEntry{sig: sig, resultHash: resHash, repeatable: call.repeatable})

	// 3. Repeated exact failure tracking with progress reset
	// (hermes-agent/agent/tool_guardrails.py:380-424).
	var failureDecision LoopDecision
	if item.Failed {
		if g.progressSinceFailed[sig] {
			delete(g.progressSinceFailed, sig)
			delete(g.exactFailureCounts, sig)
		}
		count := g.exactFailureCounts[sig] + 1
		g.exactFailureCounts[sig] = count

		if count >= g.cfg.ExactFailureHaltAfter {
			failureDecision = LoopDecision{
				Action: LoopActionHalt,
				Code:   LoopCodeExactFailureHalt,
				Tool:   sig.tool,
				Count:  count,
				Message: fmt.Sprintf(
					"Stopped worker: %s failed %d times with identical arguments without intervening progress.",
					toolLabel(sig.tool), count,
				),
			}
		} else if count == g.cfg.ExactFailureWarnAfter {
			failureDecision = LoopDecision{
				Action: LoopActionWarn,
				Code:   LoopCodeExactFailureWarn,
				Tool:   sig.tool,
				Count:  count,
				Message: fmt.Sprintf(
					"Tool loop warning: %s has failed %d times with identical arguments.",
					toolLabel(sig.tool), count,
				),
			}
		}
	} else {
		delete(g.exactFailureCounts, sig)
		delete(g.progressSinceFailed, sig)
		if isProgressResetTool(sig.tool) {
			for failedSig := range g.exactFailureCounts {
				g.progressSinceFailed[failedSig] = true
			}
		}
	}

	// Evaluate halt conditions first so a halt always wins over a warning.
	if !call.repeatable && g.streakCount >= g.cfg.IdenticalCallHaltAfter {
		g.halted = true
		return LoopDecision{
			Action: LoopActionHalt,
			Code:   LoopCodeIdenticalCallHalt,
			Tool:   sig.tool,
			Count:  g.streakCount,
			Message: fmt.Sprintf(
				"Stopped worker: %s with identical arguments returned the same result %d times in a row.",
				toolLabel(sig.tool), g.streakCount,
			),
		}
	}

	period, laps := g.detectIdenticalCycle()
	if period > 0 && laps >= g.cfg.IdenticalCallHaltAfter {
		g.halted = true
		return LoopDecision{
			Action: LoopActionHalt,
			Code:   LoopCodeIdenticalCycleHalt,
			Tool:   sig.tool,
			Count:  laps,
			Period: period,
			Message: fmt.Sprintf(
				"Stopped worker: repeating cycle of %d tool calls (ending with %s) with identical arguments "+
					"and results ran %d times.",
				period, toolLabel(sig.tool), laps,
			),
		}
	}

	if failureDecision.Action == LoopActionHalt {
		g.halted = true
		return failureDecision
	}

	// Evaluate warning conditions.
	if !call.repeatable && g.streakCount == g.cfg.IdenticalCallWarnAfter {
		return LoopDecision{
			Action: LoopActionWarn,
			Code:   LoopCodeIdenticalCallStreak,
			Tool:   sig.tool,
			Count:  g.streakCount,
			Message: fmt.Sprintf(
				"Tool loop warning: %s with identical arguments returned the same result %d times in a row.",
				toolLabel(sig.tool), g.streakCount,
			),
		}
	}

	if period > 0 && laps == g.cfg.IdenticalCallWarnAfter {
		return LoopDecision{
			Action: LoopActionWarn,
			Code:   LoopCodeIdenticalCycle,
			Tool:   sig.tool,
			Count:  laps,
			Period: period,
			Message: fmt.Sprintf(
				"Tool loop warning: the last %d rounds repeated the same cycle of %d tool calls "+
					"(ending with %s) with identical arguments and results.",
				laps, period, toolLabel(sig.tool),
			),
		}
	}

	if failureDecision.Action == LoopActionWarn {
		return failureDecision
	}

	return LoopDecision{Action: LoopActionAllow, Code: LoopCodeAllow}
}

// detectIdenticalCycle detects a repeating identical-call cycle of period 2..maxCyclePeriod
// ending at the latest observed call (hermes-agent/agent/tool_guardrails.py:493-525).
func (g *LoopGuard) detectIdenticalCycle() (period, laps int) {
	n := len(g.history)
	for p := 2; p <= maxCyclePeriod; p++ {
		if n < p*g.cfg.IdenticalCallWarnAfter {
			continue
		}
		count := 1
		for {
			base := n - p*(count+1)
			if base < 0 {
				break
			}
			equal := true
			for i := range p {
				a := g.history[base+i]
				b := g.history[n-p+i]
				if a.sig != b.sig || a.resultHash != b.resultHash {
					equal = false
					break
				}
			}
			if !equal {
				break
			}
			count++
		}
		if count >= g.cfg.IdenticalCallWarnAfter {
			allRepeatable := true
			for i := range p {
				if !g.history[n-p+i].repeatable {
					allRepeatable = false
					break
				}
			}
			if allRepeatable {
				continue
			}
			return p, count
		}
	}
	return 0, 0
}

func (g *LoopGuard) rememberPending(callID string, call pendingCall) {
	if _, exists := g.pending[callID]; !exists {
		if len(g.pendingOrder) >= maxPendingCalls {
			evict := g.pendingOrder[0]
			g.pendingOrder = g.pendingOrder[1:]
			delete(g.pending, evict)
		}
		g.pendingOrder = append(g.pendingOrder, callID)
	}
	g.pending[callID] = call
}

func (g *LoopGuard) takePending(callID string) (pendingCall, bool) {
	if callID == "" {
		return pendingCall{}, false
	}
	call, ok := g.pending[callID]
	if ok {
		delete(g.pending, callID)
	}
	return call, ok
}

func (g *LoopGuard) appendHistory(entry cycleEntry) {
	if len(g.history) >= cycleHistorySize {
		copy(g.history, g.history[1:])
		g.history[len(g.history)-1] = entry
		return
	}
	g.history = append(g.history, entry)
}

func makeToolCallSig(tool string, input json.RawMessage) toolCallSig {
	return toolCallSig{
		tool:     strings.TrimSpace(tool),
		argsHash: canonicalJSONHash(input),
	}
}

// canonicalJSONHash produces a SHA-256 hex digest of canonical compact JSON (sorted object keys).
// Non-JSON payloads fall back to hashing the trimmed raw bytes (hermes-agent/agent/tool_guardrails.py:198-206).
func canonicalJSONHash(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return sha256Hex([]byte("{}"))
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return sha256Hex(trimmed)
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return sha256Hex(trimmed)
	}
	return sha256Hex(canonical)
}

// hashToolResult hashes a tool result as canonical JSON when valid JSON, else raw text
// (hermes-agent/agent/tool_guardrails.py:622-628).
func hashToolResult(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return sha256Hex(nil)
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		if canonical, err := json.Marshal(parsed); err == nil {
			return sha256Hex(canonical)
		}
	}
	return sha256Hex([]byte(text))
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// toolLabel keeps tool names safe and readable in notices (openclaw/packages/agent-core/src/tool-repeat-guard.ts:97-99).
func toolLabel(name string) string {
	if name == "" || len(name) > 64 {
		return "a tool"
	}
	for i := range len(name) {
		c := name[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '_' && c != '.' && c != '-' && c != ':' && c != '/' {
			return "a tool"
		}
	}
	return name
}
