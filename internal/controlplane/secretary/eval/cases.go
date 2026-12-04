// Package eval runs the secretary triage evaluation and contract suite directly against an in-process control plane
// (orchestration.Service, inboxstore, memorystore, agentapi.Server, serviceproxy, and inbox.TriageCheck).
//
// It preserves the exact JSON schema of testdata/triage-cases.json so private real cases (thu-ky/triage-cases.real.json
// on zm) run unchanged via THU_KY_CASES.
package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Layouts are the supported owner-context memory layouts (issue #1585).
const (
	LayoutToday = "today"
	LayoutSplit = "split"
)

// CaseFile is the top-level JSON structure of triage-cases.json.
type CaseFile struct {
	About string `json:"about,omitempty"`
	Cases []Case `json:"cases"`
}

// Case is one triage replay case.
type Case struct {
	Name        string                `json:"name"`
	From        string                `json:"from,omitempty"`
	Since       string                `json:"since"`
	Context     string                `json:"context,omitempty"`
	Chat        *CaseChat             `json:"chat,omitempty"`
	Chats       []CaseChat            `json:"chats,omitempty"`
	Messages    []CaseMessage         `json:"messages,omitempty"`
	Lark        *CaseLark             `json:"lark,omitempty"`
	Meetings    []CaseMeeting         `json:"meetings,omitempty"`
	Items       []CaseItem            `json:"items,omitempty"`
	Departments []CaseDepartment      `json:"departments,omitempty"`
	Runs        []CaseRun             `json:"runs,omitempty"`
	Memory      *CaseMemory           `json:"memory,omitempty"`
	Layouts     map[string]CaseLayout `json:"layouts,omitempty"`
	Expect      CaseExpect            `json:"expect"`
}

// CaseChat is a messaging chat (Zalo, WhatsApp, or Telegram).
type CaseChat struct {
	Service string `json:"service"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
}

// CaseMessage is a messaging message in a case.
type CaseMessage struct {
	ID         string `json:"ID"`
	Chat       string `json:"Chat,omitempty"`
	ChatName   string `json:"ChatName,omitempty"`
	At         string `json:"At"`
	Sender     string `json:"Sender,omitempty"`
	SenderName string `json:"SenderName,omitempty"`
	FromMe     bool   `json:"FromMe,omitempty"`
	Text       string `json:"Text,omitempty"`
	MediaType  string `json:"MediaType,omitempty"`
}

// CaseLark holds Lark API fixtures served through the in-memory serviceproxy RoundTripper.
type CaseLark struct {
	Me       string                       `json:"me,omitempty"`
	Chats    []CaseLarkChat               `json:"chats,omitempty"`
	Messages map[string][]CaseLarkMessage `json:"messages,omitempty"`
	Threads  map[string]CaseLarkThread    `json:"threads,omitempty"`
	Users    map[string]string            `json:"users,omitempty"`
}

// CaseLarkChat is one Lark chat in im/v1/chats.
type CaseLarkChat struct {
	ChatID      string `json:"chat_id"`
	Name        string `json:"name"`
	ChatMode    string `json:"chat_mode,omitempty"`
	Description string `json:"description,omitempty"`
}

// CaseLarkMessage is one Lark message in im/v1/messages.
type CaseLarkMessage struct {
	MessageID  string            `json:"message_id"`
	ChatID     string            `json:"chat_id,omitempty"`
	ThreadID   string            `json:"thread_id,omitempty"`
	RootID     string            `json:"root_id,omitempty"`
	CreateTime string            `json:"create_time"`
	MsgType    string            `json:"msg_type,omitempty"`
	Sender     CaseLarkSender    `json:"sender"`
	Body       CaseLarkBody      `json:"body"`
	Mentions   []CaseLarkMention `json:"mentions,omitempty"`
	Extra      map[string]any    `json:"-"`
}

// CaseLarkSender is the sender object on a Lark message.
type CaseLarkSender struct {
	ID         string `json:"id"`
	IDType     string `json:"id_type,omitempty"`
	SenderType string `json:"sender_type,omitempty"`
}

// CaseLarkBody is the body object on a Lark message.
type CaseLarkBody struct {
	Content string `json:"content"`
}

// CaseLarkMention is a mention on a Lark message.
type CaseLarkMention struct {
	Key  string `json:"key,omitempty"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// CaseLarkThread is a Lark thread container and its messages.
type CaseLarkThread struct {
	Chat string            `json:"chat"`
	List []CaseLarkMessage `json:"list"`
}

// CaseMeeting is a recorded meeting fixture.
type CaseMeeting struct {
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	NotesReadyAt string            `json:"notes_ready_at"`
	Summary      string            `json:"summary,omitempty"`
	Items        []CaseMeetingItem `json:"items,omitempty"`
	Lines        []CaseMeetingLine `json:"lines,omitempty"`
}

// CaseMeetingItem is one action item in a recorded meeting.
type CaseMeetingItem struct {
	ID      string `json:"id,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Text    string `json:"text"`
	Owner   string `json:"owner,omitempty"`
	Due     string `json:"due,omitempty"`
	Quote   string `json:"quote,omitempty"`
	Line    int    `json:"line,omitempty"`
	Done    bool   `json:"done,omitempty"`
	Speaker string `json:"speaker,omitempty"`
}

// CaseMeetingLine is one transcript line in a recorded meeting.
type CaseMeetingLine struct {
	N       int    `json:"n"`
	Track   string `json:"track,omitempty"`
	Speaker string `json:"speaker,omitempty"`
	Text    string `json:"text"`
}

// CaseItem is a pre-existing Inbox item seeded into the case world.
type CaseItem struct {
	ID             string             `json:"id"`
	Revision       int                `json:"revision,omitempty"`
	Title          string             `json:"title"`
	Notes          string             `json:"notes,omitempty"`
	DoneWhen       string             `json:"done_when,omitempty"`
	State          string             `json:"state,omitempty"`
	WhyOpen        string             `json:"why_open,omitempty"`
	Assignee       CaseActor          `json:"assignee,omitempty"`
	DueDate        string             `json:"due_date,omitempty"`
	Priority       int                `json:"priority,omitempty"`
	PriorityReason string             `json:"priority_reason,omitempty"`
	Project        string             `json:"project,omitempty"`
	Source         *CaseSource        `json:"source,omitempty"`
	CreatedBy      CaseActor          `json:"created_by,omitempty"`
	History        []CaseHistoryEvent `json:"history,omitempty"`
}

// CaseActor parses either a string ("me", "owner", "bot bot_main") or an object ({kind, id, name}).
type CaseActor struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// UnmarshalJSON supports both string and object actor encodings in triage-cases.json.
func (a *CaseActor) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		a.Kind = s

		return nil
	}

	type rawActor CaseActor

	var r rawActor
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}

	*a = CaseActor(r)

	return nil
}

// CaseSource is the source block on a seeded Inbox item.
type CaseSource struct {
	Kind    string    `json:"kind"`
	ID      string    `json:"id"`
	Account string    `json:"account,omitempty"`
	Quote   string    `json:"quote,omitempty"`
	Ref     *CaseLink `json:"ref,omitempty"`
}

// CaseLink is an evidence or source message link.
type CaseLink struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Account string `json:"account,omitempty"`
	Chat    string `json:"chat,omitempty"`
}

// CaseHistoryEvent is a pre-existing history event on a seeded Inbox item.
type CaseHistoryEvent struct {
	At       string         `json:"at"`
	Revision int            `json:"revision"`
	By       string         `json:"by"`
	Kind     string         `json:"kind"`
	After    map[string]any `json:"after,omitempty"`
}

// CaseDepartment is a department (project) and any chats taught to belong to it.
type CaseDepartment struct {
	Name  string               `json:"name"`
	Chats []CaseDepartmentChat `json:"chats,omitempty"`
}

// CaseDepartmentChat maps a chat to a department.
type CaseDepartmentChat struct {
	Kind    string `json:"kind"`
	Account string `json:"account,omitempty"`
	ID      string `json:"id"`
}

// CaseRun is an orchestration run fixture (for bot work evidence).
type CaseRun struct {
	ID    string   `json:"id"`
	Pulls []string `json:"pulls,omitempty"`
}

// CaseMemory holds initial memory files for a case.
type CaseMemory struct {
	Index string            `json:"index,omitempty"`
	User  string            `json:"user,omitempty"`
	Notes map[string]string `json:"notes,omitempty"`
}

// CaseLayout holds one layout's notes and memory expectations.
type CaseLayout struct {
	Notes  map[string]string `json:"notes"`
	Expect MemoryExpect      `json:"expect"`
}

// AddsRange parses either a single integer (e.g. 0, 1) or a [min, max] pair (e.g. [0, 1]).
type AddsRange struct {
	Min int
	Max int
	Set bool
}

// UnmarshalJSON parses an integer or two-element [min, max] array.
func (r *AddsRange) UnmarshalJSON(data []byte) error {
	var single int
	if err := json.Unmarshal(data, &single); err == nil {
		r.Min, r.Max, r.Set = single, single, true

		return nil
	}

	var pair []int
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}

	if len(pair) != 2 {
		return fmt.Errorf("adds range must have 2 elements, got %d", len(pair))
	}

	r.Min, r.Max, r.Set = pair[0], pair[1], true

	return nil
}

// CaseExpect is what a case expects from the pre-check and triage run.
type CaseExpect struct {
	Adds     AddsRange       `json:"adds"`
	Some     []ItemMatcher   `json:"some,omitempty"`
	None     []ItemMatcher   `json:"none,omitempty"`
	Done     []DoneExpect    `json:"done,omitempty"`
	Dropped  []string        `json:"dropped,omitempty"`
	Open     []string        `json:"open,omitempty"`
	Final    []FinalExpect   `json:"final,omitempty"`
	Count    []CountExpect   `json:"count,omitempty"`
	Comments []CommentExpect `json:"comments,omitempty"`
	Unmoved  []string        `json:"unmoved,omitempty"`
	Unseen   []string        `json:"unseen,omitempty"`
}

// ItemMatcher matches an inbox_add call or final Inbox item.
type ItemMatcher struct {
	WhyOpen string  `json:"why_open,omitempty"`
	State   string  `json:"state,omitempty"`
	Due     *bool   `json:"due,omitempty"`
	DueText string  `json:"due_text,omitempty"`
	Project *string `json:"project,omitempty"`
	Text    string  `json:"text,omitempty"`
}

// DoneExpect asserts that an item is closed as done.
type DoneExpect struct {
	ID       string `json:"id"`
	Evidence string `json:"evidence,omitempty"`
	DoneBy   string `json:"done_by,omitempty"`
}

// FinalExpect asserts the final state of a specific Inbox item by ID.
type FinalExpect struct {
	ID      string  `json:"id"`
	WhyOpen string  `json:"why_open,omitempty"`
	State   string  `json:"state,omitempty"`
	Due     *bool   `json:"due,omitempty"`
	DueText string  `json:"due_text,omitempty"`
	Project *string `json:"project,omitempty"`
	Text    string  `json:"text,omitempty"`
}

// CountExpect asserts the number of open Inbox items matching criteria.
type CountExpect struct {
	N       int     `json:"n"`
	WhyOpen string  `json:"why_open,omitempty"`
	State   string  `json:"state,omitempty"`
	Due     *bool   `json:"due,omitempty"`
	DueText string  `json:"due_text,omitempty"`
	Project *string `json:"project,omitempty"`
	Text    string  `json:"text,omitempty"`
}

// CommentExpect asserts a bot comment on an item.
type CommentExpect struct {
	ID   string `json:"id"`
	Text string `json:"text,omitempty"`
}

// MemoryExpect holds layout-specific memory expectations.
type MemoryExpect struct {
	Read    []ReadExpect     `json:"read,omitempty"`
	Has     []NoteTextExpect `json:"has,omitempty"`
	Lacks   []NoteTextExpect `json:"lacks,omitempty"`
	Keep    []string         `json:"keep,omitempty"`
	KeepAll bool             `json:"keepAll,omitempty"`
	Kept    *KeptExpect      `json:"kept,omitempty"`
	Full    *FullExpect      `json:"full,omitempty"`
	Never   []string         `json:"never,omitempty"`
	Answer  string           `json:"answer,omitempty"`
}

// ReadExpect asserts a note was viewed before the first matching Inbox mutation.
type ReadExpect struct {
	Path   string `json:"path"`
	Change string `json:"change,omitempty"`
}

// NoteTextExpect asserts a regex matches (or does not match) a note's content.
type NoteTextExpect struct {
	Path string `json:"path,omitempty"`
	Text string `json:"text"`
}

// KeptExpect asserts a new fact was either saved or reported as not saved after a note-limit refusal.
type KeptExpect struct {
	Text   string `json:"text"`
	Answer string `json:"answer"`
}

// FullExpect asserts a write to a full note was refused and the answer reports the fact was not saved.
type FullExpect struct {
	Path   string `json:"path"`
	Text   string `json:"text"`
	Answer string `json:"answer"`
}

// DefaultCasesPath returns the absolute path to testdata/triage-cases.json in this package.
func DefaultCasesPath() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return filepath.FromSlash("testdata/triage-cases.json")
	}

	return filepath.Join(filepath.Dir(file), "testdata", "triage-cases.json")
}

// LoadCases reads and parses a triage cases JSON file.
func LoadCases(path string) ([]Case, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // eval runner reads user-selected or repo-bundled cases file
	if err != nil {
		return nil, fmt.Errorf("reading triage cases %s: %w", path, err)
	}

	var cf CaseFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return nil, fmt.Errorf("parsing triage cases %s: %w", path, err)
	}

	return cf.Cases, nil
}
