package subscription

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// freeList is OpenCode's public list of models, shaped as GET /zen/v1/models answered on 2026-12-02, with one row of
// each kind the filter tells apart. big-pickle's and hy4-flash-free's limits are what the list gave them on
// 2026-12-03 (issue #1764); free-nolimit stands for a free model the list gives no limit.
const freeList = `{"object":"list","data":[
 {"id":"hy4-flash-free","type":"chat","api":{"chat-completions":{}},"limit":{"context":1048576,"output":65536},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"big-pickle","type":"chat","api":{"chat-completions":{}},"limit":{"context":200000,"output":32000},
  "cost":{"text":{"input":{"price":0,"cache":{"read":0}},"output":{"price":0}}}},
 {"id":"free-nolimit","type":"chat","api":{"chat-completions":{}},"limit":{"context":0},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"glm-5.3","type":"chat","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0.6},"output":{"price":2.2}}}},
 {"id":"half-free","type":"chat","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0},"output":{"price":1}}}},
 {"id":"old-free","type":"chat","status":"deprecated","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"jev-1.13-free","type":"decision","api":{"systemone":{}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"muse-free","type":"chat","api":{"responses":{}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"unpriced","type":"chat","api":{"chat-completions":{}}}
]}`

// publicList stands in for opencode.ai: it answers the list and keeps what each request carried.
type publicList struct {
	mu      sync.Mutex
	paths   []string
	headers []http.Header
	body    string
	status  int
}

func (p *publicList) serve(t *testing.T) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.paths = append(p.paths, r.URL.Path)
		p.headers = append(p.headers, r.Header.Clone())
		status, body := p.status, p.body
		p.mu.Unlock()

		if status == 0 {
			status = http.StatusOK
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	return server.URL
}

// Scenario: issue #1706, decision 2. OpenCode Free's models are those of OpenCode's public list, read with no key,
// that are chat models on the chat completions wire, priced 0 in and out and not deprecated: a paid model, one free
// only one way, a deprecated one, jev-1.13-free on systemone (issue #1216), one on Responses and one with no price
// are left out.
func TestOpenCodeFreeListsTheFreeChatModels(t *testing.T) {
	t.Parallel()

	list := &publicList{body: freeList}
	free := NewOpenCodeFree(list.serve(t))
	models, err := free.Models(t.Context())
	require.NoError(t, err)

	assert.Equal(t, []ServedModel{
		{Name: "big-pickle", Remaining: -1, Window: 200000, Output: 32000, Wire: WireChat, Free: true},
		{Name: "free-nolimit", Remaining: -1, Wire: WireChat, Free: true},
		{Name: "hy4-flash-free", Remaining: -1, Window: 1048576, Output: 65536, Wire: WireChat, Free: true},
	}, models)
	assert.Equal(t, []string{"/zen/v1/models"}, list.paths)
	assert.Empty(t, list.headers[0].Get("Authorization"), "the list is public: no key is sent")
	assert.Equal(t, "hypomnema/"+platform.Version, list.headers[0].Get("User-Agent"))
}

// Scenario: issue #1764. The window and largest output OpenCode's public list gives a free model are what the gateway
// serves it with, as OpenCode Go's list gives a Go model's (issue #854): known once the list was read, and unknown
// for a model the list gives no limit, one it does not name, or before any read.
func TestOpenCodeFreeKeepsDisplayNamesFromPublicList(t *testing.T) {
	t.Parallel()

	namedList := `{"object":"list","data":[
		{"id":"big-pickle","name":"Big Pickle","type":"chat","api":{"chat-completions":{}},
		 "limit":{"context":200000,"output":32000},"cost":{"text":{"input":{"price":0},"output":{"price":0}}}}
	]}`
	free := NewOpenCodeFree((&publicList{body: namedList}).serve(t))

	_, ok := free.ServedDisplayName(t.Context(), "big-pickle")
	assert.False(t, ok, "nothing is known before the list is read")

	models, err := free.Models(t.Context())
	require.NoError(t, err)
	require.Len(t, models, 1)
	assert.Equal(t, "Big Pickle", models[0].DisplayName)

	got, ok := free.ServedDisplayName(t.Context(), "big-pickle")
	assert.True(t, ok)
	assert.Equal(t, "Big Pickle", got)
}

// Scenario: issue #1764. The window and largest output OpenCode's public list gives a free model are what the gateway
// serves it with, as OpenCode Go's list gives a Go model's (issue #854): known once the list was read, and unknown
// for a model the list gives no limit, one it does not name, or before any read.
func TestOpenCodeFreeGivesTheWindowItsListGives(t *testing.T) {
	t.Parallel()

	free := NewOpenCodeFree((&publicList{body: freeList}).serve(t))

	_, _, ok := free.ServedLimits(t.Context(), "big-pickle")
	assert.False(t, ok, "nothing is known before the list is read")

	_, err := free.Models(t.Context())
	require.NoError(t, err)

	window, output, ok := free.ServedLimits(t.Context(), "big-pickle")
	assert.True(t, ok)
	assert.Equal(t, [2]int64{200000, 32000}, [2]int64{window, output})

	window, output, ok = free.ServedLimits(t.Context(), "hy4-flash-free")
	assert.True(t, ok)
	assert.Equal(t, [2]int64{1048576, 65536}, [2]int64{window, output})

	_, _, ok = free.ServedLimits(t.Context(), "free-nolimit")
	assert.False(t, ok, "a list with no limit gives none, never a window of 0")

	_, _, ok = free.ServedLimits(t.Context(), "glm-5.3")
	assert.False(t, ok, "a paid model is not OpenCode Free's")
}

// paidOnly is OpenCode's public list on a day the free tier gives nothing: an answer, with no free chat model in it.
const paidOnly = `{"object":"list","data":[{"id":"glm-5.3","type":"chat","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0.6},"output":{"price":2.2}}}}]}`

// Scenario: issue #1706, decision 2 (review of PR #1711, finding 1). A Bot uses the free model iceman-free. Each read
// OpenCode answers makes the seeded opencode-free provider's list what the free tier gives now, the Bot's model
// leaving it all the same (the gateway then refuses that model, as any model off the list), and an answer with no
// free model empties it. Only a read that fails leaves the list as it was.
func TestTheHourlyUpdateGivesOpenCodeFreeTheFreeModels(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	models := func() []string {
		p, err := orch.Profiles().GetProvider(ctx, "opencode-free")
		require.NoError(t, err)

		return p.Models
	}

	require.Contains(t, models(), "iceman-free", "seeded by the migration")

	_, err = orch.PutBot(ctx, orchestration.Bot{
		Name:      "free",
		AgentSpec: orchestration.AgentSpec{Provider: "opencode-free", Model: "iceman-free"},
	})
	require.NoError(t, err)

	list := &publicList{body: freeList}
	v := NewVendorModels(fakeServed{}, orch.Profiles(), slog.New(slog.DiscardHandler)).
		WithFreeModels(NewOpenCodeFree(list.serve(t)).Models)

	v.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "free-nolimit", "hy4-flash-free"}, models(),
		"the list is the free tier's now, though a Bot used iceman-free")

	list.mu.Lock()
	list.status, list.body = http.StatusBadGateway, `{"error":"down"}`
	list.mu.Unlock()
	v.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "free-nolimit", "hy4-flash-free"}, models(),
		"an unread list changes nothing")

	failing := NewVendorModels(fakeServed{}, orch.Profiles(), slog.New(slog.DiscardHandler)).
		WithFreeModels(func(context.Context) ([]ServedModel, error) { return nil, errors.New("offline") })
	failing.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "free-nolimit", "hy4-flash-free"}, models())

	list.mu.Lock()
	list.status, list.body = http.StatusOK, paidOnly
	list.mu.Unlock()
	v.Update(ctx)
	assert.Empty(t, models(), "an answer with no free model leaves none")
}
