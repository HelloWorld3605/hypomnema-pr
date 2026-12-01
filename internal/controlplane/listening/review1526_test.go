package listening_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
)

// Issue #1526: a pfbid link's og:url names its post by the last numeric segment after posts or a group's
// permalink, after a segment that may be all digits, as yt-dlp's group form reads it
// (facebook.py:60, groups/[^/]+/(?:permalink|posts)/(?:[\da-f]+/)?(?P<id>\d+)).
func TestReview1526APfbidLinksOGURLSlugIsReadAfterPermalinkAndWhenAllDigits(t *testing.T) {
	t.Parallel()

	const (
		id      = "100000000000001"
		caption = "Bài viết thử nghiệm"
		pfbid   = "pfbid02TestGoodLink0000000000000000000000000000000000000l"
	)

	own := time.Date(2026, 11, 20, 2, 58, 45, 0, time.UTC)

	for name, c := range map[string]struct{ link, ogURL string }{
		"a group permalink with a slug": {
			link:  "https://www.facebook.com/groups/examplegroup/posts/" + pfbid + "/",
			ogURL: "https://www.facebook.com/groups/examplegroup/permalink/a-made-up-slug/" + id + "/",
		},
		"an all-digit slug": {
			link:  "https://www.facebook.com/examplepage/posts/" + pfbid + "/",
			ogURL: "https://www.facebook.com/examplepage/posts/123/" + id + "/",
		},
		"a Page named permalink": {
			link:  "https://www.facebook.com/permalink/posts/" + pfbid + "/",
			ogURL: "https://www.facebook.com/permalink/posts/a-made-up-slug/" + id + "/",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newPages(t)
			p.set(c.link, pfbidPage(c.ogURL, caption, "", story("123", own.Add(-48*time.Hour)), story(id, own)))

			got, _ := museSearch(t, newClock(), p, listening.SourceFacebook,
				answeredWith(block(1, c.link, "Page", "examplepage", "2026-11-20", "caption", caption, "none")))

			assert.Contains(t, checks(got)[c.link], "verified: the caption holds the quote; dated 2026-11-20 by its page")
			require.Len(t, got.Items, 1)
			assert.Equal(t, own, got.Items[0].PublishedAt.UTC())
		})
	}
}
