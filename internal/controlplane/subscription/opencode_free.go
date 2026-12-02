package subscription

import (
	"context"
	"net/http"
	"slices"
	"strings"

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
}

// NewOpenCodeFree returns the reader of OpenCode's free models; base is OpenCode's origin, empty for opencode.ai.
func NewOpenCodeFree(base string) *OpenCodeFree {
	if base == "" {
		base = openCodeGoBase
	}

	return &OpenCodeFree{base: strings.TrimRight(base, "/"), client: &http.Client{Timeout: limitsTimeout}}
}

// Models is every free chat model OpenCode's public list names, by name.
func (f *OpenCodeFree) Models(ctx context.Context) ([]string, error) {
	var answer struct {
		Data []openCodeModel `json:"data"`
	}

	// No key: the list is public. The gateway names itself, as it does to Go and Zen (owner, 2026-11-20).
	header := http.Header{}
	header.Set("User-Agent", "hypomnema/"+platform.Version)

	if err := getModels(ctx, f.client, f.base+"/zen/v1/models", header, &answer); err != nil {
		return nil, err
	}

	var names []string

	for _, m := range answer.Data {
		if freeChat(m) {
			names = append(names, m.ID)
		}
	}

	slices.Sort(names)

	return slices.Compact(names), nil
}

// freeChat says a model of the list is one the relay serves: a chat model on the chat completions wire, priced 0
// in and out, not deprecated.
func freeChat(m openCodeModel) bool {
	_, chat := m.API[WireChat]

	return m.ID != "" && chat && (m.Type == "" || m.Type == "chat") && m.free() && m.Status != "deprecated"
}
