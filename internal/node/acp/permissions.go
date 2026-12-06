package acp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const (
	// agyPermissionDeadline bounds how long a native agy worker waits for a coordinator or owner decision on a
	// session/request_permission before canceling it (issue #2023, gap 8; omp host.ts:56-58 holds 165 s ahead of
	// agy's 180 s interaction timeout).
	agyPermissionDeadline = 165 * time.Second
	// agyCancelDeadline bounds how long a native agy turn waits, after the session/cancel that follows a canceled
	// permission, for agy to answer session/prompt; an agy that keeps its process alive without answering is then
	// stopped and the turn fails with the cancel reason (issue #2042). omp pairs its 165 s hold with this cancel
	// timeout: host.ts:56-58 CANCEL_TIMEOUT_MS = 5_000, :637-658 waits that long for the canceled prompt response
	// ("Antigravity CLI did not confirm cancellation") and :861-869 #fail stops the process; Orca's grace after a
	// cancel is close (ACP_STOP_GRACE_MS = 4_000, acp-structured-session-adapter-deps.ts:18-19, recycled by
	// acp-steer-cancel.ts:44-55).
	agyCancelDeadline = 5 * time.Second
	// permissionWarningMaxRunes caps an agy.security.warning message copied into a question (Orca
	// antigravity-dialect.ts:94 WARNING_MAX_CHARS = 512).
	permissionWarningMaxRunes = 512
	// permissionMaxPaths bounds how many file paths from toolCall.locations are listed in a question.
	permissionMaxPaths = 5
)

type permissionRequest struct {
	ToolCall permissionToolCall `json:"toolCall"`
	Options  []permissionOption `json:"options"`
}

type permissionToolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title"`
	Name       string          `json:"name"`
	Kind       string          `json:"kind"`
	Locations  []toolLocation  `json:"locations"`
	RawInput   json.RawMessage `json:"rawInput"`
}

type toolLocation struct {
	Path string `json:"path"`
}

type permissionOption struct {
	OptionID string          `json:"optionId"`
	Name     string          `json:"name"`
	Kind     string          `json:"kind"`
	Meta     json.RawMessage `json:"_meta"`
}

// pendingPermission is an in-flight agy session/request_permission waiting on a bridge question, kept in Turn.State
// across daemon restarts.
type pendingPermission struct {
	ID       json.RawMessage           `json:"id"`
	Seq      int                       `json:"seq"`
	Title    string                    `json:"title,omitempty"`
	Header   string                    `json:"header,omitempty"`
	Options  []pendingPermissionOption `json:"options"`
	Deadline time.Time                 `json:"deadline,omitzero"`
}

type pendingPermissionOption struct {
	OptionID string `json:"option_id"`
	Label    string `json:"label"`
	Kind     string `json:"kind,omitempty"`
}

// permitAgy handles session/request_permission for native agy workers (issue #2023, gap 8). Safe local read-only
// requests (toolCall.kind "read" without network/URL targets, or "think", never interaction_ questions or warned
// options) are answered with allow_once only (never widening to allow_always). Every other request is raised
// through the worker's bridge question path so the coordinator or owner decides, and canceled if no decision arrives
// before agyPermissionDeadline.
func (t *turn) permitAgy(ctx context.Context, w *runner.Worker, m message, req permissionRequest) {
	if chosen, ok := safeAgyPermission(req); ok {
		w.Logger().InfoContext(ctx, "tool allowed",
			slog.String("event", "node.tool_allowed"), slog.String("dispatch_id", w.ID()),
			slog.String("tool", permissionTitle(req)), slog.String("kind", req.ToolCall.Kind),
			slog.String("option_id", chosen))
		w.Report(ctx, w.Send(ctx, permissionSelected(m.ID, chosen)))

		return
	}

	title := permissionTitle(req)
	if len(req.Options) == 0 {
		reason := fmt.Sprintf("agy permission request for %s offered no options and was canceled", title)
		t.recordPermissionFailure(reason)
		w.Logger().WarnContext(ctx, "permission canceled",
			slog.String("event", "node.permission_canceled"), slog.String("dispatch_id", w.ID()),
			slog.String("tool", title), slog.String("reason", reason))
		w.Report(ctx, w.Send(ctx, permissionCancelled(m.ID)))
		t.cancelTurn(ctx, w)

		return
	}

	bridgeDir := bridge.Dir(w.Dir())
	ask, opts := buildPermissionAsk(req, bridge.QuestionPartsEnabled(bridgeDir))

	seq, err := bridge.Ask(bridgeDir, ask)
	if err != nil {
		reason := fmt.Sprintf("agy permission request for %s could not be asked (%v) and was canceled", title, err)
		t.recordPermissionFailure(reason)
		w.Logger().WarnContext(ctx, "permission canceled",
			slog.String("event", "node.permission_canceled"), slog.String("dispatch_id", w.ID()),
			slog.String("tool", title), slog.String("reason", reason))
		w.Report(ctx, w.Send(ctx, permissionCancelled(m.ID)))
		t.cancelTurn(ctx, w)

		return
	}

	pending := pendingPermission{
		ID: slices.Clone(m.ID), Seq: seq, Title: title, Header: ask.Header, Options: opts,
		Deadline: time.Now().Add(t.permDeadline()),
	}

	t.mu.Lock()
	t.pendingPermissions = append(t.pendingPermissions, pending)
	t.mu.Unlock()

	w.Logger().InfoContext(ctx, "permission question raised",
		slog.String("event", "node.permission_asked"), slog.String("dispatch_id", w.ID()),
		slog.String("tool", title), slog.String("kind", req.ToolCall.Kind), slog.Int("seq", seq))
}

// safeAgyPermission reports whether an agy permission request is strictly local and read-only and therefore safe to
// auto-answer with allow_once. Offline inspection of agy 1.5.24 (stepview.KindTitleAndLocations) shows agy sends
// option kinds allow_once/reject_once (which carry no side-effect info) and maps read_url_content to toolCall.kind
// "read" and web searches to "search", so only non-URL "read" and internal "think" are treated as safe, and
// interaction_ questions (Orca antigravity-dialect.ts:55-61) or warned options (:104-115) are never auto-approved.
func safeAgyPermission(req permissionRequest) (string, bool) {
	if strings.HasPrefix(req.ToolCall.ToolCallID, "interaction_") {
		return "", false
	}

	if permissionSecurityWarning(req.Options) != "" {
		return "", false
	}

	switch req.ToolCall.Kind {
	case "think":
	case "read":
		if permissionReachesNetwork(req.ToolCall) {
			return "", false
		}
	default:
		return "", false
	}

	// Never widen an approval to allow_always (Orca acp-structured-permission-handler.ts:38 picks allow_once only).
	for _, o := range req.Options {
		if o.Kind == "allow_once" && o.OptionID != "" {
			return o.OptionID, true
		}
	}

	return "", false
}

func permissionReachesNetwork(tc permissionToolCall) bool {
	for _, s := range []string{tc.Title, tc.Name} {
		lower := strings.ToLower(strings.TrimSpace(s))
		if hasURLScheme(lower) || lower == "url" || strings.HasPrefix(lower, "url ") ||
			strings.HasPrefix(lower, "url:") || strings.Contains(lower, " url") ||
			strings.Contains(lower, "read_url") || strings.Contains(lower, "webfetch") ||
			strings.Contains(lower, "web_fetch") {
			return true
		}
	}

	for _, loc := range tc.Locations {
		if hasURLScheme(strings.ToLower(loc.Path)) {
			return true
		}
	}

	if hasURLScheme(strings.ToLower(string(tc.RawInput))) {
		return true
	}

	var raw map[string]json.RawMessage
	if len(tc.RawInput) > 0 && json.Unmarshal(tc.RawInput, &raw) == nil {
		for k, v := range raw {
			key := strings.ToLower(k)
			trimmed := bytes.TrimSpace(v)
			if (key == "url" || key == "urls") && len(trimmed) > 0 && string(trimmed) != "null" &&
				string(trimmed) != `""` && string(trimmed) != "[]" {
				return true
			}
		}
	}

	return false
}

func hasURLScheme(lower string) bool {
	return strings.Contains(lower, "http://") || strings.Contains(lower, "https://")
}

func permissionSecurityWarning(options []permissionOption) string {
	for _, o := range options {
		if len(o.Meta) == 0 {
			continue
		}

		var meta struct {
			Warning *struct {
				Title   string `json:"title"`
				Message string `json:"message"`
			} `json:"agy.security.warning"`
		}
		if json.Unmarshal(o.Meta, &meta) != nil || meta.Warning == nil {
			continue
		}

		if text := strings.TrimSpace(cmp.Or(meta.Warning.Message, meta.Warning.Title)); text != "" {
			return truncateRunes(text, permissionWarningMaxRunes)
		}
	}

	return ""
}

func permissionTitle(req permissionRequest) string {
	return cmp.Or(
		strings.TrimSpace(req.ToolCall.Title),
		strings.TrimSpace(req.ToolCall.Name),
		strings.TrimSpace(req.ToolCall.ToolCallID),
		"tool action",
	)
}

func buildPermissionAsk(req permissionRequest, parts bool) (nodeproto.Ask, []pendingPermissionOption) {
	isQuestion := strings.HasPrefix(req.ToolCall.ToolCallID, "interaction_")
	title := permissionTitle(req)

	header := "agy permission"
	text := title

	if isQuestion {
		header = "agy question"
	} else {
		var b strings.Builder
		b.WriteString("Antigravity requested permission")

		if kind := strings.TrimSpace(req.ToolCall.Kind); kind != "" {
			b.WriteString(" for ")
			b.WriteString(kind)
		}

		b.WriteString(": ")
		b.WriteString(title)

		if paths := permissionPaths(req.ToolCall.Locations); len(paths) > 0 {
			b.WriteString("\nPaths: ")
			b.WriteString(strings.Join(paths, ", "))
		}

		if warning := permissionSecurityWarning(req.Options); warning != "" {
			b.WriteString("\nWarning: ")
			b.WriteString(warning)
		}

		text = b.String()
	}

	limit := min(len(req.Options), nodeproto.MaxOptions)
	labels := make([]string, limit)
	counts := make(map[string]int, limit)

	for i := range limit {
		label := strings.TrimSpace(cmp.Or(req.Options[i].Name, req.Options[i].OptionID))
		if label == "" {
			label = fmt.Sprintf("Option %d", i+1)
		}

		labels[i] = label
		counts[label]++
	}

	opts := make([]nodeproto.Option, 0, limit)
	pending := make([]pendingPermissionOption, 0, limit)

	for i := range limit {
		o := req.Options[i]
		label := labels[i]

		if counts[label] > 1 && o.OptionID != "" {
			label = fmt.Sprintf("%s (%s)", label, o.OptionID)
		}

		desc := ""
		if !isQuestion && o.Kind != "" {
			desc = o.Kind
		}

		opts = append(opts, nodeproto.Option{Label: label, Description: desc})
		pending = append(pending, pendingPermissionOption{OptionID: o.OptionID, Label: label, Kind: o.Kind})
	}

	// Coordinator is addressed so either the coordinator or the owner can decide (orchestration/questions.go:318
	// restricts coordinator answers on owner-addressed questions; Orca routes questions to the coordinator).
	ask := nodeproto.Ask{
		Header: header, Text: truncateRunes(text, nodeproto.MaxQuestionText), Options: opts, To: "coordinator",
	}
	if !parts {
		ask = ask.OneQuestion()
		ask.Text = truncateRunes(ask.Text, nodeproto.MaxQuestionText)
	}

	return ask, pending
}

func permissionPaths(locs []toolLocation) []string {
	var paths []string

	for _, loc := range locs {
		p := strings.TrimSpace(loc.Path)
		if p == "" {
			continue
		}

		paths = append(paths, p)
		if len(paths) >= permissionMaxPaths {
			break
		}
	}

	return paths
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	runes := []rune(s)

	return string(runes[:maxRunes])
}

// pollPermissions resolves any pending agy permission questions that were answered, refused, or timed out.
func (t *turn) pollPermissions(ctx context.Context, w *runner.Worker) bool {
	if w == nil {
		return false
	}

	t.mu.Lock()
	if len(t.pendingPermissions) == 0 {
		t.mu.Unlock()

		return false
	}

	snapshot := slices.Clone(t.pendingPermissions)
	t.mu.Unlock()

	bridgeDir := bridge.Dir(w.Dir())
	now := time.Now()
	changed := false

	for _, p := range snapshot {
		if answer, ok, err := bridge.Answered(bridgeDir, p.Seq); err == nil && ok {
			if !t.takePendingPermission(p.Seq) {
				continue
			}

			changed = true

			if optID, matched := matchPermissionOption(p, answer); matched {
				w.Logger().InfoContext(ctx, "permission answered",
					slog.String("event", "node.permission_answered"), slog.String("dispatch_id", w.ID()),
					slog.String("tool", p.Title), slog.String("option_id", optID))
				w.Report(ctx, w.Send(ctx, permissionSelected(p.ID, optID)))

				continue
			}

			reason := fmt.Sprintf("agy permission request for %s received unrecognized answer %q and was canceled",
				p.Title, strings.TrimSpace(answer))
			t.recordPermissionFailure(reason)
			w.Logger().WarnContext(ctx, "permission canceled",
				slog.String("event", "node.permission_canceled"), slog.String("dispatch_id", w.ID()),
				slog.String("tool", p.Title), slog.String("reason", reason))
			w.Report(ctx, w.Send(ctx, permissionCancelled(p.ID)))
			t.cancelTurn(ctx, w)

			continue
		}

		if refusedReason, refused := bridge.Refused(bridgeDir, p.Seq); refused {
			if !t.takePendingPermission(p.Seq) {
				continue
			}

			changed = true
			why := cmp.Or(strings.TrimSpace(refusedReason), "no reason given")
			reason := fmt.Sprintf("agy permission request for %s was refused (%s) and was canceled", p.Title, why)
			t.recordPermissionFailure(reason)
			w.Logger().WarnContext(ctx, "permission canceled",
				slog.String("event", "node.permission_canceled"), slog.String("dispatch_id", w.ID()),
				slog.String("tool", p.Title), slog.String("reason", reason))
			w.Report(ctx, w.Send(ctx, permissionCancelled(p.ID)))
			t.cancelTurn(ctx, w)

			continue
		}

		if !p.Deadline.IsZero() && !now.Before(p.Deadline) {
			if !t.takePendingPermission(p.Seq) {
				continue
			}

			changed = true
			_ = bridge.Withdraw(bridgeDir, p.Seq)
			reason := fmt.Sprintf("agy permission request for %s timed out waiting for an answer and was canceled",
				p.Title)
			t.recordPermissionFailure(reason)
			w.Logger().WarnContext(ctx, "permission canceled",
				slog.String("event", "node.permission_canceled"), slog.String("dispatch_id", w.ID()),
				slog.String("tool", p.Title), slog.String("reason", reason))
			w.Report(ctx, w.Send(ctx, permissionCancelled(p.ID)))
			t.cancelTurn(ctx, w)
		}
	}

	return changed
}

// cancelPermissionRequest handles an agent-initiated $/cancel_request for an in-flight permission prompt.
func (t *turn) cancelPermissionRequest(ctx context.Context, w *runner.Worker, params json.RawMessage) {
	var cancel struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &cancel) != nil || len(cancel.ID) == 0 {
		return
	}

	p, ok := t.takePendingPermissionByID(cancel.ID)
	if !ok {
		return
	}

	if w != nil {
		_ = bridge.Withdraw(bridge.Dir(w.Dir()), p.Seq)
	}
	reason := fmt.Sprintf("agy canceled permission request for %s before an answer arrived", p.Title)
	t.recordPermissionFailure(reason)
	if w != nil {
		w.Logger().WarnContext(ctx, "permission canceled",
			slog.String("event", "node.permission_canceled"), slog.String("dispatch_id", w.ID()),
			slog.String("tool", p.Title), slog.String("reason", reason))
	}
	t.cancelTurn(ctx, w)
}

func (t *turn) withdrawPendingPermissions(w *runner.Worker) {
	t.mu.Lock()
	pending := t.pendingPermissions
	t.pendingPermissions = nil
	t.mu.Unlock()

	if w == nil {
		return
	}

	bridgeDir := bridge.Dir(w.Dir())
	for _, p := range pending {
		_ = bridge.Withdraw(bridgeDir, p.Seq)
	}
}

func (t *turn) takePendingPermission(seq int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	for i, p := range t.pendingPermissions {
		if p.Seq == seq {
			t.pendingPermissions = slices.Delete(t.pendingPermissions, i, i+1)

			return true
		}
	}

	return false
}

func (t *turn) takePendingPermissionByID(id json.RawMessage) (pendingPermission, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	target := bytes.TrimSpace(id)
	for i, p := range t.pendingPermissions {
		if bytes.Equal(bytes.TrimSpace(p.ID), target) {
			t.pendingPermissions = slices.Delete(t.pendingPermissions, i, i+1)

			return p, true
		}
	}

	return pendingPermission{}, false
}

func (t *turn) recordPermissionFailure(reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.failure == "" {
		t.failure = reason
	}
}

// cancelTurn sends session/cancel after a canceled permission and arms agyCancelDeadline, which Poll enforces
// (issue #2042). An earlier cancel's deadline is kept rather than pushed back (Orca acp-steer-cancel.ts:46 arms its
// timer only when none runs).
func (t *turn) cancelTurn(ctx context.Context, w *runner.Worker) {
	t.mu.Lock()
	session := t.session
	if session != "" && t.cancelBy.IsZero() {
		t.cancelBy = time.Now().Add(agyCancelDeadline)
	}
	t.mu.Unlock()

	if session == "" || w == nil {
		return
	}

	w.Report(ctx, w.Send(ctx, t.Interrupt()))
}

// expireCancelLocked reports the stop reason of a turn whose agy has not answered session/prompt within
// agyCancelDeadline of the cancel that followed a canceled permission (issue #2042): the cancel reason the
// permission recorded, and that agy did not end the turn. It fires once, only with the journal read to its end, so a
// session/prompt answer already written is handled first, as Poll's startup deadline does.
func (t *turn) expireCancelLocked(now time.Time, caughtUp bool) string {
	if t.cancelBy.IsZero() || t.done || !caughtUp || now.Before(t.cancelBy) {
		return ""
	}

	t.cancelBy = time.Time{}
	t.failure = fmt.Sprintf("%s; agy did not end the turn within %s of session/cancel",
		cmp.Or(t.failure, "agy permission request was canceled"), agyCancelDeadline)
	t.cancelFailure = t.failure
	t.executeCalls = nil
	t.failSteerWaitersLocked("acp turn ended")

	return t.cancelFailure
}

func (t *turn) permDeadline() time.Duration {
	if t.permissionDeadline > 0 {
		return t.permissionDeadline
	}

	return agyPermissionDeadline
}

// matchPermissionOption maps the bridge answer text back to one of the offered ACP optionIds. Unrecognized answers
// never default to allow (Orca acp-permission-requests.ts:98,135-141 cancels on unoffered options).
func matchPermissionOption(p pendingPermission, answer string) (string, bool) {
	cleaned := strings.TrimSpace(answer)
	if cleaned == "" {
		return "", false
	}

	candidates := []string{cleaned}
	if p.Header != "" {
		if rest, ok := strings.CutPrefix(cleaned, p.Header+":"); ok {
			if trimmed := strings.TrimSpace(rest); trimmed != "" {
				candidates = append(candidates, trimmed)
			}
		}
	}

	for _, c := range candidates {
		for _, o := range p.Options {
			if c == o.Label || c == o.OptionID {
				return o.OptionID, true
			}
		}
	}

	for _, c := range candidates {
		for _, o := range p.Options {
			if strings.EqualFold(c, o.Label) || strings.EqualFold(c, o.OptionID) {
				return o.OptionID, true
			}
		}
	}

	return "", false
}

func permissionSelected(id json.RawMessage, optionID string) []byte {
	//nolint:errchkjson // A map of strings and the request's own id.
	answer, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}},
	})

	return answer
}

func permissionCancelled(id json.RawMessage) []byte {
	//nolint:errchkjson // A map of strings and the request's own id.
	answer, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, //nolint:misspell // ACP's own spelling
	})

	return answer
}
