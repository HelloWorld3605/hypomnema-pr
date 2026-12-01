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
// source's refusal is its account's; TikTok's routes without the account refused on their own have their own
// steps instead (tiktokRouteFix, chosen by tiktokRefusal and Service.keptFix, issues #1600 and #1603).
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

// tiktokRouteFix is the step for TikTok's routes without the account refused on their own: yt-dlp (a login redirect, a
// 403 or a challenge it could not pass, #1538 and #1583; or its web search refused) or the web search of TikTok's site
// (issue #1603), which are no refusal of the account. It says which route was refused and when it is asked again, in
// the words of a refusal without an account above, and asks no one to sign in nor says the account works (owner,
// 2026-11-30, issue #1600). when is the rest's end as a Fix says it (atTime), or what is known without one (restWhen);
// others says another backend was asked beside them, so it serves meanwhile, which a plan pinned to one route does not
// (issue #1603). No reference separates a route's refusal from an account's, so the words are inference.
func tiktokRouteFix(routes []string, when string, others bool) string {
	names := make([]string, 0, len(routes))
	for _, b := range routes {
		name := "yt-dlp"
		if b == BackendSiteSearch {
			name = "the web search of " + Label(SourceTikTok) + "'s site"
		}

		names = append(names, name)
	}

	// yt-dlp keeps its own spelling at the start of a sentence; the web search's article is capitalised.
	subject := strings.Join(names, " and ")
	subject = strings.TrimPrefix(subject, "the ")
	if subject != strings.Join(names, " and ") {
		subject = "The " + subject
	}

	fix := subject + ", " + Label(SourceTikTok) + "'s route without the account, was refused. It is asked again"
	if len(names) > 1 {
		fix = subject + ", " + Label(SourceTikTok) + "'s routes without the account, were refused. They are asked again"
	}

	fix += when + "; test it again on the Social listening page to try it now."
	if others {
		fix += " Its other backends serve meanwhile."
	}

	return fix
}

// restWhen is when a route is asked again as a Fix says it: at its rest's end, else what is known without one.
func restWhen(until time.Time, unknown string) string {
	if at := atTime(until); at != "" {
		return at
	}

	return unknown
}

// tiktokRouted says an attempt is one of TikTok's routes without the account, yt-dlp or the web search of its site
// (issue #1603), and failed on its own, not for the account's state shared with it (#1571's skip).
func tiktokRouted(a Attempt) bool {
	return (a.Backend == BackendYtDlp || a.Backend == BackendSiteSearch) && !a.account
}

// tiktokRefusal reads a TikTok refusal's cause from the attempts of a reading (issue #1600): the attempt that names it,
// the routes without the account refused on their own when it is theirs, and when they are asked again. An attempt
// refused is one whose result is the refusal, or the one that served a stream in part beside it (servedInPart). It is
// the routes' own only when every attempt refused is a route's (tiktokRouted); any other is the account's, and wins, a
// person having to act (inference: no reference has both), whatever order they came in. ok is false when none
// refused; routes is empty for the account's.
func tiktokRefusal(streams []Stream) (cause Attempt, routes []string, until time.Time, ok bool) {
	var own, other *Attempt

	for _, st := range streams {
		for i := range st.Tried {
			a := &st.Tried[i]

			switch {
			case a.Result != string(CodeRefused) && !servedInPart(st, i, CodeRefused):
				continue
			case !tiktokRouted(*a):
				if other == nil {
					other = a
				}
			default:
				if own == nil {
					own = a
				}

				if !slices.Contains(routes, a.Backend) {
					routes = append(routes, a.Backend)
				}

				if t, err := time.Parse(time.RFC3339, a.Until); err == nil && until.IsZero() {
					until = t
				}
			}
		}
	}

	switch {
	case other != nil:
		return *other, nil, time.Time{}, true
	case own != nil:
		return *own, routes, until, true
	default:
		return Attempt{}, nil, time.Time{}, false
	}
}

// servedInPart says the stream's attempt i served it in part beside a failure of its own with the code
// (Result.Failed), its result being ok: not the one whose search cards served after an earlier failure (Stream.cards),
// the failure being that earlier attempt's (issue #1611).
func servedInPart(st Stream, i int, code Code) bool {
	a := st.Tried[i]

	return st.Code == code && !st.cards && a.Result == resultOK && a.Backend == st.ServedBy && i == len(st.Tried)-1
}

// otherBackends says an attempt of a backend other than routes was made or skipped beside them.
func otherBackends(tried []Attempt, routes []string) bool {
	return slices.ContainsFunc(tried, func(a Attempt) bool {
		return a.Backend != "" && !slices.Contains(routes, a.Backend)
	})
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
