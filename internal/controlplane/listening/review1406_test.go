package listening_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
)

// pfbidPage is a Facebook post's page, read by one who is not signed in, for a pfbid link: og:url, when given, names
// the post by its numeric id, after a slug (issue #1406: measured on 2026-11-30, a good pfbid link's og:url was
// /<page>/posts/<slug>/<numeric id>/ and a changed one had none), and the page's embedded stories follow. Small and
// made up: no real post's data.
func pfbidPage(ogURL, caption, label string, stories ...string) string {
	og := ""
	if ogURL != "" {
		og = `<meta property="og:url" content="` + ogURL + `" />`
	}

	return `<html><head><title>Page - post</title>` + og + `<meta property="og:description" content="` + caption +
		`" /></head><body><div id="root">` + label + `</div><script type="application/json">{"require":[` +
		strings.Join(stories, ",") + `]}</script></body></html>`
}

// Issue #1406: a pfbid link is its post only when the final address keeps the same pfbid, og:url names the post by a
// numeric id, and the page holds a story of that id beside its creation_time; that story, never another, dates it
// when the page shows no time label. Any rule that fails leaves the post unverified.
func TestReview1406APfbidLinkIsMatchedByItsOGURLsNumericStory(t *testing.T) {
	t.Parallel()

	const (
		id      = "100000000000001"
		caption = "Bài viết thử nghiệm"
		host    = "https://www.facebook.com/examplepage/posts/"
	)

	own := time.Date(2026, 11, 20, 2, 58, 45, 0, time.UTC)
	other := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	link := host + "pfbid02TestGoodLink0000000000000000000000000000000000000l/"
	otherLink := host + "pfbid02TestOtherLink000000000000000000000000000000000000l/"
	withSlug := host + "a-made-up-slug-of-the-post/" + id + "/"
	label := `<abbr>20 Tháng 11</abbr>`

	for name, c := range map[string]struct {
		page string
		// quote is Muse's quote, the caption when empty.
		quote string
		want  string
	}{
		"its own story after another": {page: pfbidPage(withSlug, caption, "", story("999", other), story(id, own)),
			want: "verified: the caption holds the quote; dated 2026-11-20 by its page"},
		"an og:url with no slug": {page: pfbidPage(host+id+"/", caption, "", story(id, own)),
			want: "dated 2026-11-20 by its page"},
		"a time label": {page: pfbidPage(withSlug, caption, label, story(id, own)),
			want: "verified: the caption holds the quote; its page shows the time label"},
		"no og:url": {page: pfbidPage("", caption, "", story(id, own)),
			want: "unverified: the page has no og:url"},
		"another pfbid in the final address": {page: "redirect:" + otherLink,
			want: "unverified: the page is another post (" + otherLink + ")"},
		"a sign-in page": {page: "redirect:https://www.facebook.com/login/?next=x",
			want: "unverified: the page asks for a sign-in"},
		"an og:url that is no post": {page: pfbidPage("https://www.facebook.com/examplepage/", caption, "",
			story(id, own)), want: "unverified: its og:url is not a Facebook post"},
		"an og:url with no numeric id": {page: pfbidPage(link, caption, "", story(id, own)),
			want: "unverified: its og:url names no numeric post id"},
		"no story of that id": {page: pfbidPage(withSlug, caption, "", story("999", own)),
			want: "unverified: the page holds no story of post " + id},
		"post_id and creation_time apart": {page: pfbidPage(withSlug, caption, "",
			fmt.Sprintf(`{"post_id":"%s","url":"x"},{"creation_time":%d}`, id, own.Unix())),
			want: "unverified: the page holds no story of post " + id},
		"its stories disagree": {page: pfbidPage(withSlug, caption, "", story(id, own), story(id, other)),
			want: "unverified: its date cannot be read"},
		"a date outside the window": {page: pfbidPage(withSlug, caption, "",
			story(id, time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))), want: "outside the window"},
		"a quote not in the caption": {page: pfbidPage(withSlug, caption, "", story(id, own)), quote: "Không có",
			want: "unverified: the page does not hold the quote in its caption"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newPages(t)
			p.set(link, c.page)
			p.set(otherLink, pfbidPage("", caption, "", story(id, own)))
			p.set("https://www.facebook.com/login/", `<html><head><title>Log in</title></head></html>`)

			quote := c.quote
			if quote == "" {
				quote = caption
			}

			got, _ := museSearch(t, newClock(), p, listening.SourceFacebook,
				answeredWith(block(1, link, "Page", "examplepage", "2026-11-20", "caption", quote, "none")))

			assert.Contains(t, checks(got)[link], c.want)

			if strings.HasPrefix(c.want, "unverified") || c.want == "outside the window" {
				assert.Empty(t, got.Items)

				return
			}

			require.Len(t, got.Items, 1)
			it := got.Items[0]
			assert.Equal(t, link, it.URL, "the stored address is still the link's own")
			assert.Equal(t, "pfbid02TestGoodLink0000000000000000000000000000000000000l", it.NativeID)

			if c.page == pfbidPage(withSlug, caption, label, story(id, own)) {
				assert.Nil(t, it.PublishedAt, "a page with a time label is not dated by its story")
			} else {
				assert.Equal(t, own, it.PublishedAt.UTC())
			}
		})
	}
}

// Issue #1406, unchanged: a numeric link whose og:url names another numeric post is that other post.
func TestReview1406ANumericLinkToAnotherPostStillFails(t *testing.T) {
	t.Parallel()

	link := "https://www.facebook.com/examplepage/posts/100000000000001/"
	own := time.Date(2026, 11, 20, 2, 58, 45, 0, time.UTC)

	p := newPages(t)
	p.set(link, fbPage("https://www.facebook.com/examplepage/posts/100000000000002/", "Bài viết",
		story("100000000000001", own)))

	got, _ := museSearch(t, newClock(), p, listening.SourceFacebook,
		answeredWith(block(1, link, "Page", "examplepage", "2026-11-20", "caption", "Bài viết", "none")))

	assert.Empty(t, got.Items)
	assert.Contains(t, checks(got)[link],
		"unverified: the page is another post (https://www.facebook.com/examplepage/posts/100000000000002/)")
}
