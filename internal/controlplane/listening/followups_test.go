package listening_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Follow-ups of the listening reviews, fixed together before the owner's next search (2026-11-30): each test is
// named after its issue's probe and fails on main e113b626.

// Issue #1338: a date quote that cuts a number short ("2019" of the page's "20190", "22/11/2019" of "122/11/2019") is
// no date, so the item keeps its date and stays; the same quote found whole elsewhere on the page still dates it.
func TestADateQuoteThatCutsANumberShortIsNoDate(t *testing.T) {
	t.Parallel()

	read := func(page, quote string) listening.Answer {
		t.Helper()

		// Dated by the search's snippet, 2026-11-26.
		it := webPost("https://m.example/old", "VETC ra mắt", "", 1)
		it.URL = it.NativeID

		m := &fakeModel{answer: steps(nil, nil, readWith(map[string]string{
			"VETC ra mắt": fmt.Sprintf(`"quotes":["VETC ra mắt thẻ dán"],"claims":[],`+
				`"published":{"date":"2019-11-22","quote":%q}`, quote),
		}))}

		a, err := withModel(newClock(), listening.ModelOff, "", webSource(it)).Search(t.Context(),
			plan([]string{listening.SourceWeb}, "VETC"), listening.Caller{Model: m.Model, Fetch: pages{
				it.URL: websearch.Page{Content: page + "\n\nVETC ra mắt thẻ dán cho xe con."},
			}.fetch})
		require.NoError(t, err)

		return a
	}

	for page, quote := range map[string]string{
		"Published November 22, 20190": "Published November 22, 2019",
		"Ngày đăng 122/11/2019":        "22/11/2019",
		"Đăng 2019-11-221":             "2019-11-22",
	} {
		a := read(page, quote)
		assert.Zero(t, a.Pass.Read.OutsideWindow, "%q of %q", quote, page)
		require.Len(t, a.Items, 1, "%q of %q", quote, page)
		assert.Equal(t, "2026-11-26", a.Items[0].PublishedAt.Format(time.DateOnly), quote)
	}

	a := read("Published November 22, 20190 · first posted November 22, 2019", "November 22, 2019")
	assert.Equal(t, 1, a.Pass.Read.OutsideWindow, "the quote is on the page whole too")
	assert.Empty(t, a.Items)
}
