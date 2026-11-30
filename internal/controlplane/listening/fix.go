package listening

import (
	"slices"
	"strings"
	"time"
)

// Fix is the one step that fixes a source's failure, worded once and shared by the Social listening page and
// listen_search's coverage line, so the two never disagree: last30days keeps one registry of (source, failure) fixes
// read by both its doctor and its post-run nudge (lib/prescriptions.py:1-13, lib/quality_nudge.py:6-8). Each code's
// step is what the references prescribe for it: a refusal waits out its rest or is tested again by hand (last30days'
// doctor clears its Reddit skips when asked, doctor.py:2945-2950), a rate limit and a spent quota wait (Agent-Reach
// "cooldown", runtime/manage.py:236-238), a timeout is no sign of a broken source (quality_nudge.py:445-451), a sign-in
// wall needs an account (Agent-Reach "needs_login", manage.py:233-235), a missing program is the control plane's to
// provide (last30days' ytdlp_missing fix, prescriptions.py:278-282; Agent-Reach "needs_setup", manage.py:225), and
// anything else is tested again, then
// reported (Agent-Reach docs/troubleshooting.md:18). until is when its rest ends, zero when it does not rest. A signed
// source's refusal is its account's; TikTok's yt-dlp refused on its own, its route without the account, has its own
// step instead (tiktokRouteFix, chosen by tiktokRefusal and Service.keptFix, issue #1600).
func Fix(source string, code Code, until time.Time) string {
	name := Label(source)
	at := atTime(until)

	signed := slices.Contains([]string{
		SourceX, SourceLinkedIn, SourceTikTok, SourceZhihu, SourceWeibo, SourceDouyin, SourceXiaohongshu,
	}, source)

	switch {
	case signed && code == CodeNeedLogin:
		return name + "'s account is not signed in, or its session ended: sign it in again on the Social listening " +
			"page. Its other backends serve meanwhile."
	case signed && code == CodeRefused:
		return name + " refused its signed-in account or asked it for a security check, so it is not read until you " +
			"sign in again: clear what " + name + " asks in your own browser, then sign in again on the Social " +
			"listening page. Its other backends serve meanwhile."
	}

	switch code {
	case CodeNeedLogin:
		return name + " answers only a signed-in account, and none is set up for it: its other backends serve " +
			"meanwhile."
	case CodeNeedSetup:
		program := "a program it runs"
		if source == SourceYouTube || source == SourceTikTok {
			program = "yt-dlp"
		}

		return name + " needs " + program + ", which is missing on this control plane: the control plane installs " +
			"its pinned release by itself, and " + name + " comes back once that install succeeds. If it stays " +
			"missing, its reading says why the install failed; check that this server can download the release."
	case CodeRefused:
		if at == "" {
			at = " after its rest"
		}

		return name + " refused this server's network. It is asked again" + at + "; test it again on the Social " +
			"listening page to try it now."
	case CodeRateLimited:
		if at == "" {
			at = " in an hour"
		}

		return name + " asked to slow down. It is asked again" + at + " by itself."
	case CodeLimitReached:
		if at == "" {
			at = " at 00:00 UTC"
		}

		return name + "'s daily quota is spent. It comes back" + at + " by itself."
	case CodeNotFound:
		return name + " answered that the page asked does not exist: its address may have changed. Test it " +
			"again; if it stays, the backend needs fixing."
	case CodeTimeout:
		return name + " did not answer in time, which is no sign that it is broken. It is asked again in a minute."
	case CodeNoResults:
		return name + " found nothing for its live test, a search that always has results: it may answer empty " +
			"pages to this network. Test it again later."
	case CodeBroken:
		return name + " answered something other than its usual answer: it may have changed. Test it again; if it " +
			"stays broken, the backend needs fixing."
	default:
		return ""
	}
}

// tiktokRouteFix is the step for TikTok's yt-dlp refused on its own (a login redirect, a 403 or a challenge it could
// not pass, #1538 and #1583; or its web search refused), which is no refusal of the account: it says that yt-dlp, the
// route without the account, was refused and when it is asked again, in the words of a refusal without an account
// above, and asks no one to sign in nor says the account works (owner, 2026-11-30, issue #1600). No reference separates
// a route's refusal from an account's, so the words are inference.
func tiktokRouteFix(until time.Time) string {
	at := atTime(until)
	if at == "" {
		at = " after its rest"
	}

	return "yt-dlp, " + Label(SourceTikTok) + "'s route without the account, was refused. It is asked again" + at +
		"; test it again on the Social listening page to try it now. Its other backends serve meanwhile."
}

// tiktokRefusal reads a TikTok refusal's cause from the attempts of a reading (issue #1600): the attempt that names it,
// whether it is yt-dlp's own refusal, and when yt-dlp is asked again. An attempt refused is one whose result is the
// refusal, or the one that served a stream in part beside it (Result.Failed). It is yt-dlp's own only when every
// attempt refused is yt-dlp's and none was the account's state shared with it (#1571's skip); any other is the
// account's, and wins, a person having to act (inference: no reference has both). ok is false when none refused.
func tiktokRefusal(streams []Stream) (cause Attempt, route bool, until time.Time, ok bool) {
	var own, other *Attempt

	for _, st := range streams {
		for i := range st.Tried {
			a := &st.Tried[i]
			// The attempt that served in part beside a refusal of its own; not the one whose search cards served after
			// an earlier refusal (Stream.cards), the refusal being that earlier attempt's (issue #1611).
			served := st.Code == CodeRefused && !st.cards && a.Result == resultOK && a.Backend == st.ServedBy &&
				i == len(st.Tried)-1

			switch {
			case a.Result != string(CodeRefused) && !served:
				continue
			case a.Backend != BackendYtDlp || a.account:
				if other == nil {
					other = a
				}
			default:
				if own == nil {
					own = a
				}

				if t, err := time.Parse(time.RFC3339, a.Until); err == nil && until.IsZero() {
					until = t
				}
			}
		}
	}

	switch {
	case other != nil:
		return *other, false, time.Time{}, true
	case own != nil:
		return *own, true, until, true
	default:
		return Attempt{}, false, time.Time{}, false
	}
}

// atTime is a rest's end as a Fix says it; empty when it does not rest.
func atTime(until time.Time) string {
	if until.IsZero() {
		return ""
	}

	return " at " + until.UTC().Format("15:04 UTC, Jan 2")
}

// labels are the sources' names as a person reads them, each brand's own spelling, as last30days names its sources
// for a reader in one map (render.py:239-265, SOURCE_LABELS); the owner listed YouTube, Google Play, App Store,
// Hacker News, GitHub, arXiv and DEV (issue #1373).
var labels = map[string]string{
	SourceWeb: "The web", SourceReddit: "Reddit", SourceYouTube: "YouTube", SourceGooglePlay: "Google Play",
	SourceAppStore: "App Store", SourceHackerNews: "Hacker News", SourceGitHub: "GitHub", SourceArxiv: "arXiv",
	SourceTechmeme: "Techmeme", SourceDevTo: "DEV", SourceBluesky: "Bluesky", SourceToutiao: "Toutiao",
	SourceBilibili: "Bilibili", SourceCareers: "Careers pages", SourceFacebook: "Facebook",
	SourceInstagram: "Instagram", SourceThreads: "Threads", SourceX: "X", SourceLinkedIn: "LinkedIn",
	SourceTikTok: "TikTok", SourceZhihu: "Zhihu", SourceWeibo: "Weibo", SourceDouyin: "Douyin",
	SourceXiaohongshu: "Xiaohongshu",
}

// Label is a source's name as a person reads it; an id it does not know is capitalised (last30days render.py:5311).
func Label(source string) string {
	if l, ok := labels[source]; ok {
		return l
	}

	if source == "" {
		return source
	}

	return strings.ToUpper(source[:1]) + source[1:]
}

// tells says whether a failure with this code is told to the owner: one that rests and comes back by itself is not,
// as Agent-Reach reports a rate limit as a "cooldown" to wait out, not a broken channel (runtime/manage.py:236-238),
// and last30days says a timeout needs no fix (quality_nudge.py:445-451); postiz tells only the failure a person must
// act on, a refresh that failed (refresh.integration.service.ts:148-166).
func tells(c Code) bool {
	return c != CodeRateLimited && c != CodeLimitReached && c != CodeTimeout
}
