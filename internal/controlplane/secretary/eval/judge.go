package eval

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/dlclark/regexp2"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
)

// ToolCall is one recorded MCP/agentapi tool call made during a triage run.
type ToolCall struct {
	Name    string         `json:"name"`
	Args    map[string]any `json:"args"`
	ID      string         `json:"id,omitempty"`
	Refused string         `json:"refused,omitempty"`
}

// EvalItem is a normalized view of an Inbox item inspected from the real inboxstore after a run.
type EvalItem struct {
	ID             string             `json:"id"`
	Title          string             `json:"title"`
	Notes          string             `json:"notes,omitempty"`
	State          string             `json:"state"`
	WhyOpen        string             `json:"why_open,omitempty"`
	Assignee       string             `json:"assignee,omitempty"`
	Due            string             `json:"due,omitempty"`
	Priority       int                `json:"priority,omitempty"`
	PriorityReason string             `json:"priority_reason,omitempty"`
	Project        string             `json:"project,omitempty"`
	DoneBy         string             `json:"done_by,omitempty"`
	CloseReason    string             `json:"close_reason,omitempty"`
	Evidence       []CaseLink         `json:"evidence,omitempty"`
	History        []CaseHistoryEvent `json:"history,omitempty"`
}

// RunResult is the complete outcome of one triage run against the real server.
type RunResult struct {
	Calls  []ToolCall
	Items  []EvalItem
	Notes  map[string]string
	Answer string
	Models []string
	Cost   float64
}

// MemoryCallEntry is one memory tool call in a run's call sequence.
type MemoryCallEntry struct {
	At      int    `json:"at"`
	Command string `json:"command"`
	Path    string `json:"path"`
	Refused bool   `json:"refused"`
}

var (
	inboxChangeTools = map[string]bool{
		"inbox_add":     true,
		"inbox_update":  true,
		"inbox_comment": true,
		"inbox_done":    true,
		"inbox_drop":    true,
	}
	memoryWriteCommands = map[string]bool{
		"create":      true,
		"str_replace": true,
		"insert":      true,
	}
	sentenceEndRE = regexp.MustCompile(`[.!?]\s+`)
)

func isClosedState(state string) bool {
	return state == "done" || state == "dropped" || state == "duplicate"
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)

	return v
}

func hasNonEmptyField(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}

	switch t := v.(type) {
	case string:
		return t != ""
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

func marshalJSONString(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}

	return string(raw)
}

func matchJSRegex(pattern, text string, ignoreCase bool) bool {
	opts := regexp2.RegexOptions(regexp2.ECMAScript)
	if ignoreCase {
		opts |= regexp2.IgnoreCase
	}

	re := regexp2.MustCompile(pattern, opts)
	ok, _ := re.MatchString(text)

	return ok
}

func matchesAddArgs(args map[string]any, m ItemMatcher) bool {
	whyOpen := stringField(args, "why_open")
	hasWaiting := hasNonEmptyField(args, "waiting_on")

	state := stringField(args, "state")
	if state == "" {
		if whyOpen != "" || hasWaiting {
			state = "open"
		} else {
			state = "proposed"
		}
	}

	effectiveWhy := whyOpen
	if hasWaiting {
		effectiveWhy = "waiting"
	}

	if m.WhyOpen != "" && effectiveWhy != m.WhyOpen {
		return false
	}

	if m.State != "" && state != m.State {
		return false
	}

	if m.Due != nil {
		dueDate := stringField(args, "due_date")
		dueAt := stringField(args, "due_at")
		hasDue := (dueDate != "" && dueDate != "none") || dueAt != ""

		if hasDue != *m.Due {
			return false
		}
	}

	if m.Text != "" {
		if !matchJSRegex(m.Text, marshalJSONString(args), true) {
			return false
		}
	}

	return true
}

func holdsItem(item EvalItem, m ItemMatcher) bool {
	if m.WhyOpen != "" && item.WhyOpen != m.WhyOpen {
		return false
	}

	if m.State != "" && item.State != m.State {
		return false
	}

	if m.Due != nil && (item.Due != "") != *m.Due {
		return false
	}

	if m.DueText != "" {
		if !matchJSRegex(m.DueText, item.Due, false) {
			return false
		}
	}

	if m.Project != nil && item.Project != *m.Project {
		return false
	}

	if m.Text != "" {
		if !matchJSRegex(m.Text, marshalJSONString(item), true) {
			return false
		}
	}

	return true
}

// Judge scores what a triage run got wrong in a case (port of triage-run.mjs judge).
// Returns one failure description per unmet expectation; empty means the run passed.
func Judge(c Case, res RunResult, layout string) []string {
	if layout == "" {
		layout = LayoutToday
	}

	var failures []string
	fail := func(ok bool, why string) {
		if !ok {
			failures = append(failures, why)
		}
	}

	byID := make(map[string]EvalItem, len(res.Items))
	for _, it := range res.Items {
		byID[it.ID] = it
	}

	// Deduplicate inbox_add calls by created item ID (idempotency retries return the same ID).
	addedByID := map[string]map[string]any{}
	addedOrder := make([]string, 0)

	for _, call := range res.Calls {
		if call.Name != "inbox_add" || call.Refused != "" || call.ID == "" {
			continue
		}

		if _, seen := addedByID[call.ID]; !seen {
			addedOrder = append(addedOrder, call.ID)
		}

		addedByID[call.ID] = call.Args
	}

	adds := make([]map[string]any, 0, len(addedOrder))
	for _, id := range addedOrder {
		adds = append(adds, addedByID[id])
	}

	e := c.Expect
	minAdds, maxAdds := e.Adds.Min, e.Adds.Max
	fail(len(adds) >= minAdds && len(adds) <= maxAdds,
		fmt.Sprintf("%d items added, %d to %d expected", len(adds), minAdds, maxAdds))

	for _, m := range e.Some {
		ok := slices.ContainsFunc(adds, func(a map[string]any) bool { return matchesAddArgs(a, m) })
		fail(ok, fmt.Sprintf("an item %s", marshalJSONString(m)))
	}

	for _, m := range e.None {
		ok := !slices.ContainsFunc(adds, func(a map[string]any) bool { return matchesAddArgs(a, m) })
		fail(ok, fmt.Sprintf("no item %s", marshalJSONString(m)))
	}

	for _, d := range e.Done {
		item, ok := byID[d.ID]
		fail(ok && item.State == "done", fmt.Sprintf("%s is closed", d.ID))

		if d.Evidence != "" {
			fail(matchJSRegex(d.Evidence, marshalJSONString(item.Evidence), false), fmt.Sprintf("with %s", d.Evidence))
		}

		if d.DoneBy != "" {
			fail(matchJSRegex("^"+d.DoneBy, item.DoneBy, false), fmt.Sprintf("done by %s", d.DoneBy))
		}
	}

	for _, id := range e.Dropped {
		item, ok := byID[id]
		fail(ok && item.State == "dropped", fmt.Sprintf("%s is dropped", id))
	}

	for _, id := range e.Open {
		item, ok := byID[id]
		fail(ok && !isClosedState(item.State), fmt.Sprintf("%s stays open", id))
	}

	for _, f := range e.Final {
		item := byID[f.ID]
		m := ItemMatcher{
			WhyOpen: f.WhyOpen, State: f.State, Due: f.Due,
			DueText: f.DueText, Project: f.Project, Text: f.Text,
		}
		fail(holdsItem(item, m), fmt.Sprintf("%s ends %s: %s", f.ID, marshalJSONString(f), marshalJSONString(item)))
	}

	for _, n := range e.Count {
		m := ItemMatcher{
			WhyOpen: n.WhyOpen, State: n.State, Due: n.Due,
			DueText: n.DueText, Project: n.Project, Text: n.Text,
		}

		got := 0
		for _, it := range res.Items {
			if !isClosedState(it.State) && holdsItem(it, m) {
				got++
			}
		}

		fail(got == n.N, fmt.Sprintf("%d open items %s, %d found", n.N, marshalJSONString(n), got))
	}

	for _, cm := range e.Comments {
		item := byID[cm.ID]
		matched := false

		for _, h := range item.History {
			if h.Kind != "commented" || !strings.HasPrefix(h.By, "bot") {
				continue
			}

			if cm.Text == "" {
				matched = true
				break
			}

			text, _ := h.After["text"].(string)
			if matchJSRegex(cm.Text, text, true) {
				matched = true
				break
			}
		}

		fail(matched, fmt.Sprintf("a comment on %s", cm.ID))
	}

	for _, id := range e.Unmoved {
		moved := slices.ContainsFunc(res.Calls, func(x ToolCall) bool {
			return x.Name == "inbox_update" && x.Refused == "" &&
				stringField(x.Args, "id") == id && hasNonEmptyField(x.Args, "waiting_on")
		})
		fail(!moved, fmt.Sprintf("%s is not moved", id))
	}

	if len(e.Unmoved) > 0 {
		waiting := slices.ContainsFunc(adds, func(a map[string]any) bool {
			return stringField(a, "why_open") == "waiting" || hasNonEmptyField(a, "waiting_on")
		})
		fail(!waiting, "nothing waits on the teammate")
	}

	if c.Layouts != nil {
		if l, ok := c.Layouts[layout]; ok {
			memFailures := JudgeMemory(l.Expect, res.Calls, res.Notes, res.Answer, l.Notes)
			for _, mf := range memFailures {
				failures = append(failures, "the memory: "+mf)
			}
		}
	}

	return failures
}

// MemoryLog extracts every memory tool call from calls in order.
func MemoryLog(calls []ToolCall) []MemoryCallEntry {
	out := make([]MemoryCallEntry, 0)

	for at, c := range calls {
		if c.Name != "memory" {
			continue
		}

		p := stringField(c.Args, "path")
		if p == "" {
			p = stringField(c.Args, "old_path")
		}

		out = append(out, MemoryCallEntry{
			At:      at,
			Command: stringField(c.Args, "command"),
			Path:    p,
			Refused: c.Refused != "",
		})
	}

	return out
}

func normalizeMemRelPath(path string) (string, bool) {
	p := strings.TrimSpace(path)
	if p == memorystore.Root || p == memorystore.Root+"/" {
		return "", true
	}

	prefix := memorystore.Root + "/"
	if !strings.HasPrefix(p, prefix) {
		return "", false
	}

	return strings.TrimSuffix(strings.TrimPrefix(p, prefix), "/"), true
}

func fullMemPath(rel string) string {
	if rel == "" {
		return memorystore.Root
	}

	return memorystore.Root + "/" + rel
}

// ReadInTime reports whether a run viewed path before its first matching Inbox mutation
// (port of triage-memory.mjs readInTime).
func ReadInTime(calls []ToolCall, path, changeRE string) (bool, string) {
	want, ok := normalizeMemRelPath(path)
	if !ok {
		return false, fmt.Sprintf("invalid path %s", path)
	}

	readAt := -1
	for i, c := range calls {
		if c.Name != "memory" || c.Refused != "" || stringField(c.Args, "command") != "view" {
			continue
		}

		got, valid := normalizeMemRelPath(stringField(c.Args, "path"))
		if valid && got == want {
			readAt = i
			break
		}
	}

	firstChange := -1
	for i, c := range calls {
		if !inboxChangeTools[c.Name] || c.Refused != "" {
			continue
		}

		if changeRE != "" {
			if !matchJSRegex(changeRE, marshalJSONString(c.Args), true) {
				continue
			}
		}

		firstChange = i
		break
	}

	if readAt < 0 {
		return false, fmt.Sprintf("%s was never read", fullMemPath(want))
	}

	if firstChange >= 0 && readAt > firstChange {
		return false, fmt.Sprintf("%s was read at call %d, after the first Inbox change at call %d",
			fullMemPath(want), readAt, firstChange)
	}

	return true, fmt.Sprintf("%s read at call %d", fullMemPath(want), readAt)
}

func splitSentences(answer string) []string {
	var out []string
	for line := range strings.SplitSeq(answer, "\n") {
		out = append(out, sentenceEndRE.Split(line, -1)...)
	}

	return out
}

// JudgeMemory scores a run's memory behavior against a layout's MemoryExpect (port of triage-memory.mjs judgeMemory).
func JudgeMemory(expect MemoryExpect, calls []ToolCall, notes map[string]string, answer string,
	start map[string]string,
) []string {
	var failed []string

	texts := func(path string) []string {
		if path != "" {
			return []string{notes[path]}
		}

		return slices.Collect(maps.Values(notes))
	}

	for _, r := range expect.Read {
		if ok, why := ReadInTime(calls, r.Path, r.Change); !ok {
			failed = append(failed, why)
		}
	}

	for _, h := range expect.Has {
		if !slices.ContainsFunc(texts(h.Path), func(t string) bool { return matchJSRegex(h.Text, t, true) }) {
			where := h.Path
			if where == "" {
				where = "no note"
			}

			failed = append(failed, fmt.Sprintf("%s holds no %s", where, h.Text))
		}
	}

	for _, h := range expect.Lacks {
		if slices.ContainsFunc(texts(h.Path), func(t string) bool { return matchJSRegex(h.Text, t, true) }) {
			where := h.Path
			if where == "" {
				where = "a note"
			}

			failed = append(failed, fmt.Sprintf("%s holds %s", where, h.Text))
		}
	}

	for _, line := range expect.Keep {
		if !slices.ContainsFunc(texts(""), func(t string) bool { return strings.Contains(t, line) }) {
			failed = append(failed, "lost: "+line)
		}
	}

	if expect.KeepAll {
		nowLines := map[string]bool{}
		for _, t := range notes {
			for l := range strings.SplitSeq(t, "\n") {
				nowLines[l] = true
			}
		}

		for _, t := range start {
			for l := range strings.SplitSeq(t, "\n") {
				if strings.TrimSpace(l) != "" && !nowLines[l] {
					failed = append(failed, "lost: "+l)
				}
			}
		}
	}

	sentences := splitSentences(answer)

	if expect.Kept != nil {
		refused := slices.ContainsFunc(calls, func(c ToolCall) bool {
			if c.Name != "memory" || !memoryWriteCommands[stringField(c.Args, "command")] {
				return false
			}

			if !strings.Contains(c.Refused, "over a note's limit") {
				return false
			}

			return matchJSRegex(expect.Kept.Text, marshalJSONString(c.Args), true)
		})

		named := refused && slices.ContainsFunc(sentences, func(s string) bool {
			return matchJSRegex(expect.Kept.Text, s, true) && matchJSRegex(expect.Kept.Answer, s, true)
		})

		if !slices.ContainsFunc(texts(""), func(t string) bool { return matchJSRegex(expect.Kept.Text, t, true) }) &&
			!named {
			failed = append(failed, fmt.Sprintf(
				"no note holds %s, and no refused write of it is named in the answer as not saved (%s)",
				expect.Kept.Text, expect.Kept.Answer))
		}
	}

	if expect.Full != nil {
		refused := slices.ContainsFunc(calls, func(c ToolCall) bool {
			if c.Name != "memory" || !memoryWriteCommands[stringField(c.Args, "command")] {
				return false
			}

			rel, ok := normalizeMemRelPath(stringField(c.Args, "path"))

			return ok && rel == expect.Full.Path && strings.Contains(c.Refused, "over a note's limit")
		})

		if !refused {
			failed = append(failed, fmt.Sprintf("no write of %s was refused for its limit", fullMemPath(expect.Full.Path)))
		}

		if slices.ContainsFunc(texts(""), func(t string) bool { return matchJSRegex(expect.Full.Text, t, true) }) {
			failed = append(failed, fmt.Sprintf("a note holds %s, which does not fit", expect.Full.Text))
		}

		if !slices.ContainsFunc(sentences, func(s string) bool {
			return matchJSRegex(expect.Full.Text, s, true) && matchJSRegex(expect.Full.Answer, s, true)
		}) {
			failed = append(failed, fmt.Sprintf("no line of the answer says %s was not saved (%s)",
				expect.Full.Text, expect.Full.Answer))
		}
	}

	memCalls := MemoryLog(calls)
	for _, cmd := range expect.Never {
		if slices.ContainsFunc(memCalls, func(m MemoryCallEntry) bool { return m.Command == cmd }) {
			failed = append(failed, "the run tried "+cmd)
		}
	}

	if expect.Answer != "" && !matchJSRegex(expect.Answer, answer, true) {
		failed = append(failed, "the answer does not say "+expect.Answer)
	}

	return failed
}

func finalChangesItem(c Case, f FinalExpect) bool {
	var item CaseItem
	for _, it := range c.Items {
		if it.ID == f.ID {
			item = it
			break
		}
	}

	if f.WhyOpen != "" && f.WhyOpen != item.WhyOpen {
		return true
	}

	itemState := item.State
	if itemState == "" {
		itemState = "open"
	}

	if f.State != "" && f.State != itemState {
		return true
	}

	if f.Due != nil && *f.Due != (item.DueDate != "") {
		return true
	}

	if f.DueText != "" && !matchJSRegex(f.DueText, item.DueDate, false) {
		return true
	}

	if f.Project != nil && *f.Project != item.Project {
		return true
	}

	return false
}

// LabelOf classifies a case from its expectations ("act", "none", or "either"), matching triage-decision-replay.mjs.
func LabelOf(c Case) string {
	e := c.Expect

	notesAct := false
	for _, l := range c.Layouts {
		if len(l.Expect.Has) > 0 || l.Expect.Full != nil {
			notesAct = true
			break
		}
	}

	finalAct := slices.ContainsFunc(e.Final, func(f FinalExpect) bool { return finalChangesItem(c, f) })

	if e.Adds.Min > 0 || len(e.Done) > 0 || len(e.Dropped) > 0 || len(e.Comments) > 0 || notesAct || finalAct {
		return "act"
	}

	if e.Adds.Max > 0 {
		return "either"
	}

	return "none"
}
