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
// each kind the filter tells apart.
const freeList = `{"object":"list","data":[
 {"id":"hy4-flash-free","type":"chat","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"big-pickle","type":"chat","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0,"cache":{"read":0}},"output":{"price":0}}}},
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
	names, err := NewOpenCodeFree(list.serve(t)).Models(t.Context())
	require.NoError(t, err)

	assert.Equal(t, []string{"big-pickle", "hy4-flash-free"}, names)
	assert.Equal(t, []string{"/zen/v1/models"}, list.paths)
	assert.Empty(t, list.headers[0].Get("Authorization"), "the list is public: no key is sent")
	assert.Equal(t, "hypomnema/"+platform.Version, list.headers[0].Get("User-Agent"))
}

// Scenario: issue #1706, decision 2. Each update makes the seeded opencode-free provider's list OpenCode's free
// models now, so a model the free tier stopped giving is no longer served; a list that cannot be read, or names
// none, leaves the provider as it was.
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

	list := &publicList{body: freeList}
	v := NewVendorModels(&zenReadings{}, orch.Profiles(), slog.New(slog.DiscardHandler)).
		WithFreeModels(NewOpenCodeFree(list.serve(t)).Models)

	v.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "hy4-flash-free"}, models(), "the list is the free tier's now")

	list.mu.Lock()
	list.status, list.body = http.StatusBadGateway, `{"error":"down"}`
	list.mu.Unlock()
	v.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "hy4-flash-free"}, models(), "an unread list changes nothing")

	empty := NewVendorModels(&zenReadings{}, orch.Profiles(), slog.New(slog.DiscardHandler)).
		WithFreeModels(func(context.Context) ([]string, error) { return nil, nil })
	empty.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "hy4-flash-free"}, models(), "nor does an empty one")

	failing := NewVendorModels(&zenReadings{}, orch.Profiles(), slog.New(slog.DiscardHandler)).
		WithFreeModels(func(context.Context) ([]string, error) { return nil, errors.New("offline") })
	failing.Update(ctx)
	assert.ElementsMatch(t, []string{"big-pickle", "hy4-flash-free"}, models())
}
