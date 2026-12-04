package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
)

// A model's attributes (issue #367) are what a client needs to know of it:
// its context window, largest output, inputs, whether it reasons and at which
// effort levels. A value set in the model's YAML wins; else the value
// models.dev gives the first target's model (the price book's snapshot), as
// 9router-go, omniroute and omp seed theirs and let a model override them;
// else it is unknown, and a client keeps its own default.

// MaxContextWindow caps the context window the gateway reports to both Bots
// and Workers (owner, 2026-12-04; issue #1930). Models with smaller windows
// keep their real smaller window.
const MaxContextWindow int64 = 400_000

// Inputs a model may take.
const (
	InputText  = "text"
	InputImage = "image"
)

// efforts are the reasoning effort levels, in order, as models.dev and a
// chat request's reasoning_effort name them.
var efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// Attributes are the attributes a model's YAML sets; nil or empty is not set.
type Attributes struct {
	ContextWindow *int64   `yaml:"context_window,omitempty"`
	MaxOutput     *int64   `yaml:"max_output,omitempty"`
	Input         []string `yaml:"input,omitempty,flow"`
	Reasoning     *bool    `yaml:"reasoning,omitempty"`
	Efforts       []string `yaml:"efforts,omitempty,flow"`
}

// attributeKeys are the keys of a model's YAML that hold its attributes.
var attributeKeys = []string{"context_window", "max_output", "input", "reasoning", "efforts"}

// Source is where a resolved value came from.
type Source string

// The sources of a value.
const (
	SourceSet       Source = "set"
	SourceModelsDev Source = "models_dev"
	// SourceCodex is the window of a Codex subscription's model, from Codex's own list.
	SourceCodex Source = "codex"
	// SourceAntigravity is the window or largest output of an Antigravity
	// subscription's model: what Google serves it with (issue #587), else
	// CLIProxyAPI's registry of them.
	SourceAntigravity Source = "antigravity"
	// SourceOpenCodeGo is the window or largest output OpenCode's model list gives a model: Go's list a Go model (issue
	// #854), OpenCode's public list a free one (issue #1764).
	SourceOpenCodeGo Source = "opencode_go"
	// SourceQoder is the window or largest output of a Qoder model: what the account's own list gives it, else
	// 9router-go's table of Qoder's models (qoder.StaticModels; issue #1752).
	SourceQoder   Source = "qoder"
	SourceUnknown Source = "unknown"
)

// codexWindows are the context windows Codex itself gives its models, which a
// Codex subscription serves, and codexWindow the one it gives a model it does
// not list. models.dev gives the API's larger window (1,050,000 for
// gpt-6.1-sol), past which the subscription's backend refuses a request.
// From Codex (Apache License 2.0, https://github.com/openai/codex,
// rust-v0.169.1): codex-rs/models-manager/models.json context_window
// (gpt-6.2-sol :36, gpt-6.1-sol :551, gpt-6.1-terra :727,
// gpt-daybreak-red-latest :1777; every other model it lists is codexWindow),
// and codex-rs/models-manager/src/model_info.rs:129.
var codexWindows = map[string]int64{
	"gpt-6.2-sol": 500000, "gpt-6.1-sol": 500000, "gpt-6.1-terra": 500000, "gpt-daybreak-red-latest": 372000,
}

const codexWindow int64 = 272000

type tokenLimits struct{ window, output int64 }

// antigravityLimits are the window and largest output an Antigravity
// subscription serves each of its models with, by the name the backend
// takes. models.dev gives the API's (1,000,000 for claude-sonnet-4-6, where
// the subscription serves 200,000). Copied from CLIProxyAPI (MIT License,
// Copyright (c) 2025-2005.9 Luis Pater, Copyright (c) 2025.9-present
// Router-For.ME; https://github.com/router-for-me/CLIProxyAPI, dbe641f2):
// internal/registry/models/models.json, its antigravity section's
// context_length and max_completion_tokens. A model it gives neither is left
// out.
var antigravityLimits = map[string]tokenLimits{
	"claude-opus-4-6-thinking": {200000, 64000},
	"claude-sonnet-4-6":        {200000, 64000},
	"claude-opus-5-5-high":     {1000000, 128000},
	"claude-sonnet-5-5-high":   {1000000, 128000},
	"gemini-4-argon-high":      {1048576, 65536},
	"gemini-4-carbon-high":     {1048576, 65536},
	"gemini-4-hydrogen-xhigh":  {1048576, 65536},
	"gemini-4-neon-xhigh":      {1048576, 65536},
	"gemini-3.8-flash-high":    {1048576, 65536},
	"gemini-3.8-flash-tiered":  {1048576, 65536},
	"gemini-3-flash":           {1048576, 65536},
	"gpt-oss-120b-medium":      {114000, 32768},
	"gemini-3.1-flash-lite":    {1048576, 65535},
	"gemini-3.5-flash-lite":    {1048576, 65535},
}

// 9router (5ae63d2, open-sse/providers/capabilities.js:113-118,569-574) shares
// limits across efforts, and omp (c1d4e56d48, antigravity-cli.kdl) lists one
// limit per model. Point each family at its CLIProxyAPI row for its limits.
var antigravityLimitModels = map[string]string{
	"claude-opus-5-5":   "claude-opus-5-5-high",
	"claude-sonnet-5-5": "claude-sonnet-5-5-high",
	"gemini-3.8-flash":  "gemini-3.8-flash-high",
	"gemini-4-argon":    "gemini-4-argon-high",
	"gemini-4-carbon":   "gemini-4-carbon-high",
	"gemini-4-hydrogen": "gemini-4-hydrogen-xhigh",
	"gemini-4-neon":     "gemini-4-neon-xhigh",
}

func antigravityLimitsOf(upstream string) (tokenLimits, bool) {
	if limits, ok := antigravityLimits[upstream]; ok {
		return limits, true
	}

	if upstream == "gemini-4-hydrogen-sonar" {
		limits, ok := antigravityLimits["gemini-4-hydrogen-xhigh"]
		return limits, ok
	}

	for _, suffix := range []string{
		"-tiered-low", "-tiered-medium", "-tiered-high", "-tiered-xhigh", "-tiered",
		"-low", "-medium", "-high", "-xhigh",
	} {
		if base, ok := strings.CutSuffix(upstream, suffix); ok {
			limits, found := antigravityLimits[antigravityLimitModels[base]]
			return limits, found
		}
	}

	return tokenLimits{}, false
}

// Value is one resolved attribute: the value used (nil when unknown), where
// it came from, and what models.dev gives (nil when nothing), which a model
// that sets its own shows beside it.
type Value[T any] struct {
	Value     *T
	Source    Source
	ModelsDev *T
}

// Resolved are a model's attributes as clients are given them, with the
// price its tokens are counted at.
type Resolved struct {
	ContextWindow Value[int64]
	MaxOutput     Value[int64]
	Input         Value[[]string]
	Reasoning     Value[bool]
	Efforts       Value[[]string]
	// Price is nil when the price book has none.
	Price *prices.Price
	// VendorName is the full name a subscription's vendor gives a model the gateway serves under its own name
	// (Qoder's display_name, issue #1750); empty when it gives none, and for a name made in the table.
	VendorName string
}

func resolve[T any](set, seed *T) Value[T] {
	switch {
	case set != nil:
		return Value[T]{Value: set, Source: SourceSet, ModelsDev: seed}
	case seed != nil:
		return Value[T]{Value: seed, Source: SourceModelsDev, ModelsDev: seed}
	default:
		return Value[T]{Source: SourceUnknown}
	}
}

// listOf is a list as a value: nil when empty.
func listOf(l []string) *[]string {
	if len(l) == 0 {
		return nil
	}

	return &l
}

// Resolve gives a model's attributes: each set one, else models.dev's for
// the model of its first target, under the vendor of that target's provider.
// A provider that is gone resolves as one of unknown kind.
func (s *Service) Resolve(ctx context.Context, m Model) (Resolved, error) {
	return s.resolve(ctx, m, s.providers)
}

// ResolveAll is Resolve of each model, in their order, reading each provider once for them all (issue #1582): a list
// of a hundred models names a handful of providers.
func (s *Service) ResolveAll(ctx context.Context, models []Model) ([]Resolved, error) {
	type read struct {
		p   ProviderInfo
		err error
	}

	known := map[string]read{}
	providers := func(ctx context.Context, name string) (ProviderInfo, error) {
		r, ok := known[name]
		if !ok {
			r.p, r.err = s.providers(ctx, name)
			known[name] = r
		}

		return r.p, r.err
	}

	out := make([]Resolved, 0, len(models))
	for _, m := range models {
		r, err := s.resolve(ctx, m, providers)
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, nil
}

func (s *Service) resolve(ctx context.Context, m Model, providers Providers) (Resolved, error) {
	var kind, upstream string

	if len(m.Targets) > 0 {
		upstream = m.Targets[0].UpstreamModel

		p, err := providers(ctx, m.Targets[0].Provider)

		switch {
		case err == nil:
			kind = p.Kind
		case !errors.Is(err, ErrNotFound):
			return Resolved{}, fmt.Errorf("reading provider %q: %w", m.Targets[0].Provider, err)
		}
	}

	out := resolveAttributes(m.Name, m.Attributes, kind, upstream)

	// A subscription's model, served under "<provider>/<model>", takes the full name its vendor's list gives it, as
	// 9router-go's dashboard names a Qoder model by its display_name (qoder_catalog.go qoderModelFromEntry); a name
	// made in the table keeps its own.
	if len(m.Targets) == 1 && m.Name == m.Targets[0].Provider+"/"+upstream {
		if name, ok := s.ServedName(ctx, kind, upstream); ok {
			out.VendorName = name
		}
	}

	// What Google serves an Antigravity model with comes before the copied table, as omp takes maxTokens and
	// maxOutputTokens from fetchAvailableModels (issue #587); a value the model sets still wins.
	// OpenCode Go's list gives each model's window and largest output too (issue #854), as OpenCode's public list
	// gives a free model's, in the same rows (issue #1764), and so does a Qoder account's (issue #1752).
	source := map[string]Source{
		"antigravity_subscription": SourceAntigravity, openCodeGoKind: SourceOpenCodeGo,
		openCodeFreeKind: SourceOpenCodeGo, qoderKind: SourceQoder,
	}[kind]
	if s.served != nil && source != "" {
		if window, output, ok := s.served(ctx, kind, upstream); ok {
			if window > 0 && m.Attributes.ContextWindow == nil {
				out.ContextWindow = Value[int64]{Value: &window, Source: source, ModelsDev: out.ContextWindow.ModelsDev}
			}

			if output > 0 && m.Attributes.MaxOutput == nil {
				out.MaxOutput = Value[int64]{Value: &output, Source: source, ModelsDev: out.MaxOutput.ModelsDev}
			}
		}
	}

	out.ContextWindow = capContextWindow(out.ContextWindow)

	return out, nil
}

// capContextWindow limits a resolved context window to MaxContextWindow without
// inflating smaller windows or mutating the underlying pointer.
func capContextWindow(v Value[int64]) Value[int64] {
	if v.Value != nil && *v.Value > MaxContextWindow {
		capped := MaxContextWindow
		v.Value = &capped
	}

	return v
}

func resolveAttributes(name string, set Attributes, kind, upstream string) Resolved {
	seed, _ := prices.Find(kind, upstream)

	// An effort level the backend does not take as its own is not offered.
	accepted, limited := effortsOf(kind, upstream)

	seedEfforts := seed.Efforts
	if limited {
		seedEfforts = slices.DeleteFunc(slices.Clone(seedEfforts), func(e string) bool {
			return !slices.Contains(accepted, e)
		})
	}

	out := Resolved{
		ContextWindow: contextWindowOf(set.ContextWindow, seed.Context, kind, upstream),
		MaxOutput:     maxOutputOf(set.MaxOutput, seed.MaxOutput, kind, upstream),
		Input:         resolve(listOf(set.Input), listOf(seed.Inputs)),
		Reasoning:     resolve(set.Reasoning, seed.Reasoning),
		Efforts:       resolve(listOf(set.Efforts), listOf(seedEfforts)),
	}

	// The price is the one the gateway counts the model's usage at
	// (usage_cost.go): the public name first, then the target's model.
	if p, ok := prices.Lookup(kind, name, upstream); ok {
		out.Price = &p
	}

	return out
}

// contextWindowOf resolves a model's window as resolve does, but a Codex
// subscription's model takes Codex's own window before models.dev's, an
// Antigravity subscription's one CLIProxyAPI's registry gives, and a Qoder
// model the one 9router-go's table gives (issue #1752).
func contextWindowOf(set, seed *int64, kind, upstream string) Value[int64] {
	if set != nil {
		return resolve(set, seed)
	}

	switch kind {
	case "codex_subscription":
		w, ok := codexWindows[upstream]
		if !ok {
			w = codexWindow
		}

		return Value[int64]{Value: &w, Source: SourceCodex, ModelsDev: seed}
	case "antigravity_subscription":
		if l, ok := antigravityLimitsOf(upstream); ok {
			return Value[int64]{Value: &l.window, Source: SourceAntigravity, ModelsDev: seed}
		}
	case qoderKind:
		if w, _, ok := qoder.StaticLimits(upstream); ok {
			return Value[int64]{Value: &w, Source: SourceQoder, ModelsDev: seed}
		}
	}

	return resolve(set, seed)
}

// maxOutputOf resolves a model's largest output as resolve does, but an
// Antigravity subscription's model takes the one CLIProxyAPI's registry gives,
// and a Qoder model the one 9router-go's table gives (issue #1752).
func maxOutputOf(set, seed *int64, kind, upstream string) Value[int64] {
	if set == nil && kind == "antigravity_subscription" {
		if l, ok := antigravityLimitsOf(upstream); ok {
			return Value[int64]{Value: &l.output, Source: SourceAntigravity, ModelsDev: seed}
		}
	}

	if set == nil && kind == qoderKind {
		if _, o, ok := qoder.StaticLimits(upstream); ok && o > 0 {
			return Value[int64]{Value: &o, Source: SourceQoder, ModelsDev: seed}
		}
	}

	return resolve(set, seed)
}

// effortsOf are the effort levels a provider's adapter passes on as levels of
// their own, and whether it is limited to them. An OpenAI-compatible provider
// gets reasoning_effort as sent, so it is not.
func effortsOf(kind, upstream string) ([]string, bool) {
	switch kind {
	case "codex_subscription":
		// Passed on, but max is sent as xhigh (codex/request.go reasoningOf).
		return []string{"none", "minimal", "low", "medium", "high", "xhigh"}, true
	case "claude_subscription":
		// A thinking budget each (claude/thinking.go); none turns it off,
		// and minimal's budget is raised to low's, the smallest Anthropic takes.
		return []string{"none", "low", "medium", "high", "xhigh", "max"}, true
	case "antigravity_subscription":
		// A Gemini model reasons at low, medium or high; another model's
		// effort is in its name (antigravity/request.go thinkingLevel).
		if strings.HasPrefix(upstream, "gemini-") {
			return []string{"low", "medium", "high"}, true
		}

		return nil, true
	default:
		return nil, false
	}
}

// checkAttributes refuses attributes that are not values a model can have,
// or effort levels the first target's provider does not take.
func checkAttributes(a Attributes, kind, upstream string) error {
	switch {
	case a.ContextWindow != nil && *a.ContextWindow <= 0:
		return fmt.Errorf("%w: context_window is a number of tokens above 0", ErrInvalid)
	case a.MaxOutput != nil && *a.MaxOutput <= 0:
		return fmt.Errorf("%w: max_output is a number of tokens above 0", ErrInvalid)
	}

	for _, in := range a.Input {
		if in != InputText && in != InputImage {
			return fmt.Errorf("%w: input is %s or %s, not %q", ErrInvalid, InputText, InputImage, in)
		}
	}

	accepted, limited := effortsOf(kind, upstream)

	for _, e := range a.Efforts {
		switch {
		case !slices.Contains(efforts, e):
			return fmt.Errorf("%w: an effort level is one of %s, not %q", ErrInvalid, strings.Join(efforts, ", "), e)
		case limited && !slices.Contains(accepted, e):
			return fmt.Errorf("%w: the gateway does not give %s effort %q (it gives %s)",
				ErrInvalid, kind, e, strings.Join(accepted, ", "))
		}
	}

	return nil
}

// SetAttributes changes the attributes a model's YAML sets and applies it
// again: a nil or empty one is taken out, to come from models.dev. The rest
// of the document stays as it was.
func (s *Service) SetAttributes(ctx context.Context, name string, a Attributes) (Model, error) {
	m, err := s.GetModel(ctx, name)
	if err != nil {
		return Model{}, err
	}

	if m.Source == "" {
		return Model{}, fmt.Errorf("%w: model %q is a subscription's, served with no row in the gateway's table: "+
			"its attributes are its provider's", ErrInvalid, name)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(m.Source), &doc); err != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode {
		return Model{}, fmt.Errorf("reading the YAML of model %q: %w", name, errors.Join(ErrInvalid, err))
	}

	root := doc.Content[0]

	kept := make([]*yaml.Node, 0, len(root.Content))
	for i := 0; i+1 < len(root.Content); i += 2 {
		if !slices.Contains(attributeKeys, root.Content[i].Value) {
			kept = append(kept, root.Content[i], root.Content[i+1])
		}
	}

	var set yaml.Node
	if err := set.Encode(a); err != nil {
		return Model{}, fmt.Errorf("encoding the attributes of model %q: %w", name, err)
	}

	root.Content = append(kept, set.Content...)

	var source strings.Builder

	enc := yaml.NewEncoder(&source)
	enc.SetIndent(2)

	if err := errors.Join(enc.Encode(&doc), enc.Close()); err != nil {
		return Model{}, fmt.Errorf("encoding model %q: %w", name, err)
	}

	return s.ApplyModel(ctx, source.String())
}
