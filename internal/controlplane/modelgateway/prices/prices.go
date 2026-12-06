// Package prices is the gateway's price book (issue #304): what a model's
// tokens cost at its vendor's API, generated from models.dev by ./gen and
// embedded, as Coder embeds its own (coderd/aibridge/prices). The cost of a
// request is reckoned from it as 9router-go and Coder reckon theirs
// (internal/pricing/cost.go, aibridgedserver/cost.go). For a subscription it
// is what the same tokens would cost at the API, not what the plan costs.
//
// The book also keeps what models.dev says of each model a client needs to
// know (issue #367): its context window, largest output, inputs, whether it
// reasons and its effort levels, which the gateway gives a model that does
// not set its own (Find).
package prices

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

//go:embed prices.json
var book []byte

// Price is a model's price in micro-dollars per million tokens. A cache price
// the vendor does not give is nil.
type Price struct {
	Vendor     string `json:"vendor"`
	Model      string `json:"model"`
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cache_read"`
	CacheWrite *int64 `json:"cache_write"`
}

// Model is what the book holds of a model: its price, and what models.dev
// says of it. A value models.dev does not give is nil or empty.
type Model struct {
	Price

	Name      string `json:"name,omitempty"`
	Context   *int64 `json:"context"`
	MaxOutput *int64 `json:"max_output"`
	// Inputs are the inputs it takes of text and image.
	Inputs    []string `json:"inputs"`
	Reasoning *bool    `json:"reasoning"`
	// Efforts are its reasoning effort levels, as models.dev names them.
	Efforts []string `json:"efforts"`
}

// priced reports whether models.dev gives the model a price.
func (m Model) priced() bool { return m.Input != nil && m.Output != nil }

// Tokens are a request's counts. Input includes what was read from and
// written to the cache, as the gateway records it. CacheWrite1h is the part of
// CacheWrite written for an hour (issue #448), as Anthropic reports it.
type Tokens struct {
	Input, CacheRead, CacheWrite, CacheWrite1h, Output int64
}

var (
	once    sync.Once
	byModel map[string]map[string]Model // vendor → model
	errLoad error
)

func load() {
	var all []Model
	if errLoad = json.Unmarshal(book, &all); errLoad != nil {
		errLoad = fmt.Errorf("reading the price book: %w", errLoad)

		return
	}

	byModel = map[string]map[string]Model{}
	for _, p := range all {
		if byModel[p.Vendor] == nil {
			byModel[p.Vendor] = map[string]Model{}
		}

		byModel[p.Vendor][p.Model] = p
	}

}

// vendorsOf are the vendors to look a model up under, in order: the
// provider's own, then the model's maker read from its name, for a provider
// that serves several makers' models (Antigravity, an API provider).
func vendorsOf(kind, model string) []string {
	var out []string

	switch kind {
	case "claude_subscription":
		out = append(out, "anthropic")
	case "codex_subscription":
		out = append(out, "openai")
	case "opencode_go":
		out = append(out, "opencode-go")
	}

	lower := strings.ToLower(model)

	switch {
	case strings.Contains(lower, "claude"):
		out = append(out, "anthropic")
	case strings.Contains(lower, "gemini"):
		out = append(out, "google")
	case strings.HasPrefix(lower, "gpt") || strings.HasPrefix(lower, "o1") ||
		strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "o4"):
		out = append(out, "openai")
	}

	return out
}

// Lookup finds the price of the first of models priced under the provider's
// vendors: the model asked for first, then the provider's own model, as
// Coder looks a price up (GetAIModelPriceForProvider).
func Lookup(kind string, models ...string) (Price, bool) {
	m, ok := find(kind, Model.priced, models)
	if !ok && kind == "antigravity_subscription" {
		for _, model := range models {
			if base, isEffort := antigravityEffortBase(model); isEffort {
				if m, ok = find(kind, Model.priced, []string{base}); ok {
					return m.Price, true
				}
			}
		}
	}

	return m.Price, ok
}

// antigravityBases are the Antigravity models whose effort names take the
// base model's price when the book has none for the name itself (issue
// #1502, after #972's Gemini 3.8 Flash efforts). 9router prices Opus 5.5's
// efforts and Gemini 4's names alike (open-sse/providers/pricing.js:54-56,
// 356-357), 9router-go Argon's and Hydrogen's efforts at their base's
// (internal/pricing/tables.go:91-99); the price is our book's base row.
var antigravityBases = []string{
	"gemini-3.8-flash", "gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon",
	"claude-opus-5-5", "claude-sonnet-5-5",
}

// antigravityEfforts are the effort suffixes an Antigravity name may carry,
// alone or after "tiered-".
var antigravityEfforts = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true}

// antigravityEffortBase gives the base model of an Antigravity effort name:
// a base followed by -<effort>, -tiered or -tiered-<effort>. Any other name
// has none, so an unknown model stays without a price.
func antigravityEffortBase(model string) (string, bool) {
	for _, base := range antigravityBases {
		suffix, ok := strings.CutPrefix(model, base+"-")
		if !ok {
			continue
		}

		if suffix == "tiered" || antigravityEfforts[suffix] {
			return base, true
		}

		if effort, ok := strings.CutPrefix(suffix, "tiered-"); ok && antigravityEfforts[effort] {
			return base, true
		}
	}

	return "", false
}

// AntigravityVariant splits an Antigravity effort variant, such as gemini-4-neon-high or
// antigravity-subscription/gemini-4-neon-high, into its base model and its effort level (issues #2155, #2174).
// It matches only when kind is "antigravity_subscription" and the upstream model id (with any provider/ prefix
// stripped) ends with -low, -medium, -high or -xhigh (9router-go internal/acp/agy/models.go:24-26), so a model
// whose name merely contains a level elsewhere, or belongs to another provider kind, is not a variant.
func AntigravityVariant(kind, model string) (base, effort string, ok bool) {
	if kind != "antigravity_subscription" {
		return "", "", false
	}

	if _, after, hasPrefix := strings.Cut(model, "/"); hasPrefix {
		model = after
	}

	for _, level := range []string{"low", "medium", "high", "xhigh"} {
		if b, found := strings.CutSuffix(model, "-"+level); found && b != "" {
			b = strings.TrimSuffix(b, "-tiered")
			if b != "" {
				return b, level, true
			}
		}
	}

	return "", "", false
}

// Find returns the first model's metadata under the provider's vendors.
// OpenCode Go's rows are for pricing; its model list supplies live metadata.
func Find(kind string, models ...string) (Model, bool) {
	return find(kind, func(m Model) bool { return m.Vendor != "opencode-go" }, models)
}

// Efforts returns the reasoning effort levels models.dev gives a model under the provider's vendors, OpenCode Go's
// rows included (issue #2155): a role routing entry's effort is checked against them, as oh-my-opencode checks a
// rung's reasoning against the model's metadata (packages/model-core/src/model-settings-compatibility.ts:71-104,
// 72bd9757). ok is false when models.dev gives the model none.
func Efforts(kind, model string) ([]string, bool) {
	if kind == "opencode_free" {
		kind = "opencode_go"
	}

	m, ok := find(kind, func(m Model) bool { return len(m.Efforts) > 0 }, []string{model})

	return m.Efforts, ok
}

// DisplayName returns the full display name models.dev gives a model under the provider's vendors (issue #2021).
// OpenCode Free shares OpenCode Go's catalog entries when its live list has not been read yet.
func DisplayName(kind string, models ...string) (string, bool) {
	if kind == "opencode_free" {
		kind = "opencode_go"
	}

	m, ok := find(kind, func(m Model) bool { return m.Name != "" }, models)

	return m.Name, ok
}

func find(kind string, keep func(Model) bool, models []string) (Model, bool) {
	once.Do(load)

	if errLoad != nil {
		return Model{}, false
	}

	for _, model := range models {
		if model == "" {
			continue
		}

		for _, vendor := range vendorsOf(kind, model) {
			if m, ok := byModel[vendor][model]; ok && keep(m) {
				return m, true
			}
		}
	}

	return Model{}, false
}

// Cost is what tokens cost at a price, in micro-dollars: the input not read
// from or written to the cache at the input price, the cache's at its own (the
// input price when the vendor gives none), and the output, reasoning
// included, at the output price.
//
// A write for an hour costs twice the input at Anthropic, the rest of the
// writes the book's cache_write, its five-minute rate (issue #448). models.dev
// has no one-hour rate; the multiplier is Anthropic's, as LiteLLM's catalog
// has it (cache_creation_input_token_cost_above_1hr), and the writes are
// split as LiteLLM splits them (calculate_cache_writing_cost). Other vendors
// report no one-hour part and price every write at cache_write.
func Cost(p Price, t Tokens) int64 {
	input, output := val(p.Input), val(p.Output)
	read, write := input, input

	if p.CacheRead != nil {
		read = *p.CacheRead
	}

	if p.CacheWrite != nil {
		write = *p.CacheWrite
	}

	written := t.CacheWrite * write

	if p.Vendor == "anthropic" && t.CacheWrite1h > 0 {
		written = max(t.CacheWrite-t.CacheWrite1h, 0)*write + t.CacheWrite1h*2*input
	}

	uncached := max(t.Input-t.CacheRead-t.CacheWrite, 0)
	total := uncached*input + t.CacheRead*read + written + t.Output*output

	// Prices are a million tokens'; round to the nearest micro-dollar.
	return (total + 500_000) / 1_000_000
}

func val(v *int64) int64 {
	if v == nil {
		return 0
	}

	return *v
}
