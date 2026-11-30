package listening_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
)

// YouTube through the YouTube Data API v3 with the owner's key (issue #1293), with fakes only: the API is a test
// server and the vault a map holding a made-up key. No real key and no live call.

// fakeKey is the made-up key the fake vault holds; no real key is in a test.
const fakeKey = "test-only-not-a-key"

// dataAPI is the YouTube Data API, answering from fixtures, recording each request.
type dataAPI struct {
	mu   sync.Mutex
	reqs []*http.Request
	// search answers the search: a status and Google's error reason when it fails.
	searchStatus int
	searchReason string
	// message is Google's error message.
	message string
	// arrived is told when a search comes; release, when set, holds the search's answer until it is closed.
	arrived chan struct{}
	release chan struct{}
	// videosStatus fails videos.list with that status; commentsStatus and commentsReason every commentThreads.list.
	videosStatus   int
	commentsStatus int
	commentsReason string
}

func (d *dataAPI) server(t *testing.T) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.reqs = append(d.reqs, r.Clone(r.Context()))
		d.mu.Unlock()

		fail := func(status int, reason string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(mustJSON(map[string]any{"error": map[string]any{
				"code": status, "message": d.message, "errors": []map[string]any{{"reason": reason, "domain": "youtube"}},
			}}))
		}

		switch r.URL.Path {
		case "/search":
			if d.arrived != nil {
				d.arrived <- struct{}{}
			}

			if d.release != nil {
				<-d.release
			}

			if d.searchStatus != 0 {
				fail(d.searchStatus, d.searchReason)

				return
			}

			jsonAnswer(w, map[string]any{"items": []map[string]any{
				apiResult("v1", "VETC trừ tiền hai lần &amp; không hoàn", 2),
				apiResult("v2", "Hướng dẫn nạp tiền VETC", 5),
				apiResult("v3", "VETC review", 9),
				apiResult("v4", "VETC ít người xem", 4),
				{"id": map[string]any{"kind": "youtube#channel", "channelId": "UCvetc"}},
			}})
		case "/videos":
			d.mu.Lock()
			videosStatus := d.videosStatus
			d.mu.Unlock()

			if videosStatus != 0 {
				fail(videosStatus, "badRequest")

				return
			}

			// Google's videos.list: maxResults "is not supported for use in conjunction with the id parameter"
			// (developers.google.com/youtube/v3/docs/videos/list, read 2026-11-29).
			if r.URL.Query().Has("id") && r.URL.Query().Has("maxResults") {
				fail(http.StatusBadRequest, "incompatibleParameters")

				return
			}

			jsonAnswer(w, map[string]any{"items": []map[string]any{
				apiVideo("v1", 120000), apiVideo("v2", 50000), apiVideo("v3", 9000), apiVideo("v4", 10),
			}})
		case "/commentThreads":
			id := r.URL.Query().Get("videoId")
			if d.commentsStatus != 0 {
				fail(d.commentsStatus, d.commentsReason)

				return
			}

			if id == "v2" {
				fail(http.StatusForbidden, "commentsDisabled")

				return
			}

			jsonAnswer(w, map[string]any{"items": []map[string]any{
				apiComment("c-"+id, "VETC trừ tiền hai lần ở "+id, "UCminh"),
				apiComment("u-"+id, "Cảm ơn bạn đã xem", "UC"+id),
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	return srv
}

func (d *dataAPI) requests(path string) []*http.Request {
	d.mu.Lock()
	defer d.mu.Unlock()

	var out []*http.Request

	for _, r := range d.reqs {
		if path == "" || r.URL.Path == path {
			out = append(out, r)
		}
	}

	return out
}

func apiResult(id, title string, daysAgo int) map[string]any {
	return map[string]any{
		"id": map[string]any{"kind": "youtube#video", "videoId": id},
		"snippet": map[string]any{
			"publishedAt": start.AddDate(0, 0, -daysAgo).Format(time.RFC3339), "channelId": "UC" + id,
			"channelTitle": "Kênh " + id, "title": title, "description": "Mô tả ngắn " + id,
		},
	}
}

func apiVideo(id string, views int) map[string]any {
	return map[string]any{
		"id":         id,
		"snippet":    map[string]any{"description": "Mô tả đầy đủ " + id},
		"statistics": map[string]any{"viewCount": strconv.Itoa(views), "likeCount": "30", "commentCount": "4"},
	}
}

func apiComment(id, text, author string) map[string]any {
	return map[string]any{"snippet": map[string]any{"topLevelComment": map[string]any{
		"id": id,
		"snippet": map[string]any{
			"textOriginal": text, "textDisplay": "<b>" + text + "</b>", "authorDisplayName": "@" + author,
			"likeCount": 12, "publishedAt": start.AddDate(0, 0, -1).Format(time.RFC3339),
			"authorChannelId": map[string]any{"value": author},
		},
	}}}
}

// withKey is a service reading YouTube through the fake API, then a yt-dlp of fixtures, with the vault holding the
// key or not.
func withKey(t *testing.T, c *clock, api *dataAPI, y *ytdlp, key bool) (*listening.Service, *vaultFake) {
	t.Helper()

	v := newVault()
	if key {
		v.secrets[listening.YouTubeAPISecret] = fakeKey
	}

	srv := api.server(t)
	e := listening.Endpoints{YouTubeAPIURL: srv.URL, YtDlp: y.run}

	return listening.New(listening.Config{
		Platforms: listening.Sources(e, srv.Client()), Now: c.Now, Sleep: noSleep, Secrets: v,
	}), v
}

func ytFixtures() *ytdlp {
	return &ytdlp{search: video("y1", "VETC qua yt-dlp", 2, 100, 1, 1)}
}

// Owner, 2026-11-29: the keyed backend comes first; the key goes in the X-goog-api-key header, never in an address;
// the window is publishedAfter and publishedBefore (harken sources/youtube.py:36-46); one search, one videos.list,
// then the top comments of the 3 most watched; comments turned off on one video are not a failure.
func TestYouTubeDataAPIReadsVideosAndCommentsWithTheKeyInItsHeader(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{}, ytFixtures()
	s, _ := withKey(t, newClock(), api, y, true)

	p := plan([]string{listening.SourceYouTube}, "VETC")
	p.Topic = "VETC"
	p.WindowDays = 30

	a, err := s.Search(t.Context(), p, listening.Caller{})
	require.NoError(t, err)

	for _, r := range api.requests("") {
		assert.Equal(t, fakeKey, r.Header.Get("X-Goog-Api-Key"))
		assert.NotContains(t, r.URL.String(), fakeKey, "the key is never in an address")
		assert.Empty(t, r.URL.Query().Get("key"))
	}

	search := api.requests("/search")
	require.Len(t, search, 1)
	q := search[0].URL.Query()
	assert.Equal(t, "VETC", q.Get("q"))
	assert.Equal(t, "video", q.Get("type"))
	assert.Equal(t, "relevance", q.Get("order"))
	assert.Equal(t, "8", q.Get("maxResults"))
	assert.Equal(t, "2026-10-28T00:00:00Z", q.Get("publishedAfter"))
	assert.Equal(t, "2026-11-27T23:59:59Z", q.Get("publishedBefore"))

	videos := api.requests("/videos")
	require.Len(t, videos, 1, "the statistics of every video found in one call")
	assert.Equal(t, "v1,v2,v3,v4", videos[0].URL.Query().Get("id"))

	comments := api.requests("/commentThreads")
	require.Len(t, comments, 3, "the comments of the three most watched")
	assert.Equal(t, "plainText", comments[0].URL.Query().Get("textFormat"))
	assert.Equal(t, "relevance", comments[0].URL.Query().Get("order"))
	assert.Empty(t, y.Runs(""), "yt-dlp is not run when the Data API served")

	c := coverageOf(t, a, listening.SourceYouTube)
	assert.Equal(t, listening.StateOK, c.State, "comments turned off on one video are not a failure")
	require.Len(t, c.Streams, 1)
	assert.Equal(t, listening.BackendYouTubeAPI, c.Streams[0].ServedBy)

	items := byNative(a.Items)
	v1 := items["v1"]
	assert.Equal(t, "https://www.youtube.com/watch?v=v1", v1.URL)
	assert.Equal(t, "VETC trừ tiền hai lần & không hoàn", v1.Title, "the search's snippet unescaped")
	assert.Equal(t, "Mô tả đầy đủ v1", v1.Text, "the whole description from videos.list")
	assert.Equal(t, "Kênh v1", v1.Author)
	assert.Equal(t, map[string]float64{"views": 120000, "likes": 30, "comments": 4}, v1.Engagement)

	c1 := items["c-v1"]
	assert.Equal(t, "v1", c1.Parent)
	assert.Equal(t, "https://www.youtube.com/watch?v=v1&lc=c-v1", c1.URL)
	assert.Equal(t, "VETC trừ tiền hai lần ở v1", c1.Text, "the plain text, not the HTML")
	assert.NotContains(t, items, "u-v1", "the channel's own comment")
	assert.NotContains(t, items, "c-v4", "the least watched video's comments are not read")
	assert.Contains(t, items, "v4")
}

// Owner, 2026-11-29: a spent quota is limit_reached and rests until the reset Google's docs give, midnight Pacific
// Time (determine_quota_cost, read 2026-11-29); yt-dlp, the fallback, serves meanwhile, and the next search does not
// spend a call on the API.
func TestYouTubeDataAPISpentQuotaRestsUntilMidnightPacificAndYtDlpServes(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{searchStatus: http.StatusForbidden, searchReason: "quotaExceeded"}, ytFixtures()
	s, _ := withKey(t, newClock(), api, y, true)

	a := one(t, s, listening.SourceYouTube, "VETC")

	c := coverageOf(t, a, listening.SourceYouTube)
	require.Len(t, c.Streams, 1)
	st := c.Streams[0]
	assert.Equal(t, listening.BackendYtDlp, st.ServedBy, "the yt-dlp fallback serves")
	require.NotEmpty(t, st.Tried)
	assert.Equal(t, listening.BackendYouTubeAPI, st.Tried[0].Backend)
	assert.Equal(t, string(listening.CodeLimitReached), st.Tried[0].Result)
	// 2026-11-27 12:00 UTC is 04:00 PST: the quota resets at the next midnight PST, 08:00 UTC.
	assert.Equal(t, "2026-11-28T08:00:00Z", st.Tried[0].Until)
	assert.Contains(t, byNative(a.Items), "y1")

	_ = one(t, s, listening.SourceYouTube, "VETC")
	assert.Len(t, api.requests("/search"), 1, "the API is not asked again before its quota resets")
}

// A key Google refuses is a refusal that names the fix, and its error never carries the key, even when Google's
// message would.
func TestYouTubeDataAPIRefusedKeyNeverShowsTheKey(t *testing.T) {
	t.Parallel()

	api := &dataAPI{
		searchStatus: http.StatusBadRequest, searchReason: "keyInvalid", message: "API key not valid: " + fakeKey,
	}
	y := &ytdlp{stderr: "ERROR: yt-dlp is broken here"}
	s, _ := withKey(t, newClock(), api, y, true)

	a := one(t, s, listening.SourceYouTube, "VETC")

	st := coverageOf(t, a, listening.SourceYouTube).Streams[0]
	require.NotEmpty(t, st.Tried)
	assert.Equal(t, string(listening.CodeRefused), st.Tried[0].Result)
	assert.Contains(t, st.Tried[0].Detail, "replace it on the Social listening page")

	for _, tried := range st.Tried {
		assert.NotContains(t, tried.Detail, fakeKey)
	}
}

// Without its key the Data API is not asked nor reported, as the web search leaves a keyed provider without a key
// out (websearch chain.go Link.Usable): yt-dlp reads YouTube as before.
func TestYouTubeDataAPIWithoutAKeyIsNotAsked(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{}, ytFixtures()
	s, _ := withKey(t, newClock(), api, y, false)

	a := one(t, s, listening.SourceYouTube, "VETC")

	assert.Empty(t, api.requests(""))

	st := coverageOf(t, a, listening.SourceYouTube).Streams[0]
	assert.Equal(t, listening.BackendYtDlp, st.ServedBy)

	for _, tried := range st.Tried {
		assert.NotEqual(t, listening.BackendYouTubeAPI, tried.Backend)
	}
}

// The page shows whether the key is kept, never its value, and replaces it; a new key ends the backend's rest.
func TestYouTubeDataAPIKeyIsShownAsPresentAndReplaced(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{searchStatus: http.StatusForbidden, searchReason: "quotaExceeded"}, ytFixtures()
	s, v := withKey(t, newClock(), api, y, false)
	ctx := t.Context()

	keyOf := func() *listening.KeyState {
		states, err := s.States(ctx)
		require.NoError(t, err)

		for _, st := range states {
			if st.Name != listening.SourceYouTube {
				continue
			}

			for _, b := range st.Backends {
				if b.Name == listening.BackendYouTubeAPI {
					return b.Key
				}

				assert.Nil(t, b.Key, "yt-dlp reads without a key")
			}
		}

		return nil
	}

	k := keyOf()
	require.NotNil(t, k)
	assert.False(t, k.Present)
	assert.Equal(t, listening.YouTubeAPISecret, k.Secret)
	assert.NotEmpty(t, k.Get)

	require.NoError(t, s.SetKey(ctx, listening.SourceYouTube, listening.BackendYouTubeAPI, "  "+fakeKey+"\n"))
	assert.True(t, keyOf().Present)

	_ = one(t, s, listening.SourceYouTube, "VETC")
	require.Len(t, api.requests("/search"), 1)

	require.NoError(t, s.SetKey(ctx, listening.SourceYouTube, listening.BackendYouTubeAPI, "another-test-key"))

	opened, err := v.Open(ctx, listening.YouTubeAPISecret)
	require.NoError(t, err)
	assert.Equal(t, "another-test-key", opened.Payload["value"], "the new key in place of the old")

	_ = one(t, s, listening.SourceYouTube, "VETC")
	assert.Len(t, api.requests("/search"), 2, "a new key ends the rest of the old one")

	require.ErrorIs(t, s.SetKey(ctx, listening.SourceYouTube, listening.BackendYtDlp, fakeKey), listening.ErrInvalid)
	require.ErrorIs(t, s.SetKey(ctx, listening.SourceYouTube, listening.BackendYouTubeAPI, " "), listening.ErrInvalid)
	require.ErrorIs(t, s.SetKey(ctx, "nowhere", listening.BackendYouTubeAPI, fakeKey), listening.ErrNotFound)
}

// Review round 1 of PR #1385, probe 1: videos.list by id sends no maxResults (Google's videos/list reference), and a
// videos.list that fails leaves the read partial, never ok.
func TestYouTubeDataAPIVideosListByIDAndItsFailureIsPartial(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{}, ytFixtures()
	s, _ := withKey(t, newClock(), api, y, true)

	a := one(t, s, listening.SourceYouTube, "VETC")

	videos := api.requests("/videos")
	require.Len(t, videos, 1)
	assert.False(t, videos[0].URL.Query().Has("maxResults"), "maxResults is not sent with id")
	assert.Equal(t, listening.StateOK, coverageOf(t, a, listening.SourceYouTube).State)
	assert.InDelta(t, 120000.0, byNative(a.Items)["v1"].Engagement["views"], 0)

	failing := &dataAPI{}
	fs, _ := withKey(t, newClock(), failing, ytFixtures(), true)
	fs2 := failingVideos(t, fs, failing)

	c := coverageOf(t, fs2, listening.SourceYouTube)
	assert.Equal(t, listening.StatePartial, c.State, "the statistics not read: read in part, not ok")
	assert.Equal(t, listening.CodeBroken, c.Code)
}

// failingVideos searches with a videos.list that answers 400, as Google answers a request it refuses.
func failingVideos(t *testing.T, s *listening.Service, api *dataAPI) listening.Answer {
	t.Helper()

	api.mu.Lock()
	api.videosStatus = http.StatusBadRequest
	api.mu.Unlock()

	return one(t, s, listening.SourceYouTube, "VETC")
}

// Review round 1 of PR #1385, probe 2: the page says the key is there from the vault's metadata; the key is opened,
// decrypted, only for a call to YouTube.
func TestYouTubeDataAPIKeyStateDoesNotOpenTheKey(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{}, ytFixtures()
	s, v := withKey(t, newClock(), api, y, true)

	states, err := s.States(t.Context())
	require.NoError(t, err)

	present := false

	for _, st := range states {
		for _, b := range st.Backends {
			if b.Key != nil {
				present = b.Key.Present
			}
		}
	}

	assert.True(t, present)
	assert.Zero(t, v.opened(), "showing the page opens no key")
	assert.Empty(t, api.requests(""))

	_ = one(t, s, listening.SourceYouTube, "VETC")
	assert.Equal(t, 1, v.opened(), "one search opens the key once, for its call")
}

// Review round 1 of PR #1385, probe 4: a spent quota rests until Google's reset even when the owner tests the source
// again: no search.list before then, while yt-dlp is still tested.
func TestYouTubeDataAPITestAgainKeepsTheQuotaRest(t *testing.T) {
	t.Parallel()

	api, y := &dataAPI{searchStatus: http.StatusForbidden, searchReason: "quotaExceeded"}, ytFixtures()
	s, _ := withKey(t, newClock(), api, y, true)

	_ = one(t, s, listening.SourceYouTube, "VETC")
	require.Len(t, api.requests("/search"), 1)

	runs := len(y.Runs(""))

	require.NoError(t, s.Test(t.Context(), listening.SourceYouTube, nil, true))
	assert.Len(t, api.requests("/search"), 1, "no search.list before the quota resets")
	assert.Greater(t, len(y.Runs("")), runs, "yt-dlp is tested")
}

// Review round 1 of PR #1385, P2: a spent quota answered to a call made with the old key does not rest the key the
// owner saved meanwhile.
func TestYouTubeDataAPIOldKeysQuotaDoesNotRestTheNewKey(t *testing.T) {
	t.Parallel()

	api := &dataAPI{
		searchStatus: http.StatusForbidden, searchReason: "quotaExceeded",
		arrived: make(chan struct{}, 1), release: make(chan struct{}),
	}
	s, _ := withKey(t, newClock(), api, ytFixtures(), true)

	done := make(chan struct{})

	p := plan([]string{listening.SourceYouTube}, "VETC")
	p.Topic = "VETC"

	go func() {
		defer close(done)

		_, _ = s.Search(t.Context(), p, listening.Caller{})
	}()

	<-api.arrived
	require.NoError(t, s.SetKey(t.Context(), listening.SourceYouTube, listening.BackendYouTubeAPI, "a-new-test-key"))
	close(api.release)
	<-done

	api.mu.Lock()
	api.searchStatus, api.arrived = 0, nil
	api.mu.Unlock()

	_ = one(t, s, listening.SourceYouTube, "VETC")
	assert.Len(t, api.requests("/search"), 2, "the new key is asked: the old key's quota rests only the old key")
}

// Review round 2 of PR #1385, P1: a videos.list that answers 400 is the Data API attempt's failure: its snippets are
// kept and the search is partial, and after Test again its backend shows that error, not a success.
func TestReview1385DetailsFailureStatus(t *testing.T) {
	t.Parallel()

	api := &dataAPI{videosStatus: http.StatusBadRequest}
	v := newVault()
	v.secrets[listening.YouTubeAPISecret] = fakeKey
	srv := api.server(t)
	s := listening.New(listening.Config{
		Platforms: listening.Sources(listening.Endpoints{YouTubeAPIURL: srv.URL, YtDlp: ytFixtures().run}, srv.Client()),
		Now:       newClock().Now, Sleep: noSleep, Secrets: v, DB: migrated(t),
	})

	a := one(t, s, listening.SourceYouTube, "VETC")
	c := coverageOf(t, a, listening.SourceYouTube)
	assert.Equal(t, listening.StatePartial, c.State)
	assert.Contains(t, byNative(a.Items), "v1", "the search's snippets are kept")

	require.NoError(t, s.Test(t.Context(), listening.SourceYouTube, nil, true))

	states, err := s.States(t.Context())
	require.NoError(t, err)

	var api1 *listening.BackendState

	for _, st := range states {
		for i, b := range st.Backends {
			if st.Name == listening.SourceYouTube && b.Name == listening.BackendYouTubeAPI {
				api1 = &st.Backends[i]
			}
		}
	}

	require.NotNil(t, api1)
	assert.True(t, api1.LastOK.IsZero(), "the Data API's line shows no success")
	require.NotNil(t, api1.LastError, "the Data API's line shows the statistics' error")
	assert.Equal(t, listening.CodeBroken, api1.LastError.Code)
	assert.Contains(t, api1.LastError.Detail, "statistics")
}

// Review round 2 of PR #1385, P2: a key saved between a call's key check and its rest is never rested by the old
// key's failure: the check and the rest are one step.
func TestReview1385KeyReplacedBetweenCheckAndRest(t *testing.T) {
	t.Parallel()

	v := newVault()
	v.secrets[listening.YouTubeAPISecret] = fakeKey

	var (
		s     *listening.Service
		armed atomic.Bool
	)

	ctx := t.Context()
	now := func() time.Time {
		// The owner saves a new key the first time the clock is read once armed: inside the rest of the old key's
		// failure.
		if armed.CompareAndSwap(true, false) {
			_ = s.SetKey(ctx, listening.SourceYouTube, listening.BackendYouTubeAPI, "a-new-test-key")
		}

		return start
	}
	s = listening.New(listening.Config{
		Platforms: listening.Sources(listening.Endpoints{}, siteClient), Now: now, Sleep: noSleep, Secrets: v,
	})

	id := listening.SourceYouTube + "/" + listening.BackendYouTubeAPI
	key := listening.KeyGeneration(s, id)

	armed.Store(true)

	until := listening.RestKeyed(s, id, key, listening.Fail(listening.CodeLimitReached, "quotaExceeded"))
	assert.True(t, until.IsZero())
	assert.Nil(t, listening.RestOf(s, id), "the new key does not inherit the old key's rest")
	assert.Equal(t, key+1, listening.KeyGeneration(s, id))
}

// Review round 2 of PR #1385, P2: the key is cut out of Google's reason too, should an answer ever echo it there.
func TestReview1385KeyInTheReasonIsNeverShown(t *testing.T) {
	t.Parallel()

	api := &dataAPI{searchStatus: http.StatusBadRequest, searchReason: "keyInvalid " + fakeKey}
	s, _ := withKey(t, newClock(), api, &ytdlp{stderr: "ERROR: yt-dlp is broken here"}, true)

	a := one(t, s, listening.SourceYouTube, "VETC")

	for _, tried := range coverageOf(t, a, listening.SourceYouTube).Streams[0].Tried {
		assert.NotContains(t, tried.Detail, fakeKey)
	}
}
