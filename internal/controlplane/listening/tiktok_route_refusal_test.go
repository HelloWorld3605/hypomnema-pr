package listening_test

import (
	"context"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1600: TikTok refusing yt-dlp, its route without the account, is not TikTok refusing the account. Its text
// says that yt-dlp was refused and when it is asked again, and asks no one to sign in; only the account's own
// refusal, or yt-dlp skipped because of it (#1571), asks for a sign-in again, also when both happened.

// ytDlpRefusals are TikTok's refusals of a yt-dlp read: its login redirect, a 403 and a challenge it cannot pass
// (#1538, #1583).
var ytDlpRefusals = []struct{ name, message string }{
	{"login redirect", "TikTok is requiring login for access to this content"},
	{"403", "Unable to download webpage: HTTP Error 403: Forbidden"},
	{"challenge", "Unable to solve JS challenge" + ytDlpBugReport},
}

// restEnd is how a Fix names the end of yt-dlp's rest after a refusal met at start.
var restEnd = " at " + start.Add(listening.RefusedRest).UTC().Format("15:04 UTC, Jan 2")

func assertRouteFix(t *testing.T, fix, at string) {
	t.Helper()

	assert.Contains(t, fix, "yt-dlp")
	assert.Contains(t, fix, "asked again"+at)
	assert.NotContains(t, fix, "sign in")
	assert.NotContains(t, fix, "signed-in")
	assert.NotContains(t, fix, "signed in")
}

func assertAccountFix(t *testing.T, fix string) {
	t.Helper()

	assert.Contains(t, fix, "refused its signed-in account")
	assert.Contains(t, fix, "sign in again")
}

func backendStateOf(t *testing.T, st listening.SourceState, name string) listening.BackendState {
	t.Helper()

	for _, b := range st.Backends {
		if b.Name == name {
			return b
		}
	}

	require.Failf(t, "no backend", "no backend %s in %+v", name, st.Backends)

	return listening.BackendState{}
}

func refuseYtDlp(rig *tiktokRig, message string, at func(address string) bool) {
	rig.yt.failure = func(address string) (string, error) {
		if at(address) {
			return "ERROR: [TikTok] " + message, &exec.ExitError{}
		}

		return "", nil
	}
}

func TestTikTokYtDlpRefusalAsksNoSignIn(t *testing.T) {
	for _, tc := range ytDlpRefusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("site_search served", func(t *testing.T) {
				rig, _ := tiktokYtDlpSearchRig(t)
				rig.signIn(t)
				rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 200, "body": "<html>"} }
				refuseYtDlp(rig, tc.message, func(string) bool { return true })

				st := coverageOf(t, rig.search(t), listening.SourceTikTok).Streams[0]
				require.Equal(t, listening.BackendSiteSearch, st.ServedBy)

				b := backendStateOf(t, stateOf(t, rig.svc, listening.SourceTikTok), listening.BackendYtDlp)
				require.NotNil(t, b.LastError)
				assert.Equal(t, listening.CodeRefused, b.LastError.Code)
				assertRouteFix(t, b.LastError.Fix, restEnd)
				assert.Zero(t, rig.told.Count())
			})

			t.Run("served in part", func(t *testing.T) {
				rig, urls := tiktokYtDlpSearchRig(t)
				rig.signIn(t)
				rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 200, "body": "<html>"} }
				refuseYtDlp(rig, tc.message, func(address string) bool { return address == urls[1] })

				cov := coverageOf(t, rig.search(t), listening.SourceTikTok)
				require.Equal(t, listening.BackendYtDlp, cov.Streams[0].ServedBy)
				require.Equal(t, listening.CodeRefused, cov.Code)
				assertRouteFix(t, cov.Fix, restEnd)

				src := stateOf(t, rig.svc, listening.SourceTikTok)
				require.NotNil(t, src.LastError)
				assert.Equal(t, listening.CodeRefused, src.LastError.Code)
				assertRouteFix(t, src.LastError.Fix, restEnd)
			})

			for _, account := range []bool{true, false} {
				name := "pinned, signed in"
				if !account {
					name = "pinned, no account"
				}

				t.Run(name, func(t *testing.T) {
					rig, _ := tiktokYtDlpSearchRig(t)
					if account {
						rig.signIn(t)
					}

					refuseYtDlp(rig, tc.message, func(string) bool { return true })

					a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: rig.web})
					require.NoError(t, err)
					cov := coverageOf(t, a, listening.SourceTikTok)
					require.Equal(t, listening.StateNotRead, cov.State)
					require.Equal(t, listening.CodeRefused, cov.Code)
					assertRouteFix(t, cov.Fix, restEnd)

					require.Equal(t, 1, rig.told.Count(), "the notice is sent as before")
					assert.Equal(t, listening.CodeRefused, rig.told.all[0].Code)
					assertRouteFix(t, rig.told.all[0].Fix, restEnd)

					src := stateOf(t, rig.svc, listening.SourceTikTok)
					require.NotNil(t, src.LastError)
					assert.Equal(t, listening.BackendYtDlp, src.LastError.Backend)
					assertRouteFix(t, src.LastError.Fix, restEnd)
					b := backendStateOf(t, src, listening.BackendYtDlp)
					require.NotNil(t, b.LastError)
					assertRouteFix(t, b.LastError.Fix, restEnd)

					// After a restart the rests are gone, so yt-dlp is asked on the next search; the kept errors still
					// name its refusal (issue #1603).
					rig.svc = listening.New(rig.cfg)
					src = stateOf(t, rig.svc, listening.SourceTikTok)
					require.NotNil(t, src.LastError)
					assertRouteFix(t, src.LastError.Fix, " on the next search")
					b = backendStateOf(t, src, listening.BackendYtDlp)
					require.NotNil(t, b.LastError)
					assertRouteFix(t, b.LastError.Fix, " on the next search")
				})
			}
		})
	}
}

// The account refused, yt-dlp skipped because of it (#1571): today's sign-in text, unpinned and pinned to yt-dlp.
func TestTikTokAccountRefusalKeepsItsSignInText(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 403, "body": "  "} }

	cov := coverageOf(t, rig.search(t), listening.SourceTikTok)
	skippedTikTokYtDlp(t, cov.Streams[0].Tried[1], listening.CodeRefused, "")
	require.Equal(t, 1, rig.told.Count())
	assertAccountFix(t, rig.told.all[0].Fix)

	a, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: rig.web})
	require.NoError(t, err)
	cov = coverageOf(t, a, listening.SourceTikTok)
	skippedTikTokYtDlp(t, cov.Streams[0].Tried[0], listening.CodeRefused, "")
	require.Equal(t, listening.CodeRefused, cov.Code)
	assertAccountFix(t, cov.Fix)
	assert.Empty(t, rig.yt.Asked())

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.BackendYtDlp, src.LastError.Backend, "the skipped yt-dlp is the reading's failure")
	assertAccountFix(t, src.LastError.Fix)

	rig.svc = listening.New(rig.cfg)
	src = stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assertAccountFix(t, src.LastError.Fix)
	assert.Equal(t, 1, rig.told.Count(), "the account is told once")
}

// yt-dlp refused in one search, the account in a later one: the account's notice is still sent, once, and the
// page then shows the account's text, a person having to act.
func TestTikTokYtDlpThenAccountRefusalTellsTheAccount(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.signIn(t)
	refuseYtDlp(rig, ytDlpRefusals[2].message, func(string) bool { return true })

	_, err := rig.svc.Search(t.Context(), tiktokPinned(listening.BackendYtDlp), listening.Caller{Web: rig.web})
	require.NoError(t, err)
	require.Equal(t, 1, rig.told.Count())
	assertRouteFix(t, rig.told.all[0].Fix, restEnd)

	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 403, "body": "  "} }
	_, err = rig.svc.Search(t.Context(), tiktokPinned(listening.BackendWebAPI), listening.Caller{Web: rig.web})
	require.NoError(t, err)
	require.Equal(t, 2, rig.told.Count(), "the account's refusal is told after yt-dlp's")
	assert.Equal(t, listening.CodeRefused, rig.told.all[1].Code)
	assertAccountFix(t, rig.told.all[1].Fix)

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assertAccountFix(t, src.LastError.Fix)
	b := backendStateOf(t, src, listening.BackendYtDlp)
	require.NotNil(t, b.LastError)
	assertAccountFix(t, b.LastError.Fix)

	rig.search(t)
	assert.Equal(t, 2, rig.told.Count(), "the account is told once")
}

// yt-dlp refused in one stream, the account in the next of the same search: the coverage, the page and the notice
// give the account's text.
func TestTikTokBothRefusedInOneSearchShowTheAccount(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.wrapSearch(listening.BackendSiteSearch, func(r listening.Request) listening.Request {
		r.Web = func(context.Context, string, int) (websearch.Answer, error) {
			return websearch.Answer{}, listening.Fail(listening.CodeBroken, "the web search answered nothing usable")
		}

		return r
	})
	rig.signIn(t)

	var calls atomic.Int32

	rig.tab.answer = func(string) map[string]any {
		if calls.Add(1) == 1 {
			return map[string]any{"status": 200, "body": "<html>"}
		}

		return map[string]any{"status": 403, "body": "  "}
	}
	// The first stream's yt-dlp is refused; the web API's broken rest ends before the second stream asks it.
	rig.yt.failure = func(string) (string, error) {
		rig.clock.Advance(listening.BrokenRest + time.Second)

		return "ERROR: [TikTok] " + ytDlpRefusals[1].message, &exec.ExitError{}
	}

	p := plan([]string{listening.SourceTikTok}, "VETC", "VETC thu phí")
	p.WindowDays = 30
	a, err := rig.svc.Search(t.Context(), p, listening.Caller{Web: rig.web})
	require.NoError(t, err)

	cov := coverageOf(t, a, listening.SourceTikTok)
	require.Len(t, cov.Streams, 2)
	assert.Equal(t, string(listening.CodeRefused), cov.Streams[0].Tried[1].Result)
	assert.False(t, cov.Streams[0].Tried[1].Skipped, "yt-dlp was asked and refused")
	assert.Equal(t, string(listening.CodeRefused), cov.Streams[1].Tried[0].Result)
	assert.False(t, cov.Streams[1].Tried[0].Skipped, "the account was asked and refused")
	require.Equal(t, listening.CodeRefused, cov.Code)
	assertAccountFix(t, cov.Fix)

	require.Equal(t, 1, rig.told.Count(), "the account's notice, once")
	assertAccountFix(t, rig.told.all[0].Fix)

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assertAccountFix(t, src.LastError.Fix)
}

// Only TikTok's yt-dlp refusal changes: every other signed source keeps its account's refusal text.
func TestOtherSignedSourcesKeepTheirRefusalText(t *testing.T) {
	for _, source := range []string{
		listening.SourceX, listening.SourceLinkedIn, listening.SourceTikTok, listening.SourceZhihu,
		listening.SourceWeibo, listening.SourceDouyin, listening.SourceXiaohongshu,
	} {
		fix := listening.Fix(source, listening.CodeRefused, time.Time{})
		assert.Contains(t, fix, listening.Label(source)+" refused its signed-in account", source)
		assert.Contains(t, fix, "sign in again", source)
	}
}

// The daily live test that finds yt-dlp refused, its other backends broken, tells the owner yt-dlp's step.
func TestTikTokLiveTestTellsYtDlpsRefusal(t *testing.T) {
	rig, _ := tiktokYtDlpSearchRig(t)
	rig.wrapSearch(listening.BackendSiteSearch, func(r listening.Request) listening.Request {
		r.Web = func(context.Context, string, int) (websearch.Answer, error) {
			return websearch.Answer{}, listening.Fail(listening.CodeBroken, "the web search answered nothing usable")
		}

		return r
	})
	rig.signIn(t)
	rig.tab.answer = func(string) map[string]any { return map[string]any{"status": 200, "body": "<html>"} }
	refuseYtDlp(rig, ytDlpRefusals[1].message, func(string) bool { return true })

	require.NoError(t, rig.svc.Test(t.Context(), listening.SourceTikTok, rig.web, false))
	require.Equal(t, 1, rig.told.Count())
	assert.Equal(t, listening.CodeRefused, rig.told.all[0].Code)
	assertRouteFix(t, rig.told.all[0].Fix, restEnd)

	src := stateOf(t, rig.svc, listening.SourceTikTok)
	require.NotNil(t, src.LastError)
	assert.Equal(t, listening.BackendYtDlp, src.LastError.Backend)
	assertRouteFix(t, src.LastError.Fix, restEnd)
}
