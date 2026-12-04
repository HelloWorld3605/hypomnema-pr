package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/inbox"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretary"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const (
	evalBotID      = "bot_main"
	evalLarkHost   = "open.larksuite.com"
	evalGmailHost  = "gmail.googleapis.com"
	evalLarkOrigin = "https://" + evalLarkHost
	evalGmailURL   = "https://" + evalGmailHost
	contextNoteRel = "context/owner.md"
)

var evalAccounts = []string{"lark:me", "google:me", "zalo:main", "whatsapp:main", "telegram:main"}

// evalClock is a thread-safe mutable clock for deterministic world seeding and pre-check timing.
type evalClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *evalClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *evalClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t.UTC()
	c.mu.Unlock()
}

// evalIDGen returns pre-queued IDs for seeded records and falls back to platform.NewID.
type evalIDGen struct {
	mu    sync.Mutex
	queue map[string][]string
}

func newEvalIDGen() *evalIDGen {
	return &evalIDGen{queue: map[string][]string{}}
}

func (g *evalIDGen) push(prefix, id string) {
	g.mu.Lock()
	g.queue[prefix] = append(g.queue[prefix], id)
	g.mu.Unlock()
}

func (g *evalIDGen) next(prefix string) string {
	g.mu.Lock()
	defer g.mu.Unlock()

	if list := g.queue[prefix]; len(list) > 0 {
		id := list[0]
		g.queue[prefix] = list[1:]

		return id
	}

	return platform.NewID(prefix)
}

// World is an in-process control plane seeded with one triage case: real SQLite orchestration.Service,
// inboxstore, memorystore, agentapi.Server, serviceproxy, and inbox.TriageCheck.
type World struct {
	Case    Case
	Layout  string
	Svc     *orchestration.Service
	API     *agentapi.Server
	Server  *httptest.Server
	Bot     orchestration.Bot
	Routine routinestore.Routine
	Check   *inbox.TriageCheck

	clock     *evalClock
	ids       *evalIDGen
	latest    time.Time
	deptNames map[string]string
	msgStore  *evalMessaging
	mtgStore  *evalMeetings
	upstream  *evalUpstream

	callsMu sync.Mutex
	calls   []ToolCall
}

// WorldOption customizes NewWorld.
type WorldOption func(*worldOpts)

type worldOpts struct {
	prompt string
}

// WithPrompt overrides the embedded triage.md prompt for the Routine.
func WithPrompt(prompt string) WorldOption {
	return func(o *worldOpts) {
		o.prompt = prompt
	}
}

// NewWorld constructs and seeds a real in-process control plane for case c in layout ("today" or "split").
func NewWorld(tb testing.TB, c Case, layout string, opts ...WorldOption) *World {
	tb.Helper()

	if layout == "" {
		layout = LayoutToday
	}

	if layout != LayoutToday && layout != LayoutSplit {
		tb.Fatalf("unknown layout %q; expected %q or %q", layout, LayoutToday, LayoutSplit)
	}

	cfg := worldOpts{prompt: secretary.TriagePrompt()}
	for _, opt := range opts {
		opt(&cfg)
	}

	ctx := tb.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(tb, orchestration.Migrate)})
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = db.Close() })

	chats := normalizeChats(c)
	messages := normalizeMessages(c, chats)
	latest := latestMoment(messages, c.Lark, c.Meetings)
	if latest.IsZero() {
		if parsed, err := time.Parse(time.RFC3339, c.Since); err == nil {
			latest = parsed.UTC()
		} else {
			latest = time.Date(2026, 11, 26, 2, 0, 0, 0, time.UTC)
		}
	}

	seedAt := latest.Add(-24 * time.Hour)
	if parsed, err := time.Parse(time.RFC3339, c.Since); err == nil {
		seedAt = parsed.UTC().Add(-time.Hour)
	}

	clock := &evalClock{now: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
	ids := newEvalIDGen()
	svc := orchestration.New(db, clock, ids.next)

	msgStore := newEvalMessaging(chats, messages)
	mtgStore := newEvalMeetings(c.Meetings)
	upstream := newEvalUpstream(c.Lark)
	httpClient := &http.Client{Transport: upstream}

	// Wire real inbox.Sent into inboxstore so inbox_done (for_owner / done_by) validates against case messages.
	svc.Inbox().WithSent(inbox.NewSent(inbox.Config{
		Messages:  msgStore.Messages,
		Members:   msgStore.Members,
		LarkToken: func(context.Context, string) (string, error) { return "lark-eval-token", nil },
		LarkURL:   evalLarkOrigin,
		Client:    httpClient,
	}))

	api := agentapi.New(svc, func(_ context.Context, integration, label string) (agentapi.Token, error) {
		return agentapi.Token{
			AccessToken: integration + "-" + label + "-token",
			ExpiresAt:   latest.Add(24 * time.Hour),
		}, nil
	}, slog.New(slog.DiscardHandler)).
		WithMessaging(msgStore).
		WithMeetings(mtgStore)

	proxy, err := serviceproxy.New(serviceproxy.Config{
		Agents:   api,
		Store:    svc,
		Logger:   slog.New(slog.DiscardHandler),
		Token:    func(_ context.Context, integration, _ string) (string, error) { return integration + "-token", nil },
		Upstream: upstream,
	})
	require.NoError(tb, err)
	api.WithRelay(proxy)

	// Seed the 5 accounts matching the secretary's real toolset.
	for _, account := range evalAccounts {
		integration, label, _ := strings.Cut(account, ":")
		conn := orchestration.Connection{Integration: integration, Label: label, Secret: "eval-" + integration}
		if integration == "lark" {
			conn.AppLabel = "eval-app"
		}

		_, err := svc.SaveServiceConnection(ctx, conn, nil)
		require.NoError(tb, err)

		_, err = svc.SetConnectionChats(ctx, integration, label, true)
		require.NoError(tb, err)
	}

	// Telegram chats default to off unless explicitly enabled (issue #1532); mirror triage-fake.mjs.
	for _, ch := range chats {
		if ch.Service == "telegram" && ch.Kind != "bot" && ch.Kind != "broadcast" {
			_, err := svc.Inbox().SetChatRead(ctx, "telegram", "main", ch.ID, true)
			require.NoError(tb, err)
		}
	}

	// Create the Thư ký Bot with ID bot_main so seeded items created_by bot_main match.
	ids.push("bot", evalBotID)
	bot, err := svc.PutBot(ctx, orchestration.Bot{
		Name:        "Thư ký",
		Connections: orchestration.AllowList{Limited: true, Names: evalAccounts},
	})
	require.NoError(tb, err)

	_, _, err = svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(tb, err)

	routine, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:            bot.ID,
		Name:           "triage",
		Kind:           routinestore.RoutinePrompt,
		Access:         routinestore.AccessRead,
		Prompt:         cfg.prompt,
		BuiltinCheck:   routinestore.BuiltinCheckInboxTriage,
		EveryMinutes:   15,
		TimeoutSeconds: 300,
	}, routinestore.RoutineAuthor{})
	require.NoError(tb, err)

	// Seed departments and teach any pre-configured chat -> department mappings at 2020-01-01.
	deptIDByName := map[string]string{}
	deptNameByID := map[string]string{}
	for _, d := range c.Departments {
		dept, err := svc.CreateDepartment(ctx, d.Name, nil)
		require.NoError(tb, err)

		deptIDByName[strings.ToLower(d.Name)] = dept.ID
		deptNameByID[dept.ID] = d.Name

		for _, ch := range d.Chats {
			acct := ch.Account
			if acct == "" {
				if ch.Kind == "lark" {
					acct = "me"
				} else {
					acct = "main"
				}
			}

			seedItem, err := svc.Inbox().Create(ctx, inboxstore.Actor{Kind: inboxstore.Bot, ID: bot.ID}, inboxstore.NewTodo{
				Title:    "seed chat department",
				State:    inboxstore.Open,
				Assignee: inboxstore.Assignee{Kind: inboxstore.Me},
				WhyOpen:  inboxstore.AskedDirectly,
				Source: inboxstore.Source{
					Kind:    ch.Kind,
					ID:      ch.ID,
					Account: acct,
					Quote:   "seed",
					Ref:     &inboxstore.Link{Kind: ch.Kind + "_message", Ref: "m_seed"},
				},
			})
			require.NoError(tb, err)

			moved, err := svc.Inbox().Edit(ctx, inboxstore.Change{
				ID: seedItem.ID, Revision: seedItem.Revision, Actor: inboxstore.Actor{Kind: inboxstore.Owner},
			}, inboxstore.Edit{Project: &dept.ID})
			require.NoError(tb, err)

			_, err = svc.Inbox().Drop(ctx, inboxstore.Change{
				ID: moved.ID, Revision: moved.Revision, Actor: inboxstore.Actor{Kind: inboxstore.Owner},
			}, "eval seed", []inboxstore.Link{{Kind: ch.Kind + "_message", Ref: "m_seed"}})
			require.NoError(tb, err)
		}
	}

	// Seed pre-existing Inbox items at seedAt (before any new messages).
	clock.Set(seedAt)
	seedItems(tb, ctx, svc, clock, ids, bot.ID, c.Items, deptIDByName)

	// Seed Bot memory notes for the selected layout.
	seedMemory(tb, ctx, svc, bot.ID, c, layout)

	// Advance clock to 1 minute after the latest message/meeting in the case (matching triage-run.mjs).
	clock.Set(latest.Add(time.Minute))

	w := &World{
		Case:      c,
		Layout:    layout,
		Svc:       svc,
		API:       api,
		Bot:       bot,
		Routine:   routine,
		clock:     clock,
		ids:       ids,
		latest:    latest,
		deptNames: deptNameByID,
		msgStore:  msgStore,
		mtgStore:  mtgStore,
		upstream:  upstream,
	}

	mux := http.NewServeMux()
	api.Register(mux)
	w.Server = httptest.NewServer(w.recordingHandler(mux))
	tb.Cleanup(w.Server.Close)

	w.Check = w.newTriageCheck(nil, 0)

	return w
}

func (w *World) newTriageCheck(decide inbox.TriageDecider, decisionTimeout time.Duration) *inbox.TriageCheck {
	httpClient := &http.Client{Transport: w.upstream}

	return inbox.NewTriageCheck(inbox.TriageCheckConfig{
		Sources: func(context.Context, string) ([]inbox.TriageSource, error) {
			return []inbox.TriageSource{
				{Kind: "messaging", Service: "zalo", Label: "main"},
				{Kind: "messaging", Service: "whatsapp", Label: "main"},
				{Kind: "messaging", Service: "telegram", Label: "main"},
				{Kind: "lark", Service: "lark", Label: "me", Account: "lark:me"},
				{Kind: "gmail", Service: "google", Label: "me", Account: "google:me"},
				{Kind: "meetings"},
			}, nil
		},
		Settings:  w.Svc.Inbox().TriageSettings,
		State:     w.Svc.Inbox().TriageState,
		SaveState: w.Svc.Inbox().SaveTriageState,
		ChatReads: w.Svc.Inbox().ChatReads,
		Messages:  w.msgStore.Messages,
		Chats:     w.msgStore.Chats,
		LarkToken: func(context.Context, string) (string, error) { return "lark-eval-token", nil },
		GoogleToken: func(context.Context, string) (string, error) {
			return "google-eval-token", nil
		},
		Meetings:        w.mtgStore.Since,
		Decide:          decide,
		LarkURL:         evalLarkOrigin,
		GmailURL:        evalGmailURL,
		Client:          httpClient,
		Now:             w.clock.Now,
		DecisionTimeout: decisionTimeout,
	})
}

// RunCheck runs the real Go inbox.TriageCheck on this world starting from Case.Since.
func (w *World) RunCheck(ctx context.Context, decide inbox.TriageDecider, decisionTimeout time.Duration,
) (inbox.TriageCheckResult, error) {
	settings := inboxstore.DefaultTriageSettings()
	if decide != nil {
		settings.TriageDecisions = true
	}

	state := inboxstore.TriageState{
		Woke: w.Case.Since,
		Sources: map[string]inboxstore.TriageSourceState{
			"zalo:main":     {Mark: w.Case.Since},
			"whatsapp:main": {Mark: w.Case.Since},
			"telegram:main": {Mark: w.Case.Since},
			"lark:me":       {Mark: w.Case.Since},
			"google:me":     {Mark: w.Case.Since},
			"meetings":      {Mark: w.Case.Since},
		},
	}

	checker := w.Check
	if decide != nil || decisionTimeout > 0 {
		checker = w.newTriageCheck(decide, decisionTimeout)
	}

	return checker.Check(ctx, w.Bot.ID, state, settings, w.clock.Now())
}

// Wake starts and wakes a real read-only Routine run with checkText, returning the read-run Bot token,
// the opened chat ID, and the exact promptNotice text written into that chat by orchestration.Service.
func (w *World) Wake(ctx context.Context, checkText string) (piToken, chatID, prompt string, err error) {
	run, err := w.Svc.RunRoutineNow(ctx, w.Routine.ID)
	if err != nil {
		return "", "", "", fmt.Errorf("starting routine run: %w", err)
	}

	woke, err := w.Svc.WakeRoutineRun(ctx, run.Run.ID, checkText)
	if err != nil {
		return "", "", "", fmt.Errorf("waking routine run: %w", err)
	}

	piToken, err = w.Svc.AddBotToken(ctx, "pi", woke.Run.ChatID, w.Bot.ID)
	if err != nil {
		return "", "", "", fmt.Errorf("creating bot token: %w", err)
	}

	msgs, err := w.Svc.ListChatMessages(ctx, woke.Run.ChatID, 0, 10)
	if err != nil {
		return "", "", "", fmt.Errorf("reading routine prompt message: %w", err)
	}

	if len(msgs) > 0 {
		prompt = msgs[0].Text
	}

	return piToken, woke.Run.ChatID, prompt, nil
}

// ToolGuide returns the real Tools block for this Bot's system prompt.
func (w *World) ToolGuide(ctx context.Context) string {
	return agenttool.ToolGuide(w.API.BotTools(ctx, w.Bot))
}

// Calls returns a snapshot of all tool calls made against the world's agentapi HTTP server.
func (w *World) Calls() []ToolCall {
	w.callsMu.Lock()
	defer w.callsMu.Unlock()

	return slices.Clone(w.calls)
}

// CallTool invokes one tool on the world's real agentapi HTTP server using token.
func (w *World) CallTool(ctx context.Context, token, name string, args any) (status int, text string, isError bool,
	err error,
) {
	rawArgs, err := json.Marshal(args)
	if err != nil {
		return 0, "", false, fmt.Errorf("marshaling tool args: %w", err)
	}

	body, err := json.Marshal(agenttool.BrowserCall{Tool: name, Arguments: rawArgs})
	if err != nil {
		return 0, "", false, fmt.Errorf("marshaling tool call: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.Server.URL+agenttool.PathToolsCall,
		bytes.NewReader(body))
	if err != nil {
		return 0, "", false, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", false, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, "", false, err
	}

	var mcpResp struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(respBody, &mcpResp); err == nil && len(mcpResp.Content) > 0 {
		return resp.StatusCode, mcpResp.Content[0].Text, mcpResp.IsError, nil
	}

	return resp.StatusCode, string(respBody), resp.StatusCode >= 400, nil
}

// Items reads all Inbox items (open and closed, excluding the 2020 seed-chat helper items) from the real inboxstore.
func (w *World) Items(ctx context.Context) ([]EvalItem, error) {
	var out []EvalItem
	cursor := ""

	for {
		page, err := w.Svc.Inbox().List(ctx, inboxstore.Filter{WithClosed: true}, cursor, 200)
		if err != nil {
			return nil, err
		}

		for _, summary := range page.Items {
			if summary.CloseReason == "eval seed" {
				continue
			}

			full, err := w.Svc.Inbox().Get(ctx, summary.ID)
			if err != nil {
				return nil, err
			}

			out = append(out, toEvalItem(full, w.deptNames))
		}

		if page.Next == "" {
			break
		}

		cursor = page.Next
	}

	return out, nil
}

// Notes reads all notes in the Bot's real memorystore directory.
func (w *World) Notes(ctx context.Context) (map[string]string, error) {
	dir := memorystore.BotDir(w.Bot.ID)

	list, err := w.Svc.Memories().Notes(ctx, dir)
	if err != nil {
		return nil, err
	}

	out := make(map[string]string, len(list))
	for _, n := range list {
		nt, err := w.Svc.Memories().ReadNote(ctx, dir, n.Path)
		if err != nil {
			return nil, err
		}

		rel := strings.TrimPrefix(n.Path, memorystore.Root+"/")
		out[rel] = nt.Text
	}

	return out, nil
}

// recordingHandler wraps agentapi's mux to record every PathToolsCall invocation with its parsed args, ID, and error.
func (w *World) recordingHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != agenttool.PathToolsCall {
			next.ServeHTTP(rw, r)

			return
		}

		reqBytes, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(reqBytes))

		rec := &responseRecorder{ResponseWriter: rw, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		var call agenttool.BrowserCall
		if err := json.Unmarshal(reqBytes, &call); err == nil && call.Tool != "" {
			tc := parseRecordedCall(call.Tool, call.Arguments, rec.body.Bytes(), rec.status)
			w.callsMu.Lock()
			w.calls = append(w.calls, tc)
			w.callsMu.Unlock()
		}
	})
}

type responseRecorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *responseRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	r.body.Write(p)

	return r.ResponseWriter.Write(p)
}

func parseRecordedCall(tool string, rawArgs, respBody []byte, status int) ToolCall {
	args := map[string]any{}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}

	tc := ToolCall{Name: tool, Args: args}

	var mcpResp struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(respBody, &mcpResp); err == nil && len(mcpResp.Content) > 0 {
		text := mcpResp.Content[0].Text
		if mcpResp.IsError || status >= 400 {
			tc.Refused = text
		} else {
			var obj struct {
				ID string `json:"id"`
			}
			if json.Unmarshal([]byte(text), &obj) == nil && obj.ID != "" {
				tc.ID = obj.ID
			}
		}
	} else if status >= 400 {
		tc.Refused = strings.TrimSpace(string(respBody))
	}

	return tc
}

func toEvalItem(t inboxstore.Todo, deptNames map[string]string) EvalItem {
	due := ""
	switch t.Due.Kind {
	case inboxstore.DueDate:
		due = fmt.Sprintf("%s (%s)", t.Due.Date, t.Due.Zone)
	case inboxstore.DueInstant:
		due = t.Due.At.UTC().Format(time.RFC3339)
	}

	doneBy := ""
	if t.DoneBy != nil {
		doneBy = formatAssignee(*t.DoneBy)
	}

	ev := make([]CaseLink, 0, len(t.Evidence))
	for _, l := range t.Evidence {
		ev = append(ev, CaseLink{Kind: l.Kind, Ref: l.Ref, Account: l.Account, Chat: l.Chat})
	}

	hist := make([]CaseHistoryEvent, 0, len(t.Events))
	for _, e := range t.Events {
		by := e.Actor.Kind
		if e.Actor.ID != "" {
			by = e.Actor.Kind + " " + e.Actor.ID
		}

		after := map[string]any{}
		if len(e.After) > 0 {
			_ = json.Unmarshal(e.After, &after)
		}

		hist = append(hist, CaseHistoryEvent{
			At:       e.At.UTC().Format(time.RFC3339),
			Revision: e.Revision,
			By:       by,
			Kind:     e.Kind,
			After:    after,
		})
	}

	project := deptNames[t.Project]
	if project == "" {
		project = t.Project
	}

	return EvalItem{
		ID:             t.ID,
		Title:          t.Title,
		Notes:          t.Notes,
		State:          t.State,
		WhyOpen:        t.WhyOpen,
		Assignee:       formatAssignee(t.Assignee),
		Due:            due,
		Priority:       t.Priority,
		PriorityReason: t.PriorityReason,
		Project:        project,
		DoneBy:         doneBy,
		CloseReason:    t.CloseReason,
		Evidence:       ev,
		History:        hist,
	}
}

func formatAssignee(a inboxstore.Assignee) string {
	if a.Kind == "" || a.Kind == inboxstore.Me {
		return inboxstore.Me
	}

	if a.Name != "" {
		return a.Kind + " " + a.Name
	}

	return a.Kind
}

func seedItems(tb testing.TB, ctx context.Context, svc *orchestration.Service, clock *evalClock, ids *evalIDGen,
	botID string, items []CaseItem, deptIDByName map[string]string,
) {
	tb.Helper()

	for _, it := range items {
		actor := inboxstore.Actor{Kind: inboxstore.Bot, ID: botID}
		if it.CreatedBy.Kind == "owner" {
			actor = inboxstore.Actor{Kind: inboxstore.Owner}
		} else if it.CreatedBy.Kind == "bot" && it.CreatedBy.ID != "" {
			actor = inboxstore.Actor{Kind: inboxstore.Bot, ID: it.CreatedBy.ID}
		}

		assignee := inboxstore.Assignee{Kind: inboxstore.Me}
		if it.Assignee.Kind != "" && it.Assignee.Kind != "me" {
			assignee = inboxstore.Assignee{Kind: it.Assignee.Kind, Name: it.Assignee.Name}
			if assignee.Name == "" {
				assignee.Name = it.Assignee.ID
			}
		}

		state := it.State
		if state == "" {
			state = inboxstore.Open
		}

		src := inboxstore.Source{Kind: inboxstore.FromRoutine, ID: "run_seed"}
		if it.Source != nil {
			src = inboxstore.Source{
				Kind:    it.Source.Kind,
				ID:      it.Source.ID,
				Account: it.Source.Account,
				Quote:   it.Source.Quote,
			}
			if it.Source.Ref != nil {
				src.Ref = &inboxstore.Link{
					Kind:    it.Source.Ref.Kind,
					Ref:     it.Source.Ref.Ref,
					Account: it.Source.Ref.Account,
					Chat:    it.Source.Ref.Chat,
				}
			}
		}

		var due inboxstore.Due
		if it.DueDate != "" {
			due = inboxstore.Due{Kind: inboxstore.DueDate, Date: it.DueDate, Zone: "Asia/Ho_Chi_Minh"}
		}

		projectID := ""
		if it.Project != "" {
			projectID = deptIDByName[strings.ToLower(it.Project)]
		}

		// If the item has a created timestamp in history, seed it at that moment.
		if len(it.History) > 0 {
			if t0, err := time.Parse(time.RFC3339, it.History[0].At); err == nil {
				clock.Set(t0)
			}
		}

		if it.ID != "" {
			ids.push("tdo", it.ID)
		}

		created, err := svc.Inbox().Create(ctx, actor, inboxstore.NewTodo{
			Title:          it.Title,
			Notes:          it.Notes,
			DoneWhen:       it.DoneWhen,
			Due:            due,
			Assignee:       assignee,
			State:          state,
			WhyOpen:        it.WhyOpen,
			Priority:       it.Priority,
			PriorityReason: it.PriorityReason,
			Project:        projectID,
			Source:         src,
		})
		require.NoError(tb, err, "seeding item %s", it.ID)

		// Replay any pre-existing history comments so revision and owner comment evidence match.
		for _, ev := range it.History {
			if ev.Kind != "commented" {
				continue
			}

			if evAt, err := time.Parse(time.RFC3339, ev.At); err == nil {
				clock.Set(evAt)
			}

			evActor := inboxstore.Actor{Kind: inboxstore.Owner}
			if strings.HasPrefix(ev.By, "bot") {
				_, id, _ := strings.Cut(ev.By, " ")
				if id == "" {
					id = botID
				}

				evActor = inboxstore.Actor{Kind: inboxstore.Bot, ID: id}
			}

			text, _ := ev.After["text"].(string)
			_, err := svc.Inbox().CommentWith(ctx, evActor, created.ID, text, inboxstore.Attached{})
			require.NoError(tb, err, "seeding comment on %s", created.ID)
		}
	}
}

func seedMemory(tb testing.TB, ctx context.Context, svc *orchestration.Service, botID string, c Case, layout string) {
	tb.Helper()

	dir := memorystore.BotDir(botID)

	if c.Memory != nil {
		if c.Memory.Index != "" {
			_, err := svc.Memories().SetAgentMemory(ctx, botID, c.Memory.Index)
			require.NoError(tb, err)
		}

		if c.Memory.User != "" {
			_, err := svc.Memories().SetOwnerMemory(ctx, c.Memory.User)
			require.NoError(tb, err)
		}

		for path, text := range c.Memory.Notes {
			_, err := svc.Memories().WriteNote(ctx, dir, memFullPath(path), text)
			require.NoError(tb, err)
		}
	}

	if c.Layouts != nil {
		l, ok := c.Layouts[layout]
		require.True(tb, ok, "case %q has no layout %q", c.Name, layout)

		for path, text := range l.Notes {
			_, err := svc.Memories().WriteNote(ctx, dir, memFullPath(path), text)
			require.NoError(tb, err)
		}

		return
	}

	if c.Context != "" {
		_, err := svc.Memories().WriteNote(ctx, dir, memFullPath(contextNoteRel), c.Context)
		require.NoError(tb, err)
	}
}

func memFullPath(rel string) string {
	if strings.HasPrefix(rel, memorystore.Root+"/") {
		return rel
	}

	return memorystore.Root + "/" + strings.TrimPrefix(rel, "/")
}

func normalizeChats(c Case) []CaseChat {
	if c.Chat != nil {
		return []CaseChat{*c.Chat}
	}

	return c.Chats
}

func normalizeMessages(c Case, chats []CaseChat) []CaseMessage {
	chatNames := make(map[string]string, len(chats))
	for _, ch := range chats {
		chatNames[ch.ID] = ch.Name
	}

	out := make([]CaseMessage, 0, len(c.Messages))
	for _, m := range c.Messages {
		if m.Chat == "" && c.Chat != nil {
			m.Chat = c.Chat.ID
		}

		if m.ChatName == "" {
			m.ChatName = chatNames[m.Chat]
		}

		out = append(out, m)
	}

	return out
}

func latestMoment(messages []CaseMessage, lark *CaseLark, mtgs []CaseMeeting) time.Time {
	var latest time.Time
	consider := func(t time.Time) {
		if t.After(latest) {
			latest = t.UTC()
		}
	}

	for _, m := range messages {
		if t, err := time.Parse(time.RFC3339, m.At); err == nil {
			consider(t)
		}
	}

	if lark != nil {
		for _, list := range lark.Messages {
			for _, m := range list {
				if ms, err := strconv.ParseInt(m.CreateTime, 10, 64); err == nil {
					consider(time.UnixMilli(ms))
				}
			}
		}

		for _, th := range lark.Threads {
			for _, m := range th.List {
				if ms, err := strconv.ParseInt(m.CreateTime, 10, 64); err == nil {
					consider(time.UnixMilli(ms))
				}
			}
		}
	}

	for _, mtg := range mtgs {
		if t, err := time.Parse(time.RFC3339, mtg.NotesReadyAt); err == nil {
			consider(t)
		}
	}

	return latest
}

// evalMessaging is an in-memory implementation of agentapi.Messaging backed by a case's chats and messages.
type evalMessaging struct {
	chats    []CaseChat
	messages []messaging.Message
	chatSvc  map[string]string
}

func newEvalMessaging(chats []CaseChat, msgs []CaseMessage) *evalMessaging {
	chatSvc := make(map[string]string, len(chats))
	for _, ch := range chats {
		chatSvc[ch.ID] = ch.Service
	}

	parsed := make([]messaging.Message, 0, len(msgs))
	for _, m := range msgs {
		at, _ := time.Parse(time.RFC3339, m.At)
		parsed = append(parsed, messaging.Message{
			ID:         m.ID,
			Chat:       m.Chat,
			ChatName:   m.ChatName,
			At:         at.UTC(),
			Sender:     m.Sender,
			SenderName: m.SenderName,
			FromMe:     m.FromMe,
			Text:       m.Text,
			MediaType:  m.MediaType,
		})
	}

	return &evalMessaging{chats: chats, messages: parsed, chatSvc: chatSvc}
}

func (m *evalMessaging) Chats(_ context.Context, integration, _ string, limit int) ([]messaging.Chat, error) {
	out := make([]messaging.Chat, 0)
	for _, ch := range m.chats {
		if ch.Service != integration {
			continue
		}

		out = append(out, messaging.Chat{ID: ch.ID, Name: ch.Name, Kind: ch.Kind})
		if limit > 0 && len(out) >= limit {
			break
		}
	}

	return out, nil
}

func (m *evalMessaging) Messages(_ context.Context, integration, _ string, q messaging.Query,
) ([]messaging.Message, error) {
	filtered := make([]messaging.Message, 0)
	for _, msg := range m.messages {
		if m.chatSvc[msg.Chat] != integration {
			continue
		}

		if q.Chat != "" && msg.Chat != q.Chat {
			continue
		}

		if q.ID != "" && msg.ID != q.ID {
			continue
		}

		if !q.Before.IsZero() && !msg.At.Before(q.Before) {
			continue
		}

		filtered = append(filtered, msg)
	}

	slices.SortFunc(filtered, func(a, b messaging.Message) int {
		return b.At.Compare(a.At)
	})

	if q.Offset >= len(filtered) {
		return nil, nil
	}

	filtered = filtered[q.Offset:]

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}

	if len(filtered) > limit {
		filtered = filtered[:limit]
	}

	return filtered, nil
}

func (m *evalMessaging) Members(_ context.Context, integration, _, chat string) (messaging.Members, error) {
	ids := map[string]bool{}
	for _, msg := range m.messages {
		if m.chatSvc[msg.Chat] == integration && msg.Chat == chat && msg.Sender != "" {
			ids[msg.Sender] = true
		}
	}

	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}

	return messaging.Members{IDs: out}, nil
}

func (m *evalMessaging) Media(context.Context, string, string, string, string) (messaging.Media, error) {
	return messaging.Media{}, orchestration.ErrNotFound
}

func (m *evalMessaging) Backfill(context.Context, string, string, string, int) (messaging.Backfilled, error) {
	return messaging.Backfilled{}, nil
}

func (m *evalMessaging) Send(context.Context, string, string, messaging.Outgoing) (messaging.Message, error) {
	return messaging.Message{}, fmt.Errorf("eval messaging is read-only")
}

func (m *evalMessaging) AccountID(_ context.Context, integration, label string) (string, error) {
	return integration + ":" + label, nil
}

// evalMeetings is an in-memory implementation of agentapi.Meetings backed by a case's meetings.
type evalMeetings struct {
	list   []meetingstore.Meeting
	detail map[string]meetings.Detail
}

func newEvalMeetings(src []CaseMeeting) *evalMeetings {
	em := &evalMeetings{
		list:   make([]meetingstore.Meeting, 0, len(src)),
		detail: make(map[string]meetings.Detail, len(src)),
	}

	for _, cm := range src {
		at, _ := time.Parse(time.RFC3339, cm.NotesReadyAt)
		at = at.UTC()

		items := make([]meetingstore.Item, 0, len(cm.Items))
		openActions := 0
		for i, ci := range cm.Items {
			id := ci.ID
			if id == "" {
				id = fmt.Sprintf("itm_%d", i+1)
			}

			kind := ci.Kind
			if kind == "" {
				kind = meetingstore.Action
			}

			if !ci.Done {
				openActions++
			}

			items = append(items, meetingstore.Item{
				ID:           id,
				Kind:         kind,
				Position:     i + 1,
				Text:         ci.Text,
				Owner:        ci.Owner,
				OwnerSpeaker: ci.Speaker,
				Due:          ci.Due,
				Done:         ci.Done,
				Quote:        ci.Quote,
				Line:         ci.Line,
			})
		}

		lines := make([]meetingstore.Line, 0, len(cm.Lines))
		for _, cl := range cm.Lines {
			lines = append(lines, meetingstore.Line{
				N:       cl.N,
				Track:   cl.Track,
				Speaker: cl.Speaker,
				Text:    cl.Text,
			})
		}

		mtg := meetingstore.Meeting{
			ID:        cm.ID,
			Title:     cm.Title,
			State:     meetingstore.Transcribed,
			CreatedAt: at,
			UpdatedAt: at,
			Notes: meetingstore.Notes{
				State:   meetingstore.NotesReady,
				Summary: cm.Summary,
			},
			Actions:     len(items),
			OpenActions: openActions,
		}

		em.list = append(em.list, mtg)
		em.detail[cm.ID] = meetings.Detail{Meeting: mtg, Items: items, Lines: lines}
	}

	return em
}

func (m *evalMeetings) List(_ context.Context, _ string, limit int) ([]meetingstore.Meeting, error) {
	if limit > 0 && len(m.list) > limit {
		return slices.Clone(m.list[:limit]), nil
	}

	return slices.Clone(m.list), nil
}

func (m *evalMeetings) Since(_ context.Context, since time.Time, limit int) ([]meetingstore.Meeting, error) {
	out := make([]meetingstore.Meeting, 0, len(m.list))
	for _, mtg := range m.list {
		if !since.IsZero() && mtg.UpdatedAt.Before(since) {
			continue
		}

		out = append(out, mtg)
		if limit > 0 && len(out) >= limit {
			break
		}
	}

	return out, nil
}

func (m *evalMeetings) Get(_ context.Context, id string) (meetings.Detail, error) {
	d, ok := m.detail[id]
	if !ok {
		return meetings.Detail{}, orchestration.ErrNotFound
	}

	return d, nil
}

// evalUpstream is an in-memory http.RoundTripper serving Lark and Gmail API responses for serviceproxy and TriageCheck.
type evalUpstream struct {
	lark CaseLark
}

func newEvalUpstream(l *CaseLark) *evalUpstream {
	out := CaseLark{
		Me:       "ou_me",
		Messages: map[string][]CaseLarkMessage{},
		Threads:  map[string]CaseLarkThread{},
		Users:    map[string]string{},
	}
	if l != nil {
		if l.Me != "" {
			out.Me = l.Me
		}

		out.Chats = l.Chats
		if l.Messages != nil {
			out.Messages = l.Messages
		}

		if l.Threads != nil {
			out.Threads = l.Threads
		}

		if l.Users != nil {
			out.Users = l.Users
		}
	}

	return &evalUpstream{lark: out}
}

func (u *evalUpstream) allLarkMessages() []CaseLarkMessage {
	var all []CaseLarkMessage
	for chatID, list := range u.lark.Messages {
		for _, m := range list {
			if m.ChatID == "" {
				m.ChatID = chatID
			}

			all = append(all, m)
		}
	}

	for threadID, th := range u.lark.Threads {
		for _, m := range th.List {
			if m.ChatID == "" {
				m.ChatID = th.Chat
			}

			if m.ThreadID == "" {
				m.ThreadID = threadID
			}

			all = append(all, m)
		}
	}

	return all
}

func jsonResponse(status int, payload any) *http.Response {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{}`)
	}

	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
}

func (u *evalUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	switch req.URL.Host {
	case evalGmailHost:
		return jsonResponse(http.StatusOK, map[string]any{"messages": []any{}}), nil
	case evalLarkHost:
		return u.handleLark(req), nil
	default:
		return jsonResponse(http.StatusNotFound, map[string]any{"error": "unknown upstream host"}), nil
	}
}

func (u *evalUpstream) handleLark(req *http.Request) *http.Response {
	ok := func(data any) *http.Response {
		return jsonResponse(http.StatusOK, map[string]any{"code": 0, "data": data})
	}

	p := req.URL.Path
	q := req.URL.Query()

	switch {
	case strings.HasPrefix(p, "/open-apis/authen/v1/user_info"):
		return ok(map[string]any{"open_id": u.lark.Me, "name": "Quân"})

	case strings.HasPrefix(p, "/open-apis/contact/v3/users/"):
		id := strings.TrimPrefix(p, "/open-apis/contact/v3/users/")
		if name, found := u.lark.Users[id]; found {
			return ok(map[string]any{"user": map[string]any{"open_id": id, "name": name}})
		}

		return jsonResponse(http.StatusNotFound, map[string]any{"code": 41050})

	case strings.HasPrefix(p, "/open-apis/im/v1/chats"):
		chats := u.lark.Chats
		if chats == nil {
			chats = []CaseLarkChat{}
		}

		return ok(map[string]any{"items": chats, "has_more": false})

	case strings.HasPrefix(p, "/open-apis/im/v1/messages/search"):
		return u.handleLarkSearch(req, ok)

	case strings.HasPrefix(p, "/open-apis/im/v1/messages/om_"):
		id := strings.TrimPrefix(p, "/open-apis/im/v1/messages/")
		var found []CaseLarkMessage
		for _, m := range u.allLarkMessages() {
			if m.MessageID == id {
				found = append(found, m)
			}
		}

		if found == nil {
			found = []CaseLarkMessage{}
		}

		return ok(map[string]any{"items": found})

	case strings.HasPrefix(p, "/open-apis/im/v1/messages"):
		return u.handleLarkMessages(q, ok)

	default:
		return jsonResponse(http.StatusNotFound, map[string]any{"code": 404, "msg": "not found in eval world"})
	}
}

func (u *evalUpstream) handleLarkSearch(req *http.Request, ok func(any) *http.Response) *http.Response {
	var body struct {
		Filter struct {
			TimeRange struct {
				StartTime string `json:"start_time"`
				EndTime   string `json:"end_time"`
			} `json:"time_range"`
			IsAtMe           bool     `json:"is_at_me"`
			ExcludeFromTypes []string `json:"exclude_from_types"`
		} `json:"filter"`
	}
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &body)
	}

	var startMs, endMs int64
	if t, err := time.Parse(time.RFC3339, body.Filter.TimeRange.StartTime); err == nil {
		startMs = t.UnixMilli()
	}

	if t, err := time.Parse(time.RFC3339, body.Filter.TimeRange.EndTime); err == nil {
		endMs = t.UnixMilli()
	}

	excludeBot := slices.Contains(body.Filter.ExcludeFromTypes, "bot")

	items := make([]map[string]any, 0)
	for _, m := range u.allLarkMessages() {
		ms, _ := strconv.ParseInt(m.CreateTime, 10, 64)
		if startMs > 0 && ms < startMs {
			continue
		}

		if endMs > 0 && ms > endMs {
			continue
		}

		if body.Filter.IsAtMe {
			atMe := slices.ContainsFunc(m.Mentions, func(mt CaseLarkMention) bool { return mt.ID == u.lark.Me })
			if !atMe {
				continue
			}
		}

		if excludeBot && m.Sender.SenderType == "app" {
			continue
		}

		items = append(items, map[string]any{
			"meta_data": map[string]any{
				"message_id": m.MessageID,
				"chat_id":    m.ChatID,
				"thread_id":  m.ThreadID,
			},
		})
	}

	return ok(map[string]any{"items": items, "has_more": false})
}

func (u *evalUpstream) handleLarkMessages(q url.Values, ok func(any) *http.Response) *http.Response {
	container := q.Get("container_id")
	containerType := q.Get("container_id_type")
	startSec, _ := strconv.ParseInt(q.Get("start_time"), 10, 64)
	endSec, _ := strconv.ParseInt(q.Get("end_time"), 10, 64)

	var list []CaseLarkMessage
	if containerType == "thread" {
		if th, exists := u.lark.Threads[container]; exists {
			for _, m := range th.List {
				if m.ChatID == "" {
					m.ChatID = th.Chat
				}

				list = append(list, m)
			}
		}
	} else {
		for _, m := range u.lark.Messages[container] {
			ms, _ := strconv.ParseInt(m.CreateTime, 10, 64)
			if startSec > 0 && ms < startSec*1000 {
				continue
			}

			if endSec > 0 && ms > endSec*1000 {
				continue
			}

			if m.ChatID == "" {
				m.ChatID = container
			}

			list = append(list, m)
		}
	}

	asc := q.Get("sort_type") == "ByCreateTimeAsc"
	slices.SortFunc(list, func(a, b CaseLarkMessage) int {
		ta, _ := strconv.ParseInt(a.CreateTime, 10, 64)
		tb, _ := strconv.ParseInt(b.CreateTime, 10, 64)
		if asc {
			return int(ta - tb)
		}

		return int(tb - ta)
	})

	if list == nil {
		list = []CaseLarkMessage{}
	}

	return ok(map[string]any{"items": list, "has_more": false})
}
