package listening_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1603, the follow-ups of #1600: TikTok's web search refused is no refusal of its account either, a reading
// served in part keeps the serving backend's failure, and the route's text says only what is known.

func assertNoSignIn(t *testing.T, fix string) {
	t.Helper()

	require.NotEmpty(t, fix)
	assert.NotContains(t, fix, "sign in")
	assert.NotContains(t, fix, "signed-in")
	assert.NotContains(t, fix, "signed in")
}

// refuseSiteSearch makes TikTok's web search on its site refused by every provider.
func refuseSiteSearch(rig *tiktokRig) {
	rig.wrapSearch(listening.BackendSiteSearch, func(r listening.Request) listening.Request {
		r.Web = func(context.Context, string, int) (websearch.Answer, error) {
			return websearch.Answer{}, listening.Fail(listening.CodeRefused, "every provider refused this network")
		}

		return r
	})
}

// TikTok's web search refused, the account fine: no sign-in is asked, on the coverage, the notice or the page.
func TestTikTokSiteSearchRefusalAsksNoSignIn(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	refuseSiteSearch(rig)
	rig.signIn(t)

	a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendSiteSearch), listening.Caller{Web: rig.web})
	require.NoError(t, err)

	cov := coverageOf(t, a, listening.SourceTikTok)
	require.Equal(t, listening.CodeRefused, cov.Code)
	assertNoSignIn(t, cov.Fix)
	assert.Contains(t, cov.Fix, "web search")
	assert.Contains(t, cov.Fix, "asked again"+restEnd)
	assert.NotContains(t, cov.Fix, "other backends", "a plan pinned to it was served by no other backend")

	require.Equal(t, 1, rig.told.Count())
	assertNoSignIn(t, rig.told.all[0].Fix)

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.BackendSiteSearch, src.LastError.Backend)
	assertNoSignIn(t, src.LastError.Fix)
	b := backendStateOf(t, src, listening.BackendSiteSearch)
	require.NotNil(t, b.LastError)
	assertNoSignIn(t, b.LastError.Fix)
	assert.Contains(t, b.LastError.Fix, "asked again"+restEnd)
}

// yt-dlp and the web search both refused, the account fine and asked: the text names both routes and asks no
// sign-in.
func TestTikTokYtDlpAndSiteSearchRefusedAskNoSignIn(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	refuseSiteSearch(rig)
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 200, "body": "<html>"} }
	refuseYtDlp(rig, ytDlpRefusals[1].message, func(string) bool { return true })

	cov := coverageOf(t, rig.search(t), listening.SourceTikTok)
	require.Equal(t, listening.CodeRefused, cov.Code)
	assertNoSignIn(t, cov.Fix)
	assert.Contains(t, cov.Fix, "yt-dlp and the web search")
	assert.Contains(t, cov.Fix, "were refused")

	require.Equal(t, 1, rig.told.Count())
	assertNoSignIn(t, rig.told.all[0].Fix)

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assertNoSignIn(t, src.LastError.Fix)
}

// A plan pinned to yt-dlp has no other backend serving meanwhile; an unpinned one does.
func TestTikTokRouteFixSaysOtherBackendsOnlyWhenAsked(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.signIn(t)
	refuseYtDlp(rig, ytDlpRefusals[0].message, func(string) bool { return true })

	a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: rig.web})
	require.NoError(t, err)
	cov := coverageOf(t, a, listening.SourceTikTok)
	assertRouteFix(t, cov.Fix, restEnd)
	assert.NotContains(t, cov.Fix, "other backends")
	require.Equal(t, 1, rig.told.Count())
	assert.NotContains(t, rig.told.all[0].Fix, "other backends")
}

// A reading served in part beside its own failure, after another backend failed otherwise, is kept under the backend
// that served it, whose failure the code is (every source, not only TikTok).
func TestAPartialReadKeepsTheServingBackend(t *testing.T) {
	c := newClock()
	until := start.Add(2 * time.Hour)
	served := routed("site_search", "web", func(string) (listening.Result, error) {
		f := listening.Fail(listening.CodeRefused, "the next page refused")
		f.Until = until

		return listening.Result{Items: []listening.Item{post("p1", "VETC thu phí sai", 1)}, Failed: f}, nil
	})
	s := kept(t, c, nil, listening.Platform{Name: "forum", Backends: []listening.Backend{
		(&backend{err: context.DeadlineExceeded}).spec("json", "forum.example"), served,
	}})

	cov := coverageOf(t, search(t, s, "forum"), "forum")
	require.Equal(t, listening.StatePartial, cov.State)
	require.Equal(t, listening.CodeRefused, cov.Code)
	assert.Equal(t, listening.Fix("forum", listening.CodeRefused, until), cov.Fix, "the serving backend's rest end")

	src := stateOf(t, s, "forum")
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.CodeRefused, src.LastError.Code)
	assert.Equal(t, "site_search", src.LastError.Backend)
	assert.True(t, strings.Contains(src.LastError.Detail, "the next page refused"), src.LastError.Detail)
}
