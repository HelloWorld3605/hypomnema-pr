package listening_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Follow-ups of the listening reviews, fixed together before the owner's next search (2026-11-30): each test is
// named after its issue's probe and fails on main e113b626.

// Issue #1338: a date quote that cuts a number short ("2019" of the page's "20190", "22/11/2019" of "122/11/2019") is
// no date, so the item keeps its date and stays; the same quote found whole elsewhere on the page still dates it.
func TestADateQuoteThatCutsANumberShortIsNoDate(t *testing.T) {
	t.Parallel()

	read := func(page, quote string) listening.Answer {
		t.Helper()

		// Dated by the search's snippet, 2026-11-26.
		it := webPost("https://m.example/old", "VETC ra mắt", "", 1)
		it.URL = it.NativeID

		m := &fakeModel{answer: steps(nil, nil, readWith(map[string]string{
			"VETC ra mắt": fmt.Sprintf(`"quotes":["VETC ra mắt thẻ dán"],"claims":[],`+
				`"published":{"date":"2019-11-22","quote":%q}`, quote),
		}))}

		a, err := withModel(newClock(), listening.ModelOff, "", webSource(it)).Search(t.Context(),
			plan([]string{listening.SourceWeb}, "VETC"), listening.Caller{Model: m.Model, Fetch: pages{
				it.URL: websearch.Page{Content: page + "\n\nVETC ra mắt thẻ dán cho xe con."},
			}.fetch})
		require.NoError(t, err)

		return a
	}

	for page, quote := range map[string]string{
		"Published November 22, 20190": "Published November 22, 2019",
		"Ngày đăng 122/11/2019":        "22/11/2019",
		"Đăng 2019-11-221":             "2019-11-22",
	} {
		a := read(page, quote)
		assert.Zero(t, a.Pass.Read.OutsideWindow, "%q of %q", quote, page)
		require.Len(t, a.Items, 1, "%q of %q", quote, page)
		assert.Equal(t, "2026-11-26", a.Items[0].PublishedAt.Format(time.DateOnly), quote)
	}

	a := read("Published November 22, 20190 · first posted November 22, 2019", "November 22, 2019")
	assert.Equal(t, 1, a.Pass.Read.OutsideWindow, "the quote is on the page whole too")
	assert.Empty(t, a.Items)
}

// Issue #1346: a Retry-After in seconds is seconds however many (RFC 9110 §10.2.3, delay-seconds), never a Unix time;
// only the reset headers' large values are times (last30days _EPOCH_RESET_THRESHOLD).
func TestALongRetryAfterIsSecondsNotUnixTime(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

	f := listening.HTTPFailure(http.StatusTooManyRequests, http.Header{"Retry-After": {"100000000"}}, now)
	assert.Equal(t, now.Add(100_000_000*time.Second), f.Until, "more than three years, as the header says")

	reset := now.Add(time.Hour).Unix()
	f = listening.HTTPFailure(http.StatusTooManyRequests,
		http.Header{"X-Ratelimit-Reset": {strconv.FormatInt(reset, 10)}}, now)
	assert.WithinDuration(t, time.Unix(reset, 0), f.Until, 0, "a reset header's Unix time is still a time")

	f = listening.HTTPFailure(http.StatusTooManyRequests, http.Header{"Retry-After": {"10000000000"}}, now)
	assert.True(t, f.Until.After(now.AddDate(200, 0, 0)), "317 years, past a Duration's range, still wait: %s", f.Until)
}

// Issue #1346: a YouTube video yt-dlp read outside the window is counted where it is dropped, as Reddit's threads
// are (sources.go), so the coverage says outside_window=1, not 0.
func TestYouTubeCountsTheVideosItDropsByDate(t *testing.T) {
	t.Parallel()

	y := &ytdlp{search: video("old1", "VETC 2026", 60, 900, 10, 2)}
	a := one(t, keyless(newClock(), listening.Endpoints{YtDlp: y.run}), listening.SourceYouTube, "VETC")
	assert.Empty(t, a.Items)
	assert.Equal(t, 1, coverageOf(t, a, listening.SourceYouTube).Dropped.OutsideWindow)

	y = &ytdlp{search: strings.Join([]string{
		video("old1", "VETC 2026", 60, 900, 10, 2), video("new1", "VETC tháng này", 3, 500, 10, 2),
	}, "\n")}
	a = one(t, keyless(newClock(), listening.Endpoints{YtDlp: y.run}), listening.SourceYouTube, "VETC")
	assert.Contains(t, byNative(a.Items), "new1")
	assert.Equal(t, 1, coverageOf(t, a, listening.SourceYouTube).Dropped.OutsideWindow)
}

// Issue #1390: an HTTP 200 whose body is XHTML, not the reviews feed's Atom root, is a broken answer, not an empty
// feed, even when the JSON form answers nothing after it.
func TestAppStoreXHTMLIsNotAnEmptyFeed(t *testing.T) {
	t.Parallel()

	_, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search":
			jsonAnswer(w, map[string]any{"results": []map[string]any{{"trackId": 1179408386, "trackName": "VETC"}}})
		case strings.HasSuffix(r.URL.Path, "/xml"):
			w.Header().Set("Content-Type", "application/xhtml+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml">` +
				`<head><title>Made-up page</title></head><body><p>Not a feed.</p></body></html>`))
		default:
			jsonAnswer(w, map[string]any{"feed": map[string]any{}})
		}
	})

	a := one(t, keyless(newClock(), listening.Endpoints{ITunesURL: base}), listening.SourceAppStore, "VETC")
	cov := coverageOf(t, a, listening.SourceAppStore)
	assert.Equal(t, listening.CodeBroken, cov.Code, "state %s", cov.State)
	assert.NotEqual(t, listening.StateNoResults, cov.State)
}

// Issue #1530, P3: an XHTML 200 on one spelling's XML form is that form's broken answer, not the feed's: the same
// spelling's JSON form is still asked, as obsei asks it after an XML form without reviews (appstore._page,
// appstore.py:126-140), and its reviews serve the source. A later page no form of which is the feed keeps the
// reviews read before it, the read partial.
func TestAppStoreXHTMLOnTheXMLFormStillAsksTheJSONForm(t *testing.T) {
	t.Parallel()

	for name, everyPage := range map[string]bool{"on the first page": false, "on every page": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/search":
					jsonAnswer(w, map[string]any{"results": []map[string]any{{"trackId": 1179408386, "trackName": "VETC"}}})
				case strings.HasSuffix(r.URL.Path, "/xml") && (everyPage || strings.Contains(r.URL.Path, "/page=1/")):
					w.Header().Set("Content-Type", "application/xhtml+xml")
					_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>` +
						`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Made-up page</title></head>` +
						`<body><p>Not a feed.</p></body></html>`))
				case strings.HasSuffix(r.URL.Path, "/xml"):
					emptyAppStoreXML(w)
				case strings.Contains(r.URL.Path, "/page=1/"):
					jsonAnswer(w, map[string]any{"feed": map[string]any{"entry": []any{
						appStoreEntry("a1", "minh", "Lỗi", "VETC trừ tiền sai", "1", "2026-11-26T19:42:23-07:00"),
					}}})
				default:
					jsonAnswer(w, map[string]any{"feed": map[string]any{}})
				}
			})

			a := one(t, keyless(newClock(), listening.Endpoints{ITunesURL: base}), listening.SourceAppStore, "VETC")
			assert.Equal(t, []string{"Lỗi"}, ids(a.Items), "the first page's JSON reviews are read")

			cov := coverageOf(t, a, listening.SourceAppStore)
			if !everyPage {
				assert.Equal(t, listening.StateOK, cov.State, "code %s", cov.Code)

				return
			}

			assert.Equal(t, listening.StatePartial, cov.State)
			assert.Equal(t, listening.CodeBroken, cov.Code, "the second page was not the feed")
		})
	}
}

// dataAPIBackend is the Data API backend's line on the Social listening page.
func dataAPIBackend(t *testing.T, s *listening.Service) listening.BackendState {
	t.Helper()

	for _, b := range stateOf(t, s, listening.SourceYouTube).Backends {
		if b.Name == listening.BackendYouTubeAPI {
			return b
		}
	}

	require.Fail(t, "no Data API backend")

	return listening.BackendState{}
}

// keptYouTube is a service with a database reading YouTube through the fake Data API, then yt-dlp's fixtures.
func keptYouTube(t *testing.T, api *dataAPI) *listening.Service {
	t.Helper()

	v := newVault()
	v.secrets[listening.YouTubeAPISecret] = fakeKey
	srv := api.server(t)

	return listening.New(listening.Config{
		Platforms: listening.Sources(listening.Endpoints{YouTubeAPIURL: srv.URL, YtDlp: ytFixtures().run}, srv.Client()),
		Now:       newClock().Now, Sleep: noSleep, Secrets: v, DB: migrated(t),
	})
}

// Issue #1395, first probe: videos.list answers 400, then commentThreads.list 403 quotaExceeded. The quota is the
// worse failure, and it is still the backend's own: Test again shows the Data API's line failed with limit_reached,
// not a success, as it does when only the comments' quota is spent.
func TestYouTubeDataAPIQuotaAfterAStatisticsFailureStaysTheBackendsFailure(t *testing.T) {
	t.Parallel()

	for name, videos := range map[string]int{"after a statistics failure": http.StatusBadRequest, "alone": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := keptYouTube(t, &dataAPI{
				videosStatus: videos, commentsStatus: http.StatusForbidden, commentsReason: "quotaExceeded",
			})
			require.NoError(t, s.Test(t.Context(), listening.SourceYouTube, nil, true))

			b := dataAPIBackend(t, s)
			assert.True(t, b.LastOK.IsZero(), "no success on the Data API's line")
			require.NotNil(t, b.LastError, "the backend rests for its quota: its line shows the failure")
			assert.Equal(t, listening.CodeLimitReached, b.LastError.Code)
		})
	}
}

// Issue #1395, second probe: with videos.list alone answering 400, the search's JSON says the Data API's attempt
// failed (its result is the failure's code), as the settings line does, not "ok" beside a partial broken source.
func TestYouTubeDataAPIStatisticsFailureIsTheAttemptsResult(t *testing.T) {
	t.Parallel()

	a := one(t, keptYouTube(t, &dataAPI{videosStatus: http.StatusBadRequest}), listening.SourceYouTube, "VETC")
	c := coverageOf(t, a, listening.SourceYouTube)
	require.Equal(t, listening.StatePartial, c.State)
	assert.Equal(t, listening.CodeBroken, c.Code)

	require.NotEmpty(t, c.Streams)
	require.NotEmpty(t, c.Streams[0].Tried)
	tried := c.Streams[0].Tried[0]
	assert.Equal(t, listening.BackendYouTubeAPI, tried.Backend)
	assert.Equal(t, string(listening.CodeBroken), tried.Result)
	assert.Equal(t, listening.BackendYouTubeAPI, c.Streams[0].ServedBy, "its snippets still serve the stream")
}

// readsCounted is a forum whose full reads are counted, each read running then.
func readsCounted(name string, reads *atomic.Int32, then func(), items ...listening.Item) listening.Platform {
	p := forum(name, items...)
	p.Read = func(_ context.Context, _ listening.Request, it listening.Item) (listening.Document, error) {
		reads.Add(1)

		if then != nil {
			then()
		}

		return listening.Document{Text: it.Title + "\n\n" + it.Text}, nil
	}

	return p
}

// Issue #1350, P1: the owner switches a source off while the model ranks the items, or while its full read is out.
// No full read of it starts after, and the answer has it off with none of its items, as a source switched off during
// its last search request is answered; a source left on is answered as it is.
func TestASourceSwitchedOffDuringTheSemanticPassIsAnsweredOff(t *testing.T) {
	t.Parallel()

	for _, during := range []string{"rerank", "read"} {
		t.Run(during, func(t *testing.T) {
			t.Parallel()

			var (
				s                 *listening.Service
				offReads, onReads atomic.Int32
				once              sync.Once
			)

			off := func() { once.Do(func() { require.NoError(t, s.SetSource(context.Background(), "forum", false)) }) }

			var whenRead func()
			if during == "read" {
				whenRead = off
			}

			s = listening.New(listening.Config{
				Platforms: []listening.Platform{
					readsCounted("forum", &offReads, whenRead, post("f1", "VETC trừ tiền hai lần", 1)),
					readsCounted("board", &onReads, nil, post("b1", "VETC nạp tiền nhanh", 2)),
				},
				Now: newClock().Now, Sleep: noSleep, DB: migrated(t),
			})

			m := &fakeModel{answer: steps(func(call modelCall) (string, error) {
				if during == "rerank" {
					off()
				}

				return scoresBy(nil)(call)
			}, keepClusters, readWith(map[string]string{
				"VETC trừ tiền hai lần": `"quotes":["VETC trừ tiền hai lần"],"claims":[]`,
				"VETC nạp tiền nhanh":   `"quotes":["VETC nạp tiền nhanh"],"claims":[]`,
			}))}

			a, err := s.Search(t.Context(), plan([]string{"forum", "board"}, "VETC"), listening.Caller{Model: m.Model})
			require.NoError(t, err)

			if during == "rerank" {
				assert.Zero(t, offReads.Load(), "no full read of a source switched off starts")
			}

			assert.Equal(t, listening.StateOff, coverageOf(t, a, "forum").State)
			assert.Equal(t, listening.StateOK, coverageOf(t, a, "board").State)
			assert.Equal(t, []string{"VETC nạp tiền nhanh"}, ids(a.Items), "none of the switched-off source's items")
			assert.Equal(t, int32(1), onReads.Load())

			require.Len(t, a.Clusters, 1, "no cluster keeps the switched-off source's items")
			assert.Equal(t, []string{a.Items[0].ID}, a.Clusters[0].Items)
			assert.NotContains(t, a.Clusters[0].Sources, "forum")
		})
	}
}

// Issue #1530, the two P2s of offMeanwhile: two sources find the same address and the owner switches one off while
// the model ranks. Whichever copy Dedupe kept, the post the source left on read stays in the answer as that source's
// alone: the switched-off source names neither the item nor its cluster.
func TestASharedPostOfASourceSwitchedOffStaysTheOnSources(t *testing.T) {
	t.Parallel()

	for name, order := range map[string][]string{
		"the switched-off source's copy kept": {"forum", "board"},
		"the on source's copy kept":           {"board", "forum"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				s    *listening.Service
				once sync.Once
			)

			platforms := make([]listening.Platform, 0, len(order))
			for _, n := range order {
				platforms = append(platforms, forum(n, post("shared-page", "VETC trừ tiền hai lần", 1)))
			}

			s = listening.New(listening.Config{Platforms: platforms, Now: newClock().Now, Sleep: noSleep, DB: migrated(t)})

			m := &fakeModel{answer: steps(func(call modelCall) (string, error) {
				once.Do(func() { require.NoError(t, s.SetSource(context.Background(), "forum", false)) })

				return scoresBy(nil)(call)
			}, keepClusters, readWith(map[string]string{
				"VETC trừ tiền hai lần": `"quotes":["VETC trừ tiền hai lần"],"claims":[]`,
			}))}

			a, err := s.Search(t.Context(), plan(order, "VETC"), listening.Caller{Model: m.Model})
			require.NoError(t, err)

			assert.Equal(t, listening.StateOff, coverageOf(t, a, "forum").State)
			assert.Equal(t, listening.StateOK, coverageOf(t, a, "board").State)

			require.Len(t, a.Items, 1, "the on source read the post")
			assert.Equal(t, "board", a.Items[0].Source)
			assert.Empty(t, a.Items[0].SeenIn, "the switched-off source is no contributor")

			require.Len(t, a.Clusters, 1)
			assert.Equal(t, []string{a.Items[0].ID}, a.Clusters[0].Items)
			assert.Equal(t, []string{"board"}, a.Clusters[0].Sources)
		})
	}
}

// thenSource is a source whose one backend answers item at once and reads again after every stream's first pass
// (Result.Then), counting its Then reads and running then before each answers.
func thenSource(name string, item listening.Item, reads *atomic.Int32, then func()) listening.Platform {
	search := func(context.Context, listening.Request) (listening.Result, error) {
		return listening.Result{Items: []listening.Item{item}, Then: func(context.Context) listening.Result {
			reads.Add(1)

			if then != nil {
				then()
			}

			return listening.Result{}
		}}, nil
	}

	p := forum(name)
	p.Backends = []listening.Backend{{Name: "fake", Host: name, Search: search}}

	return p
}

// Issue #1530, P3: a Then read is a read, so the switch is read before it starts, as before each search request
// (registry.go): the owner switches a source off while another source's Then read is out, and the source's own Then
// read never starts; the answer has it off with none of its items.
func TestNoThenReadStartsForASourceSwitchedOff(t *testing.T) {
	t.Parallel()

	var (
		s                    *listening.Service
		boardReads, offReads atomic.Int32
	)

	s = listening.New(listening.Config{
		Platforms: []listening.Platform{
			thenSource("board", post("b1", "VETC nạp tiền nhanh", 2), &boardReads, func() {
				require.NoError(t, s.SetSource(context.Background(), "forum", false))
			}),
			thenSource("forum", post("f1", "VETC trừ tiền hai lần", 1), &offReads, nil),
		},
		Now: newClock().Now, Sleep: noSleep, DB: migrated(t),
	})

	a, err := s.Search(t.Context(), plan([]string{"board", "forum"}, "VETC"), listening.Caller{})
	require.NoError(t, err)

	assert.Equal(t, int32(1), boardReads.Load())
	assert.Zero(t, offReads.Load(), "no Then read of a source switched off starts")
	assert.Equal(t, listening.StateOff, coverageOf(t, a, "forum").State)
	assert.Equal(t, listening.StateOK, coverageOf(t, a, "board").State)
	assert.Equal(t, []string{"VETC nạp tiền nhanh"}, ids(a.Items))
}

// Issue #1350, P2: a full read's path rest (Arctic Shift's comments answering 429) is the source's, so Test again
// clears it as it clears the search's: the next search's read asks the path again.
func TestTestAgainClearsAFullReadsPathRest(t *testing.T) {
	t.Parallel()

	const path = "comments.example/thread"

	var asked atomic.Int32

	p := forum("forum", post("f1", "VETC trừ tiền hai lần", 1))
	p.Read = func(_ context.Context, r listening.Request, it listening.Item) (listening.Document, error) {
		doc := listening.Document{Text: it.Title}
		if f := r.Resting(path); f != nil {
			return doc, f
		}

		if asked.Add(1) == 1 {
			f := listening.Fail(listening.CodeRateLimited, "HTTP 429")
			r.Rest(path, f)

			return doc, f
		}

		return doc, nil
	}

	s := kept(t, newClock(), nil, p)
	m := &fakeModel{answer: steps(scoresBy(nil), keepClusters, nil)}
	searchWith := func() {
		_, err := s.Search(t.Context(), plan([]string{"forum"}, "VETC"), listening.Caller{Model: m.Model})
		require.NoError(t, err)
	}

	searchWith()
	require.Equal(t, int32(1), asked.Load())

	require.NoError(t, s.Test(t.Context(), "forum", nil, true))
	assert.Equal(t, listening.GroupWorking, stateOf(t, s, "forum").Group)

	searchWith()
	assert.Equal(t, int32(2), asked.Load(), "Test again cleared the read's rest")
}

// Issue #1350, P2: the live test reads with no window (Agent-Reach's live tests name none, channels/reddit.py:50), so
// a provider's result dated after today is a read, not a clean zero that breaks the web source.
func TestTheLiveTestKeepsAFutureDatedWebResult(t *testing.T) {
	t.Parallel()

	s := kept(t, newClock(), nil, webOnly())
	web := func(context.Context, string, int) (websearch.Answer, error) {
		return websearch.Answer{Provider: "exa", Results: []websearch.Result{{
			Title: "VETC made-up news", URL: "https://news.example/vetc", Snippet: "VETC made-up news",
			PublishedAt: start.AddDate(0, 0, 1).Format(time.RFC3339),
		}}}, nil
	}

	require.NoError(t, s.Test(t.Context(), listening.SourceWeb, web, true))

	st := stateOf(t, s, listening.SourceWeb)
	assert.Equal(t, listening.GroupWorking, st.Group, "code %s", st.Code)
}

// Issue #1530, P3: a source not read for a day is unverified, and keeps the code of its last reading when that one did
// not pass (SourceState.Code: why the last reading did not pass), so the card can tell a reading read in part from one
// that passed when its error and its success have the same time (listening-state.ts failureShown).
func TestAStaleSourceKeepsItsLastReadingsCode(t *testing.T) {
	t.Parallel()

	c := newClock()
	half := listening.Backend{
		Name: "api", Host: "half.example",
		Search: func(_ context.Context, r listening.Request) (listening.Result, error) {
			if r.Query == "ETC" {
				return listening.Result{}, listening.Fail(listening.CodeRefused, "HTTP 403")
			}

			return listening.Result{Items: []listening.Item{post("h1", "VETC", 1)}}, nil
		},
	}
	ok := &backend{items: []listening.Item{post("p1", "VETC", 1)}}

	s := kept(t, c, nil,
		listening.Platform{Name: "half", Backends: []listening.Backend{half}},
		listening.Platform{Name: "ok", Backends: []listening.Backend{ok.spec("api", "ok.example")}},
	)

	_, err := s.Search(t.Context(), listening.Plan{
		Sources: []string{"half"}, Subqueries: []listening.Subquery{{Query: "VETC"}, {Query: "ETC"}},
	}, listening.Caller{})
	require.NoError(t, err)
	search(t, s, "ok")

	c.Advance(listening.Fresh + time.Minute)

	st := stateOf(t, s, "half")
	assert.Equal(t, listening.GroupUnverified, st.Group)
	assert.Equal(t, listening.CodeRefused, st.Code, "why its last reading was read in part")

	st = stateOf(t, s, "ok")
	assert.Equal(t, listening.GroupUnverified, st.Group)
	assert.Empty(t, st.Code, "its last reading passed")
}
