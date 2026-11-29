package listening_test

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
)

// Issue #1374: the sources the live test of v0.9.147 marked broken, each failure as it was replayed on 2026-11-29.

// The live test reads with no window (health.go test), and GitHub, arXiv and DEV made the empty start a date of year
// 1: GitHub answered `422 The year 1 in "0001-01-01" is outside the accepted range 1970 to 2970`, arXiv `500` to
// `submittedDate:[000101010000 TO …]`, and DEV was asked `top=106752` days, which answered the whole archive's top
// articles, none about the topic. With no window each asks without a date, as the APIs allow (GitHub's search takes a
// query with no `created:`, arXiv's search_query no submittedDate, Forem's `top` is optional).
func TestTheLiveTestAsksGitHubArxivAndDEVWithNoDate(t *testing.T) {
	t.Parallel()

	gh, ghURL := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("q"), "0001-01-01") {
			w.WriteHeader(http.StatusUnprocessableEntity)

			return
		}

		jsonAnswer(w, map[string]any{"items": []map[string]any{{
			"id": 1, "title": "Vietnamese input breaks the editor", "html_url": "https://github.com/acme/editor/issues/7",
			"user": map[string]any{"login": "dev"}, "created_at": "2026-11-20T10:00:00Z",
		}}})
	})
	ax, axURL := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("search_query"), "[0001") {
			w.WriteHeader(http.StatusInternalServerError)

			return
		}

		_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>http://arxiv.org/abs/2611.1</id>` +
			`<title>Vietnamese speech</title><summary>A corpus.</summary><published>2026-11-20T00:00:00Z</published>` +
			`</entry></feed>`))
	})
	dv, dvURL := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		title := "Beyond the Linear CV"
		if r.URL.Query().Get("top") == "" {
			title = "Vietnam developer meetup notes"
		}

		jsonAnswer(w, []map[string]any{{
			"id": 1, "title": title, "description": "", "url": "https://dev.to/a/b",
			"published_at": "2026-11-20T00:00:00Z", "tag_list": []string{"vietnamese"},
		}})
	})

	c := newClock()
	s := kept(t, c, nil, listening.Sources(listening.Endpoints{GitHubURL: ghURL, ArxivURL: axURL, DevToURL: dvURL},
		http.DefaultClient)...)

	for _, source := range []string{listening.SourceGitHub, listening.SourceArxiv, listening.SourceDevTo} {
		require.NoError(t, s.Test(t.Context(), source, nil, true))

		st := stateOf(t, s, source)
		assert.Equal(t, listening.GroupWorking, st.Group, "%s: %+v", source, st.LastError)
	}

	require.Len(t, gh.Requests(), 1)
	assert.Equal(t, "is:public Vietnamese in:title", gh.Requests()[0].URL.Query().Get("q"))

	require.NotEmpty(t, ax.Requests())
	assert.Equal(t, `all:"Vietnamese"`, ax.Requests()[0].URL.Query().Get("search_query"))

	require.Len(t, dv.Requests(), 1)
	assert.False(t, dv.Requests()[0].URL.Query().Has("top"), dv.Requests()[0].URL.RawQuery)
}

// With a window, the three keep asking for it as before.
func TestGitHubArxivAndDEVStillAskForTheWindow(t *testing.T) {
	t.Parallel()

	ax, axURL := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"></feed>`))
	})
	dv, dvURL := startSite(t, func(w http.ResponseWriter, _ *http.Request) { jsonAnswer(w, []any{}) })

	one(t, keyless(newClock(), listening.Endpoints{ArxivURL: axURL}), listening.SourceArxiv, "Vietnamese")
	require.NotEmpty(t, ax.Requests())
	assert.Equal(t, `all:"Vietnamese" AND submittedDate:[202610280000 TO 202611272359]`,
		ax.Requests()[0].URL.Query().Get("search_query"))

	one(t, keyless(newClock(), listening.Endpoints{DevToURL: dvURL}), listening.SourceDevTo, "vietnam")
	require.Len(t, dv.Requests(), 1)
	assert.Equal(t, "31", dv.Requests()[0].URL.Query().Get("top"))
}

// yt-dlp missing is no broken answer: the coverage says what is missing and that the control plane provides it
// (last30days prescriptions.py "ytdlp_missing", a failure of its own with its own fix; Agent-Reach NEED_SETUP,
// runtime/result.py), and the TikTok fallback that runs the same yt-dlp says the same.
func TestAMissingYtDlpSaysTheControlPlaneMustProvideIt(t *testing.T) {
	t.Parallel()

	missing := func(context.Context, ...string) ([]byte, string, error) {
		return nil, "", fmt.Errorf("the control plane has not installed its pinned yt-dlp 2026.11.23 and deno 2.9.8: "+
			"fetching yt-dlp 2026.11.23: status 503 (%w)", exec.ErrNotFound)
	}

	s := listening.New(listening.Config{Platforms: listening.Sources(listening.Endpoints{YtDlp: missing},
		http.DefaultClient), Now: newClock().Now, Sleep: noSleep})

	a := one(t, s, listening.SourceYouTube, "VETC")
	cov := coverageOf(t, a, listening.SourceYouTube)

	assert.Equal(t, listening.Code("need_setup"), cov.Code)
	assert.Contains(t, cov.Streams[0].Tried[0].Detail, "status 503", "why it is missing")
	assert.Contains(t, cov.Fix, "yt-dlp")
	assert.Contains(t, cov.Fix, "the control plane installs")
	assert.NotContains(t, cov.Fix, "usual answer")
}

// A Facebook post's page, to a reader who is not signed in, has no <time> element: its date is in the story data the
// page embeds, `"post_id":"<id>","creation_time":<unix>` (replayed on 2026-11-29 with a public Page post of VETC;
// yt-dlp reads a Facebook post's `creation_time` from the same data, extractor/facebook.py:699). Before, every
// Facebook post whose quote and identity checked stayed unverified: "its date cannot be read from the link or the
// page". The date is the story's whose post_id is the post's own: another story's date dates nothing.
func TestAFacebookPostIsDatedByItsOwnStoryInThePage(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	own := "https://www.facebook.com/vetc.vn/posts/122101731687085368/"
	other := "https://www.facebook.com/vetc.vn/posts/122101731687085999/"
	at := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC).Unix()

	page := func(id, storyID string) string {
		return `<html><head><meta property="og:url" content="https://www.facebook.com/vetc.vn/posts/` + id + `/">` +
			`<meta property="og:description" content="VETC thông báo bảo trì hệ thống"></head><body>` +
			`<script type="application/json" data-sjs>{"node_v2":{"__typename":"Story","post_id":"` + storyID +
			`","creation_time":` + fmt.Sprint(at) + `,"cix_screen":null}}</script></body></html>`
	}

	p.set(own, page("122101731687085368", "122101731687085368"))
	p.set(other, page("122101731687085999", "122101731687085000"))

	m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) {
		return answeredWith(block(1, own, "VETC", "VETC.vn", "2026-11-10", "caption", "VETC thông báo bảo trì", "none") +
			block(2, other, "VETC", "VETC.vn", "2026-11-10", "caption", "VETC thông báo bảo trì", "none")), nil
	}}

	got, err := museService(c, m, p).Search(t.Context(), plan([]string{listening.SourceFacebook}, "VETC"),
		listening.Caller{})
	require.NoError(t, err)

	require.Len(t, got.Items, 1, "%+v", got.Unverified)
	assert.Equal(t, own, got.Items[0].URL)
	assert.Equal(t, "2026-11-10", got.Items[0].PublishedAt.Format(time.DateOnly))
	assert.Equal(t, "verified: the caption holds the quote; dated 2026-11-10 by its page", got.Items[0].Check)

	require.Len(t, got.Unverified, 1)
	assert.Equal(t, other, got.Unverified[0].URL)
	assert.Contains(t, got.Unverified[0].Check, "its date cannot be read from the link or the page")
}

// Apple's CDN answers the two forms of one spelling apart: on 2026-11-29 (09:51-09:53 UTC, Vietnam's store) Shopee's
// `id=959841449/xml` held 50 reviews three times while its four JSON spellings held none. Each spelling is asked as
// XML, then JSON, as obsei asks it (sources/appstore.py:126-140), and an XML entry is read as obsei reads it
// (_from_xml: the text content, not the HTML one).
func TestTheAppStoreFeedIsAskedAsXMLThenJSON(t *testing.T) {
	t.Parallel()

	as, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search":
			jsonAnswer(w, map[string]any{"results": []map[string]any{{"trackId": 959841449, "trackName": "Shopee"}}})
		case r.URL.Path == "/vn/rss/customerreviews/id=959841449/xml":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><feed xmlns:im="http://itunes.apple.com/rss" ` +
				`xmlns="http://www.w3.org/2005/Atom"><entry><id>14844156779</id><title>Giao chậm</title>` +
				`<content type="text">Đơn giao chậm hai ngày</content><im:rating>2</im:rating>` +
				`<updated>2026-11-26T23:24:56-07:00</updated><author><name>lan</name></author>` +
				`<link rel="related" href="https://itunes.apple.com/vn/review?id=959841449&amp;type=Purple%20Software"/>` +
				`<content type="html">&lt;table&gt;</content></entry></feed>`))
		case strings.HasSuffix(r.URL.Path, "/xml"):
			emptyAppStoreXML(w)
		default:
			jsonAnswer(w, map[string]any{"feed": map[string]any{}})
		}
	})

	a := one(t, keyless(newClock(), listening.Endpoints{ITunesURL: base}), listening.SourceAppStore, "Shopee")

	var asked []string
	for _, r := range as.Requests()[1:] {
		asked = append(asked, strings.TrimPrefix(r.URL.Path, "/vn/rss/customerreviews/"))
	}

	assert.Equal(t, []string{
		"page=1/id=959841449/sortby=mostrecent/xml", "page=1/id=959841449/sortby=mostrecent/json",
		"id=959841449/sortby=mostrecent/xml", "id=959841449/sortby=mostrecent/json",
		"id=959841449/sortBy=mostRecent/xml", "id=959841449/sortBy=mostRecent/json",
		"id=959841449/xml",
		"page=2/id=959841449/sortby=mostrecent/xml", "page=2/id=959841449/sortby=mostrecent/json",
	}, asked)

	require.Len(t, a.Items, 1)
	it := a.Items[0]
	assert.Equal(t, "14844156779", it.NativeID)
	assert.Equal(t, "Giao chậm", it.Title)
	assert.Equal(t, "Đơn giao chậm hai ngày", it.Text)
	assert.Equal(t, "lan", it.Author)
	assert.Equal(t, map[string]float64{"rating": 2}, it.Engagement)
	assert.Equal(t, "https://itunes.apple.com/vn/review?id=959841449&type=Purple%20Software&reviewId=14844156779", it.URL)
	require.NotNil(t, it.PublishedAt)
	assert.Equal(t, time.Date(2026, 11, 27, 6, 24, 56, 0, time.UTC), *it.PublishedAt)
}

// emptyAppStoreXML is the feed's XML form with no review, as Apple answers a spelling it serves empty.
func emptyAppStoreXML(w http.ResponseWriter) {
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><feed xmlns="http://www.w3.org/2005/Atom"></feed>`))
}
