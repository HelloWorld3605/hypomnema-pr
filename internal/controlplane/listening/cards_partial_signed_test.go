package listening_test

import (
	"context"
	"net/http"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1611 on the real routes, with made-up answers: TikTok, X and Reddit when only the web search's cards serve.

// tiktokCards is the TikTok rig whose yt-dlp finds nothing, so only site_search's cards can serve.
func tiktokCards(t *testing.T) *tiktokRig {
	t.Helper()

	rig, _ := tiktokYtDlpSearchRig(t)
	rig.wrapSearch(listening.BackendYtDlp, func(r listening.Request) listening.Request {
		r.Web = func(context.Context, string, int) (websearch.Answer, error) {
			return websearch.Answer{}, websearch.ErrNoResults
		}

		return r
	})

	return rig
}

// servedByCards checks a TikTok or X coverage of one stream served by site_search's cards.
func servedByCards(t *testing.T, a listening.Answer, source string) listening.Coverage {
	t.Helper()

	cov := coverageOf(t, a, source)
	require.Len(t, cov.Streams, 1)
	require.Equal(t, listening.BackendSiteSearch, cov.Streams[0].ServedBy)
	require.NotEmpty(t, a.Items)

	for _, it := range a.Items {
		require.Equal(t, listening.EvidenceSearchCard, it.Evidence)
	}

	return cov
}

// #1537's case 3b: the account refused and yt-dlp stopped by it (#1571), a card serving: partial, refused, the
// account's step, every attempt listed; in this search and in a later one during the account's stop. The account's
// own notice is sent once, and no other.
func TestTikTokCardsAfterTheAccountRefusedArePartial(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 403, "body": "  "} }

	for _, name := range []string{"this search", "a later search during the stop"} {
		cov := servedByCards(t, rig.search(t), listening.SourceTikTok)
		assert.Equal(t, listening.StatePartial, cov.State, name)
		assert.Equal(t, listening.CodeRefused, cov.Code, name)
		assertAccountFix(t, cov.Fix)

		tried := cov.Streams[0].Tried
		require.Len(t, tried, 3, name)
		assert.Equal(t, listening.BackendWebAPI, tried[0].Backend)
		assert.Equal(t, string(listening.CodeRefused), tried[0].Result)
		skippedTikTokYtDlp(t, tried[1], listening.CodeRefused, "")
		assert.Equal(t, "ok", tried[2].Result)

		src := stateOf(t, rig.svc, listening.SourceTikTok)
		assert.Equal(t, listening.GroupUnverified, src.Group, name)
		require.NotNil(t, src.LastError)
		assert.Equal(t, listening.CodeRefused, src.LastError.Code)
		assert.Equal(t, listening.BackendWebAPI, src.LastError.Backend)
		assertAccountFix(t, src.LastError.Fix)
	}

	assert.Empty(t, rig.yt.Asked())
	require.Equal(t, 1, rig.told.Count(), "the account's own notice, once")
	assertAccountFix(t, rig.told.all[0].Fix)

	rig.svc = listening.New(rig.cfg)
	src := stateOf(t, rig.svc, listening.SourceTikTok)
	assert.Equal(t, listening.GroupUnverified, src.Group)
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.BackendWebAPI, src.LastError.Backend)
	assertAccountFix(t, src.LastError.Fix)
}

// yt-dlp refused on its own, the account's answer broken: partial, refused, yt-dlp's own step naming its rest, kept
// under yt-dlp on the page, also after a restart and in a later search while yt-dlp rests. No notice.
func TestTikTokCardsAfterYtDlpRefusedArePartial(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 200, "body": "<html>"} }
	refuseYtDlp(rig, ytDlpRefusals[1].message, func(string) bool { return true })

	cov := servedByCards(t, rig.search(t), listening.SourceTikTok)
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeRefused, cov.Code, "more specific than the account's broken answer")
	assertRouteFix(t, cov.Fix, restEnd)

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	assert.Equal(t, listening.GroupUnverified, src.Group)
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.BackendYtDlp, src.LastError.Backend)
	assertRouteFix(t, src.LastError.Fix, restEnd)

	asked := len(rig.yt.Asked())
	rig.clock.Advance(listening.BrokenRest + time.Minute)

	cov = servedByCards(t, rig.search(t), listening.SourceTikTok)
	assert.Len(t, rig.yt.Asked(), asked, "yt-dlp rests")
	assert.True(t, cov.Streams[0].Tried[1].Skipped)
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeRefused, cov.Code)
	assertRouteFix(t, cov.Fix, restEnd)
	assert.Zero(t, rig.told.Count(), "a partial reading sends no notice")

	// After a restart no rest is known, so yt-dlp is asked on the next search (issue #1603).
	rig.svc = listening.New(rig.cfg)
	src = stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.BackendYtDlp, src.LastError.Backend)
	assertRouteFix(t, src.LastError.Fix, " on the next search")
}

// No TikTok account was ever signed in: that alone changes nothing, but a yt-dlp failure beside it makes the cards
// partial with yt-dlp's code, never need_login, and its step.
func TestTikTokNeverSignedInCountsOnlyYtDlpsFailure(t *testing.T) {
	t.Run("alone", func(t *testing.T) {
		rig := tiktokCards(t)

		cov := servedByCards(t, rig.search(t), listening.SourceTikTok)
		assert.Equal(t, string(listening.CodeNeedLogin), cov.Streams[0].Tried[0].Result)
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Empty(t, cov.Code)
		assert.Equal(t, listening.GroupWorking, stateOf(t, rig.svc, listening.SourceTikTok).Group)
	})

	for _, tc := range []struct {
		name  string
		setup func(rig *tiktokRig, urls []string)
		code  listening.Code
		fix   string
	}{
		{
			name: "yt-dlp refused",
			setup: func(rig *tiktokRig, _ []string) {
				refuseYtDlp(rig, ytDlpRefusals[0].message, func(string) bool { return true })
			},
			code: listening.CodeRefused,
		},
		{
			name: "yt-dlp missing",
			setup: func(rig *tiktokRig, _ []string) {
				rig.yt.failure = func(string) (string, error) { return "", exec.ErrNotFound }
			},
			code: listening.CodeNeedSetup, fix: "yt-dlp, which is missing",
		},
		{
			name: "yt-dlp's answer broken",
			setup: func(rig *tiktokRig, urls []string) {
				for _, u := range urls {
					rig.yt.videos[u] = map[string]any{"title": "no id"}
				}
			},
			code: listening.CodeBroken, fix: "answered something other than its usual answer",
		},
		{
			name: "the web search timed out for yt-dlp",
			setup: func(rig *tiktokRig, _ []string) {
				rig.wrapSearch(listening.BackendYtDlp, func(r listening.Request) listening.Request {
					r.Web = func(context.Context, string, int) (websearch.Answer, error) {
						return websearch.Answer{}, context.DeadlineExceeded
					}

					return r
				})
			},
			code: listening.CodeTimeout, fix: "did not answer in time",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, urls := tiktokYtDlpSearchRig(t)
			tc.setup(rig, urls)

			cov := servedByCards(t, rig.search(t), listening.SourceTikTok)
			assert.Equal(t, string(listening.CodeNeedLogin), cov.Streams[0].Tried[0].Result)
			assert.Equal(t, listening.StatePartial, cov.State)
			assert.Equal(t, tc.code, cov.Code, "never need_login")

			src := stateOf(t, rig.svc, listening.SourceTikTok)
			assert.Equal(t, listening.GroupUnverified, src.Group)
			require.NotNil(t, src.LastError)
			assert.Equal(t, tc.code, src.LastError.Code)
			assert.Equal(t, listening.BackendYtDlp, src.LastError.Backend)

			if tc.code == listening.CodeRefused {
				assertRouteFix(t, cov.Fix, restEnd)
				assertRouteFix(t, src.LastError.Fix, restEnd)
			} else {
				assert.Contains(t, cov.Fix, tc.fix)
				assert.Contains(t, src.LastError.Fix, tc.fix)
			}

			assert.Zero(t, rig.told.Count())
		})
	}
}

// An expired TikTok session (a sign-in page) is a failure: partial, need_login and its step, in this search and the
// next, which the account's state skips.
func TestTikTokCardsAfterAnExpiredSessionArePartial(t *testing.T) {
	rig := tiktokCards(t)
	rig.signIn(t)
	rig.tab.land = "https://www.tiktok.com/login"

	for range 2 {
		cov := servedByCards(t, rig.search(t), listening.SourceTikTok)
		assert.Equal(t, string(listening.CodeNeedLogin), cov.Streams[0].Tried[0].Result)
		assert.Equal(t, listening.StatePartial, cov.State)
		assert.Equal(t, listening.CodeNeedLogin, cov.Code)
		assert.Equal(t, listening.Fix(listening.SourceTikTok, listening.CodeNeedLogin, time.Time{}), cov.Fix)

		src := stateOf(t, rig.svc, listening.SourceTikTok)
		assert.Equal(t, listening.GroupUnverified, src.Group)
		require.NotNil(t, src.LastError)
		assert.Equal(t, listening.BackendWebAPI, src.LastError.Backend)
		assert.Equal(t, cov.Fix, src.LastError.Fix)
	}

	assert.Equal(t, 1, rig.told.Count(), "the account's own notice, once")
}

// A pinned site_search, or one the owner put first, has no earlier backend: its cards stay ok.
func TestTikTokCardsFirstStayOK(t *testing.T) {
	t.Run("pinned", func(t *testing.T) {
		rig, _ := tiktokYtDlpSearchRig(t)
		refuseYtDlp(rig, ytDlpRefusals[0].message, func(string) bool { return true })

		a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendSiteSearch), listening.Caller{Web: rig.web})
		require.NoError(t, err)
		assert.Equal(t, listening.StateOK, servedByCards(t, a, listening.SourceTikTok).State)
	})

	t.Run("first in the owner's order", func(t *testing.T) {
		rig, _ := tiktokYtDlpSearchRig(t)
		refuseYtDlp(rig, ytDlpRefusals[0].message, func(string) bool { return true })
		require.NoError(t, rig.svc.SetOrder(t.Context(), listening.SourceTikTok, []string{
			listening.BackendSiteSearch, listening.BackendWebAPI, listening.BackendYtDlp,
		}))

		cov := servedByCards(t, rig.search(t), listening.SourceTikTok)
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Len(t, cov.Streams[0].Tried, 1)
	})
}

// X: no account ever signed in changes nothing; each failure of a signed-in account makes the cards partial with its
// code and step; a pinned site_search stays ok.
func TestXCardsAfterTheAccountFailed(t *testing.T) {
	t.Run("never signed in", func(t *testing.T) {
		rig := newSignedRig(t)
		require.NoError(t, rig.svc.Consent(t.Context(), listening.SourceX))

		cov := servedByCards(t, rig.search(t, listening.SourceX), listening.SourceX)
		assert.Equal(t, string(listening.CodeNeedLogin), cov.Streams[0].Tried[0].Result)
		assert.True(t, cov.Streams[0].Tried[0].Skipped)
		assert.Equal(t, listening.StateOK, cov.State)
		assert.Empty(t, cov.Code)
	})

	for _, tc := range []struct {
		name   string
		status int
		code   listening.Code
		fix    string
	}{
		{"expired", http.StatusUnauthorized, listening.CodeNeedLogin, "its session ended: sign it in again"},
		{"refused", http.StatusForbidden, listening.CodeRefused, "refused its signed-in account"},
		{"rate limited", http.StatusTooManyRequests, listening.CodeRateLimited, "asked to slow down"},
		{"timeout", http.StatusGatewayTimeout, listening.CodeTimeout, "did not answer in time"},
		{"broken", http.StatusInternalServerError, listening.CodeBroken, "other than its usual answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newSignedRig(t)
			rig.signInX(t)
			rig.x.status = tc.status

			cov := servedByCards(t, rig.search(t, listening.SourceX), listening.SourceX)
			assert.Equal(t, listening.StatePartial, cov.State)
			assert.Equal(t, tc.code, cov.Code)
			assert.Contains(t, cov.Fix, tc.fix)

			src := stateOf(t, rig.svc, listening.SourceX)
			assert.Equal(t, listening.GroupUnverified, src.Group)
			require.NotNil(t, src.LastError)
			assert.Equal(t, tc.code, src.LastError.Code)
			assert.Equal(t, listening.BackendXGraphQL, src.LastError.Backend)
			assert.Contains(t, src.LastError.Fix, tc.fix)

			// A later search: the account's state or the backend's rest skips it, and the cards stay partial.
			cov = servedByCards(t, rig.search(t, listening.SourceX), listening.SourceX)
			assert.True(t, cov.Streams[0].Tried[0].Skipped)
			assert.Equal(t, listening.StatePartial, cov.State)
			assert.Equal(t, tc.code, cov.Code)

			told := 0
			if tc.code == listening.CodeNeedLogin || tc.code == listening.CodeRefused {
				told = 1
			}

			assert.Equal(t, told, rig.told.Count(), "only the account's own notice")
		})
	}

	t.Run("pinned site_search", func(t *testing.T) {
		rig := newSignedRig(t)
		rig.signInX(t)
		rig.x.status = http.StatusForbidden

		p := plan([]string{listening.SourceX}, "VETC")
		p.WindowDays = 30
		p.Backends = map[string]string{listening.SourceX: listening.BackendSiteSearch}

		before := rig.x.searches

		a, err := rig.svc.Search(t.Context(), p, listening.Caller{Web: rig.web})
		require.NoError(t, err)
		assert.Equal(t, listening.StateOK, servedByCards(t, a, listening.SourceX).State)
		assert.Equal(t, before, rig.x.searches, "X itself is not asked")
	})
}

// Reddit's JSON refused: the web search's threads alone, the archive not read, are partial and refused; one thread
// the archive filled is a copy that was read, and nothing changes. Issue #1611's third Reddit case, a part not read by
// the archive itself keeping its own code when every item is a card, has no Reddit test: webArcticBackend
// (sources.go) gives the archive's failure as its error only when no thread is left, and never as Result.Failed beside
// threads, so Reddit's route cannot reach that case today. The registry's rule for any backend that serves with a
// Result.Failed is TestAPartialReadKeepsItsOwnCode (cards_partial_test.go; issue #1618).
func TestRedditCardsAfterItsJSONRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		archive func(t *testing.T) string
		state   string
		code    listening.Code
	}{
		{
			name: "the archive not read",
			archive: func(t *testing.T) string {
				_, u := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				})

				return u
			},
			state: listening.StatePartial, code: listening.CodeRefused,
		},
		{
			name:    "the archive filled the threads",
			archive: func(t *testing.T) string { _, u := archive(t); return u },
			state:   listening.StateOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, redditURL := startSite(t, blockedPage)
			s := listening.New(listening.Config{
				Platforms: listening.Sources(listening.Endpoints{RedditURL: redditURL, ArcticURL: tc.archive(t)},
					siteClient),
				Now: newClock().Now, Sleep: noSleep,
			})

			a, err := s.Search(t.Context(), plan([]string{listening.SourceReddit}, "VETC"),
				listening.Caller{Web: redditWeb})
			require.NoError(t, err)

			cov := coverageOf(t, a, listening.SourceReddit)
			require.Equal(t, listening.BackendWebArctic, cov.Streams[0].ServedBy)
			assert.Equal(t, string(listening.CodeRefused), cov.Streams[0].Tried[0].Result)
			assert.Equal(t, tc.state, cov.State)
			assert.Equal(t, tc.code, cov.Code)

			if tc.code != "" {
				assert.Equal(t, listening.Fix(listening.SourceReddit, tc.code, start.Add(listening.RefusedRest)), cov.Fix)
			}
		})
	}
}
