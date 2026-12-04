package inbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/inbox"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

func TestTriageCheckMessagingFiltersRankingTelegramAndCarry(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	mark := t0.Add(-15 * time.Minute).Format(time.RFC3339Nano)

	zaloMsgs := []messaging.Message{
		{ID: "z1", Chat: "g_group", ChatName: "Ops Group", SenderName: "Lan", Text: "Hi team", At: t0.Add(-5 * time.Minute)},
		{
			ID: "z2", Chat: "g_named", ChatName: "Design", SenderName: "Minh",
			Text: "anh Đạt xem giúp", At: t0.Add(-4 * time.Minute),
		},
		{ID: "z3", Chat: "u_dm", ChatName: "Trang", SenderName: "Trang", Text: "ping", At: t0.Add(-3 * time.Minute)},
		{ID: "z4", Chat: "g_off", ChatName: "Muted", SenderName: "Bob", Text: "ignored", At: t0.Add(-2 * time.Minute)},
		{
			ID: "z5", Chat: "g_mine", ChatName: "Solo", SenderName: "Me", FromMe: true,
			Text: "dạ oki chị", At: t0.Add(-1 * time.Minute),
		},
		{ID: "z6", Chat: "g_bot", ChatName: "Zalo Pay", SenderName: "Zalo", Text: "promo", At: t0.Add(-1 * time.Minute)},
		{
			ID: "z7", Chat: "g_nr", ChatName: "Alerts", SenderName: "no-reply@example.com",
			Text: "auto", At: t0.Add(-1 * time.Minute),
		},
		{
			ID: "z8", Chat: "g_rev", ChatName: "Revoked", SenderName: "Lan",
			Text: "oops", Revoked: true, At: t0.Add(-1 * time.Minute),
		},
	}
	tgMsgs := []messaging.Message{
		{ID: "t1", Chat: "user:100", ChatName: "Stranger", SenderName: "Stranger", Text: "hi", At: t0.Add(-2 * time.Minute)},
		{ID: "t2", Chat: "user:200", ChatName: "Chosen TG", SenderName: "Kai", Text: "hello", At: t0.Add(-2 * time.Minute)},
	}

	reads := []inboxstore.ChatRead{
		{Integration: "zalo", Label: "main", Chat: "g_off", Reads: false},
		{Integration: "telegram", Label: "main", Chat: "user:200", Reads: true},
	}

	chk := inbox.NewTriageCheck(inbox.TriageCheckConfig{
		Sources: func(context.Context, string) ([]inbox.TriageSource, error) {
			return []inbox.TriageSource{
				{Kind: "messaging", Service: "zalo", Label: "main"},
				{Kind: "messaging", Service: "telegram", Label: "main"},
			}, nil
		},
		ChatReads: func(context.Context, string, string) ([]inboxstore.ChatRead, error) {
			return reads, nil
		},
		Messages: func(_ context.Context, integration, _ string, q messaging.Query) ([]messaging.Message, error) {
			if q.Offset > 0 {
				return nil, nil
			}

			if integration == "zalo" {
				return zaloMsgs, nil
			}

			return tgMsgs, nil
		},
		Chats: func(_ context.Context, integration, _ string, _ int) ([]messaging.Chat, error) {
			if integration == "zalo" {
				return []messaging.Chat{
					{ID: "u_dm", Kind: "dm"},
					{ID: "g_group", Kind: "group"},
					{ID: "g_named", Kind: "group"},
					{ID: "g_mine", Kind: "group"},
				}, nil
			}

			return []messaging.Chat{{ID: "user:200", Kind: "dm"}}, nil
		},
	})

	settings := inboxstore.DefaultTriageSettings()
	settings.OwnerNames = []string{"anh Đạt"}
	settings.PerRun = 3

	st := inboxstore.TriageState{
		Sources: map[string]inboxstore.TriageSourceState{
			"zalo:main":     {Mark: mark},
			"telegram:main": {Mark: mark},
		},
		Woke: mark,
	}

	res, err := chk.Check(t.Context(), "bot_main", st, settings, t0)
	require.NoError(t, err)
	require.True(t, res.Wake)
	assert.Contains(t, res.Text, inbox.TriageIntro)
	assert.Contains(t, res.Text, `zalo:main chat "Trang" (id u_dm)`)
	assert.Contains(t, res.Text, `zalo:main chat "Design" (id g_named)`)
	assert.Contains(t, res.Text, `telegram:main chat "Chosen TG" (id user:200)`)
	assert.Contains(t, res.Text, "2 more conversations are told at the next check.")
	assert.Contains(t, res.Text, "owner_changed_since "+mark)

	// Skipped chats never appear.
	for _, skip := range []string{"g_off", "Zalo Pay", "g_nr", "g_rev", "Stranger"} {
		assert.NotContains(t, res.Text, skip)
	}

	// Remaining 2 conversations (Ops Group + Solo) are carried; switching off Ops Group drops it on next run.
	require.Len(t, res.State.Carry, 2)
	reads = append(reads, inboxstore.ChatRead{Integration: "zalo", Label: "main", Chat: "g_group", Reads: false})

	res2, err := chk.Check(t.Context(), "bot_main", res.State, settings, t0.Add(15*time.Minute))
	require.NoError(t, err)
	require.True(t, res2.Wake)
	assert.NotContains(t, res2.Text, "Ops Group")
	assert.Contains(t, res2.Text, `zalo:main chat "Solo" (id g_mine): 1 of his own`)
	assert.Empty(t, res2.State.Carry)
}

func TestTriageCheckLarkGmailMeetingsAndDecisions(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	mark := t0.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	msgMs := t0.Add(-5 * time.Minute).UnixMilli()

	larkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/open-apis/authen/v1/user_info"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"open_id":"ou_me"}}`))
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/chats"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[` +
				`{"chat_id":"oc_1","name":"Eng","chat_mode":"group"}],"has_more":false}}`))
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/search"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[],"has_more":false}}`))
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"message_id":  "om_1",
							"create_time": "1796356500000",
							"msg_type":    "text",
							"sender":      map[string]any{"id": "ou_other", "sender_type": "user"},
							"body":        map[string]any{"content": `{"text":"please check"}`},
						},
					},
					"has_more": false,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(larkSrv.Close)

	gmailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/gmail/v1/users/me/messages":
			_, _ = w.Write([]byte(`{"messages":[{"id":"m1"},{"id":"m2"}]}`))
		case r.URL.Path == "/gmail/v1/users/me/messages/m1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "m1", "threadId": "th1", "labelIds": []string{"INBOX"},
				"internalDate": "1796356500000", "snippet": "need quote",
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "From", "value": "client@example.com"},
					{"name": "Subject", "value": "Quote"},
				}},
			})
		case r.URL.Path == "/gmail/v1/users/me/messages/m2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "m2", "threadId": "th2", "labelIds": []string{"INBOX"},
				"internalDate": "1796356500000", "snippet": "weekly digest",
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "From", "value": "news@example.com"},
					{"name": "Subject", "value": "Digest"},
					{"name": "List-Unsubscribe", "value": "<mailto:u@example.com>"},
				}},
			})
		case r.URL.Path == "/gmail/v1/users/me/threads/th1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []map[string]any{{
					"id": "m1", "threadId": "th1", "labelIds": []string{"INBOX"}, "snippet": "thanks!",
					"payload": map[string]any{"headers": []map[string]string{
						{"name": "From", "value": "client@example.com"},
						{"name": "Subject", "value": "Quote"},
					}},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gmailSrv.Close)

	_ = msgMs

	var decided atomic.Int32
	chk := inbox.NewTriageCheck(inbox.TriageCheckConfig{
		Sources: func(context.Context, string) ([]inbox.TriageSource, error) {
			return []inbox.TriageSource{
				{Kind: "lark", Account: "lark:me", Label: "me"},
				{Kind: "gmail", Account: "google:me", Label: "me"},
				{Kind: "meetings"},
			}, nil
		},
		ChatReads:   func(context.Context, string, string) ([]inboxstore.ChatRead, error) { return nil, nil },
		LarkToken:   func(context.Context, string) (string, error) { return "tok", nil },
		GoogleToken: func(context.Context, string) (string, error) { return "gtok", nil },
		LarkURL:     larkSrv.URL,
		GmailURL:    gmailSrv.URL,
		Meetings: func(context.Context, time.Time, int) ([]meetingstore.Meeting, error) {
			return []meetingstore.Meeting{
				{ID: "mtg_1", Title: "Standup", OpenActions: 2, Notes: meetingstore.Notes{State: meetingstore.NotesReady}},
				{ID: "mtg_2", Title: "Pending", OpenActions: 0, Notes: meetingstore.Notes{State: "writing"}},
			}, nil
		},
		Decide: func(_ context.Context, body []byte) ([]byte, error) {
			decided.Add(1)
			if strings.Contains(string(body), `"source":"mail"`) {
				return []byte(`{"answers":{"triage":{"choice":"skip",` +
					`"probabilities":{"reply":0.05,"important":0.05,"done":0.05,"skip":0.85}}}}`), nil
			}

			return []byte(`{"answers":{"triage":{"choice":"reply",` +
				`"probabilities":{"reply":0.9,"important":0.05,"done":0.02,"skip":0.03}}}}`), nil
		},
	})

	st := inboxstore.TriageState{
		Sources: map[string]inboxstore.TriageSourceState{
			"lark:me":   {Mark: mark},
			"google:me": {Mark: mark},
			"meetings":  {Mark: mark},
		},
	}

	// Decision model off by default: decider not called, mail thread included.
	settings := inboxstore.DefaultTriageSettings()
	resOff, err := chk.Check(t.Context(), "bot_main", st, settings, t0)
	require.NoError(t, err)
	assert.Zero(t, decided.Load())
	assert.Contains(t, resOff.Text, `lark:me chat "Eng" (id oc_1)`)
	assert.Contains(t, resOff.Text, `google:me mail thread "Quote" (thread th1)`)
	assert.NotContains(t, resOff.Text, "Digest", "List-Unsubscribe mail filtered out")
	assert.Contains(t, resOff.Text, `meeting "Standup" (id mtg_1): notes ready, 2 open actions`)
	assert.NotContains(t, resOff.Text, "Pending")

	// Decision model on: mail answered skip@0.85 is set aside; Lark chat and meeting stay.
	settings.TriageDecisions = true
	resOn, err := chk.Check(t.Context(), "bot_main", st, settings, t0)
	require.NoError(t, err)
	assert.Equal(t, int32(2), decided.Load(), "lark + mail asked, meeting never asked")
	assert.Contains(t, resOn.Text, `lark:me chat "Eng" (id oc_1)`)
	assert.NotContains(t, resOn.Text, `google:me mail thread "Quote" (thread th1)`)
	assert.Contains(t, resOn.Text, `meeting "Standup" (id mtg_1): notes ready, 2 open actions`)
}

func TestMigrateFiltersJSON(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"dropChats": ["^1001$", "^Zalo "],
		"ownerNames": ["Đạt", "anh Dat"],
		"perRun": 10,
		"dropLarkApps": false,
		"futureKey": 42
	}`)

	got, drops, imported, unknown, err := inbox.MigrateFiltersJSON(raw, inboxstore.DefaultTriageSettings())
	require.NoError(t, err)
	assert.Equal(t, []string{"^1001$", "^Zalo "}, drops)
	assert.Equal(t, []string{"dropLarkApps", "ownerNames", "perRun"}, imported)
	assert.Equal(t, []string{"futureKey"}, unknown)
	assert.Equal(t, []string{"Đạt", "anh Dat"}, got.OwnerNames)
	assert.Equal(t, 10, got.PerRun)
	assert.False(t, got.DropLarkApps)
	assert.False(t, got.TriageDecisions)
}

func TestTriageCheckGmailDecisionSortsByInternalDate(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	mark := t0.Add(-1 * time.Hour).Format(time.RFC3339Nano)
	baseMs := t0.Add(-10 * time.Minute).UnixMilli()

	// Build 55 messages returned out of chronological order by Gmail threads.get (newest first).
	// The oldest 5 (seq 0..4) must be dropped, and the newest 50 (seq 5..54) must reach Decide oldest-first.
	type msgJSON struct {
		ID           string   `json:"id"`
		ThreadID     string   `json:"threadId"`
		LabelIDs     []string `json:"labelIds"`
		Snippet      string   `json:"snippet"`
		InternalDate string   `json:"internalDate"`
		Payload      struct {
			Headers []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"headers"`
		} `json:"payload"`
	}

	threadMsgs := make([]msgJSON, 0, 55)
	for i := 54; i >= 0; i-- {
		var m msgJSON
		m.ID = fmt.Sprintf("m%02d", i)
		m.ThreadID = "th_sort"
		m.LabelIDs = []string{"INBOX"}
		m.Snippet = fmt.Sprintf("seq-%02d", i)
		m.InternalDate = fmt.Sprintf("%d", baseMs+int64(i)*1000)
		m.Payload.Headers = []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}{
			{Name: "From", Value: "Alice <alice@example.com>"},
			{Name: "Subject", Value: "Long thread"},
		}
		threadMsgs = append(threadMsgs, m)
	}

	gmailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []map[string]string{{"id": "m54", "threadId": "th_sort"}},
			})
		case "/gmail/v1/users/me/messages/m54":
			_ = json.NewEncoder(w).Encode(threadMsgs[0])
		case "/gmail/v1/users/me/threads/th_sort":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": threadMsgs})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gmailSrv.Close)

	var captured inbox.TriageDecisionRequest
	chk := inbox.NewTriageCheck(inbox.TriageCheckConfig{
		Sources: func(context.Context, string) ([]inbox.TriageSource, error) {
			return []inbox.TriageSource{{Kind: "gmail", Account: "google:me", Label: "me"}}, nil
		},
		ChatReads:   func(context.Context, string, string) ([]inboxstore.ChatRead, error) { return nil, nil },
		GoogleToken: func(context.Context, string) (string, error) { return "gtok", nil },
		GmailURL:    gmailSrv.URL,
		Decide: func(_ context.Context, body []byte) ([]byte, error) {
			require.NoError(t, json.Unmarshal(body, &captured))

			return []byte(`{"answers":{"triage":{"choice":"reply",` +
				`"probabilities":{"reply":0.9,"important":0.05,"done":0.02,"skip":0.03}}}}`), nil
		},
	})

	st := inboxstore.TriageState{
		Sources: map[string]inboxstore.TriageSourceState{"google:me": {Mark: mark}},
	}
	settings := inboxstore.DefaultTriageSettings()
	settings.TriageDecisions = true

	_, err := chk.Check(t.Context(), "bot_main", st, settings, t0)
	require.NoError(t, err)
	require.Len(t, captured.State.Messages, 50)
	assert.Equal(t, "seq-05", captured.State.Messages[0].Text)
	assert.Equal(t, "seq-54", captured.State.Messages[49].Text)
}
