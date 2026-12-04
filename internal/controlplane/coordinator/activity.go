package coordinator

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

// pi's activity, kept and relayed as Omnara does (issue #41, PR 4): each
// finished reply is kept with its text and thinking, each finished tool call
// is kept with its arguments and result, and what happens in between (text
// as it is written, a tool starting, pi working or idle) goes to the chat's
// watchers from memory only. pi's records are described in its docs/json.md.

// MaxToolOutput caps a kept tool result.
const MaxToolOutput = 16 << 10

// Part is one piece of a kept message, stored as JSON in its parts.
type Part struct {
	// Type is text, thinking or tool_result.
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// ID, Name and Args name a tool call.
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name,omitempty"`
	Args json.RawMessage `json:"args,omitempty"`
	// Output is a tool's result text, cut at MaxToolOutput when Truncated.
	Output     string `json:"output,omitempty"`
	Error      bool   `json:"error,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
}

// record is the part of a pi stdout record the supervisor reads.
type record struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Command is the command a response answers.
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
	Message *struct {
		Role       string `json:"role"`
		StopReason string `json:"stopReason"`
		Error      string `json:"errorMessage"`
		Content    []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content"`
	} `json:"message"`
	Event *struct {
		Type         string `json:"type"`
		ContentIndex int    `json:"contentIndex"`
		Delta        string `json:"delta"`
	} `json:"assistantMessageEvent"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Result     *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	IsError    bool  `json:"isError"`
	DurationMs int64 `json:"durationMs"`
	// Reason, Aborted and ErrorMessage say how a compaction ended (compaction_end).
	Reason       string `json:"reason"`
	Aborted      bool   `json:"aborted"`
	ErrorMessage string `json:"errorMessage"`
}

func (p *proc) handle(ctx context.Context, line []byte) {
	var rec record
	if err := json.Unmarshal(line, &rec); err != nil {
		return
	}

	switch rec.Type {
	case "response":
		p.mu.Lock()
		ch := p.waiting[rec.ID]
		lateSeqs, late := p.answeredResponse(rec, ch != nil)
		p.mu.Unlock()

		// Apply working-state acknowledgements in stdout order, before a fast turn can settle (issue #1965):
		// prompt started (even after caller timeout), prompt refused because pi is already processing, and
		// get_state reporting isStreaming/isCompacting.
		if (rec.Success && rec.Command == "prompt" && dispositionOf(rec.Data) == "started") ||
			(!rec.Success && rec.Command == "prompt" && isAlreadyProcessing(rec.Error)) ||
			(rec.Success && rec.Command == "get_state" && stateIsWorking(rec.Data)) {
			p.setWorking(true)
		}

		if ch != nil {
			ch <- response{Success: rec.Success, Error: rec.Error, Data: rec.Data}
		} else if late {
			p.handleLatePrompt(ctx, rec, lateSeqs)
		}
	case "agent_start":
		p.setWorking(true)
		p.s.turnStarted(ctx, p)
	case "agent_settled":
		p.settleSteers(ctx)

		// A stopped turn whose end said neither error nor aborted is said stopped here.
		if p.stopping() {
			p.keepMessages(ctx, orchestration.NewChatMessage{
				Role: orchestration.ChatSystem, Kind: orchestration.ChatStopped, Text: stoppedText,
			})
		}

		// Not working before the stop clears, so that no pass sees a working pi without the stop and steers it
		// with what the stop dropped (unsent, issue #1192).
		p.setWorking(false)
		p.stopSettled()
		p.s.turnSettled(ctx, p)
		p.s.settled()
	case "turn_end":
		p.refreshUsage(ctx)
	case "compaction_end":
		p.keepCompactionFailure(ctx, rec)
		p.refreshUsage(ctx)
	case "message_start":
		switch {
		case rec.Message == nil:
		case rec.Message.Role == "assistant":
			p.mu.Lock()
			p.streams = nil
			p.mu.Unlock()
			p.s.publish(p.chatID, Frame{Event: FrameReset})
		case rec.Message.Role == "user":
			p.steerRead(ctx)
		}
	case "message_update":
		p.relayDelta(rec)
	case "message_end":
		p.flushDeltas()
		p.keepReply(ctx, rec)
	case "tool_execution_start":
		p.mu.Lock()
		p.calls[rec.ToolCallID] = rec.Args
		p.mu.Unlock()

		p.s.publish(p.chatID, Frame{Event: FrameTool, Data: map[string]any{
			"phase": "start", "id": rec.ToolCallID, "name": rec.ToolName,
			"args": json.RawMessage(p.s.cfg.Mask.JSON(rec.Args)),
		}})
	case "tool_execution_end":
		p.keepTool(ctx, rec)
	}
}

// handleLatePrompt settles a prompt whose caller timed out before pi answered (issue #1965).
func (p *proc) handleLatePrompt(ctx context.Context, rec record, seqs []int64) {
	if !rec.Success {
		p.s.cfg.Logger.WarnContext(ctx, "timed-out prompt was refused by pi",
			slog.String("event", "coordinator.late_prompt_failed"), slog.String("chat_id", p.chatID),
			slog.String("error", rec.Error))

		// pi resets _isAgentRunActive = false without emitting agent_settled when _prepareRun throws
		// (pi agent-session.ts:1964-1970). Clear working unless pi refused because another turn is running.
		if !isAlreadyProcessing(rec.Error) {
			p.setWorking(false)
			p.s.settled()
		}

		return
	}

	if dispositionOf(rec.Data) == "queued" {
		return
	}

	p.s.recallRead(p.chatID)
	p.markRead(ctx, seqs)
}

// keepCompactionFailure keeps, as a failed row, why a compaction pi ran by itself failed (issue #675): above all its
// "Context overflow recovery failed" when a request stays too large after pi compacted and tried again, after which
// pi ends the turn. pi's own interactive mode shows that errorMessage in the chat (modes/interactive/
// interactive-mode.ts, compaction_end) and its status reporter ends the run with it (program-status-reporter.ts).
// A compaction the owner asked for is told by compact, from pi's answer to the command, and one that was aborted
// by its stopped row.
func (p *proc) keepCompactionFailure(ctx context.Context, rec record) {
	if rec.Reason == "manual" || rec.Aborted || strings.TrimSpace(rec.ErrorMessage) == "" {
		return
	}

	p.keepMessages(ctx, orchestration.NewChatMessage{
		Role: orchestration.ChatSystem, Kind: orchestration.ChatFailed, Text: rec.ErrorMessage,
	})
}

// relayDelta sends text and thinking as pi writes them.
func (p *proc) relayDelta(rec record) {
	e := rec.Event
	if e == nil {
		return
	}

	var kind string

	switch e.Type {
	case "text_delta":
		kind = "text"
	case "thinking_delta":
		kind = "thinking"
	default:
		return
	}

	// A value an agent read is masked whole even when pi writes it across deltas: the block's stream holds back
	// what may still become one (issue #1785).
	key := kind + "/" + strconv.Itoa(e.ContentIndex)

	p.mu.Lock()
	if p.streams == nil {
		p.streams = map[string]*secretmask.Stream{}
	}

	st := p.streams[key]
	if st == nil {
		st = p.s.cfg.Mask.Stream()
		p.streams[key] = st
	}

	delta := st.Write(e.Delta)
	p.mu.Unlock()

	if delta == "" {
		return
	}

	p.s.publish(p.chatID, Frame{Event: FrameDelta, Data: map[string]any{
		"kind": kind, "index": e.ContentIndex, "delta": delta,
	}})
}

// flushDeltas sends, masked, what the reply's streams held back: the reply is written.
func (p *proc) flushDeltas() {
	p.mu.Lock()
	streams := p.streams
	p.streams = nil
	p.mu.Unlock()

	for _, key := range slices.Sorted(maps.Keys(streams)) {
		rest := streams[key].Flush()
		if rest == "" {
			continue
		}

		kind, index, _ := strings.Cut(key, "/")
		n, _ := strconv.Atoi(index)

		p.s.publish(p.chatID, Frame{Event: FrameDelta, Data: map[string]any{"kind": kind, "index": n, "delta": rest}})
	}
}

// stoppedText is the row that ends a turn the owner stopped.
const stoppedText = "Stopped"

// failedPrefix starts the row that says pi's model call failed.
const failedPrefix = "pi's model call failed: "

// keepReply keeps an assistant message's text and thinking, and its error.
// Tool calls are kept when they end, with their results. A turn the owner
// stopped ends with a stopped row instead of a failure, kept in the same
// write as its last text so a reader sees both together; pi reports such a
// turn as aborted, or as a failed call.
func (p *proc) keepReply(ctx context.Context, rec record) {
	m := rec.Message
	if m == nil || m.Role != "assistant" {
		return
	}

	var (
		parts []Part
		texts []string
	)

	for _, c := range m.Content {
		switch {
		case c.Type == "text" && strings.TrimSpace(c.Text) != "":
			parts = append(parts, Part{Type: "text", Text: c.Text})
			texts = append(texts, c.Text)
		case c.Type == "thinking" && strings.TrimSpace(c.Thinking) != "":
			parts = append(parts, Part{Type: "thinking", Text: c.Thinking})
		}
	}

	var msgs []orchestration.NewChatMessage

	if len(parts) > 0 {
		raw, err := json.Marshal(parts)
		if err != nil {
			return
		}

		msgs = append(msgs, orchestration.NewChatMessage{
			Role: orchestration.ChatCoordinator, Text: strings.Join(texts, "\n\n"), Parts: raw,
		})
	}

	ended := m.StopReason == "error" || m.StopReason == "aborted"

	switch {
	case ended && p.stopping():
		msgs = append(msgs, orchestration.NewChatMessage{
			Role: orchestration.ChatSystem, Kind: orchestration.ChatStopped, Text: stoppedText,
		})
	case m.StopReason == "error":
		msgs = append(msgs, orchestration.NewChatMessage{
			Role: orchestration.ChatSystem, Kind: orchestration.ChatFailed, Text: failedPrefix + m.Error,
		})
	}

	p.keepMessages(ctx, msgs...)
}

// keepTool keeps a finished tool call with its arguments and result.
func (p *proc) keepTool(ctx context.Context, rec record) {
	p.mu.Lock()
	args := p.calls[rec.ToolCallID]
	delete(p.calls, rec.ToolCallID)
	p.mu.Unlock()

	var out []string

	if rec.Result != nil {
		for _, c := range rec.Result.Content {
			if c.Type == "text" {
				out = append(out, c.Text)
			}
		}
	}

	// Masked before it is cut, so the cut never leaves a piece of a value an agent read (issue #1785).
	output, truncated := capText(p.s.cfg.Mask.String(strings.Join(out, "\n")), MaxToolOutput)

	p.keep(ctx, orchestration.ChatTool, toolLine(rec.ToolName, args), []Part{{
		Type: "tool_result", ID: rec.ToolCallID, Name: rec.ToolName, Args: args, Output: output,
		Error: rec.IsError, Truncated: truncated, DurationMs: rec.DurationMs,
	}})

	p.s.publish(p.chatID, Frame{Event: FrameTool, Data: map[string]any{"phase": "end", "id": rec.ToolCallID}})
}

// capText cuts s to at most limit bytes on a character boundary.
func capText(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}

	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut], true
}

func (p *proc) keep(ctx context.Context, role orchestration.ChatRole, text string, parts []Part) {
	var raw json.RawMessage

	if parts != nil {
		var err error

		if raw, err = json.Marshal(parts); err != nil {
			return
		}
	} else if strings.TrimSpace(text) == "" {
		return
	}

	p.keepMessages(ctx, orchestration.NewChatMessage{Role: role, Text: text, Parts: raw})
}

// keepMessages keeps messages in one write.
func (p *proc) keepMessages(ctx context.Context, msgs ...orchestration.NewChatMessage) {
	if len(msgs) == 0 {
		return
	}

	if _, err := p.s.svc.AddChatMessages(ctx, p.chatID, msgs...); err != nil && ctx.Err() == nil {
		p.s.cfg.Logger.ErrorContext(ctx, "keeping a chat message failed", slog.String("chat_id", p.chatID),
			slog.Any("error", err))
	}
}
