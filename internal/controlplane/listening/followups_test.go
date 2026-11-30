package listening_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
