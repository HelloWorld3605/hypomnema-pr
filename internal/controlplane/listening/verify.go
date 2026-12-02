package listening

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"
)

// Checking what Muse found (issue #1292, design row "Verification"; issue #1383): each post's link is opened, and the
// post counts only when its page is that post, holds the quote, and its date, read from the link's id or the page and
// never from Muse, lies in the window. last30days checks each post Grok gives against the window by the date its id
// holds, because a fabricated post "carries a plausible handle and a numeric id by construction"
// (grok_x._validate_items, lib/grok_x.py:31-36 and 400-440); trend-opportunity-radar opens each detail and keeps it
// only when its identity is the requested one and its text and time label are there (run_facebook_opencli_capture.py:
// 236-276, normalize_detail). No reference compares a model's quote with the post's page: _validate_items checks only
// the id's date, the handle and the ids' pattern, and radar reads the text it keeps from the page itself; the quote's
// check is the owner's (issue #1292; kept by the owner, issue #1383).

const (
	// verifyGap, verifyEvery and verifyCooldown are radar's pace for a platform it did not calibrate: a read every 10
	// seconds, 30 seconds more after every five (collection-pacing-contract.md:7-8; Facebook's own,
	// run_facebook_opencli_capture.py:23-24 and 145-151).
	verifyGap      = 10 * time.Second
	verifyEvery    = 5
	verifyCooldown = 30 * time.Second
	// igEpochMS is the epoch an Instagram media id's top bits count milliseconds from (last30days
	// shortform_oss._IG_EPOCH_MS and _IG_ALPHABET, lib/shortform_oss.py:66-70).
	igEpochMS  = 1314220021721
	igAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	// visibleText is how much of a page's visible text is read for a block's words: radar reads 6,000 characters
	// (run_facebook_opencli_capture.py:59, 62).
	visibleText = 6000
)

// verifyCadence is the links' pace at one site (Pacer.Read).
var verifyCadence = Cadence{Gap: verifyGap, Every: verifyEvery, Cooldown: verifyCooldown}

// igFloor: an id dated before 2016 is no post's (last30days shortform_oss._MIN_ID_TS).
var igFloor = time.Date(2016, 1, 1, 0, 0, 0, 0, time.UTC)

// shortcodeDate is the date an Instagram shortcode holds: its media id's top bits are milliseconds since igEpochMS; nil
// when it is no shortcode or the date is not plausible, before 2016 or more than two days ahead (last30days
// shortform_oss.post_timestamp_from_url, lib/shortform_oss.py:129-160). last30days decodes Instagram's and TikTok's
// ids only; a Threads post is dated by its page (issue #1383: on 2026-11-29 six public Threads pages each had a time
// element equal to the shortcode's date to the second, so the shortcode added nothing).
func shortcodeDate(code string, now time.Time) *time.Time {
	if code == "" || len(code) > 11 {
		return nil
	}

	var id uint64

	for _, ch := range code {
		i := strings.IndexRune(igAlphabet, ch)
		if i < 0 {
			return nil
		}

		id = id*64 + uint64(i)
	}

	at := time.UnixMilli(int64(id>>23) + igEpochMS).UTC()
	if at.Before(igFloor) || at.After(now.Add(48*time.Hour)) {
		return nil
	}

	return &at
}

// page is what a post's page shows to a reader who is not signed in: its meta tags, title, time label and visible
// text.
type page struct {
	final       *url.URL
	ogURL       string
	description string
	metaDesc    string
	ogTitle     string
	title       string
	// label is the page's first time label, an abbr's or a time element's datetime, else its text (radar DETAIL_JS's
	// observed_time_label, run_facebook_opencli_capture.py:47, 59); text the start of its visible text, outside
	// scripts and styles, as radar reads innerText.
	label string
	text  string
	// raw is the page as read, for a Facebook story's creation_time (facebookStoryTime).
	raw []byte
}

// The words of a page that stops the reads of its site, in its title and visible text (radar detect_safety_stop,
// run_facebook_opencli_capture.py:97-104): a captcha, a rate limit, or a checkpoint asking for a permission.
var (
	captchaWords    = regexp.MustCompile(`(?i)captcha|验证码|security check|安全检查|confirm you(?:'|’)re human|确认你是真人`)
	rateLimitWords  = regexp.MustCompile(`(?i)too many requests|rate limit|try again later|操作过于频繁|请求过多|请稍后再试`)
	checkpointWords = regexp.MustCompile(`(?i)approval required|permission required|需要你的许可|需要获得许可|请确认你的身份`)
	// isoLabel is a time label that is a date: radar takes published_at from a label only when it starts so
	// (run_facebook_opencli_capture.py:267).
	isoLabel = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)
)

// blockError is a page that stops the search's reads of its site: radar ends its run on it and opens no other
// detail (run_facebook_opencli_capture.py:25 HARD_STOP_REASONS, 427-430), "waiting longer is not permission to retry"
// (collection-pacing-contract.md:12).
type blockError struct{ why string }

func (e *blockError) Error() string { return "the page is " + e.why }

// blocked says why a page stops its site's reads, nil when it does not: its path a checkpoint, or its title and visible
// text a captcha's, a rate limit's or a checkpoint's words. A sign-in page is not a stop: a reader who is not signed in
// meets one for each post that is not public (on 2026-11-29 a Facebook photo link was sent to /login, and the Page
// post opened next read in full).
func (pg page) blocked() *blockError {
	text := pg.title + "\n" + pg.text

	switch {
	case captchaWords.MatchString(text):
		return &blockError{"a captcha or a security check"}
	case rateLimitWords.MatchString(text):
		return &blockError{"a rate limit"}
	case strings.HasPrefix(strings.ToLower(pg.final.Path), "/checkpoint"), checkpointWords.MatchString(text):
		return &blockError{"a checkpoint"}
	}

	return nil
}

// unavailable are the words of a page that is no longer there (trend-opportunity-radar is_unavailable_surface,
// run_facebook_opencli_capture.py:85-87).
var unavailable = regexp.MustCompile(
	`(?i)link may be broken|page may have been removed|content isn't available|content is not available`)

// instagramDescription is an Instagram page's description, "12 likes, 3 comments - name on …", which gives the post's
// counts and its account (trend-opportunity-radar run_instagram_opencli_capture.py:55-63); instagramTitle is its
// title, `… on Instagram: "caption"`, which gives the caption (the same lines).
var (
	instagramDescription = regexp.MustCompile(
		`(?i)^([\d,.]+) likes?,\s*([\d,.]+) comments?\s*-\s*([A-Za-z0-9._]+)\s+on\s+`)
	instagramTitle  = regexp.MustCompile(`(?s)on Instagram:\s*"(.*)"\s*$`)
	instagramQuoted = regexp.MustCompile(`(?s):\s*"(.*)"\.?\s*$`)
)

// check opens a post's link and gives it as an item, whether it was verified (an unverified one says why in its
// Check), and the group or account observed for it, from its link or its page, empty when neither names one. Every
// link is opened while the search's Muse time lasts, even one whose id dates it outside the window (issue #1292:
// open each link), until a page of its site stops the reads (blocked), and the post counts only when everything
// checks:
//   - the page is the post, not a sign-in page, a gone post or another post;
//   - the quote is the caption's, found in one field that holds the caption (og:description, the description, or
//     Instagram's title), never stitched from several; a quote Muse read from a comment or an image's text is not in
//     a page a reader who is not signed in sees, so it cannot be checked (trend-opportunity-radar
//     comment-evidence-contract.md:5 and run_facebook_opencli_capture.py:249-271 keep observed comments apart);
//   - the date read from an Instagram link's id or from the page, never Muse's, lies in the window; a page whose time
//     label is no date keeps its post undated, as radar keeps it (run_facebook_opencli_capture.py:246-268).
//
// Muse's date is not compared with the page's (issue #1383: on 2026-11-29 the dates Muse gave its ten real Threads
// posts were within a day of their pages' for all ten, so the comparison, which no reference makes, rejected nothing);
// an unverified post keeps it as a lead's date.
func (mr *museReader) check(ctx context.Context, r Request, lane *museLane, p musePost) (Item, bool, string) {
	it := Item{
		NativeID: p.ref.id, URL: p.ref.url, Author: p.author, Container: p.ref.container, Text: p.quote,
		QuoteFrom: p.quoteFrom, DateConfidence: "low",
	}

	observed := p.ref.container

	if len(p.counts) > 0 {
		it.Engagement = p.counts
	}

	it.PublishedAt = parseMuseDate(p.date)

	var linkDate *time.Time
	if mr.site.dated {
		linkDate = shortcodeDate(p.ref.id, r.now())
	}

	fail := func(format string, args ...any) (Item, bool, string) {
		if it.Container == "" {
			it.Container = p.where
		}

		it.Check = "unverified: " + fmt.Sprintf(format, args...)

		return it, false, observed
	}

	host := hostOf(p.ref.url)
	if why := lane.stopped(host); why != "" {
		return fail("not checked: an earlier page of %s was %s, and the search opens no more of its links", host, why)
	}

	left := lane.left(r.now())
	if left <= 0 {
		return fail("not checked: the search's time ran out")
	}

	pg, err := mr.open(ctx, r, p.ref.url, left)
	if err == nil {
		if b := pg.blocked(); b != nil {
			err = b
		}
	}

	var block *blockError
	if errors.As(err, &block) {
		lane.stop(host, block.why)
	}

	if err != nil {
		return fail("not checked: %s", err.Error())
	}

	storyID, why := pg.notThePost(mr.site, p.ref)
	if why != "" {
		return fail("%s", why)
	}

	desc := instagramDescription.FindStringSubmatch(pg.description)
	if observed == "" && desc != nil {
		observed = "@" + desc[3]
	}

	it.Container = observed

	quote := foldText(p.quote)

	switch {
	case p.quoteFrom == "comment", p.quoteFrom == "image_text":
		return fail("not checkable: Muse read the quote from %s, which the page does not show",
			quoteSource(p.quoteFrom))
	case p.quoteFrom == "":
		return fail("Muse did not say where it read the quote")
	case quote == "":
		return fail("Muse gave no quote")
	case !slices.ContainsFunc(pg.captions(mr.site),
		func(field string) bool { return strings.Contains(foldText(field), quote) }):
		return fail("the page does not hold the quote in its caption")
	}

	dated, by := linkDate, "link"
	if dated == nil {
		dated, by = pg.date(), "page"
	}

	if dated == nil && pg.label == "" && mr.site.source == SourceFacebook {
		dated = facebookStoryTime(pg.raw, storyID, r.now())
	}

	switch {
	case dated == nil && pg.label == "":
		return fail("its date cannot be read from the link or the page")
	case dated != nil && !inDays(dated, r.From, r.To):
		it.PublishedAt = dated

		return fail("its %s dates it %s, outside the window", by, dated.Format(time.DateOnly))
	}

	if desc != nil {
		likes, _ := parseCount(desc[1])
		comments, _ := parseCount(desc[2])
		it.Engagement = map[string]float64{"likes": likes, "comments": comments}
	}

	if dated == nil {
		it.PublishedAt = nil
		it.Check = fmt.Sprintf("verified: the caption holds the quote; its page shows the time label %q, which is no "+
			"date", pg.label)

		return it, true, observed
	}

	it.PublishedAt = dated
	it.DateConfidence = "high"
	it.Check = fmt.Sprintf("verified: the caption holds the quote; dated %s by its %s", dated.Format(time.DateOnly), by)

	return it, true, observed
}

// facebookStoryTime is a Facebook post's time from its page's embedded data: the creation_time of the story whose
// post_id is the post's numeric id, the two beside each other in one object, never another story's; nil when the
// id is not numeric, no such story is there, its stories give different times, or the time is not plausible (before
// 2004, or more than two days ahead). The id is the link's own, or for a pfbid link the numeric id its page's og:url
// names, which notThePost has matched to a story of the page (issue #1406). It is read only when the page shows no
// time label, which a reader who is not signed in never gets from Facebook (issue #1383: 3 of 3 public Page posts
// had none, and each had its story's creation_time; the rendered page showed that same date 2 of 2 times). No
// reference matches a post's story so: yt-dlp reads publish_time, then creation_time, of a video object
// (facebook.py:699), which supports the field, not this match; it is kept on that measured evidence (the owner,
// 2026-11-29, on PR #1397), and for pfbid links on the live check of issue #1406 (the owner, 2026-11-30).
func facebookStoryTime(raw []byte, id string, now time.Time) *time.Time {
	var found string

	for _, at := range facebookStoryTimes(raw, id) {
		if found != "" && at != found {
			return nil
		}

		found = at
	}

	secs, err := strconv.ParseInt(found, 10, 64)
	if err != nil {
		return nil
	}

	at := time.Unix(secs, 0).UTC()
	if at.Year() < 2004 || at.After(now.Add(48*time.Hour)) {
		return nil
	}

	return &at
}

// facebookStoryTimes are the creation_times of the page's stories whose post_id is id, each beside its
// creation_time in one object, as written; none when id is not numeric.
func facebookStoryTimes(raw []byte, id string) []string {
	if !numericID(id) {
		return nil
	}

	quoted := regexp.QuoteMeta(id)
	pattern := regexp.MustCompile(`"post_id":"` + quoted + `","creation_time":(\d+)\b|"creation_time":(\d+),"post_id":"` +
		quoted + `"`)

	var out []string
	for _, m := range pattern.FindAllSubmatch(raw, -1) {
		out = append(out, string(m[1])+string(m[2]))
	}

	return out
}

func numericID(id string) bool { return id != "" && strings.Trim(id, "0123456789") == "" }

// date is the page's date: its time label when the label is one (radar's published_at,
// run_facebook_opencli_capture.py:267), nil otherwise.
func (pg page) date() *time.Time {
	if !isoLabel.MatchString(pg.label) {
		return nil
	}

	return parseDate(pg.label)
}

// captions are the page's fields that hold the post's caption, each on its own. An Instagram page's description and
// title wrap the caption in metadata, its counts, account and date ("12 likes, 3 comments - name on November 4,
// 2026: "caption""), so only the caption inside is taken, as trend-opportunity-radar reads it, the title's first,
// then the description's (run_instagram_opencli_capture.py:55-71); a field it cannot split gives none.
func (pg page) captions(site museSite) []string {
	if site.source != SourceInstagram {
		return []string{pg.description, pg.metaDesc}
	}

	var out []string

	if m := instagramTitle.FindStringSubmatch(pg.ogTitle); m != nil {
		out = append(out, m[1])
	}

	for _, field := range []string{pg.description, pg.metaDesc} {
		if m := instagramQuoted.FindStringSubmatch(field); m != nil {
			out = append(out, m[1])
		}
	}

	return out
}

// quoteSource says where Muse read a quote.
func quoteSource(from string) string {
	switch from {
	case "caption":
		return "the caption"
	case "image_text":
		return "the text in an image or video"
	case "comment":
		return "a comment"
	default:
		return "the post"
	}
}

// notThePost says why a page is not the post asked for, empty when it is: a sign-in page, by its path (radar
// detect_safety_stop, run_facebook_opencli_capture.py:101), a page that is gone (radar is_unavailable_surface), or
// another post or none (radar normalize_detail compares the requested and observed ids,
// run_facebook_opencli_capture.py:236-240). A password field alone is no sign-in page here: radar's rule is for its
// signed-in browser, and a page read by one who is not signed in may carry the sign-in form beside the post (issue
// #1383: on 2026-11-29 no public post page of 19 had one in its HTML, both sign-in pages also had /login in their
// path, and Facebook's rendered page of a good post had two). A Facebook pfbid link is checked by pfbidPost. When the
// page is the post, it also gives the id of the post's story on the page, which dates it (facebookStoryTime): the
// link's own id, or a pfbid link's numeric one.
func (pg page) notThePost(site museSite, want postRef) (string, string) {
	path := strings.ToLower(pg.final.Path)

	switch {
	case strings.HasPrefix(path, "/login"), strings.HasPrefix(path, "/accounts/login"):
		return "", "the page asks for a sign-in"
	case unavailable.MatchString(pg.description + "\n" + pg.title):
		return "", "the post is not available"
	case site.source == SourceFacebook && strings.HasPrefix(want.id, "pfbid"):
		return pg.pfbidPost(site, want)
	}

	observed := pg.ogURL
	if observed == "" {
		observed = pg.final.String()
	}

	got, ok := site.post(observed)

	switch {
	case !ok:
		return "", "the page is not a " + site.name + " post"
	case got.id != want.id:
		return "", "the page is another post (" + got.url + ")"
	}

	return want.id, ""
}

// pfbidPost says why the page of a Facebook pfbid link is not its post, empty when it is, with the numeric id of the
// post's story. Read by one who is not signed in, a changed pfbid's page keeps its address and answers 200 as a good
// one does, but has no og:url and no story of the post (issue #1406: the live check of 2026-11-30, one good link from
// yt-dlp's test, facebook.py:257, and the same link changed), so the post must pass all of these:
//   - the final address is a Facebook post with the link's pfbid (radar compares the requested id with the browser's
//     location.href after loading, run_facebook_opencli_capture.py:236-240; the response's final address in its
//     place is inference);
//   - og:url is there and names a Facebook post by a numeric id, after a slug or not, with no fallback to the final
//     address, and the page holds a story whose post_id is that id beside its creation_time in one object. No
//     reference does this: it rests on that live check, and is inference the owner approved on 2026-11-30.
func (pg page) pfbidPost(site museSite, want postRef) (string, string) {
	got, ok := site.post(pg.final.String())

	switch {
	case !ok:
		return "", "the page is not a " + site.name + " post"
	case got.id != want.id:
		return "", "the page is another post (" + got.url + ")"
	case pg.ogURL == "":
		return "", "the page has no og:url, which names a pfbid link's post by its numeric id"
	}

	id, ok := facebookNumericPost(pg.ogURL)

	switch {
	case !ok:
		return "", "its og:url is not a Facebook post (" + pg.ogURL + ")"
	case !numericID(id):
		return "", "its og:url names no numeric post id (" + pg.ogURL + ")"
	case len(facebookStoryTimes(pg.raw, id)) == 0:
		return "", "the page holds no story of post " + id + " beside its creation_time"
	}

	return id, ""
}

// facebookNumericPost is the post id of a Facebook og:url, false when it is no post: a Page's or a group's post
// named by a slug and then its numeric id (/<page>/posts/<slug>/<id>/, issue #1406's live check) is read as
// /<page>/posts/<id>/. As yt-dlp reads a group's post (facebook.py:60,
// groups/[^/]+/(?:permalink|posts)/(?:[\da-f]+/)?(?P<id>\d+)), the slug may follow a group's permalink as well as
// its posts, and may be all digits: the id is the numeric segment after it (issue #1526). Only a pfbid link's page
// is read so.
func facebookNumericPost(raw string) (string, bool) {
	if u, err := url.Parse(raw); err == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")

		// at is the index of the posts or permalink segment, in the shapes facebookPost reads.
		at := -1

		switch {
		case len(parts) >= 3 && strings.EqualFold(parts[0], "groups") &&
			(strings.EqualFold(parts[2], "posts") || strings.EqualFold(parts[2], "permalink")):
			at = 2
		case len(parts) >= 2 && strings.EqualFold(parts[1], "posts") && !strings.EqualFold(parts[0], "groups"):
			at = 1
		}

		if at >= 0 && at+2 < len(parts) && numericID(parts[at+2]) {
			u.Path = "/" + strings.Join(slices.Delete(parts, at+1, at+2), "/") + "/"
			raw = u.String()
		}
	}

	ref, ok := facebookPost(raw)

	return ref.id, ok
}

// open reads a post's page, in its turn at the site, as a reader who is not signed in: the same request the probe of
// 2026-11-27 made with curl, which Threads answers with the post's caption in og:description.
func (mr *museReader) open(ctx context.Context, r Request, address string, left time.Duration) (page, error) {
	host := hostOf(address)

	// Within the search's Muse time, the wait for the site's turn included.
	ctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()

	wait := r.Pace
	if r.Read != nil {
		wait = func(ctx context.Context, host string, _ time.Duration) (func(), error) {
			return r.Read(ctx, host, verifyCadence)
		}
	}

	if wait != nil {
		done, err := wait(ctx, host, verifyGap)
		if err != nil {
			return page{}, fmt.Errorf("the search's time ran out")
		}

		defer done()
	}

	ctx, cancelCall := context.WithTimeout(ctx, callTimeout)
	defer cancelCall()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return page{}, err
	}

	req.Header.Set("User-Agent", redditUserAgent)
	req.Header.Set("Accept", "text/html")

	resp, err := mr.client.Do(req)
	if err != nil {
		return page{}, fmt.Errorf("%s", AsFailure(err).Detail)
	}

	defer resp.Body.Close() //nolint:errcheck // A read body's close has nothing to report.

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		return page{}, &blockError{"a rate limit (HTTP 429)"}
	default:
		return page{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return page{}, fmt.Errorf("%s", AsFailure(err).Detail)
	}

	pg := readPostPage(bytes.NewReader(raw))
	pg.final = resp.Request.URL
	pg.raw = raw

	return pg, nil
}

// readPostPage reads a page's meta tags, its title, its first time label and the start of its visible text: the
// fields radar reads of a detail (og:url, og:title, og:description or the description, the first abbr's or time's
// datetime or text, the page's text: run_facebook_opencli_capture.py:47, 59, run_instagram_opencli_capture.py:23).
func readPostPage(body io.Reader) page {
	var (
		pg                page
		inTitle, inHidden bool
		inLabel           bool
		text              strings.Builder
	)

	z := html.NewTokenizer(body)

	for {
		switch z.Next() {
		case html.ErrorToken:
			pg.text = text.String()

			return pg
		case html.TextToken:
			raw := strings.TrimSpace(string(z.Text()))

			switch {
			case inTitle && pg.title == "":
				pg.title = raw
			case inLabel && pg.label == "":
				pg.label = strings.Join(strings.Fields(raw), " ")
			}

			if !inHidden && !inTitle && raw != "" && text.Len() < visibleText {
				text.WriteString(raw + " ")
			}
		case html.EndTagToken:
			name, _ := z.TagName()

			switch string(name) {
			case "script", "style", "template":
				inHidden = false
			case "abbr", "time":
				inLabel = false
			}

			inTitle = false
		case html.CommentToken, html.DoctypeToken:
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			attr := func(name string) string {
				for _, a := range tok.Attr {
					if strings.EqualFold(a.Key, name) {
						return a.Val
					}
				}

				return ""
			}

			switch tok.Data {
			case "title":
				inTitle = true
			case "script", "style", "template":
				inHidden = true
			case "abbr", "time":
				if pg.label == "" {
					pg.label = strings.TrimSpace(attr("datetime"))
					inLabel = pg.label == ""
				}
			case "meta":
				content := attr("content")

				switch strings.ToLower(attr("property") + attr("name")) {
				case "og:url":
					pg.ogURL = content
				case "og:description":
					pg.description = content
				case "description":
					pg.metaDesc = content
				case "og:title":
					pg.ogTitle = content
				}
			}
		}
	}
}

// foldText is text as a quote is compared: NFKC, lowercased, typographic quotation marks made plain, every run of
// white space one space, and no punctuation or space at either end, so that a quote Muse ends with a comma the page
// does not have still matches (probe 2026-11-27: "Chào mừng em về vs đội của a," against the page's
// "Chào mừng em về vs đội của a"). No reference compares a model's quote to a page; this is the issue's own check.
func foldText(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	s = strings.NewReplacer("“", `"`, "”", `"`, "„", `"`, "‘", "'", "’", "'", "«", `"`, "»", `"`).Replace(s)
	s = strings.Join(strings.Fields(s), " ")

	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
}

var (
	isoDay = regexp.MustCompile(`\b(\d{4})-(\d{1,2})-(\d{1,2})\b`)
	vnDay  = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})/(\d{4})\b`)
)

// parseMuseDate reads the date Muse gave: YYYY-MM-DD as asked, or D/M/YYYY as it wrote in Vietnamese (probe
// 2026-11-27, "31/10/2026"); nil when none.
func parseMuseDate(s string) *time.Time {
	var y, m, d string

	if g := isoDay.FindStringSubmatch(s); g != nil {
		y, m, d = g[1], g[2], g[3]
	} else if g := vnDay.FindStringSubmatch(s); g != nil {
		y, m, d = g[3], g[2], g[1]
	} else {
		return nil
	}

	yi, _ := strconv.Atoi(y)
	mi, _ := strconv.Atoi(m)
	di, _ := strconv.Atoi(d)

	t := time.Date(yi, time.Month(mi), di, 0, 0, 0, 0, time.UTC)

	// A day that does not exist (2026-11-31) is no date: time.Date would roll it into the next month.
	if t.Year() != yi || int(t.Month()) != mi || t.Day() != di {
		return nil
	}

	return &t
}
