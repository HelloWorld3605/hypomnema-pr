package listening_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1610: each item says where its text was read, `evidence`: direct_post, archive_record, verified or
// search_card (trend-opportunity-radar's direct_post and search_card, references/scoring-contract.md:32). Every test
// here reads made-up answers only.

var evidenceLabels = []string{
	listening.EvidenceDirectPost, listening.EvidenceArchiveRecord, listening.EvidenceVerified,
	listening.EvidenceSearchCard,
}

// hasLabels checks that every answered item has one of the four labels and that no unverified lead has any.
func hasLabels(t *testing.T, a listening.Answer) {
	t.Helper()

	for _, it := range a.Items {
		assert.Contains(t, evidenceLabels, it.Evidence, "%s/%s %s has a label", it.Source, it.Backend, it.NativeID)
	}

	for _, it := range a.Unverified {
		assert.Empty(t, it.Evidence, "the unverified lead %s is no evidence", it.URL)
	}
}

// evRoute is one route that builds items, the made-up answers it reads and the label each of its items must have.
type evRoute struct {
	// routes are the source/backend pairs this row reads: a pair of registered() with no row fails the test.
	routes []string
	run    func(t *testing.T) listening.Answer
	want   func(it listening.Item) string
}

func always(label string) func(listening.Item) string {
	return func(listening.Item) string { return label }
}

// commentsDirect is a route whose comments are read from the site's own API while its videos are not.
func commentsDirect(video string) func(listening.Item) string {
	return func(it listening.Item) string {
		if it.Parent != "" {
			return listening.EvidenceDirectPost
		}

		return video
	}
}

func route(source, backend string) string { return source + "/" + backend }

// noYtDlp is a yt-dlp that is not installed: no test runs the real one.
func noYtDlp(context.Context, ...string) ([]byte, string, error) { return nil, "", exec.ErrNotFound }

// webAnswer is the web search's answer of made-up pages, each dated in the window.
func webAnswer(_ context.Context, query string, _ int) (websearch.Answer, error) {
	return websearch.Answer{Provider: "fake", Query: query, Results: []websearch.Result{
		{Title: "VETC trừ tiền hai lần", URL: "https://news.example/vetc", Snippet: "VETC trừ tiền hai lần ở trạm",
			PublishedAt: "2026-11-25T08:00:00Z"},
		{Title: "VETC lỗi đăng nhập", URL: "https://blog.example/vetc-login", Snippet: "Ứng dụng VETC báo lỗi",
			PublishedAt: "2026-11-24T08:00:00Z"},
	}}, nil
}

func evWeb(t *testing.T) listening.Answer {
	t.Helper()

	s := keyless(newClock(), listening.Endpoints{YtDlp: noYtDlp})
	a, err := s.Search(t.Context(), plan([]string{listening.SourceWeb}, "VETC"), listening.Caller{Web: webAnswer})
	require.NoError(t, err)

	return a
}

func evRedditJSON(t *testing.T) listening.Answer {
	t.Helper()

	_, redditURL := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		jsonAnswer(w, map[string]any{"data": map[string]any{"children": []map[string]any{{"data": map[string]any{
			"id": "zz9", "title": "VETC có còn ai dùng không", "selftext": "Mình vẫn dùng", "author": "lan",
			"subreddit": "VietNam", "permalink": "/r/VietNam/comments/zz9/vetc/",
			"created_utc": start.AddDate(0, 0, -2).Unix(), "score": 42, "num_comments": 17,
		}}}}})
	})

	return one(t, keyless(newClock(), listening.Endpoints{RedditURL: redditURL}), listening.SourceReddit, "VETC")
}

// evWebArctic is Reddit's web search with Arctic Shift filling one of its two threads: the other stays the card the
// search showed.
func evWebArctic(t *testing.T) listening.Answer {
	t.Helper()

	_, redditURL := startSite(t, blockedPage)
	_, arcticURL := archiveOf(t, map[string]struct {
		title string
		days  int
	}{"aaa1": {"VETC trừ tiền hai lần ở trạm Long Thành", 2}})

	a, err := redditOnly(t, newClock(), redditURL, arcticURL).Search(t.Context(),
		plan([]string{listening.SourceReddit}, "VETC"),
		listening.Caller{Web: threadsWeb([2]string{"aaa1", "VETC trừ tiền"}, [2]string{"bbb2", "VETC lỗi đăng nhập"})})
	require.NoError(t, err)

	return a
}

func evYouTubeAPI(api *dataAPI) func(t *testing.T) listening.Answer {
	return func(t *testing.T) listening.Answer {
		t.Helper()

		s, _ := withKey(t, newClock(), api, &ytdlp{stderr: "not run"}, true)
		p := plan([]string{listening.SourceYouTube}, "VETC")
		p.Topic = "VETC"

		a, err := s.Search(t.Context(), p, listening.Caller{})
		require.NoError(t, err)
		require.Equal(t, listening.BackendYouTubeAPI, coverageOf(t, a, listening.SourceYouTube).Streams[0].ServedBy)

		return a
	}
}

func evYouTubeYtDlp(t *testing.T) listening.Answer {
	t.Helper()

	y := &ytdlp{search: strings.Join([]string{
		video("v1", "VETC trừ tiền hai lần", 2, 120000, 3000, 400), video("v2", "Hướng dẫn nạp tiền VETC", 5, 900, 1, 1),
	}, "\n")}

	return one(t, keyless(newClock(), listening.Endpoints{YtDlp: y.run}), listening.SourceYouTube, "VETC")
}

func evGooglePlay(t *testing.T) listening.Answer {
	t.Helper()

	_, base := play(t, func(string) (int, string) {
		return http.StatusOK, playAnswer([][]any{
			playReview("r1", "Rain HTL", "app lỏ trừ tiền hai lần", 1, start.Add(-3*time.Hour), 4),
			playReview("r2", "Lan", "rất tốt", 5, start.AddDate(0, 0, -40), 1),
		}, "")
	})

	return one(t, keyless(newClock(), listening.Endpoints{PlayURL: base}), listening.SourceGooglePlay, "VETC")
}

func evAppStore(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search":
			jsonAnswer(w, map[string]any{"results": []map[string]any{{"trackId": 1179408386, "trackName": "VETC"}}})
		case strings.HasSuffix(r.URL.Path, "/xml"):
			emptyAppStoreXML(w)
		case strings.Contains(r.URL.Path, "/page=1/"):
			jsonAnswer(w, map[string]any{"feed": map[string]any{"entry": []any{
				appStoreEntry("a1", "minh", "Lỗi", "VETC trừ tiền sai", "1", "2026-11-26T19:42:23-07:00"),
				appStoreEntry("a2", "lan", "Ổn", "Dùng tốt", "5", "2026-09-01T10:00:00-07:00"),
			}}})
		default:
			jsonAnswer(w, map[string]any{"feed": map[string]any{}})
		}
	})

	return one(t, keyless(newClock(), listening.Endpoints{ITunesURL: base}), listening.SourceAppStore, "VETC")
}

func evHackerNews(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		jsonAnswer(w, map[string]any{"hits": []map[string]any{
			{"objectID": "1001", "title": "VETC toll app charges twice", "author": "an", "points": 50,
				"num_comments": 10, "created_at_i": start.AddDate(0, 0, -2).Unix(), "_tags": []string{"story"}},
			{"objectID": "1002", "comment_text": "<p>VETC app is down again</p>", "story_id": 1001,
				"story_title": "VETC toll app charges twice", "author": "binh",
				"created_at_i": start.AddDate(0, 0, -1).Unix(), "_tags": []string{"comment"}},
		}})
	})

	return one(t, keyless(newClock(), listening.Endpoints{AlgoliaURL: base}), listening.SourceHackerNews, "VETC toll")
}

func evGitHub(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		jsonAnswer(w, map[string]any{"items": []map[string]any{{
			"id": 1, "title": "VETC login fails on Android", "html_url": "https://github.com/acme/vetc-sdk/issues/7",
			"user": map[string]any{"login": "dev"}, "created_at": "2026-11-20T10:00:00Z", "comments": 3,
			"reactions": map[string]any{"total_count": 5}, "body": "Steps to reproduce",
		}}})
	})

	return one(t, keyless(newClock(), listening.Endpoints{GitHubURL: base}), listening.SourceGitHub, "VETC")
}

func evArxiv(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">%s</feed>`,
			fmt.Sprintf(arxivEntry, "2611.0001v1", "Vietnamese speech recognition", "We study ASR.",
				"2026-11-20T10:00:00Z", "2611.0001v1", "Nguyen A"))
	})

	return one(t, keyless(newClock(), listening.Endpoints{ArxivURL: base}), listening.SourceArxiv, "vietnamese speech")
}

func evTechmeme(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, "<html><body>"+techmemeItem+"</body></html>", "https://news.example/vetc-ipo",
			"VETC operator files for an IPO in Hanoi", "The toll operator said.", "Nov 26, 2026, 4:35 PM")
	})

	return one(t, keyless(newClock(), listening.Endpoints{TechmemeURL: base}), listening.SourceTechmeme, "VETC")
}

func evDevTo(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		jsonAnswer(w, []map[string]any{{
			"id": 1, "title": "Building a VETC toll payment client", "description": "Notes on the VETC API",
			"url": "https://dev.to/an/vetc", "published_at": "2026-11-20T10:00:00Z", "public_reactions_count": 12,
			"comments_count": 2, "user": map[string]any{"username": "an"},
		}})
	})

	return one(t, keyless(newClock(), listening.Endpoints{DevToURL: base}), listening.SourceDevTo, "VETC toll")
}

func evBluesky(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		jsonAnswer(w, map[string]any{"posts": []map[string]any{{
			"uri":       "at://did:plc:abc/app.bsky.feed.post/3kxyz",
			"author":    map[string]any{"handle": "minh.bsky.social"},
			"record":    map[string]any{"text": "VETC trừ tiền hai lần", "createdAt": "2026-11-25T08:00:00Z"},
			"indexedAt": "2026-11-25T08:00:01Z", "likeCount": 7,
		}}})
	})

	return one(t, keyless(newClock(), listening.Endpoints{BlueskyURL: base}), listening.SourceBluesky, "VETC")
}

// evToutiao reads Toutiao's search cards and its hot board, both only headlines and excerpts.
func evToutiao(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html><body>"+
				toutiaoCard("7712276526502363657", "VETC thu phí", "金融界", start.AddDate(0, 0, -2), 583, 3, 3)+
				"</body></html>")
		case "/hot-event/hot-board/":
			jsonAnswer(w, map[string]any{"data": []map[string]any{{
				"Title": "VETC 收费争议", "Url": "https://www.toutiao.com/trending/771/", "HotValue": "10426",
				"ClusterIdStr": "771",
			}}})
		default:
			http.NotFound(w, r)
		}
	})

	s := keyless(newClock(), listening.Endpoints{ToutiaoURL: base, ToutiaoHotURL: base})

	return pinned(t, s, listening.SourceToutiao, listening.BackendToutiao, "VETC")
}

func evBilibili(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startBilibili(t, biliResults, biliResults)

	return one(t, keyless(newClock(), listening.Endpoints{BilibiliURL: base}), listening.SourceBilibili, "VETC")
}

func evCareers(t *testing.T) listening.Answer {
	t.Helper()

	_, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		if r.URL.Path == "/careers" {
			_, _ = io.WriteString(w, jobPage("Backend Engineer", "Hà Nội", "2026-11-22",
				"Phát triển dịch vụ Go xử lý giao dịch ETC"))

			return
		}

		http.NotFound(w, r)
	})

	web := func(context.Context, string, int) (websearch.Answer, error) {
		return websearch.Answer{Provider: "fake", Results: []websearch.Result{
			{Title: "Tuyển dụng VETC", URL: base + "/careers"},
		}}, nil
	}

	a, err := keyless(newClock(), listening.Endpoints{}).Search(t.Context(),
		plan([]string{listening.SourceCareers}, "VETC"), listening.Caller{Web: web})
	require.NoError(t, err)

	return a
}

// evMuse is Muse's Threads posts: one passes the check, one is a lead its check could not bear out.
func evMuse(t *testing.T) listening.Answer {
	t.Helper()

	p := newPages(t)
	good := threadsURL("minhtiensg", codeNov4)
	image := threadsURL("lalamwg123", codeNov14)
	p.post(good, good, "App VETC vừa gửi thông báo, mời mua bảo hiểm.")
	p.post(image, image, "📢 XE CHƯA CÓ THẺ VETC? DÁN NGAY THÔI!")

	text := block(1, good, "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "App VETC vừa gửi thông báo,",
		"none") + block(2, image, "@lalamwg123", "@lalamwg123", "2026-11-14", "image_text",
		"DÁN THẺ eTag VETC Nhanh chóng", "none")
	m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) { return answeredWith(text), nil }}

	a, err := museService(newClock(), m, p).Search(t.Context(), plan([]string{listening.SourceThreads}, "VETC"),
		listening.Caller{})
	require.NoError(t, err)
	require.Len(t, a.Unverified, 1, "the post whose quote is an image's text is a lead")

	return a
}

func evX(t *testing.T) listening.Answer {
	t.Helper()

	rig := newSignedRig(t)
	rig.signInX(t)
	rig.x.tweets = []map[string]any{tweet(snowflake(start.Add(-72*time.Hour)), "rider", "VETC charged me twice", 40)}

	a := rig.search(t, listening.SourceX)
	require.Equal(t, listening.BackendXGraphQL, coverageOf(t, a, listening.SourceX).Streams[0].ServedBy)

	return a
}

func evLinkedIn(t *testing.T) listening.Answer {
	t.Helper()

	rig := newSignedRig(t)
	urn := fmt.Sprintf("urn:li:activity:%d", time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC).UnixMilli()<<22)
	signInLinkedIn(t, rig, &pageFake{snapshot: linkedInPosts(urn)})

	a := rig.search(t, listening.SourceLinkedIn)
	require.Equal(t, listening.BackendRenderedPage, coverageOf(t, a, listening.SourceLinkedIn).Streams[0].ServedBy)

	return a
}

// evTikTokWebAPI is TikTok's web API as the account: a video and its top comment.
func evTikTokWebAPI(t *testing.T) listening.Answer {
	t.Helper()

	rig := newTikTokRig(t)
	recent := start.Add(-24 * time.Hour)
	id := tiktokID(recent, 1)

	rig.tab.answer = func(address string) map[string]any {
		u, _ := url.Parse(address)

		switch u.Path {
		case "/api/search/item/full/":
			return tiktokBody(map[string]any{"status_code": 0, "has_more": 0, "item_list": []any{
				tiktokVideo(id, "top.one", "VETC thu phí sai", recent, "120000"),
			}})
		case "/api/comment/list/":
			return tiktokBody(map[string]any{"status_code": 0, "comments": []any{map[string]any{
				"cid": id + "1", "text": "VETC trừ tiền hai lần ở trạm", "digg_count": 9,
				"create_time": recent.Add(time.Minute).Unix(), "user": map[string]any{"unique_id": "viewer"},
			}}})
		}

		return map[string]any{"status": 404, "body": ""}
	}

	rig.signIn(t)

	a := rig.search(t)
	require.Equal(t, listening.BackendWebAPI, coverageOf(t, a, listening.SourceTikTok).Streams[0].ServedBy)

	return a
}

func evTikTokYtDlp(t *testing.T) listening.Answer {
	t.Helper()

	rig, _ := tiktokYtDlpSearchRig(t)

	a := rig.search(t)
	require.Equal(t, listening.BackendYtDlp, coverageOf(t, a, listening.SourceTikTok).Streams[0].ServedBy)

	return a
}

func evZhihuAPI(t *testing.T) listening.Answer {
	t.Helper()

	rig := newCNRig(t)
	signInZhihu(t, rig)
	rig.zhihu.set(func(*http.Request) (int, string) { return 200, zhihuResults(t, start.Add(-72*time.Hour)) })

	a := rig.search(t, listening.SourceZhihu)
	require.Equal(t, listening.BackendZhihuAPI, coverageOf(t, a, listening.SourceZhihu).Streams[0].ServedBy)

	return a
}

func evZhihuPage(t *testing.T) listening.Answer {
	t.Helper()

	rig := newCNRig(t)
	signInZhihu(t, rig)
	rig.zhihu.set(func(*http.Request) (int, string) { return 200, `{"error":{"code":10003,"message":"x"}}` })
	rig.page("listening:zhihu", &pageFake{
		respond: func(string, int) []browser.Response {
			return []browser.Response{{URL: "https://www.zhihu.com/api/v4/search_v3?q=x", Status: 200, RequestID: "s1"}}
		},
		bodies: map[string]string{"s1": zhihuResults(t, start.Add(-24*time.Hour))},
		eval: func(string, string) any {
			return map[string]any{"href": "https://www.zhihu.com/search", "ready": "complete", "text": ""}
		},
	})

	a := rig.search(t, listening.SourceZhihu)
	require.Equal(t, listening.BackendZhihuPage, coverageOf(t, a, listening.SourceZhihu).Streams[0].ServedBy)

	return a
}

func evWeiboAPI(t *testing.T) listening.Answer {
	t.Helper()

	rig := newCNRig(t)
	require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceWeibo))
	rig.weibo.set(weiboAnswers(true, func() (int, string) { return 200, weiboCards(t) }))
	require.NoError(t, rig.svc.PasteCookies(t.Context(), listening.SourceWeibo, "SUB=account-sub", ""))

	a := rig.search(t, listening.SourceWeibo)
	require.Equal(t, listening.BackendWeiboAPI, coverageOf(t, a, listening.SourceWeibo).Streams[0].ServedBy)

	return a
}

func evWeiboPage(t *testing.T) listening.Answer {
	t.Helper()

	rig := newCNRig(t)
	require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceWeibo))
	rig.weibo.set(weiboAnswers(true, func() (int, string) { return 200, weiboCards(t) }))
	require.NoError(t, rig.svc.PasteCookies(t.Context(), listening.SourceWeibo, "SUB=account-sub", ""))
	rig.weibo.set(weiboAnswers(true, func() (int, string) { return http.StatusInternalServerError, "" }))

	tab := &weiboTab{clock: rig.clock}
	tab.answer = tab.answers(t)
	rig.page("listening:weibo", tab.page())

	a := rig.search(t, listening.SourceWeibo)
	require.Equal(t, listening.BackendWeiboPage, coverageOf(t, a, listening.SourceWeibo).Streams[0].ServedBy)

	return a
}

func evDouyin(t *testing.T) listening.Answer {
	t.Helper()

	rig := newCNRig(t)
	signInDouyin(t, rig)
	rig.page("listening:douyin", douyinPage(asJSON(t, map[string]any{"status_code": 0, "has_more": 0, "data": []any{
		map[string]any{"type": 1, "aweme_info": map[string]any{
			"aweme_id": "7300000000000000009", "desc": "越南 ETC", "create_time": start.Add(-48 * time.Hour).Unix(),
			"author": map[string]any{"nickname": "抖音用户"}, "statistics": map[string]any{"play_count": 1000},
		}},
	}})))

	a := rig.search(t, listening.SourceDouyin)
	require.Equal(t, listening.BackendDouyinPage, coverageOf(t, a, listening.SourceDouyin).Streams[0].ServedBy)

	return a
}

func evXiaohongshu(t *testing.T) listening.Answer {
	t.Helper()

	rig := newCNRig(t)
	signInXiaohongshu(t, rig)

	tab := &xhsTab{answer: `{"code":0,"success":true,"data":{"items":[{}],"has_more":true}}`, feeds: []any{
		map[string]any{"id": "0123456789abcdef01234567", "xsecToken": "tok=", "modelType": "note",
			"noteCard": map[string]any{"displayTitle": "越南旅行", "user": map[string]any{"nickname": "小红"}}},
	}}
	rig.page("listening:xiaohongshu", tab.page(t))

	a := rig.search(t, listening.SourceXiaohongshu)
	require.Equal(t, listening.BackendXiaohongshuPage,
		coverageOf(t, a, listening.SourceXiaohongshu).Streams[0].ServedBy)

	return a
}

// siteSearchLinks are a post's address on each signed-in source, as the web search finds it.
var siteSearchLinks = map[string]string{
	"site:x.com": "https://x.com/someone/status/" + snowflake(start.Add(-48*time.Hour)),
	"site:linkedin.com/posts": fmt.Sprintf("https://www.linkedin.com/posts/someone_vetc-activity-%d-AbCd",
		start.Add(-48*time.Hour).UnixMilli()<<22),
	"site:tiktok.com":      "https://www.tiktok.com/@viewer.one/video/" + tiktokID(start.Add(-72*time.Hour), 7),
	"site:zhihu.com":       "https://www.zhihu.com/question/123/answer/456",
	"site:weibo.com":       "https://weibo.com/1001/Abcdef123",
	"site:douyin.com":      "https://www.douyin.com/video/7300000000000000001",
	"site:xiaohongshu.com": "https://www.xiaohongshu.com/explore/0123456789abcdef01234567",
}

// evSiteSearch reads one signed-in source whose account is not signed in: the web search's cards of its posts serve.
func evSiteSearch(source string) func(t *testing.T) listening.Answer {
	return func(t *testing.T) listening.Answer {
		t.Helper()

		e := listening.Endpoints{YtDlp: noYtDlp}
		s := listening.New(listening.Config{
			Platforms: append(listening.SignedSources(e, siteClient), listening.SignedChineseSources(e, siteClient)...),
			Now:       newClock().Now, Sleep: noSleep, DB: migrated(t), Browser: newBrowser(), Secrets: newVault(),
		})
		require.NoError(t, s.Consent(t.Context(), source))

		web := func(_ context.Context, query string, _ int) (websearch.Answer, error) {
			for site, link := range siteSearchLinks {
				if strings.HasPrefix(query, site+" ") {
					return websearch.Answer{Provider: "fake", Results: []websearch.Result{
						{URL: link, Title: "a post", Snippet: "VETC thu phí sai"},
					}}, nil
				}
			}

			return websearch.Answer{}, websearch.ErrNoResults
		}

		p := plan([]string{source}, "VETC")
		p.WindowDays = 30

		a, err := s.Search(t.Context(), p, listening.Caller{Web: web})
		require.NoError(t, err)
		require.Equal(t, listening.BackendSiteSearch, coverageOf(t, a, source).Streams[0].ServedBy)

		return a
	}
}

// evRoutes are every route of the issue's table.
func evRoutes() map[string]evRoute {
	direct, card := listening.EvidenceDirectPost, listening.EvidenceSearchCard

	rows := map[string]evRoute{
		"web search cards": {routes: []string{route(listening.SourceWeb, listening.BackendWebSearch)}, run: evWeb,
			want: always(card)},
		"reddit json posts": {
			routes: []string{route(listening.SourceReddit, listening.BackendRedditJSON)}, run: evRedditJSON,
			want: always(direct),
		},
		"reddit threads filled by arctic shift or only searched": {
			routes: []string{route(listening.SourceReddit, listening.BackendWebArctic)}, run: evWebArctic,
			want: func(it listening.Item) string {
				if it.NativeID == "aaa1" {
					return listening.EvidenceArchiveRecord
				}

				return card
			},
		},
		"youtube data api with the videos' details": {
			routes: []string{route(listening.SourceYouTube, listening.BackendYouTubeAPI)},
			run:    evYouTubeAPI(&dataAPI{}), want: always(direct),
		},
		"youtube data api whose videos.list failed": {
			run: evYouTubeAPI(&dataAPI{videosStatus: http.StatusInternalServerError}), want: commentsDirect(card),
		},
		"youtube yt-dlp": {
			routes: []string{route(listening.SourceYouTube, listening.BackendYtDlp)}, run: evYouTubeYtDlp,
			want: always(direct),
		},
		"google play reviews": {
			routes: []string{route(listening.SourceGooglePlay, listening.BackendPlay)}, run: evGooglePlay,
			want: always(direct),
		},
		"app store reviews": {
			routes: []string{route(listening.SourceAppStore, listening.BackendAppStore)}, run: evAppStore,
			want: always(direct),
		},
		"hacker news": {
			routes: []string{route(listening.SourceHackerNews, listening.BackendAlgolia)}, run: evHackerNews,
			want: always(direct),
		},
		"github": {routes: []string{route(listening.SourceGitHub, listening.BackendGitHub)}, run: evGitHub,
			want: always(direct)},
		"arxiv abstracts": {routes: []string{route(listening.SourceArxiv, listening.BackendArxiv)}, run: evArxiv,
			want: always(direct)},
		"techmeme headlines": {
			routes: []string{route(listening.SourceTechmeme, listening.BackendTechmeme)}, run: evTechmeme,
			want: always(card),
		},
		"dev.to descriptions": {routes: []string{route(listening.SourceDevTo, listening.BackendForem)}, run: evDevTo,
			want: always(card)},
		"bluesky": {routes: []string{route(listening.SourceBluesky, listening.BackendAppView)}, run: evBluesky,
			want: always(direct)},
		"toutiao cards and hot board": {
			routes: []string{route(listening.SourceToutiao, listening.BackendToutiao)}, run: evToutiao,
			want: always(card),
		},
		"bilibili": {routes: []string{route(listening.SourceBilibili, listening.BackendBilibili)}, run: evBilibili,
			want: always(card)},
		"careers job postings": {
			routes: []string{route(listening.SourceCareers, listening.BackendCareers)}, run: evCareers,
			want: always(direct),
		},
		// Facebook, Instagram and Threads are one route: Muse's answer checked by opening each link (verify.go).
		"muse posts that pass the check": {
			routes: []string{
				route(listening.SourceThreads, listening.BackendMuse),
				route(listening.SourceFacebook, listening.BackendMuse),
				route(listening.SourceInstagram, listening.BackendMuse),
			},
			run: evMuse, want: always(listening.EvidenceVerified),
		},
		"x as the account": {routes: []string{route(listening.SourceX, listening.BackendXGraphQL)}, run: evX,
			want: always(direct)},
		"linkedin as the account": {
			routes: []string{route(listening.SourceLinkedIn, listening.BackendRenderedPage)}, run: evLinkedIn,
			want: always(direct),
		},
		"tiktok web api videos and comments": {
			routes: []string{route(listening.SourceTikTok, listening.BackendWebAPI)}, run: evTikTokWebAPI,
			want: always(direct),
		},
		"tiktok yt-dlp": {routes: []string{route(listening.SourceTikTok, listening.BackendYtDlp)},
			run: evTikTokYtDlp, want: always(direct)},
		"zhihu api excerpts": {routes: []string{route(listening.SourceZhihu, listening.BackendZhihuAPI)},
			run: evZhihuAPI, want: always(card)},
		"zhihu page excerpts": {routes: []string{route(listening.SourceZhihu, listening.BackendZhihuPage)},
			run: evZhihuPage, want: always(card)},
		"weibo api": {routes: []string{route(listening.SourceWeibo, listening.BackendWeiboAPI)}, run: evWeiboAPI,
			want: always(direct)},
		"weibo page": {routes: []string{route(listening.SourceWeibo, listening.BackendWeiboPage)}, run: evWeiboPage,
			want: always(direct)},
		"douyin page": {routes: []string{route(listening.SourceDouyin, listening.BackendDouyinPage)}, run: evDouyin,
			want: always(direct)},
		"xiaohongshu titles": {
			routes: []string{route(listening.SourceXiaohongshu, listening.BackendXiaohongshuPage)},
			run:    evXiaohongshu, want: always(card),
		},
	}

	for site := range siteSearchLinks {
		source := map[string]string{
			"site:x.com": listening.SourceX, "site:linkedin.com/posts": listening.SourceLinkedIn,
			"site:tiktok.com": listening.SourceTikTok, "site:zhihu.com": listening.SourceZhihu,
			"site:weibo.com": listening.SourceWeibo, "site:douyin.com": listening.SourceDouyin,
			"site:xiaohongshu.com": listening.SourceXiaohongshu,
		}[site]
		rows["site search of "+source] = evRoute{
			routes: []string{route(source, listening.BackendSiteSearch)}, run: evSiteSearch(source), want: always(card),
		}
	}

	return rows
}

// Design table "Which label each route gives": every route of every registered source gives its items the label the
// table names, fallbacks and partial reads included, and no answered item is without one.
func TestEveryRouteSaysWhereItsTextWasRead(t *testing.T) {
	rows := evRoutes()

	covered := map[string]bool{}
	for _, row := range rows {
		for _, r := range row.routes {
			covered[r] = true
		}
	}

	for _, p := range registered() {
		for _, b := range p.Backends {
			assert.True(t, covered[route(p.Name, b.Name)], "the route %s/%s has no row", p.Name, b.Name)
		}
	}

	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			a := row.run(t)
			require.NotEmpty(t, a.Items, "the route answered items")
			hasLabels(t, a)

			for _, it := range a.Items {
				assert.Equal(t, row.want(it), it.Evidence, "%s/%s %s", it.Source, it.Backend, it.NativeID)
			}
		})
	}
}

// Design "The answer has evidence and no item-level direct; unverified items have neither".
func TestTheAnswerSaysEvidenceAndNoLongerDirect(t *testing.T) {
	raw, err := json.Marshal(evMuse(t))
	require.NoError(t, err)

	var answer struct {
		Items      []map[string]any `json:"items"`
		Unverified []map[string]any `json:"unverified"`
	}

	require.NoError(t, json.Unmarshal(raw, &answer))
	require.NotEmpty(t, answer.Items)
	require.NotEmpty(t, answer.Unverified)

	for _, it := range answer.Items {
		assert.Equal(t, listening.EvidenceVerified, it["evidence"])
		assert.NotContains(t, it, "direct")
	}

	for _, it := range answer.Unverified {
		assert.NotContains(t, it, "evidence")
		assert.NotContains(t, it, "direct")
	}
}

// Design "When labels change", the full read: a web page read becomes direct_post, one whose read fails stays the
// search's card; a Reddit card read from Arctic Shift becomes archive_record; an archive copy and a Reddit post keep
// their labels and are not fetched again, even when only their comments fail.
func TestAFullReadLabelsOnlyWhatItRead(t *testing.T) {
	t.Parallel()

	arctic, arcticURL := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/posts/ids":
			jsonAnswer(w, map[string]any{"data": []map[string]any{{
				"id": r.URL.Query().Get("ids"), "title": "VETC trừ tiền ở trạm Long Thành",
				"selftext": "Bị trừ 2 lần ở trạm Long Thành.", "author": "an", "subreddit": "VietNam",
				"created_utc": day(3).Unix(),
			}}})
		case "/api/comments/tree":
			if r.URL.Query().Get("link_id") == "t3_post1" {
				w.WriteHeader(http.StatusInternalServerError)

				return
			}

			jsonAnswer(w, map[string]any{"data": []any{}})
		default:
			http.NotFound(w, r)
		}
	})

	thread := func(id, title, evidence string, daysAgo int) listening.Item {
		it := authored(id, title, "u/"+id, daysAgo)
		it.URL = "https://www.reddit.com/r/VietNam/comments/" + id + "/x/"
		it.Text, it.Evidence = title+" ở trạm", evidence

		return it
	}

	page := func(address, title string, daysAgo int) listening.Item {
		it := webPost(address, title, "", daysAgo)
		it.URL, it.Evidence = address, listening.EvidenceSearchCard

		return it
	}

	reddit := listening.Sources(listening.Endpoints{ArcticURL: arcticURL}, siteClient)[1]
	platforms := []listening.Platform{
		{Name: listening.SourceReddit, Read: reddit.Read, Backends: []listening.Backend{(&backend{items: []listening.Item{
			thread("card1", "Thẻ dán VETC bong ra", listening.EvidenceSearchCard, 1),
			thread("arch1", "Nạp tiền VETC mất phí", listening.EvidenceArchiveRecord, 2),
			thread("post1", "Tổng đài VETC không nghe máy", listening.EvidenceDirectPost, 3),
		}}).spec("fake", "r")}},
		webSource(page("https://a.example/read", "VETC mở thêm làn ETC", 1),
			page("https://a.example/gone", "VETC đổi giá thẻ dán", 2),
			page("https://voz.vn/t/vetc.1/", "Thớt VETC hoàn tiền chậm", 3)),
	}

	web := pages{"https://a.example/read": {Content: "VETC mở thêm làn ETC ở trạm Long Thành."}}
	m := &fakeModel{answer: steps(nil, nil, readsAll(nil))}
	p := plan([]string{listening.SourceReddit, listening.SourceWeb}, "VETC")
	p.Topic = "VETC"

	a, err := withModel(newClock(), listening.ModelOff, "", platforms...).
		Search(t.Context(), p, listening.Caller{Model: m.Model, Fetch: web.fetch})
	require.NoError(t, err)
	require.Equal(t, listening.StepModel, a.Pass.Read.State, a.Pass.Read.Reason)
	hasLabels(t, a)

	for title, want := range map[string]string{
		"Thẻ dán VETC bong ra":         listening.EvidenceArchiveRecord,
		"Nạp tiền VETC mất phí":        listening.EvidenceArchiveRecord,
		"Tổng đài VETC không nghe máy": listening.EvidenceDirectPost,
		"VETC mở thêm làn ETC":         listening.EvidenceDirectPost,
		"VETC đổi giá thẻ dán":         listening.EvidenceSearchCard,
		"Thớt VETC hoàn tiền chậm":     listening.EvidenceSearchCard,
	} {
		assert.Equal(t, want, itemByTitle(t, a, title).Evidence, title)
	}

	var posts []string

	for _, r := range arctic.Requests() {
		if r.URL.Path == "/api/posts/ids" {
			posts = append(posts, r.URL.Query().Get("ids"))
		}
	}

	assert.Equal(t, []string{"card1"}, posts, "only the search's card is fetched from the archive")
	assert.Contains(t, a.Pass.Read.Detail, "read in part", "the direct post's comments failed")
}

// evCopy is a copy of one post as a route gives it.
func evCopy(source, id, address, text, evidence string) listening.Item {
	at := start.AddDate(0, 0, -1)

	return listening.WithBody(listening.Item{
		Source: source, NativeID: id, URL: address, Title: "VETC trừ tiền", Text: text, Evidence: evidence,
		PublishedAt: &at,
	})
}

// Design "When labels change", two copies of one post: the text, the text kept for the full read and the label come
// from one copy, the first in direct_post, verified, archive_record, search_card, then the longer text, in either
// order; near-duplicates that are different posts each keep their own.
func TestMergedCopiesKeepTheirTextWithItsLabel(t *testing.T) {
	t.Parallel()

	const address = "https://www.reddit.com/r/VietNam/comments/abc123/x/"

	longCard := "VETC trừ tiền hai lần ở trạm Long Thành, ai cũng bị, tổng đài hẹn bảy ngày, đọc thêm trong thớt dài này"

	for name, tc := range map[string]struct {
		copies []listening.Item
		want   listening.Item
	}{
		"a longer card and a shorter direct post at one address": {
			copies: []listening.Item{
				evCopy(listening.SourceWeb, address, address, longCard, listening.EvidenceSearchCard),
				evCopy(listening.SourceReddit, "abc123", address, "Bị trừ 2 lần.", listening.EvidenceDirectPost),
			},
			want: listening.Item{Text: "Bị trừ 2 lần.", Evidence: listening.EvidenceDirectPost},
		},
		"an archive copy and a direct post of one thread": {
			copies: []listening.Item{
				evCopy(listening.SourceReddit, "abc123", address, longCard, listening.EvidenceArchiveRecord),
				evCopy(listening.SourceReddit, "abc123", address, "Bị trừ 2 lần.", listening.EvidenceDirectPost),
			},
			want: listening.Item{Text: "Bị trừ 2 lần.", Evidence: listening.EvidenceDirectPost},
		},
		"a verified post and an archive copy at one address": {
			copies: []listening.Item{
				evCopy(listening.SourceReddit, "abc123", address, longCard, listening.EvidenceArchiveRecord),
				evCopy(listening.SourceThreads, "p1", address, "Bị trừ 2 lần.", listening.EvidenceVerified),
			},
			want: listening.Item{Text: "Bị trừ 2 lần.", Evidence: listening.EvidenceVerified},
		},
		"two cards of one page: the longer text": {
			copies: []listening.Item{
				evCopy(listening.SourceWeb, address, address, "Bị trừ 2 lần.", listening.EvidenceSearchCard),
				evCopy(listening.SourceWeb, address, address, longCard, listening.EvidenceSearchCard),
			},
			want: listening.Item{Text: longCard, Evidence: listening.EvidenceSearchCard},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, order := range [][]listening.Item{tc.copies, {tc.copies[1], tc.copies[0]}} {
				out := listening.Dedupe(slices.Clone(order))
				require.Len(t, out, 1)
				assert.Equal(t, tc.want.Text, out[0].Text)
				assert.Equal(t, tc.want.Text, listening.Body(out[0]), "the full read reads the same copy")
				assert.Equal(t, tc.want.Evidence, out[0].Evidence)
			}
		})
	}

	t.Run("near-duplicates by different authors", func(t *testing.T) {
		t.Parallel()

		card := evCopy(listening.SourceWeb, "https://a.example/1", "https://a.example/1",
			"VETC trừ tiền hai lần ở trạm Long Thành hôm qua lúc chiều tối", listening.EvidenceSearchCard)
		card.Author = "lan"
		other := evCopy(listening.SourceWeb, "https://b.example/2", "https://b.example/2",
			"VETC trừ tiền hai lần ở trạm Long Thành hôm qua lúc chiều tối mình cũng bị y hệt", listening.EvidenceDirectPost)
		other.Author = "minh"

		for _, order := range [][]listening.Item{{card, other}, {other, card}} {
			out := listening.Dedupe(slices.Clone(order))
			require.Len(t, out, 1, "the second is a near-duplicate of the first")
			assert.Equal(t, order[0].Text, out[0].Text, "the kept item keeps its own words")
			assert.Equal(t, order[0].Text, listening.Body(out[0]))
			assert.Equal(t, order[0].Evidence, out[0].Evidence)
			assert.Equal(t, order[0].URL, out[0].URL, "which item is kept does not change")
		}
	})
}

// Design "Cluster audit": a cluster passes direct_source with one direct_post, archive_record or verified member,
// never with search cards alone. Each case is a cluster of three copies of what one route gives, three authors, every
// member core: only direct_source can fail, so each result shows this one change.
func TestTheAuditCountsWhereTheTextWasRead(t *testing.T) {
	only := func(run func(*testing.T) listening.Answer, keep func(listening.Item) bool) func(*testing.T) listening.Item {
		return func(t *testing.T) listening.Item {
			t.Helper()

			for _, it := range run(t).Items {
				if keep == nil || keep(it) {
					return it
				}
			}

			require.FailNow(t, "the route gave no such item")

			return listening.Item{}
		}
	}

	comment := func(it listening.Item) bool { return it.Parent != "" }

	for _, tc := range []struct {
		name   string
		item   func(*testing.T) listening.Item
		passes bool
	}{
		{"only Hacker News", only(evHackerNews, nil), true},
		{"only YouTube comments", only(evYouTubeAPI(&dataAPI{}), comment), true},
		{"only reviews", only(evGooglePlay, nil), true},
		{"only Muse posts", only(evMuse, nil), true},
		{"only Xiaohongshu", only(evXiaohongshu, nil), false},
		{"only Zhihu", only(evZhihuAPI, nil), false},
		{"only cards", only(evWeb, nil), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := tc.item(t)

			var items []listening.Item

			for _, author := range []string{"lan", "minh", "hoa"} {
				member := it
				member.Author, member.Fit = author, listening.FitCore
				items = append(items, member)
			}

			got := listening.AuditOf([]int{0, 1, 2}, items)

			if tc.passes {
				assert.Equal(t, listening.AuditPassed, got.Status, "%+v", got)
				assert.Equal(t, 3, got.Direct)
			} else {
				assert.Equal(t, listening.AuditFailed, got.Status)
				assert.Equal(t, []string{"direct_source"}, got.Failed)
				assert.Zero(t, got.Direct)
			}
		})
	}
}
