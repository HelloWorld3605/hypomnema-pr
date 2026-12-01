package listening

import (
	"slices"
	"time"
)

// What a source covered, as the answer says it: read with items, read and empty, read in part, or not read. Only a
// clean zero says nobody talked: a source that failed is "not read", with its cause, never a zero (last30days
// references/synthesis.md and lib/schema.py:505-554; last30days-cn SKILL.md §5: "⚠️ 0" only when the search worked;
// trend-opportunity-radar sampling-contract.md: a zero is evidence about the query, a block is not a zero).
const (
	StateOK        = "ok"
	StatePartial   = "partial"
	StateNoResults = "no_results"
	StateNotRead   = "not_read"
	// StateOff: the owner switched the source off while the search ran; no read of it started after, and nothing of
	// it is answered (issue #1290, review round 1).
	StateOff = "off"
)

// Coverage is one source's line of the answer.
type Coverage struct {
	Source string `json:"source"`
	// State is StateOK, StatePartial, StateNoResults or StateNotRead.
	State string `json:"state"`
	// Items are those read in the window, before duplicates are removed.
	Items   int   `json:"items"`
	Dropped Drops `json:"dropped"`
	// Unverified counts what a model said it found that its links did not bear out (Answer.Unverified).
	Unverified int `json:"unverified,omitempty"`
	// Code is why a stream was not read, or read only in part, the most actionable of them (last30days
	// FAILURE_SPECIFICITY); empty when every stream was read. A stream that only search cards served after an earlier
	// backend failed was read in part, with that failure's code (Stream.Code, issue #1611).
	Code Code `json:"code,omitempty"`
	// Fix is the one step that fixes Code, the same words the Social listening page shows (Fix).
	Fix     string   `json:"fix,omitempty"`
	Streams []Stream `json:"streams"`
}

// Drops counts rejected candidates before deduplication, one reason per candidate.
type Drops struct {
	MissingDate   int `json:"missing_date"`
	OutsideWindow int `json:"outside_window"`
	OffTopic      int `json:"off_topic"`
}

func (d *Drops) add(other Drops) {
	d.MissingDate += other.MissingDate
	d.OutsideWindow += other.OutsideWindow
	d.OffTopic += other.OffTopic
}

// Stream is one subquery's reading of the source: the backend that served, or why none did, and each tried.
type Stream struct {
	Subquery string `json:"subquery"`
	ServedBy string `json:"served_by,omitempty"`
	Items    int    `json:"items"`
	// Unverified counts the stream's unverified items (Answer.Unverified).
	Unverified int `json:"unverified,omitempty"`
	// Code is no_results for a clean zero, a failure's code when nothing read it, empty when it was served in full,
	// and the failure's code beside its items when it was served in part (Result.Failed), or when only search cards
	// served it after an earlier backend failed (cardsOnly, issue #1611).
	Code    Code      `json:"code,omitempty"`
	Tried   []Attempt `json:"tried"`
	dropped Drops
	// cards: Code is an earlier backend's failure before search cards served (cardsOnly), not the serving backend's.
	cards bool
}

// read says the stream was read: served, or read and empty.
func (s Stream) read() bool { return s.Code == "" || s.Code == CodeNoResults }

// settle sets the source's state from its streams: ok when every stream was read and some found items, no_results
// when every stream was read and none did, not_read when none was read, partial otherwise (last30days add_items and
// record_failure, lib/schema.py:383-554, which keep a failure beside items as "partial"). A stream served in part has
// a code, its own failure beside its items or the earlier failure before only search cards served it (cardsOnly,
// issue #1611), so it is not read in full and the source is partial.
func (c Coverage) settle() Coverage {
	var failed []Code

	read := 0

	for _, s := range c.Streams {
		c.Items += s.Items
		c.Unverified += s.Unverified
		c.Dropped.add(s.dropped)

		if s.read() {
			read++
		} else {
			failed = append(failed, s.Code)
		}
	}

	switch {
	case len(failed) == 0 && c.Items > 0:
		c.State = StateOK
	case len(failed) == 0:
		c.State = StateNoResults
	case read == 0 && c.Items == 0:
		c.State = StateNotRead
	default:
		c.State = StatePartial
	}

	if len(failed) > 0 {
		c.Code = slices.MinFunc(failed, func(a, b Code) int { return specificity(a) - specificity(b) })
		c.Fix = Fix(c.Source, c.Code, c.until())

		if c.Source == SourceTikTok && c.Code == CodeRefused {
			if _, routes, until, _ := tiktokRefusal(c.Streams); len(routes) > 0 {
				var tried []Attempt
				for _, st := range c.Streams {
					tried = append(tried, st.Tried...)
				}

				c.Fix = tiktokRouteFix(routes, restWhen(until, " after its rest"), otherBackends(tried, routes))
			}
		}
	}

	return c
}

// until is when the first attempt that failed with the source's code may be asked again, the one that served a stream
// in part beside that failure included (servedInPart, issue #1603); zero when none says.
func (c Coverage) until() time.Time {
	for _, s := range c.Streams {
		for i, a := range s.Tried {
			if a.Result != string(c.Code) && !servedInPart(s, i, c.Code) || a.Until == "" {
				continue
			}

			if t, err := time.Parse(time.RFC3339, a.Until); err == nil {
				return t
			}
		}
	}

	return time.Time{}
}
