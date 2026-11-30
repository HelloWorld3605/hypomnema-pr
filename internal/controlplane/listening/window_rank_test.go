package listening

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRankDownweightsAnOutOfWindowSurvivor(t *testing.T) {
	t.Parallel()

	to := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	atStart := to.AddDate(0, 0, -30)
	before := atStart.AddDate(0, 0, -1)
	score := func(published time.Time) float64 {
		items := rank(Plan{WindowDays: 30}, []stream{{
			source: "web", subquery: Subquery{Label: "q1", Query: "VETC", Weight: 1},
			items: []Item{{Source: "web", NativeID: "a", URL: "https://example.org/a",
				Title: "VETC", PublishedAt: &published}},
		}}, to)
		require.Len(t, items, 1)

		return items[0].Score
	}
	assert.InDelta(t, math.Round(score(atStart)*0.35*10)/10, score(before), 0.1)
}

// Issue #1382, A: a Reddit post Arctic Shift archived under 36 hours ago has no settled score: its engagement is
// unknown, not zero, so it takes the weighted average of the final score's other signals (last30days
// rerank._final_score and _engagement_pending, lib/rerank.py:1228-1252; reddit_hydrate.label_archive_post).
func TestAFreshArchivedRedditPostsEngagementIsUnknownNotZero(t *testing.T) {
	t.Parallel()

	to := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	fresh := redditPost{ID: "abc", Title: "VETC thu phí", CreatedUTC: float64(to.Add(-2 * time.Hour).Unix()),
		Score: new(1.0), NumComments: new(1.0)}.item(to, true)
	items := rank(Plan{WindowDays: 30}, []stream{{
		source: SourceReddit, subquery: Subquery{Label: "q1", Query: "VETC thu phí", Weight: 1},
		items: []Item{func() Item { fresh.Source = SourceReddit; return fresh }()},
	}}, to)
	require.Len(t, items, 1)

	it := items[0]
	known := finalScore(Item{Source: it.Source, relevance: it.relevance, rrf: it.rrf, freshness: it.freshness})
	assert.InDelta(t, math.Round((known+0.15*known/0.95)*10)/10, it.Score, 0.05)
}
