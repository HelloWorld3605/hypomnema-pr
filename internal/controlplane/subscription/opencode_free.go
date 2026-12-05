package subscription

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// OpenCode Free (issue #1706): OpenCode's free models, served by the gateway with no account through a Bun relay
// (modelgateway opencode_free_adapter.go). Its list of models is OpenCode's public one, GET /zen/v1/models, read
// with no key, of which a model is served when it is a chat model on the chat completions wire, priced 0 in and out
// and not deprecated (decision 2 of issue #1706): the free tier rotates, so a fixed list goes stale overnight
// (OmniRoute open-sse/executors/opencodeFreeTierContract.ts:95-180 deriveFreeIdsFromCatalog: available, free, not
// deprecated; 9Router providers/registry/opencode.js modelsFetcher of the same URL). A model served on another wire,
// such as jev-1.13-free on /zen/v1/systemone (issue #1216), is left out: the relay serves chat alone.

// OpenCodeFree reads OpenCode's public list of models for the free ones.
type OpenCodeFree struct {
	// base is OpenCode's origin; a test names its own.
	base   string
	client *http.Client

	mu sync.Mutex
	// limits are the window and largest output the latest list read gives each free model it gives any (issue
	// #1764), as Service keeps what an OpenCode Go key's list gives (ServedLimits).
	limits map[string][2]int64
	// names are the full display names the latest list read gives each free model (issue #2021).
	names map[string]string
}

// NewOpenCodeFree returns the reader of OpenCode's free models; base is OpenCode's origin, empty for opencode.ai.
func NewOpenCodeFree(base string) *OpenCodeFree {
	if base == "" {
		base = openCodeGoBase
	}

	return &OpenCodeFree{base: strings.TrimRight(base, "/"), client: &http.Client{Timeout: limitsTimeout}}
}

// Models is every free chat model OpenCode's public list names, with the window and largest output the list gives it
// (issue #1764), as OpenCode Go's Models gives a Go model's; it keeps them for ServedLimits.
func (f *OpenCodeFree) Models(ctx context.Context) ([]ServedModel, error) {
	var answer struct {
		Data []openCodeModel `json:"data"`
	}

	// No key: the list is public. The gateway names itself, as it does to Go and Zen (owner, 2026-11-20).
	header := http.Header{}
	header.Set("User-Agent", "hypomnema/"+platform.Version)

	if err := getModels(ctx, f.client, f.base+"/zen/v1/models", header, &answer); err != nil {
		return nil, err
	}

	models := []ServedModel{}
	limits := map[string][2]int64{}
	names := map[string]string{}

	for _, m := range answer.Data {
		if !freeChat(m) {
			continue
		}

		models = append(models, ServedModel{
			Name: m.ID, Remaining: -1, Window: m.Limit.Context, Output: m.Limit.Output, Wire: WireChat, Free: true,
			DisplayName: m.Name,
		})

		if m.Limit.Context > 0 || m.Limit.Output > 0 {
			limits[m.ID] = [2]int64{m.Limit.Context, m.Limit.Output}
		}

		if m.Name != "" {
			names[m.ID] = m.Name
		}
	}

	f.mu.Lock()
	f.limits = limits
	f.names = names
	f.mu.Unlock()

	return sortedModels(models), nil
}

// ServedLimits is the window and largest output the latest list read gives a free model; ok is false when it gave
// none, or no list was read yet. A value of 0 is one the list does not give.
func (f *OpenCodeFree) ServedLimits(_ context.Context, model string) (window, output int64, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	l, ok := f.limits[model]

	return l[0], l[1], ok
}

// ServedDisplayName is the full display name the latest list read gives a free model (issue #2021); ok is false when
// it gave none, or no list was read yet.
func (f *OpenCodeFree) ServedDisplayName(_ context.Context, model string) (name string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	name, ok = f.names[model]

	return name, ok && name != ""
}

// freeChat says a model of the list is one the relay serves: a chat model on the chat completions wire, priced 0
// in and out, not deprecated.
func freeChat(m openCodeModel) bool {
	_, chat := m.API[WireChat]

	return m.ID != "" && chat && (m.Type == "" || m.Type == "chat") && m.free() && m.Status != "deprecated"
}
