package listening_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
)

// Issue #1383: the Muse sources' link checks and the signed-in sources follow the references, or keep what was
// measured on real public pages (the pull request's table).

// museSearch runs one search of source with Muse answering answers in turn, NO POSTS FOUND after them.
func museSearch(t *testing.T, c *clock, p *postPages, source string, answers ...muse.Result) (listening.Answer,
	*fakeMuse,
) {
	t.Helper()

	m := &fakeMuse{answer: func(n int, _ muse.Question) (muse.Result, error) {
		if n < len(answers) {
			return answers[n], nil
		}

		return answeredWith("NO POSTS FOUND"), nil
	}}

	got, err := museService(c, m, p).Search(t.Context(), plan([]string{source}, "VETC"), listening.Caller{})
	require.NoError(t, err)

	return got, m
}

// checks are the answer's posts by their address: the Check each was given.
func checks(a listening.Answer) map[string]string {
	out := map[string]string{}
	for _, it := range append(append([]listening.Item(nil), a.Items...), a.Unverified...) {
		out[it.URL] = it.Check
	}

	return out
}

// threadsPage is a Threads post's page as a reader who is not signed in gets it (measured 2026-11-29, six posts):
// its og tags and a time element whose datetime is the post's own.
func threadsPage(address, caption, datetime string) string {
	return `<html><head><meta property="og:url" content="` + address + `" /><meta property="og:description" content="` +
		caption + `" /></head><body><time dateTime="` + datetime + `" title="x">Nov 5, 2026</time></body></html>`
}

// A Threads post is dated by its page's time element, never by its shortcode: on 2026-11-29 the six public posts'
// pages each had one, equal to the shortcode's date to the second, so the shortcode, which no reference decodes for
// Threads (last30days decodes Instagram's and TikTok's only, shortform_oss.py:129-160), added nothing.
func TestReview1383AThreadsPostIsDatedByItsPage(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	a := threadsURL("minhtiensg", codeNov4) // its shortcode says 2026-11-04
	p.set(a, threadsPage(a, "App VETC vừa gửi thông báo", "2026-11-05T10:00:00.000Z"))

	got, _ := museSearch(t, c, p, listening.SourceThreads, answeredWith(block(1, a, "@minhtiensg", "@minhtiensg",
		"2026-11-05", "caption", "App VETC vừa gửi thông báo", "none")))

	require.Len(t, got.Items, 1, "%+v", got.Unverified)
	assert.Equal(t, "2026-11-05", got.Items[0].PublishedAt.Format(time.DateOnly))
	assert.Contains(t, got.Items[0].Check, "by its page")
}

// The date Muse gave is not compared with the page's: the window is checked on the page's date alone. On 2026-11-29
// Muse's dates of its ten real Threads posts (thread 42a947cb, 2026-11-27) were within a day of their pages' for 10 of
// 10, so the comparison, which no reference makes (grok_x._validate_items checks only the id's date), rejected
// nothing and prevented no error; Muse giving no date in the form asked rejects nothing either.
func TestReview1383MusesDateIsNotComparedWithThePage(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	far := threadsURL("tuong_2904", codeNov2)
	none := threadsURL("coccoc.official", codeNov8)
	p.set(far, threadsPage(far, "Chào mừng em về vs đội của a", "2026-11-02T09:13:56.000Z"))
	p.set(none, threadsPage(none, "Vào web đọc truyện", "2026-11-08T13:41:35.000Z"))

	got, _ := museSearch(t, c, p, listening.SourceThreads, answeredWith(
		block(1, far, "@tuong_2904", "@tuong_2904", "2026-11-12", "caption", "Chào mừng em về vs đội của a", "none")+
			block(2, none, "@coccoc.official", "@coccoc.official", "last week", "caption", "Vào web đọc truyện", "none")))

	why := checks(got)
	require.Len(t, got.Items, 2, "%v", why)
	assert.Contains(t, why[far], "dated 2026-11-02 by its page")
	assert.Contains(t, why[none], "dated 2026-11-08 by its page")
}

// A password field alone is no sign-in page for a reader who is not signed in: radar's rule is for a signed-in
// browser (run_facebook_opencli_capture.py:101). On 2026-11-29 none of 19 public post pages had one in their HTML,
// the two sign-in pages also had /login in their path, and Facebook's rendered page of a good post had two (its
// sign-in form). The sign-in path still fails a post.
func TestReview1383APasswordFieldAloneIsNoSignInPage(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	a := threadsURL("minhtiensg", codeNov4)
	p.set(a, `<html><head><meta property="og:url" content="`+a+`" /><meta property="og:description" content="App VETC `+
		`vừa gửi" /></head><body><time datetime="2026-11-04T14:07:32.000Z"></time><form><input type="password" />`+
		`</form></body></html>`)

	got, _ := museSearch(t, c, p, listening.SourceThreads,
		answeredWith(block(1, a, "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "App VETC vừa gửi", "none")))

	require.Len(t, got.Items, 1, "%v", checks(got))
}

// A page whose time label is not a date keeps its post, undated: radar keeps a detail with a visible time label and
// leaves published_at empty unless the label is ISO (run_facebook_opencli_capture.py:246-268).
func TestReview1383ATimeLabelThatIsNoDateKeepsThePostUndated(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	a := "https://www.facebook.com/Lycoccafe/posts/1480501950751082/"
	p.set(a, `<html><head><meta property="og:url" content="`+a+`" /><meta property="og:description" content="Iced `+
		`coffee 270.ml" /></head><body><abbr>8 Tháng 2</abbr></body></html>`)

	got, _ := museSearch(t, c, p, listening.SourceFacebook, answeredWith(block(1, a, "Ly Cốc", "Ly Cốc Thủy Tinh",
		"2026-11-08", "caption", "Iced coffee 270.ml", "none")))

	require.Len(t, got.Items, 1, "%v", checks(got))
	assert.Nil(t, got.Items[0].PublishedAt, "the label is no date")
	assert.Equal(t, "low", got.Items[0].DateConfidence)
	assert.Contains(t, got.Items[0].Check, `"8 Tháng 2"`)
}

// A captcha, a checkpoint or a rate limit stops the search's reads of that site: the next links are not opened and
// say so (radar collection-pacing-contract.md:12 and run_facebook_opencli_capture.py:25, 427-430). Its words are read
// in the page's visible text, as radar reads innerText: on 2026-11-29 every one of 24 real pages had them in its
// scripts and none in its text.
func TestReview1383ABlockStopsTheSitesNextLinks(t *testing.T) {
	t.Parallel()

	for name, set := range map[string]func(p *postPages, address string){
		"captcha": func(p *postPages, address string) {
			p.set(address, `<html><head><title>Security check</title></head><body><p>Please confirm you're human.</p>`+
				`</body></html>`)
		},
		"rate limit status": func(p *postPages, address string) {
			u := strings.TrimPrefix(address, "https://")
			p.mu.Lock()
			p.status[u] = http.StatusTooManyRequests
			p.html[u] = "slow down"
			p.mu.Unlock()
		},
		"rate limit words": func(p *postPages, address string) {
			p.set(address, `<html><body><div>Too many requests. Try again later.</div></body></html>`)
		},
		"checkpoint": func(p *postPages, address string) {
			p.set(address, "redirect:/checkpoint/block/?next=x")
			p.set("https://www.threads.com/checkpoint/block/", `<html><head><title>Threads</title></head></html>`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newClock()
			p := newPages(t)
			first := threadsURL("minhtiensg", codeNov4)
			blocked := threadsURL("tuong_2904", codeNov2)
			after := threadsURL("coccoc.official", codeNov8)
			p.set(first, `<html><head><meta property="og:url" content="`+first+`" /><meta property="og:description" `+
				`content="App VETC vừa gửi" /><script>var s="captcha; rate limit; try again later";</script></head>`+
				`<body><time datetime="2026-11-04T14:07:32.000Z"></time></body></html>`)
			set(p, blocked)
			p.set(after, threadsPage(after, "Vào web đọc truyện", "2026-11-08T13:41:35.000Z"))

			got, _ := museSearch(t, c, p, listening.SourceThreads, answeredWith(
				block(1, first, "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "App VETC vừa gửi", "none")+
					block(2, blocked, "@tuong_2904", "@tuong_2904", "2026-11-02", "caption", "Chào", "none")+
					block(3, after, "@coccoc.official", "@coccoc.official", "2026-11-08", "caption", "Vào web đọc truyện",
						"none")))

			why := checks(got)
			assert.True(t, strings.HasPrefix(why[first], "verified"), "words in a script are no block: %s", why[first])
			assert.Contains(t, why[blocked], "not checked")
			assert.Contains(t, why[after], "not checked", "the link after the block is not opened")
			assert.NotContains(t, p.opened(), strings.TrimPrefix(after, "https://"))
		})
	}
}

// Links are opened at radar's pace for a platform it did not calibrate: 10 seconds apart, and 30 seconds more after
// every five reads (collection-pacing-contract.md:7-8; run_facebook_opencli_capture.py:23-24, 145-151).
func TestReview1383LinksAreOpenedAtRadarsPace(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)

	var (
		mu sync.Mutex
		at []time.Duration
	)

	p.onHit = func() {
		mu.Lock()
		at = append(at, c.Now().Sub(start))
		mu.Unlock()
	}

	var text strings.Builder

	for i, code := range []string{codeNov4, codeNov8, codeNov2, codeNov4b, codeNov14, "DfwWTcnFPJg"} {
		a := threadsURL(fmt.Sprintf("user%d", i), code)
		p.set(a, threadsPage(a, "VETC "+code, "2026-11-04T14:07:32.000Z"))
		text.WriteString(block(i+1, a, "@x", "@x", "2026-11-04", "caption", "VETC "+code, "none"))
	}

	_, _ = museSearch(t, c, p, listening.SourceThreads, answeredWith(text.String()))

	mu.Lock()
	defer mu.Unlock()

	require.Len(t, at, 6)

	var gaps []time.Duration
	for i := 1; i < len(at); i++ {
		gaps = append(gaps, at[i]-at[i-1])
	}

	assert.Equal(t, []time.Duration{10 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second,
		40 * time.Second}, gaps)
}

// A question is asked at most twice, the question and one continuation, as grok_x tries a query twice
// (attempts=2, lib/grok_x.py:1177, 1206-1240) and #1292 asks to "continue once in the same thread"; an extra question
// for a group or account is asked once, as grok_x asks each handle (attempts=1, :1368).
func TestReview1383MuseIsAskedABoundedNumberOfTimes(t *testing.T) {
	t.Parallel()

	t.Run("first question", func(t *testing.T) {
		t.Parallel()

		c := newClock()
		m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) {
			return answeredWith("I'll send the verified list once that check returns."), nil
		}}

		got, err := museService(c, m, newPages(t)).Search(t.Context(), plan([]string{listening.SourceThreads}, "VETC"),
			listening.Caller{})
		require.NoError(t, err)

		asked := m.questions()
		require.Len(t, asked, 2, "the question and one continuation")
		assert.Equal(t, museThread, asked[1].Thread)

		tried := coverageOf(t, got, listening.SourceThreads).Streams[0].Tried[0]
		assert.Equal(t, string(listening.CodeTimeout), tried.Result)
		assert.Contains(t, tried.Detail, "not yet a list")
	})

	t.Run("extra question", func(t *testing.T) {
		t.Parallel()

		c := newClock()
		p := newPages(t)
		a := threadsURL("minhtiensg", codeNov4)
		p.set(a, threadsPage(a, "App VETC vừa gửi", "2026-11-04T14:07:32.000Z"))

		got, m := museSearch(t, c, p, listening.SourceThreads,
			answeredWith(block(1, a, "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "App VETC vừa gửi", "none")),
			answeredWith("Still checking @minhtiensg's posts."),
			answeredWith("Still checking."))

		assert.Len(t, m.questions(), 2, "the extra question is not continued")
		assert.Len(t, got.Items, 1)
	})
}

// A TikTok comment is given its video's link, the only address TikTok gives it, and is kept apart from the video and
// from the video's other comments by its own id; the video's author's own comment is kept, marked as the author's
// (last30days _normalize_comments, tiktok.py:740-781, is_uploader).
func TestReview1383TikTokCommentsHaveTheirVideosLinkAndTheAuthorsAreKept(t *testing.T) {
	rig := newTikTokRig(t)

	recent := start.Add(-24 * time.Hour)
	video := tiktokID(recent, 1)

	rig.tab.answer = func(address string) map[string]any {
		switch {
		case strings.Contains(address, "/api/search/item/full/"):
			return tiktokBody(map[string]any{"status_code": 0, "item_list": []any{
				tiktokVideo(video, "top.one", "VETC thu phí sai", recent, "120000"),
			}})
		case strings.Contains(address, "/api/comment/list/"):
			return tiktokBody(map[string]any{"status_code": 0, "comments": []any{
				map[string]any{"cid": video + "1", "text": "VETC trừ tiền hai lần ở trạm", "digg_count": 9,
					"create_time": recent.Unix(), "user": map[string]any{"unique_id": "rider"}},
				map[string]any{"cid": video + "2", "text": "Tổng đài không nghe máy", "digg_count": 5,
					"create_time": recent.Unix(), "user": map[string]any{"unique_id": "driver"}},
				map[string]any{"cid": video + "3", "text": "Mình đã gửi hướng dẫn hoàn tiền", "digg_count": 3,
					"create_time": recent.Unix(), "user": map[string]any{"unique_id": "top.one"}},
			}})
		}

		return map[string]any{"status": 404, "body": ""}
	}

	rig.signIn(t)

	a := rig.search(t)

	link := "https://www.tiktok.com/@top.one/video/" + video
	uploader := map[string]any{}

	var comments int

	for _, it := range a.Items {
		assert.Equal(t, link, it.URL, "a comment has its video's link")

		if it.Parent == "" {
			continue
		}

		comments++

		raw, err := json.Marshal(it)
		require.NoError(t, err)

		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		uploader[it.Author] = fields["is_uploader"]
	}

	assert.Equal(t, 3, comments, "the three comments stay apart from the video and from each other")
	assert.Equal(t, map[string]any{"rider": false, "driver": false, "top.one": true}, uploader)
}

// birdBearer is the web client's public bearer bird sends (twitter-client-base.js:186).
const birdBearer = "AAAAAAAAAAAAAAAAAAAAANRILgAAAAAAnNwIzUejRCOuH5E6I8xnZz4puTs%3D" +
	"1Zv7ttfk8LF81IUq16cHjhLTvJu4FA33AGWWjCpTnA"

// X is searched with bird's built-in bearer and query ids, and X's bundles are read only when X refuses every id
// (twitter-client-base.js:94-136, runtime-query-ids.js:627-637). On 2026-11-29 x.com's signed-out pages linked none of
// the bundles the bearer was read from (they load x-web/entry-client-logged-out-*.js, which holds no bearer), while
// bird's bearer was accepted (api.x.com guest/activate.json answered 200).
func TestReview1383XSearchesWithBirdsBearerWhenTheBundlesAreGone(t *testing.T) {
	rig := newSignedRig(t)

	rig.x.mu.Lock()
	rig.x.noBundles = true
	rig.x.queryID = "6AAys3t42mosm_yTI_QENg" // bird's query-ids.json SearchTimeline
	rig.x.tweets = []map[string]any{tweet(snowflake(start.Add(-time.Hour)), "rider", "VETC charged me twice", 4)}
	rig.x.mu.Unlock()

	rig.signInX(t)

	a := rig.search(t, listening.SourceX)

	cov := coverageOf(t, a, listening.SourceX)
	assert.Equal(t, listening.BackendXGraphQL, cov.Streams[0].ServedBy, "%+v", cov.Streams[0].Tried)
	require.Len(t, a.Items, 1)

	rig.x.mu.Lock()
	defer rig.x.mu.Unlock()

	assert.Empty(t, rig.x.noCookie, "no page or bundle is read while bird's ids serve")
}

// Xiaohongshu says an account is signed in by the signed-in user's link in its side bar, the one sign
// xiaohongshu-mcp looks for (login.go:20-36); the state's flag alone no longer counts. A signed-out page, read on
// 2026-11-29 with a new profile, had no such link (and loggedIn false, a guest userInfo).
func TestReview1383XiaohongshuIsSignedInOnlyByItsSideBarsUser(t *testing.T) {
	rig := newCNRig(t)
	require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceXiaohongshu))

	flagOnly := &xhsTab{loggedIn: "flag only", answer: `{"code":0,"success":true,"data":{"has_more":false}}`}
	rig.page("listening-check:xiaohongshu", flagOnly.page(t))

	err := rig.svc.PasteCookies(t.Context(), listening.SourceXiaohongshu, "web_session=s1; a1=d", "")
	require.ErrorIs(t, err, listening.ErrInvalid, "a flag without the side bar's user is no sign-in")
	assert.Nil(t, stateOf(t, rig.svc, listening.SourceXiaohongshu).Signed.Account)
}

// fbPage is a Facebook post's page as a reader who is not signed in gets it (measured 2026-11-29, three Page posts):
// its og tags, no time label, and the embedded stories, each "post_id" beside its "creation_time".
func fbPage(address, caption string, stories ...string) string {
	return `<html><head><title>Page - post</title><meta property="og:url" content="` + address + `" />` +
		`<meta property="og:description" content="` + caption + `" /></head><body><div id="root"></div>` +
		`<script type="application/json">{"require":[` + strings.Join(stories, ",") + `]}</script></body></html>`
}

func story(postID string, at time.Time) string {
	return fmt.Sprintf(`{"__typename":"Story","post_id":"%s","creation_time":%d,"url":"x"}`, postID, at.Unix())
}

// A Facebook post page with no time label is dated by the creation_time of the story whose post_id is the link's
// numeric id, never by another story's, and stays undated and unverified when no such story is there or such stories
// disagree (the owner, 2026-11-29, on PR #1397; measured: 3 of 3 public pages had the field, and the rendered page
// showed the same date 2 of 2 times). A pfbid page whose og:url names no numeric id is not its post (issue #1406;
// a good one is dated by its og:url's numeric story, review1406_test.go).
func TestReview1383AFacebookPostWithNoLabelIsDatedByItsOwnStory(t *testing.T) {
	t.Parallel()

	const id = "122101731687085368"

	own := time.Date(2026, 11, 20, 2, 58, 45, 0, time.UTC)
	other := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	link := "https://www.facebook.com/vetc.vn/posts/" + id + "/"
	pfbid := "https://www.facebook.com/vetc.vn/posts/pfbid02ctYnjmd5KMebJS5F7eB6wU2MQ5Sgx1xPp3hKeYkGsQxp2D4HKFtp/"

	for name, c := range map[string]struct {
		link, page string
		want       string
	}{
		"its own story among others": {link, fbPage(link, "VETC đã cập nhật", story("999", other), story(id, own),
			story(id, own)), "dated 2026-11-20 by its page"},
		"no story of its id": {link, fbPage(link, "VETC đã cập nhật", story("999", other)), "date cannot be read"},
		"its stories disagree": {link, fbPage(link, "VETC đã cập nhật", story(id, own), story(id, other)),
			"date cannot be read"},
		"a pfbid link": {pfbid, fbPage(pfbid, "VETC đã cập nhật", story(id, own)), "og:url names no numeric post id"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c2 := newClock()
			p := newPages(t)
			p.set(c.link, c.page)

			got, _ := museSearch(t, c2, p, listening.SourceFacebook,
				answeredWith(block(1, c.link, "VETC", "VETC.vn", "2026-11-20", "caption", "VETC đã cập nhật", "none")))

			assert.Contains(t, checks(got)[c.link], c.want)

			if strings.HasPrefix(c.want, "dated") {
				require.Len(t, got.Items, 1)
				assert.Equal(t, own, got.Items[0].PublishedAt.UTC())
			} else {
				assert.Empty(t, got.Items)
			}
		})
	}

	t.Run("a visible label wins", func(t *testing.T) {
		t.Parallel()

		c2 := newClock()
		p := newPages(t)
		p.set(link, strings.Replace(fbPage(link, "VETC đã cập nhật", story(id, own)), `<div id="root">`,
			`<div id="root"><abbr>20 Tháng 11</abbr>`, 1))

		got, _ := museSearch(t, c2, p, listening.SourceFacebook,
			answeredWith(block(1, link, "VETC", "VETC.vn", "2026-11-20", "caption", "VETC đã cập nhật", "none")))

		require.Len(t, got.Items, 1)
		assert.Nil(t, got.Items[0].PublishedAt, "the label is no date, and creation_time is read only without one")
	})
}
