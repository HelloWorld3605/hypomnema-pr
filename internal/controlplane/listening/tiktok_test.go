package listening_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// TikTok (issue #1294), with fakes only: the account's tab is a fake page whose fetches TikTok's web API answers as
// the test says, yt-dlp a fake command and the web search a function. No real account, cookie or call.

// tiktokTab is the account's tab on TikTok: navigating loads TikTok's web client, and each fetch from it is answered
// by answer, given the address the backend asked.
type tiktokTab struct {
	mu      sync.Mutex
	at      string
	visits  []string
	fetches []string
	// land is where navigating lands, when it is not the address.
	land   string
	answer func(address string) map[string]any
}

var tiktokAddress = regexp.MustCompile(`const address = ("(?:[^"\\]|\\.)*");`)

func (p *tiktokTab) Navigate(_ context.Context, address string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.at = address
	if p.land != "" {
		p.at = p.land
	}

	p.visits = append(p.visits, address)

	return nil
}

func (p *tiktokTab) Responses(context.Context) ([]browser.Response, error) { return nil, nil }

// Body, Hover and Click are the tab's (listening.Page, issue #1362); TikTok's read uses none.
func (p *tiktokTab) Body(context.Context, browser.Response) ([]byte, error) { return nil, nil }

func (p *tiktokTab) Hover(context.Context, float64, float64) error { return nil }

func (p *tiktokTab) Click(context.Context, float64, float64) error { return nil }

func (p *tiktokTab) Evaluate(_ context.Context, expression string, result any) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	var answer any

	switch m := tiktokAddress.FindStringSubmatch(expression); {
	case m != nil:
		var address string
		if err := json.Unmarshal([]byte(m[1]), &address); err != nil {
			return err
		}

		p.fetches = append(p.fetches, address)
		answer = map[string]any{"status": 200, "body": `{"status_code":0,"item_list":[],"has_more":0}`}

		if p.answer != nil {
			answer = p.answer(address)
		}
	case strings.Contains(expression, "byted_acrawler"):
		answer = map[string]any{"href": p.at, "ready": "complete", "signer": p.at != ""}
	default:
		return fmt.Errorf("an expression the fake does not know: %.60s", expression)
	}

	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, result)
}

func (p *tiktokTab) fetched() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.fetches...)
}

// tiktokID is a TikTok id made at t: its high 32 bits are the time (shortform_oss.py:132).
func tiktokID(t time.Time, low uint64) string {
	return strconv.FormatUint(uint64(t.Unix())<<32|low, 10) //nolint:gosec // The test's times are after 1970.
}

func tiktokBody(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return map[string]any{"status": 200, "body": string(raw)}
}

func tiktokVideo(id, author, desc string, at time.Time, plays string) map[string]any {
	return map[string]any{
		"id": id, "desc": desc, "createTime": at.Unix(),
		"author": map[string]any{"uniqueId": author, "nickname": "Name of " + author},
		"stats":  map[string]any{"playCount": 1, "diggCount": 1, "commentCount": 1, "shareCount": 1},
		"statsV2": map[string]any{
			"playCount": plays, "diggCount": "5000", "commentCount": "300", "shareCount": "20",
		},
	}
}

// ytDlpFake answers each address it is given with its JSON, or with failure for that address.
type ytDlpFake struct {
	mu      sync.Mutex
	asked   []string
	videos  map[string]map[string]any
	failure func(address string) (string, error)
}

func (y *ytDlpFake) run(_ context.Context, args ...string) ([]byte, string, error) {
	y.mu.Lock()
	defer y.mu.Unlock()

	address := args[len(args)-1]
	y.asked = append(y.asked, address)

	if y.failure != nil {
		if stderr, err := y.failure(address); err != nil {
			return nil, stderr, err
		}
	}

	v, ok := y.videos[address]
	if !ok {
		return nil, "ERROR: [TikTok] Unable to extract", fmt.Errorf("exit status 1")
	}

	raw, err := json.Marshal(v)

	return raw, "", err
}

func (y *ytDlpFake) Asked() []string {
	y.mu.Lock()
	defer y.mu.Unlock()

	return append([]string(nil), y.asked...)
}

type tiktokRig struct {
	svc     *listening.Service
	cfg     listening.Config
	vault   *vaultFake
	browser *browserFake
	told    *told
	yt      *ytDlpFake
	web     listening.WebSearch
	webAsks []string
	tab     *tiktokTab
	check   *tiktokTab
	clock   *clock
	// sleep is the pacer's wait, onPage what an account tab's opening tells; nil: none waits, none is told.
	sleep  func(ctx context.Context, d time.Duration) error
	onPage func(key string)
}

func newTikTokRig(t *testing.T) *tiktokRig {
	t.Helper()

	rig := &tiktokRig{
		vault: newVault(), told: &told{}, yt: &ytDlpFake{videos: map[string]map[string]any{}},
		tab: &tiktokTab{}, check: &tiktokTab{}, clock: newClock(),
	}

	rig.browser = &browserFake{made: map[string][]browser.Cookie{}, pages: map[string]*pageFake{}}
	tabs := &tiktokBrowser{browserFake: rig.browser, rig: rig, tabs: map[string]listening.Page{
		"listening:tiktok": rig.tab, "listening-check:tiktok": rig.check,
	}}

	var mu sync.Mutex

	rig.web = func(_ context.Context, query string, _ int) (websearch.Answer, error) {
		mu.Lock()
		rig.webAsks = append(rig.webAsks, query)
		mu.Unlock()

		return websearch.Answer{Provider: "fake", Results: []websearch.Result{
			{URL: "https://www.tiktok.com/@viewer.one/video/" + tiktokID(start.Add(-72*time.Hour), 7), Title: "a video",
				Snippet: "VETC trừ tiền hai lần"},
			{URL: "https://www.tiktok.com/@old.one/video/" + tiktokID(start.AddDate(0, -6, 0), 8), Title: "old",
				Snippet: "VETC năm ngoái"},
			{URL: "https://www.tiktok.com/discover/vetc", Title: "not a video", Snippet: "VETC"},
		}}, nil
	}

	rig.cfg = listening.Config{
		Platforms: listening.SignedSources(listening.Endpoints{YtDlp: rig.yt.run}, siteClient),
		Now:       rig.clock.Now, Sleep: func(ctx context.Context, d time.Duration) error {
			if rig.sleep != nil {
				return rig.sleep(ctx, d)
			}

			return nil
		}, DB: migrated(t), Tell: rig.told.tell, Browser: tabs,
		Secrets: rig.vault,
	}
	rig.svc = listening.New(rig.cfg)

	return rig
}

// tiktokBrowser is the shared browser whose account tabs are TikTok's.
type tiktokBrowser struct {
	*browserFake
	rig  *tiktokRig
	tabs map[string]listening.Page
}

func (b *tiktokBrowser) Page(ctx context.Context, key string, cookies []browser.Cookie) (listening.Page, error) {
	if _, err := b.browserFake.Page(ctx, key, cookies); err != nil {
		return nil, err
	}

	if b.rig.onPage != nil {
		b.rig.onPage(key)
	}

	if p, ok := b.tabs[key]; ok {
		return p, nil
	}

	return &tiktokTab{}, nil
}

func (r *tiktokRig) signIn(t *testing.T) {
	t.Helper()

	require.NoError(t, r.svc.Consent(t.Context(), listening.SourceTikTok))
	require.NoError(t, r.svc.PasteCookies(t.Context(), listening.SourceTikTok,
		"tt_csrf_token=c1; sessionid=session-1; msToken=token-1", "secondary"))
}

func (r *tiktokRig) search(t *testing.T) listening.Answer {
	t.Helper()

	p := plan([]string{listening.SourceTikTok}, "VETC")
	p.WindowDays = 30

	a, err := r.svc.Search(t.Context(), p, listening.Caller{Web: r.web})
	require.NoError(t, err)

	return a
}

func TestTikTokIsOffUntilItsConsentAndNeedsItsSessionAndMsToken(t *testing.T) {
	rig := newTikTokRig(t)

	st := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, st.Signed)
	assert.Equal(t, "TikTok", st.Label)
	assert.Contains(t, st.Signed.Consent, "CAPTCHA")
	assert.Contains(t, st.Signed.Consent, "12 seconds")

	err := rig.svc.PasteCookies(t.Context(), listening.SourceTikTok, "sessionid=s1; msToken=m1", "")
	require.ErrorIs(t, err, listening.ErrInvalid, "no sign-in before the consent")

	require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceTikTok))

	for header, missing := range map[string]string{
		"msToken=only-a-visitors-token": "sessionid or sid_tt or uid_tt",
		"sessionid=very-secret":         "msToken",
	} {
		err := rig.svc.PasteCookies(t.Context(), listening.SourceTikTok, header, "")
		require.ErrorIs(t, err, listening.ErrInvalid)
		assert.Contains(t, err.Error(), missing)
		assert.NotContains(t, err.Error(), "very-secret")
	}

	assert.False(t, rig.vault.has("listening-tiktok"))
	assert.Empty(t, rig.check.fetched(), "cookies that lack the session are not searched with")

	require.NoError(t, rig.svc.SignInStart(t.Context(), listening.SourceTikTok))
	assert.Equal(t, []string{"https://www.tiktok.com/login"}, rig.browser.opened)
}

func TestTikTokReadsItsWebAPIFromTheAccountsTab(t *testing.T) {
	rig := newTikTokRig(t)

	recent := start.Add(-24 * time.Hour)
	top := tiktokID(recent, 1)
	second := tiktokID(recent.Add(-time.Hour), 2)
	old := tiktokID(start.AddDate(0, -3, 0), 3)

	rig.tab.answer = func(address string) map[string]any {
		u, _ := url.Parse(address)

		switch u.Path {
		case "/api/search/item/full/":
			return tiktokBody(map[string]any{"status_code": 0, "has_more": 1, "item_list": []any{
				tiktokVideo(second, "second.one", "VETC lại lỗi", recent.Add(-time.Hour), "900"),
				tiktokVideo(top, "top.one", "VETC thu phí sai\nlần hai", recent, "120000"),
				tiktokVideo(old, "old.one", "VETC cũ", start.AddDate(0, -3, 0), "999999"),
				map[string]any{"id": "not-an-id", "author": "x"},
			}})
		case "/api/comment/list/":
			video := u.Query().Get("aweme_id")
			author := map[string]string{top: "top.one", second: "second.one"}[video]
			comments := []any{map[string]any{
				"cid": video + "0", "text": "VETC my own reply", "digg_count": 9, "create_time": recent.Unix(),
				"user": map[string]any{"unique_id": author},
			}}

			said := []string{
				"VETC trừ tiền hai lần ở trạm", "VETC hỗ trợ chậm quá", "VETC app hay lỗi đăng nhập",
				"VETC hoàn tiền sau một tuần", "VETC thẻ dán bị bong", "VETC tổng đài không nghe máy",
				"VETC nạp tiền mất phí",
			}
			for i, text := range said {
				comments = append(comments, map[string]any{
					"cid": video + strconv.Itoa(i+1), "text": text + " (" + author + ")", "digg_count": 3 + 50*(i/6),
					"create_time": recent.Add(time.Minute).Unix(),
					"user":        map[string]any{"unique_id": fmt.Sprintf("%s-u%d", author, i)},
				})
			}

			return tiktokBody(map[string]any{"status_code": 0, "comments": comments})
		}

		return map[string]any{"status": 404, "body": ""}
	}

	rig.signIn(t)
	assert.Len(t, rig.check.fetched(), 1, "a sign-in is verified by one search, without the comments")

	a := rig.search(t)

	cov := coverageOf(t, a, listening.SourceTikTok)
	assert.Equal(t, listening.BackendWebAPI, cov.Streams[0].ServedBy)

	var videos, comments []listening.Item

	for _, it := range a.Items {
		if it.Parent == "" {
			videos = append(videos, it)
		} else {
			comments = append(comments, it)
		}
	}

	require.Len(t, videos, 2, "the video outside the window and the one without an id are dropped")

	byID := map[string]listening.Item{}
	for _, v := range videos {
		byID[v.NativeID] = v
	}

	v := byID[top]
	assert.Equal(t, "https://www.tiktok.com/@top.one/video/"+top, v.URL)
	assert.Equal(t, recent, v.PublishedAt.UTC())
	assert.InDelta(t, 120000, v.Engagement["views"], 0, "statsV2's counts are read first")
	assert.InDelta(t, 20, v.Engagement["shares"], 0)
	assert.Equal(t, listening.EvidenceDirectPost, v.Evidence)

	require.Len(t, comments, 2*5, "five comments of each video read, the author's own among them")

	assert.True(t, slices.ContainsFunc(comments, func(c listening.Item) bool { return c.Author == "top.one-u6" }),
		"the most liked comment, last in TikTok's list, is kept: the most liked come first")

	for _, c := range comments {
		own := c.Author == "top.one" || c.Author == "second.one"
		require.NotNil(t, c.IsUploader)
		assert.Equal(t, own, *c.IsUploader, "the author's own comment is kept, marked (issue #1383)")
		assert.Equal(t, byID[c.Parent].URL, c.URL, "a comment has its video's address")
	}

	fetches := rig.tab.fetched()
	require.Len(t, fetches, 3, "one search page, then one comment list for each video in the window")
	assert.Contains(t, fetches[0], "/api/search/item/full/?")
	assert.Contains(t, fetches[0], "keyword=VETC")
	assert.Contains(t, fetches[0], "from_page=search")
	assert.Contains(t, fetches[1], "aweme_id="+top, "the most watched video's comments first")

	for _, f := range fetches {
		assert.NotContains(t, f, "msToken", "TikTok's own client signs the request")
		assert.NotContains(t, f, "X-Bogus")
	}

	rig.tab.mu.Lock()
	assert.Equal(t, []string{"https://www.tiktok.com/"}, rig.tab.visits, "the tab opens TikTok once and is kept")
	rig.tab.mu.Unlock()

	rig.browser.mu.Lock()
	assert.Equal(t, "session-1", cookieValue(rig.browser.made["listening:tiktok"], "sessionid"),
		"the account's tab is made in its own context with its cookies")
	rig.browser.mu.Unlock()
}

func cookieValue(jar []browser.Cookie, name string) string {
	for _, c := range jar {
		if c.Name == name {
			return c.Value
		}
	}

	return ""
}

func TestTikTokRefusalStopsYtDlpUntilTheAccountChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"empty body", 200},
		{"HTTP 403", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, urls := tiktokYtDlpSearchRig(t)
			rig.signIn(t)

			refuse := func(string) map[string]any { return map[string]any{"status": tc.status, "body": "  "} }
			rig.tab.answer = refuse

			for _, phase := range []string{"same search", "later search", "after restart"} {
				t.Run(phase, func(t *testing.T) {
					if phase == "after restart" {
						rig.svc = listening.New(rig.cfg)
					}

					st := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
					assert.Equal(t, listening.BackendSiteSearch, st.ServedBy)
					require.Len(t, st.Tried, 3)
					assert.Equal(t, string(listening.CodeRefused), st.Tried[0].Result)
					skippedTikTokYtDlp(t, st.Tried[1], listening.CodeRefused, "")
					assert.Empty(t, rig.yt.Asked())
					assert.Len(t, rig.tab.fetched(), 1)
					assert.Equal(t, listening.AccountRefused, stateOf(t, rig.svc, listening.SourceTikTok).Signed.Account.State)
					assert.Equal(t, 1, rig.told.Count())
				})
			}

			rig.check.answer = refuse
			require.Error(t, rig.svc.PasteCookies(t.Context(), listening.SourceTikTok,
				"sessionid=failed; msToken=failed", "failed"))
			assert.Equal(t, listening.AccountRefused, stateOf(t, rig.svc, listening.SourceTikTok).Signed.Account.State)

			rig.check.answer = nil
			rig.tab.answer = nil
			rig.signIn(t)
			st := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
			assert.Equal(t, listening.BackendYtDlp, st.ServedBy)
			assert.False(t, st.Tried[0].Skipped, "the new account was asked")
			assert.Equal(t, urls, rig.yt.Asked())

			rig.tab.answer = refuse
			rig.search(t)
			require.NoError(t, rig.svc.SignOut(t.Context(), listening.SourceTikTok))
			st = coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
			assert.Equal(t, listening.BackendYtDlp, st.ServedBy)
			assert.Equal(t, slices.Concat(urls, urls), rig.yt.Asked())
			assert.Equal(t, 2, rig.told.Count(), "only the two real account refusals tell the owner")
		})
	}
}

func skippedTikTokYtDlp(t *testing.T, a listening.Attempt, code listening.Code, until string) {
	t.Helper()

	assert.Equal(t, listening.BackendYtDlp, a.Backend)
	assert.True(t, a.Skipped)
	assert.Equal(t, string(code), a.Result)
	assert.Contains(t, a.Detail, "account")
	assert.Equal(t, until, a.Until)
}

func TestTikTokAccountWaitStopsYtDlpUntilItEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   listening.Code
		until  time.Time
	}{
		{"rate limit", 429, listening.CodeRateLimited, start.Add(2 * time.Minute)},
		{"spent quota", 402, listening.CodeLimitReached, start.Truncate(24 * time.Hour).Add(24 * time.Hour)},
	} {
		for _, endpoint := range []string{"search", "comments"} {
			t.Run(tc.name+"/"+endpoint, func(t *testing.T) {
				rig, urls := tiktokYtDlpSearchRig(t)
				rig.signIn(t)

				recent := start.Add(-24 * time.Hour)
				rig.tab.answer = func(address string) map[string]any {
					if endpoint == "search" || strings.Contains(address, "/api/comment/list/") {
						return map[string]any{"status": tc.status, "retry_after": "120", "body": ""}
					}

					return tiktokBody(map[string]any{"status_code": 0, "item_list": []any{
						tiktokVideo(tiktokID(recent, 1), "top.one", "VETC thu phí sai", recent, "100"),
						tiktokVideo(tiktokID(recent, 2), "two.one", "VETC lần nữa", recent, "50"),
					}})
				}

				a := rig.search(t)
				if endpoint == "comments" {
					cov := coverageOf(t, a, listening.SourceTikTok)
					assert.Equal(t, listening.BackendWebAPI, cov.Streams[0].ServedBy)
					assert.Equal(t, tc.code, cov.Code, "the wait after the videos makes the read partial")
					assert.Len(t, a.Items, 2)
					assert.Len(t, rig.tab.fetched(), 2, "no other comment list is asked")
				} else {
					st := coverageOf(t, a, listening.SourceTikTok).Streams[0]
					skippedTikTokYtDlp(t, st.Tried[1], tc.code, tc.until.Format(time.RFC3339))
				}

				assert.Equal(t, listening.AccountSignedIn, stateOf(t, rig.svc, listening.SourceTikTok).Signed.Account.State)
				rig.clock.Advance(tc.until.Sub(start) - time.Second)
				st := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
				skippedTikTokYtDlp(t, st.Tried[1], tc.code, tc.until.Format(time.RFC3339))
				assert.Equal(t, listening.BackendSiteSearch, st.ServedBy)
				assert.Empty(t, rig.yt.Asked())
				assert.Zero(t, rig.told.Count())

				rig.clock.Advance(time.Second)
				rig.tab.answer = nil
				st = coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
				assert.Equal(t, listening.BackendYtDlp, st.ServedBy)
				assert.Equal(t, urls, rig.yt.Asked())
			})
		}
	}
}

func TestTikTokBarriersAndBrokenAnswersAreNotZeros(t *testing.T) {
	cases := []struct {
		name   string
		answer map[string]any
		land   string
		code   listening.Code
	}{
		{name: "sign-in page", land: "https://www.tiktok.com/login?redirect_url=x", code: listening.CodeNeedLogin},
		{name: "another site", land: "https://example.com/", code: listening.CodeBroken},
		{name: "401", answer: map[string]any{"status": 401, "body": ""}, code: listening.CodeNeedLogin},
		{name: "408", answer: map[string]any{"status": 408, "body": ""}, code: listening.CodeTimeout},
		{name: "not JSON", answer: map[string]any{"status": 200, "body": "<html>"}, code: listening.CodeBroken},
		{name: "status code", answer: tiktokBody(map[string]any{"status_code": 10201, "status_msg": "x"}),
			code: listening.CodeBroken},
		{name: "no list", answer: tiktokBody(map[string]any{"status_code": 0}), code: listening.CodeBroken},
		{name: "more without a list", answer: tiktokBody(map[string]any{"status_code": 0, "has_more": 1}),
			code: listening.CodeBroken},
		{name: "fetch failed", answer: map[string]any{"status": 0, "error": "Failed to fetch"}, code: listening.CodeBroken},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig, urls := tiktokYtDlpSearchRig(t)
			rig.signIn(t)

			if c.land != "" {
				rig.tab.land = c.land
			} else {
				answer := c.answer
				rig.tab.answer = func(string) map[string]any { return answer }
			}

			a := rig.search(t)
			cov := coverageOf(t, a, listening.SourceTikTok)
			assert.Equal(t, string(c.code), cov.Streams[0].Tried[0].Result)
			assert.Equal(t, listening.BackendYtDlp, cov.Streams[0].ServedBy)
			assert.Equal(t, urls, rig.yt.Asked())
		})
	}
}

func TestTikTokWithoutYtDlpTheWebSearchCardsServe(t *testing.T) {
	rig := newTikTokRig(t)
	require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceTikTok))
	rig.yt.failure = func(string) (string, error) { return "", exec.ErrNotFound }

	a := rig.search(t)

	cov := coverageOf(t, a, listening.SourceTikTok)
	require.Len(t, cov.Streams[0].Tried, 3)
	assert.Equal(t, string(listening.CodeNeedLogin), cov.Streams[0].Tried[0].Result, "no account is signed in")
	assert.Equal(t, string(listening.CodeNeedSetup), cov.Streams[0].Tried[1].Result)
	assert.Contains(t, cov.Streams[0].Tried[1].Detail, "yt-dlp is missing on the control plane")
	assert.Equal(t, listening.BackendSiteSearch, cov.Streams[0].ServedBy)
	assert.Equal(t, []string{"site:tiktok.com VETC", "site:tiktok.com VETC"}, rig.webAsks)

	require.Len(t, a.Items, 1, "only a video's address is kept, and the old one is outside the window")
	assert.Equal(t, "viewer.one", a.Items[0].Author)
	assert.Equal(t, start.Add(-72*time.Hour), a.Items[0].PublishedAt.UTC(), "a card is dated by its video's id")
}

func tiktokYtDlpSearchRig(t *testing.T) (*tiktokRig, []string) {
	t.Helper()

	rig := newTikTokRig(t)
	require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceTikTok))

	var (
		urls    []string
		results []websearch.Result
	)

	for i := range 3 {
		at := start.Add(-time.Duration(i+1) * 24 * time.Hour)
		id := tiktokID(at, 0)
		id = id[:len(id)-3] + "429"
		address := "https://www.tiktok.com/@viewer.one/video/" + id
		urls = append(urls, address)
		results = append(results, websearch.Result{URL: address, Title: "VETC trừ tiền hai lần"})
		rig.yt.videos[address] = map[string]any{
			"id": id, "description": "VETC trừ tiền hai lần", "timestamp": at.Unix(), "webpage_url": address,
		}
	}

	rig.web = func(context.Context, string, int) (websearch.Answer, error) {
		return websearch.Answer{Provider: "fake", Results: results}, nil
	}

	return rig, urls
}

func TestTikTokYtDlpStopsAndRestsAfterRefusalOrRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		code          listening.Code
		rest          time.Duration
	}{
		{"login redirect", "TikTok is requiring login for access to this content", listening.CodeRefused, 6 * time.Hour},
		{"403", "Unable to download webpage: HTTP Error 403: Forbidden", listening.CodeRefused, 6 * time.Hour},
		{"429", "Unable to download webpage: HTTP Error 429: Retry later", listening.CodeRateLimited, time.Hour},
		// TikTok's JavaScript challenge that yt-dlp 2026.11.23 could not pass (extractor/tiktok.py:223-259), as yt-dlp
		// prints an unexpected ExtractorError (utils/_utils.py:960-970, 1008-1014; issue #1583).
		{"challenge not solved", "Unable to solve JS challenge" + ytDlpBugReport, listening.CodeRefused, 6 * time.Hour},
		{"challenge data", "Unable to extract challenge data" + ytDlpBugReport, listening.CodeRefused, 6 * time.Hour},
		{"challenge digest", "Unable to extract challenge expected digest" + ytDlpBugReport, listening.CodeRefused,
			6 * time.Hour},
		{"challenge hash", "Unable to extract challenge base hash" + ytDlpBugReport, listening.CodeRefused, 6 * time.Hour},
		{"challenge cookie", "Unable to extract challenge cookie name" + ytDlpBugReport, listening.CodeRefused,
			6 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for stop, name := range []string{"first video", "second video"} {
				t.Run(name, func(t *testing.T) {
					rig, urls := tiktokYtDlpSearchRig(t)
					rig.yt.failure = func(address string) (string, error) {
						if address == urls[stop] {
							return "ERROR: [TikTok] " + tc.message, &exec.ExitError{}
						}

						return "", nil
					}

					a := rig.search(t)
					cov := coverageOf(t, a, listening.SourceTikTok)
					stream := cov.Streams[0]
					attempt := stream.Tried[1]
					assert.Equal(t, listening.BackendYtDlp, attempt.Backend)
					assert.Equal(t, start.Add(tc.rest).Format(time.RFC3339), attempt.Until)
					assert.Equal(t, urls[:stop+1], rig.yt.Asked())
					if stop == 0 {
						assert.Equal(t, string(tc.code), attempt.Result)
						assert.Equal(t, listening.BackendSiteSearch, stream.ServedBy)
					} else {
						assert.Equal(t, tc.code, cov.Code)
						assert.Equal(t, listening.BackendYtDlp, stream.ServedBy)
						require.Len(t, a.Items, 1)
						assert.Equal(t, urls[0], a.Items[0].URL)
					}

					next := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
					assert.True(t, next.Tried[1].Skipped)
					assert.Equal(t, listening.BackendSiteSearch, next.ServedBy)
					assert.Equal(t, urls[:stop+1], rig.yt.Asked(), "yt-dlp stays idle during the rest")
					assert.Zero(t, rig.told.Count(), "no one is asked to sign in")
				})
			}
		})
	}
}

// ytDlpBugReport is what yt-dlp 2026.11.23 adds to an unexpected ExtractorError (utils/_utils.py:960-970).
const ytDlpBugReport = "; please report this issue on  https://github.com/yt-dlp/yt-dlp/issues?q= , filling out " +
	"the appropriate issue template. Confirm you are on the latest version using  yt-dlp -U"

// A yt-dlp read that cannot pass TikTok's JavaScript challenge rests yt-dlp's route without an account only: the
// signed-in account stays signed in, is asked again in the next search, and no one is told (issue #1583).
func TestTikTokYtDlpChallengeLeavesTheAccountAlone(t *testing.T) {
	rig, urls := tiktokYtDlpSearchRig(t)
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 200, "body": "<html>"} }
	rig.yt.failure = func(string) (string, error) {
		return "ERROR: [TikTok] 1: Unable to solve JS challenge" + ytDlpBugReport, &exec.ExitError{}
	}

	st := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
	assert.Equal(t, string(listening.CodeBroken), st.Tried[0].Result)
	assert.Equal(t, string(listening.CodeRefused), st.Tried[1].Result)
	assert.Equal(t, start.Add(6*time.Hour).Format(time.RFC3339), st.Tried[1].Until)
	assert.Equal(t, listening.BackendSiteSearch, st.ServedBy)
	assert.Equal(t, urls[:1], rig.yt.Asked())
	assert.Equal(t, listening.AccountSignedIn, stateOf(t, rig.svc, listening.SourceTikTok).Signed.Account.State)
	assert.Zero(t, rig.told.Count())

	fetched := len(rig.tab.fetched())
	rig.clock.Advance(2 * time.Minute) // the web API's own rest after its broken answer
	next := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
	assert.False(t, next.Tried[0].Skipped, "the account is asked again")
	assert.Greater(t, len(rig.tab.fetched()), fetched)
	assert.True(t, next.Tried[1].Skipped)
	assert.NotContains(t, next.Tried[1].Detail, "account", "the rest is the route's, not the account's")
	assert.Equal(t, urls[:1], rig.yt.Asked())
	assert.Equal(t, listening.AccountSignedIn, stateOf(t, rig.svc, listening.SourceTikTok).Signed.Account.State)
	assert.Zero(t, rig.told.Count())
}

// Only the five full messages of yt-dlp's challenge code are a refusal: a page yt-dlp did not recognize, universal
// data missing after the page, or another error that only names a challenge stays broken (issue #1583).
func TestTikTokYtDlpOtherPageFailuresStayBroken(t *testing.T) {
	for _, message := range []string{
		"Unexpected response from webpage request" + ytDlpBugReport,
		"Unable to extract universal data for rehydration" + ytDlpBugReport,
		"Unable to solve the challenge",
		"Unable to extract challenge data block",
		"Unable to extract challenge",
	} {
		t.Run(message, func(t *testing.T) {
			rig, urls := tiktokYtDlpSearchRig(t)
			rig.yt.failure = func(address string) (string, error) {
				id := address[strings.LastIndexByte(address, '/')+1:]

				return "ERROR: [TikTok] " + id + ": " + message, &exec.ExitError{}
			}

			first := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
			assert.Equal(t, string(listening.CodeBroken), first.Tried[1].Result)
			assert.Equal(t, start.Add(2*time.Minute).Format(time.RFC3339), first.Tried[1].Until, "a broken route's rest")
			assert.Equal(t, urls, rig.yt.Asked(), "the failed video does not stop later reads")

			rig.clock.Advance(2 * time.Minute)
			next := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
			assert.False(t, next.Tried[1].Skipped)
			assert.Equal(t, slices.Concat(urls, urls), rig.yt.Asked())
		})
	}
}

func TestTikTokYtDlpVideoFailuresDoNotRestTheRoute(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"private", "You do not have permission to view this post. Log into an account that has access"},
		{"sensitive", "This post may not be comfortable for some audiences. Log in for access"},
		{"10204", "Your IP address is blocked from accessing this post"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, urls := tiktokYtDlpSearchRig(t)
			rig.yt.failure = func(address string) (string, error) {
				id := address[strings.LastIndexByte(address, '/')+1:]

				return "ERROR: [TikTok] " + id + ": " + tc.message, &exec.ExitError{}
			}

			first := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
			attempt := first.Tried[1]
			assert.Equal(t, listening.BackendYtDlp, attempt.Backend)
			assert.Equal(t, string(listening.CodeNotFound), attempt.Result, "all three failed reads are reported")
			assert.Contains(t, attempt.Detail, tc.message)
			assert.Empty(t, attempt.Until)
			assert.Equal(t, listening.BackendSiteSearch, first.ServedBy)
			assert.Equal(t, urls, rig.yt.Asked(), "the first failed video does not stop later reads")

			next := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
			assert.False(t, next.Tried[1].Skipped)
			assert.Equal(t, slices.Concat(urls, urls), rig.yt.Asked())
		})
	}
}

func TestTikTokAccountGateCoversPinnedAndHealthReads(t *testing.T) {
	t.Run("refusal", func(t *testing.T) {
		rig, _ := tiktokYtDlpSearchRig(t)
		rig.signIn(t)
		rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 403} }
		rig.search(t)

		p := tiktokPinned(listening.BackendYtDlp)
		a, err := rig.svc.Search(t.Context(), p, listening.Caller{Web: rig.web})
		require.NoError(t, err)
		skippedTikTokYtDlp(t, coverageOf(t, a, listening.SourceTikTok).Streams[0].Tried[0], listening.CodeRefused, "")

		rig.clock.Advance(listening.Fresh + time.Minute)
		rig.svc.TestStale(t.Context(), rig.web)
		assert.Equal(t, rig.clock.Now(), stateOf(t, rig.svc, listening.SourceTikTok).CheckedAt)
		assert.Empty(t, rig.yt.Asked(), "the daily test skipped yt-dlp")

		require.NoError(t, rig.svc.Test(t.Context(), listening.SourceTikTok, rig.web, true))
		assert.Empty(t, rig.yt.Asked(), "test again skipped yt-dlp")
		assert.Len(t, rig.tab.fetched(), 1)
		assert.Equal(t, 1, rig.told.Count())
	})

	t.Run("rate limit", func(t *testing.T) {
		rig, urls := tiktokYtDlpSearchRig(t)
		rig.signIn(t)
		throttle := func(string) map[string]any { return map[string]any{"status": 429, "retry_after": "120"} }
		rig.tab.answer = throttle
		rig.search(t)

		rig.tab.answer = nil
		require.NoError(t, rig.svc.Test(t.Context(), listening.SourceTikTok, rig.web, true))
		assert.Equal(t, urls, rig.yt.Asked(), "clearing the rest allows both backends")
		assert.Len(t, rig.tab.fetched(), 2)

		rig.tab.answer = throttle
		require.NoError(t, rig.svc.Test(t.Context(), listening.SourceTikTok, rig.web, true))
		assert.Equal(t, urls, rig.yt.Asked(), "a fresh 429 stops yt-dlp within test again")
		assert.Len(t, rig.tab.fetched(), 3)
		assert.Zero(t, rig.told.Count())
	})
}

func tiktokPinned(backend string) listening.Plan {
	p := plan([]string{listening.SourceTikTok}, "VETC")
	p.WindowDays = 30
	p.Backends = map[string]string{listening.SourceTikTok: backend}

	return p
}

func (r *tiktokRig) wrapSearch(backend string, wrap func(listening.Request) listening.Request) {
	for _, p := range r.cfg.Platforms {
		if p.Name != listening.SourceTikTok {
			continue
		}

		for i, b := range p.Backends {
			if b.Name == backend {
				p.Backends[i].Search = func(ctx context.Context, req listening.Request) (listening.Result, error) {
					return b.Search(ctx, wrap(req))
				}
			}
		}
	}

	r.svc = listening.New(r.cfg)
}

func TestTikTokQueuedYtDlpSeesAccountStopBeforeTheTurnEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   listening.Code
		until  string
	}{
		{"refused", 403, listening.CodeRefused, ""},
		{"rate limited", 429, listening.CodeRateLimited, start.Add(2 * time.Minute).Format(time.RFC3339)},
		{"limit reached", 402, listening.CodeLimitReached,
			start.Truncate(24 * time.Hour).Add(24 * time.Hour).Format(time.RFC3339)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, _ := tiktokYtDlpSearchRig(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			reading, queued, ytDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
			rig.wrapSearch(listening.BackendWebAPI, func(r listening.Request) listening.Request {
				if r.Session.Verifying() {
					return r
				}

				read := r.Read
				r.Read = func(ctx context.Context, host string, cadence listening.Cadence) (func(), error) {
					end, err := read(ctx, host, cadence)
					if err != nil {
						return nil, err
					}

					return func() {
						end()
						// The queued search gets its turn before the account backend can return its result.
						select {
						case <-ytDone:
						case <-ctx.Done():
						}
					}, nil
				}

				return r
			})
			rig.wrapSearch(listening.BackendYtDlp, func(r listening.Request) listening.Request {
				pace := r.Pace
				signal := sync.OnceFunc(func() { close(queued) })
				r.Pace = func(ctx context.Context, host string, gap time.Duration) (func(), error) {
					signal()

					return pace(ctx, host, gap)
				}

				return r
			})
			rig.signIn(t)
			rig.tab.answer = func(string) map[string]any {
				close(reading)
				select {
				case <-queued:
				case <-ctx.Done():
				}

				return map[string]any{"status": tc.status, "retry_after": "120"}
			}

			account := make(chan error, 1)
			go func() {
				_, err := rig.svc.Search(ctx, tiktokPinned(listening.BackendWebAPI), listening.Caller{Web: rig.web})
				account <- err
			}()

			select {
			case <-reading:
			case <-ctx.Done():
				t.Fatal("the account did not get TikTok's turn")
			}

			a, err := rig.svc.Search(ctx, tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: rig.web})
			close(ytDone)
			require.NoError(t, err)
			require.NoError(t, <-account)
			require.NoError(t, ctx.Err())
			skippedTikTokYtDlp(t, coverageOf(t, a, listening.SourceTikTok).Streams[0].Tried[0], tc.code, tc.until)
			assert.Empty(t, rig.yt.Asked())
		})
	}
}

func TestTikTokYtDlpKeepsTheVideoReadBeforeTheAccountStop(t *testing.T) {
	for _, filtered := range []bool{false, true} {
		name := "video in window"
		if filtered {
			name = "video filtered out"
		}

		t.Run(name, func(t *testing.T) {
			checkTikTokYtDlpPartial(t, filtered)
		})
	}
}

func checkTikTokYtDlpPartial(t *testing.T, filtered bool) {
	t.Helper()

	rig, urls := tiktokYtDlpSearchRig(t)
	if filtered {
		rig.yt.videos[urls[0]]["timestamp"] = start.AddDate(0, -6, 0).Unix()
	}

	rig.wrapSearch(listening.BackendYtDlp, func(r listening.Request) listening.Request {
		pace := r.Pace
		turns := 0
		r.Pace = func(ctx context.Context, host string, gap time.Duration) (func(), error) {
			turns++
			if turns == 2 {
				_, err := rig.svc.Search(ctx, tiktokPinned(listening.BackendWebAPI), listening.Caller{Web: rig.web})
				if err != nil {
					return nil, err
				}
			}

			return pace(ctx, host, gap)
		}

		return r
	})
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 403} }

	a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: rig.web})
	require.NoError(t, err)
	cov := coverageOf(t, a, listening.SourceTikTok)
	assert.Equal(t, listening.CodeRefused, cov.Code)

	if filtered {
		assert.Empty(t, a.Items)
		skippedTikTokYtDlp(t, cov.Streams[0].Tried[0], listening.CodeRefused, "")
	} else {
		assert.Equal(t, listening.StatePartial, cov.State)
		assert.Contains(t, cov.Streams[0].Tried[0].Detail, "account")
		require.Len(t, a.Items, 1)
		assert.Equal(t, urls[0], a.Items[0].URL)
	}

	assert.Equal(t, urls[:1], rig.yt.Asked())
	assert.Nil(t, stateOf(t, rig.svc, listening.SourceTikTok).Backends[1].Resting)
	assert.Equal(t, 1, rig.told.Count())
}

func TestTikTokYtDlpSkipsWhenAccountStateCannotBeReadAfterProbe(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.wrapSearch(listening.BackendYtDlp, func(r listening.Request) listening.Request {
		// The registry has already probed the backend. Break the account read before Search runs.
		_, err := rig.cfg.DB.ExecContext(t.Context(), "ALTER TABLE listening_accounts RENAME TO unavailable_accounts")
		assert.NoError(t, err)

		return r
	})

	web := func(ctx context.Context, query string, limit int) (websearch.Answer, error) {
		t.Error("yt-dlp started discovery with unreadable account state")

		return rig.web(ctx, query, limit)
	}
	a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: web})
	require.NoError(t, err)
	skippedTikTokYtDlp(t, coverageOf(t, a, listening.SourceTikTok).Streams[0].Tried[0], listening.CodeBroken, "")
	assert.Empty(t, rig.yt.Asked())
	assert.Zero(t, rig.told.Count())
}
