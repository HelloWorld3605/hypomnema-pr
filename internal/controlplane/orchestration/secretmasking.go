package orchestration

import (
	"encoding/json"
	"regexp"
	"slices"
)

// What a worker reports holds what its tools printed, and so may hold a value it read from the vault (issue
// #1785). Each report's content is masked here, in its write, after the report's receipt hash was taken from it as
// the node sent it: a report sent again gets its receipt whatever was registered meanwhile, and the report's kind,
// ids and keys are never masked, as only content is (review round 1 of PR #1789).

// nodeCut is the note a node puts where it cut a long text or input string (node/transcript's cut): the text before
// it may end in a piece of a value.
var nodeCut = regexp.MustCompile(`\n… \[\d+ more bytes not kept\]$`)

// maskCut masks a text a node may have cut.
func (s *Service) maskCut(text string) string {
	if loc := nodeCut.FindStringIndex(text); loc != nil {
		return s.mask.Head(text[:loc[0]]) + text[loc[0]:]
	}

	return s.mask.String(text)
}

// maskItem masks a transcript item's text and the strings of its tool input.
func (s *Service) maskItem(it Item) Item {
	if s.mask.Len() == 0 {
		return it
	}

	it.Text = s.maskCut(it.Text)

	if len(it.Input) > 0 {
		var input any
		if json.Unmarshal(it.Input, &input) == nil {
			if raw, err := json.Marshal(s.maskCutStrings(input)); err == nil {
				it.Input = raw
			}
		} else {
			it.Input = s.mask.JSON(it.Input)
		}
	}

	return it
}

func (s *Service) maskCutStrings(v any) any {
	switch t := v.(type) {
	case string:
		return s.maskCut(t)
	case []any:
		for i := range t {
			t[i] = s.maskCutStrings(t[i])
		}

		return t
	case map[string]any:
		for k, e := range t {
			t[k] = s.maskCutStrings(e)
		}

		return t
	default:
		return v
	}
}

// maskAsk masks a question's words and options.
func (s *Service) maskAsk(a Ask) Ask {
	if s.mask.Len() == 0 {
		return a
	}

	a.Header, a.Text, a.Options = s.mask.String(a.Header), s.mask.String(a.Text), s.maskOptions(a.Options)

	more := slices.Clone(a.More)
	for i, p := range more {
		more[i] = Part{Header: s.mask.String(p.Header), Text: s.mask.String(p.Text), Options: s.maskOptions(p.Options)}
	}

	a.More = more

	return a
}

func (s *Service) maskOptions(options []Option) []Option {
	out := slices.Clone(options)
	for i, o := range out {
		out[i] = Option{Label: s.mask.String(o.Label), Description: s.mask.String(o.Description), AllowsText: o.AllowsText}
	}

	return out
}

// maskResult masks a worker's result: its summary, what its evidence points at and why it exited.
func (s *Service) maskResult(r Result) Result {
	if s.mask.Len() == 0 {
		return r
	}

	r.Summary = s.mask.String(r.Summary)
	r.Exit.Reason = s.mask.String(r.Exit.Reason)

	evidence := slices.Clone(r.Evidence)
	for i, e := range evidence {
		evidence[i] = Evidence{Kind: e.Kind, Ref: s.mask.String(e.Ref)}
	}

	r.Evidence = evidence

	return r
}
