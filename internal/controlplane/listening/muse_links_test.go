package listening_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
)

// itemURLs are the URLs of a search's checked items.
func itemURLs(got listening.Answer) []string {
	var urls []string
	for _, it := range got.Items {
		urls = append(urls, it.URL)
	}

	return urls
}

// Issue #1351 (CodeRabbit on PR #1325, muse.go:834): a post that writes its link only as a label takes a link of the
// answer that no other post prints; the URL the next post prints is that post's, even when the page lists it first.
func TestMuseAPrintedLinkIsNeverAnotherPostsFallback(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	a := threadsURL("minhtiensg", codeNov4)
	b := threadsURL("coccoc.official", codeNov8)
	p.post(a, a, "Bài A về VETC")
	p.post(b, b, "Bài B về VETC")

	text := block(1, "Bài đăng", "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "Bài A về VETC", "none") +
		"\n" + block(2, b, "@coccoc.official", "@coccoc.official", "2026-11-08", "caption", "Bài B về VETC", "none")
	m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) {
		// The page lists B's link before A's: A's card comes later.
		return answeredWith(text, metaLink(b), metaLink(a)), nil
	}}

	got, err := museService(c, m, p).Search(t.Context(), plan([]string{listening.SourceThreads}, "VETC"),
		listening.Caller{})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{a, b}, itemURLs(got), "unverified: %+v", got.Unverified)
}

// Issue #1351 (CodeRabbit on PR #1325, muse.go:839): a block with nothing but its number takes no link, so the
// complete post after it keeps the answer's only link.
func TestMuseAnEmptyBlockTakesNoLink(t *testing.T) {
	t.Parallel()

	c := newClock()
	p := newPages(t)
	a := threadsURL("minhtiensg", codeNov4)
	p.post(a, a, "Bài A về VETC")

	text := "post: 1\n\n" +
		block(2, "Bài đăng", "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "Bài A về VETC", "none")
	m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) {
		return answeredWith(text, metaLink(a)), nil
	}}

	got, err := museService(c, m, p).Search(t.Context(), plan([]string{listening.SourceThreads}, "VETC"),
		listening.Caller{})
	require.NoError(t, err)
	assert.Equal(t, []string{a}, itemURLs(got), "unverified: %+v", got.Unverified)
	for _, q := range m.questions() {
		assert.NotContains(t, q.Prompt, "Continue:", "the usable list is not asked again")
	}
}
