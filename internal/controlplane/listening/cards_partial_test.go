package listening_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1611: a stream that only search cards serve, after an earlier backend of it failed, is partial with that
// failure's code, so a Bot does not read the source's own posts as read. A setup never done (no account ever signed
// in, an optional API key missing), a clean zero, no earlier backend, or one item that is not a card change nothing.

// card is a search's card of a post: only its title and snippet were read.
func card(id, title string, daysAgo int) listening.Item {
	it := post(id, title, daysAgo)
	it.Evidence = listening.EvidenceSearchCard

	return it
}

// copied is an archive's copy of a post.
func copied(id, title string, daysAgo int) listening.Item {
	it := post(id, title, daysAgo)
	it.Evidence = listening.EvidenceArchiveRecord

	return it
}

// routed is a backend that answers each subquery as answer says.
func routed(name, host string, answer func(query string) (listening.Result, error)) listening.Backend {
	return listening.Backend{Name: name, Host: host, Search: func(_ context.Context, r listening.Request) (
		listening.Result, error,
	) {
		return answer(r.Query)
	}}
}

// cardForum is a made-up source: its own JSON first, then the web search's cards of its posts.
func cardForum(first listening.Backend, cards ...listening.Item) listening.Platform {
	return listening.Platform{Name: "forum", Backends: []listening.Backend{
		first, (&backend{items: cards}).spec("site_search", "web"),
	}}
}

func TestCardsAfterAnEarlierFailureArePartial(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		code listening.Code
	}{
		{"refused", listening.Fail(listening.CodeRefused, "HTTP 403"), listening.CodeRefused},
		{"rate limited", listening.Fail(listening.CodeRateLimited, "HTTP 429"), listening.CodeRateLimited},
		{"limit reached", listening.Fail(listening.CodeLimitReached, "HTTP 402"), listening.CodeLimitReached},
		{"expired session", listening.Fail(listening.CodeNeedLogin, "its session ended"), listening.CodeNeedLogin},
		{"timeout", context.DeadlineExceeded, listening.CodeTimeout},
		{"broken answer", errors.New("not its JSON"), listening.CodeBroken},
		{"missing program", listening.Fail(listening.CodeNeedSetup, "a program is missing"), listening.CodeNeedSetup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newClock()
			s := service(c, cardForum((&backend{err: tc.err}).spec("json", "forum.example"),
				card("c1", "VETC thu phí sai", 1), card("c2", "VETC trừ tiền", 2)))

			a, err := s.Search(t.Context(), plan([]string{"forum"}, "VETC"), listening.Caller{})
			require.NoError(t, err)

			cov := coverageOf(t, a, "forum")
			assert.Equal(t, listening.StatePartial, cov.State)
			assert.Equal(t, tc.code, cov.Code)
			assert.Equal(t, 2, cov.Items, "the cards are kept")
			require.Len(t, cov.Streams, 1)
			assert.Equal(t, "site_search", cov.Streams[0].ServedBy)
			assert.Equal(t, tc.code, cov.Streams[0].Code)
			require.Len(t, cov.Streams[0].Tried, 2, "every attempt is listed")
			assert.Equal(t, string(tc.code), cov.Streams[0].Tried[0].Result)
			assert.Equal(t, "ok", cov.Streams[0].Tried[1].Result)

			var until time.Time
			if u := cov.Streams[0].Tried[0].Until; u != "" {
				until, err = time.Parse(time.RFC3339, u)
				require.NoError(t, err)
			}

			assert.Equal(t, listening.Fix("forum", tc.code, until), cov.Fix)
			require.NotEmpty(t, cov.Fix)
			assert.Len(t, a.Items, 2, "no item is dropped for its label")
		})
	}
}

// A failure beside no items (Result.Failed) and a skip for a rest from an earlier search count as failures too.
func TestCardsAfterAPartOrARestArePartial(t *testing.T) {
	t.Parallel()

	t.Run("failed beside no items", func(t *testing.T) {
		t.Parallel()

		first := routed("json", "forum.example", func(string) (listening.Result, error) {
			return listening.Result{Failed: listening.Fail(listening.CodeRefused, "the next page refused")}, nil
		})
		s := service(newClock(), cardForum(first, card("c1", "VETC thu phí sai", 1)))

		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, listening.StatePartial, cov.State)
		assert.Equal(t, listening.CodeRefused, cov.Code)
	})

	t.Run("resting from an earlier search", func(t *testing.T) {
		t.Parallel()

		c := newClock()
		first := &backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}
		s := service(c, cardForum(first.spec("json", "forum.example"), card("c1", "VETC thu phí sai", 1)))

		search(t, s, "forum")
		c.Advance(time.Hour)

		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, 1, first.Calls(), "the refused backend rests")
		require.Len(t, cov.Streams[0].Tried, 2)
		assert.True(t, cov.Streams[0].Tried[0].Skipped)
		assert.Equal(t, listening.StatePartial, cov.State)
		assert.Equal(t, listening.CodeRefused, cov.Code)
		assert.Contains(t, cov.Fix, "asked again at "+start.Add(listening.RefusedRest).Format("15:04 UTC"))
	})
}

func TestCardsStayAsReadWithoutAnEarlierFailure(t *testing.T) {
	t.Parallel()

	cards := []listening.Item{card("c1", "VETC thu phí sai", 1), card("c2", "VETC trừ tiền", 2)}

	t.Run("an earlier backend read nothing", func(t *testing.T) {
		t.Parallel()

		s := service(newClock(), cardForum((&backend{}).spec("json", "forum.example"), cards...))
		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Empty(t, cov.Code)
		assert.Equal(t, string(listening.CodeNoResults), cov.Streams[0].Tried[0].Result)
	})

	t.Run("its optional API key is missing", func(t *testing.T) {
		t.Parallel()

		keyed := (&backend{err: listening.Fail(listening.CodeRefused, "never asked")}).spec("api", "api.example")
		keyed.Key = &listening.APIKey{Secret: "listening-forum"}
		s := service(newClock(), cardForum(keyed, cards...))

		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Empty(t, cov.Code)
		require.Len(t, cov.Streams[0].Tried, 1, "a backend without its key is not asked")
	})

	t.Run("the cards come first", func(t *testing.T) {
		t.Parallel()

		refused := &backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}
		s := service(newClock(), listening.Platform{Name: "forum", Backends: []listening.Backend{
			(&backend{items: cards}).spec("site_search", "web"), refused.spec("json", "forum.example"),
		}})

		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Zero(t, refused.Calls())
	})

	t.Run("pinned to the cards", func(t *testing.T) {
		t.Parallel()

		refused := &backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}
		s := service(newClock(), cardForum(refused.spec("json", "forum.example"), cards...))
		p := plan([]string{"forum"}, "VETC")
		p.Backends = map[string]string{"forum": "site_search"}

		a, err := s.Search(t.Context(), p, listening.Caller{})
		require.NoError(t, err)

		cov := coverageOf(t, a, "forum")
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Zero(t, refused.Calls())
	})

	t.Run("the owner's order puts the cards first", func(t *testing.T) {
		t.Parallel()

		refused := &backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}
		s := kept(t, newClock(), nil, cardForum(refused.spec("json", "forum.example"), cards...))
		require.NoError(t, s.SetOrder(t.Context(), "forum", []string{"site_search", "json"}))

		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Zero(t, refused.Calls())
	})

	t.Run("one item is an archive copy", func(t *testing.T) {
		t.Parallel()

		s := service(newClock(), cardForum((&backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}).spec(
			"json", "forum.example"), append([]listening.Item{copied("a1", "VETC hoàn tiền", 3)}, cards...)...))

		cov := coverageOf(t, search(t, s, "forum"), "forum")
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Empty(t, cov.Code)
	})
}

// Only the items in the window serve: a copy dated outside it leaves the cards alone.
func TestCardsAreCountedAfterTheWindow(t *testing.T) {
	t.Parallel()

	s := service(newClock(), cardForum((&backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}).spec(
		"json", "forum.example"), card("c1", "VETC thu phí sai", 1), copied("old", "VETC năm ngoái", 200)))
	p := plan([]string{"forum"}, "VETC")
	p.WindowDays = 30

	a, err := s.Search(t.Context(), p, listening.Caller{})
	require.NoError(t, err)

	cov := coverageOf(t, a, "forum")
	assert.Equal(t, 1, cov.Dropped.OutsideWindow)
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeRefused, cov.Code)
}

// A backend that served in part with its own failure keeps that failure's code, also when every item is a card and
// an earlier failure is more specific.
func TestAPartialReadKeepsItsOwnCode(t *testing.T) {
	t.Parallel()

	served := routed("site_search", "web", func(string) (listening.Result, error) {
		return listening.Result{
			Items:  []listening.Item{card("c1", "VETC thu phí sai", 1)},
			Failed: listening.Fail(listening.CodeTimeout, "the second page did not answer"),
		}, nil
	})
	s := service(newClock(), listening.Platform{Name: "forum", Backends: []listening.Backend{
		(&backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}).spec("json", "forum.example"), served,
	}})

	cov := coverageOf(t, search(t, s, "forum"), "forum")
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeTimeout, cov.Code)
}

// Several streams settle as today: the state, the most specific code and its fix. The earlier backend's failures are
// its probe's, which rest nothing, so one stream's failure does not reach the other's.
func TestMixedStreamsSettleAsBefore(t *testing.T) {
	t.Parallel()

	type failures = map[string]*listening.SourceError

	probed := func(name, host string, byQuery failures, it func(q string) listening.Item) listening.Backend {
		b := routed(name, host, func(q string) (listening.Result, error) {
			return listening.Result{Items: []listening.Item{it(q)}}, nil
		})
		b.Probe = func(r listening.Request) *listening.SourceError { return byQuery[r.Query] }

		return b
	}

	for _, tc := range []struct {
		name          string
		first, second map[string]*listening.SourceError
		state         string
		code          listening.Code
	}{
		{
			name:  "one ok, one partial",
			first: map[string]*listening.SourceError{"VETC lỗi": listening.Fail(listening.CodeTimeout, "slow")},
			state: listening.StatePartial, code: listening.CodeTimeout,
		},
		{
			name: "two partial with different codes",
			first: map[string]*listening.SourceError{
				"VETC": listening.Fail(listening.CodeTimeout, "slow"), "VETC lỗi": listening.Fail(listening.CodeRefused, "403"),
			},
			state: listening.StatePartial, code: listening.CodeRefused,
		},
		{
			name: "one partial, one not read",
			first: map[string]*listening.SourceError{
				"VETC": listening.Fail(listening.CodeTimeout, "slow"), "VETC lỗi": listening.Fail(listening.CodeBroken, "x"),
			},
			second: map[string]*listening.SourceError{"VETC lỗi": listening.Fail(listening.CodeBroken, "not its JSON")},
			state:  listening.StatePartial, code: listening.CodeTimeout,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := service(newClock(), listening.Platform{Name: "forum", Backends: []listening.Backend{
				probed("json", "a.example", tc.first, func(q string) listening.Item { return post("p-"+q, q, 1) }),
				probed("site_search", "web", tc.second, func(q string) listening.Item { return card("c-"+q, q, 1) }),
			}})

			a, err := s.Search(t.Context(), plan([]string{"forum"}, "VETC", "VETC lỗi"), listening.Caller{})
			require.NoError(t, err)

			cov := coverageOf(t, a, "forum")
			assert.Equal(t, tc.state, cov.State)
			assert.Equal(t, tc.code, cov.Code)
			assert.Equal(t, listening.Fix("forum", tc.code, time.Time{}), cov.Fix)
		})
	}
}

// A full read that works later changes the item's label, not the coverage: the search still missed part of the source.
func TestAFullReadLaterKeepsThePartialState(t *testing.T) {
	t.Parallel()

	web := listening.Sources(listening.Endpoints{}, siteClient)[0]
	it := webPost("https://a.example/read", "VETC mở thêm làn ETC", "", 1)
	it.URL = "https://a.example/read"
	platform := listening.Platform{Name: listening.SourceWeb, Read: web.Read, Backends: []listening.Backend{
		(&backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}).spec("first", "first.example"),
		(&backend{items: []listening.Item{it}}).spec("fake", "web"),
	}}

	pages := pages{"https://a.example/read": {Content: "VETC mở thêm làn ETC ở trạm Long Thành."}}
	m := &fakeModel{answer: steps(nil, nil, readsAll(nil))}
	p := plan([]string{listening.SourceWeb}, "VETC")
	p.Topic = "VETC"

	a, err := withModel(newClock(), listening.ModelOff, "", platform).
		Search(t.Context(), p, listening.Caller{Model: m.Model, Fetch: pages.fetch})
	require.NoError(t, err)
	require.Equal(t, listening.StepModel, a.Pass.Read.State, a.Pass.Read.Reason)

	assert.Equal(t, listening.EvidenceDirectPost, itemByTitle(t, a, "VETC mở thêm làn ETC").Evidence)

	cov := coverageOf(t, a, listening.SourceWeb)
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeRefused, cov.Code)
}

// The web source's own results are cards, with no earlier backend: they stay ok.
func TestTheWebSourceCardsStayOK(t *testing.T) {
	t.Parallel()

	web := listening.Sources(listening.Endpoints{}, siteClient)[0]
	s := service(newClock(), web)
	answer := func(context.Context, string, int) (websearch.Answer, error) {
		return websearch.Answer{Provider: "fake", WindowBasis: websearch.WindowServerBounds,
			Results: []websearch.Result{{URL: "https://a.example/vetc", Title: "VETC", Snippet: "VETC thu phí sai"}}}, nil
	}

	a, err := s.Search(t.Context(), plan([]string{listening.SourceWeb}, "VETC"), listening.Caller{Web: answer})
	require.NoError(t, err)

	cov := coverageOf(t, a, listening.SourceWeb)
	require.NotEmpty(t, a.Items)
	assert.Equal(t, listening.EvidenceSearchCard, a.Items[0].Evidence)
	assert.Equal(t, listening.StateOK, cov.State)
}

// The page: a partial reading of cards puts the source in unverified, with the failed backend and its fix, also after
// a restart; it sends no notice; a later good reading clears it.
func TestThePageShowsTheFailedBackendOfACardsReading(t *testing.T) {
	t.Parallel()

	c := newClock()
	tell := &told{}
	first := &backend{err: listening.Fail(listening.CodeRefused, "HTTP 403")}
	cfg := listening.Config{
		Platforms: []listening.Platform{cardForum(first.spec("json", "forum.example"), card("c1", "VETC thu phí", 1))},
		Now:       c.Now, Sleep: noSleep, DB: migrated(t), Tell: tell.tell,
	}
	s := listening.New(cfg)

	search(t, s, "forum")

	at := " at " + start.Add(listening.RefusedRest).UTC().Format("15:04 UTC, Jan 2")
	st := stateOf(t, s, "forum")
	assert.Equal(t, listening.GroupUnverified, st.Group)
	assert.Equal(t, listening.CodeRefused, st.Code)
	require.NotNil(t, st.LastError)
	assert.Equal(t, "json", st.LastError.Backend)
	assert.Equal(t, "HTTP 403", st.LastError.Detail)
	assert.Equal(t, listening.Fix("forum", listening.CodeRefused, start.Add(listening.RefusedRest)), st.LastError.Fix)
	assert.Contains(t, st.LastError.Fix, at)
	assert.Zero(t, tell.Count(), "a partial reading sends no notice")

	s = listening.New(cfg)
	st = stateOf(t, s, "forum")
	assert.Equal(t, listening.GroupUnverified, st.Group)
	require.NotNil(t, st.LastError)
	assert.Equal(t, "json", st.LastError.Backend)
	assert.Equal(t, listening.Fix("forum", listening.CodeRefused, time.Time{}), st.LastError.Fix)

	first.set([]listening.Item{post("p1", "VETC thu phí", 1)}, nil)
	search(t, s, "forum")

	st = stateOf(t, s, "forum")
	assert.Equal(t, listening.GroupWorking, st.Group, "a later good reading clears it")
	assert.Empty(t, st.Code)
	assert.Zero(t, tell.Count())
}
