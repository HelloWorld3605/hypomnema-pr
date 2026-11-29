package listening_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1382, A: a careers page is a snapshot of the roles open now, so a role posted before the window is still
// current evidence and is kept (last30days normalize.py:142-148: "26 open roles filtered to 3 by a 30-day window").
func TestAnOpenRolePostedBeforeTheWindowIsKept(t *testing.T) {
	t.Parallel()

	_, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		switch r.URL.Path {
		case "/careers":
			_, _ = io.WriteString(w, `<a href="/jobs/old">Old</a><a href="/jobs/new">New</a>`)
		case "/jobs/old":
			_, _ = io.WriteString(w, jobPage("Founding Research Scientist, Human Simulation", "Hà Nội", "2025-06-01",
				"Nghiên cứu mô phỏng hành vi người lái xe"))
		case "/jobs/new":
			_, _ = io.WriteString(w, jobPage("Backend Engineer", "Hà Nội", "2026-11-22", "Phát triển dịch vụ Go"))
		default:
			http.NotFound(w, r)
		}
	})

	web := func(context.Context, string, int) (websearch.Answer, error) {
		return websearch.Answer{Provider: "duckduckgo", Results: []websearch.Result{
			{Title: "Tuyển dụng VETC", URL: base + "/careers"},
		}}, nil
	}

	a, err := keyless(newClock(), listening.Endpoints{}).Search(t.Context(),
		plan([]string{listening.SourceCareers}, "VETC"), listening.Caller{Web: web})
	require.NoError(t, err)

	var titles []string
	for _, it := range a.Items {
		titles = append(titles, it.Title)
	}

	assert.ElementsMatch(t, []string{"Founding Research Scientist, Human Simulation", "Backend Engineer"}, titles)
	assert.Zero(t, coverageOf(t, a, listening.SourceCareers).Dropped.OutsideWindow)
}

// Issue #1382, A: relevance is last30days' token_overlap_relevance (relevance.py:137-220): an informative-word term
// beside coverage, and a match on generic words alone kept under the relevance floor. The expected values are what
// the reference answers for the same inputs (its scripts/lib run with python3, jieba absent, 2026-11-29).
func TestRelevanceIsTheReferencesScore(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		query, text string
		want        float64
	}{
		{"VETC review", "a good review of the new phone", 0.09},
		{"VETC review", "VETC thu phí không dừng", 0.51},
		{"VETC thu phí review", "VETC thu phí không dừng bị lỗi", 0.71},
		{"best VETC tips", "VETC tips for drivers", 0.7},
		{"VETC", "trạm thu phí VETC", 1.0},
	} {
		assert.InDelta(t, c.want, listening.Relevance(c.query, c.text), 1e-9, "%q / %q", c.query, c.text)
	}
}

// Issue #1382, A: Chinese has no spaces between words, so a Chinese run is cut into character bigrams and its
// function words are stopwords, as last30days does without jieba (cjk.py:30-107, relevance.py:93-108,
// dedupe.py:61-105). The expected values are the reference's for the same inputs.
func TestChineseTextIsSegmentedAsTheReferenceDoes(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		query, text string
		want        float64
	}{
		{"大模型 测评", "国产大模型的最新测评", 0.89},
		{"大模型", "国产大模型评测", 1.0},
		{"国产大模型", "今天天气很好", 0},
	} {
		assert.InDelta(t, c.want, listening.Relevance(c.query, c.text), 1e-9, "%q / %q", c.query, c.text)
	}

	assert.InDelta(t, 0.5333, listening.Similarity("国产大模型的最新测评发布", "国产大模型最新测评结果发布", ""), 1e-4)
	assert.Zero(t, listening.Similarity("国产大模型的最新测评发布", "今天天气很好适合出门", ""))
}

// Issue #1382, A: Toutiao's search is read a number of pages set by the depth, 1, 2 or 3, not by another source's
// page size (last30days-skill-cn toutiao.py:49).
func TestToutiaoReadsAsManyPagesAsItsDepthSays(t *testing.T) {
	t.Parallel()

	for depth, want := range map[string]int{
		listening.DepthQuick: 1, listening.DepthStandard: 2, listening.DepthDeep: 3,
	} {
		site, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/search" {
				jsonAnswer(w, map[string]any{"data": []any{}})

				return
			}

			page := r.URL.Query().Get("page_num")

			var cards strings.Builder
			for i := range 6 {
				id := fmt.Sprintf("77%s%02d", page, i)
				cards.WriteString(toutiaoCard(id, "VETC "+id, "人民网", start.AddDate(0, 0, -1), 1, 0, 0))
			}

			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html><body>"+cards.String()+"</body></html>")
		})

		s := keyless(newClock(), listening.Endpoints{ToutiaoURL: base, ToutiaoHotURL: base})
		p := plan([]string{listening.SourceToutiao}, "VETC")
		p.Backends = map[string]string{listening.SourceToutiao: listening.BackendToutiao}
		p.Depth = depth

		_, err := s.Search(t.Context(), p, listening.Caller{})
		require.NoError(t, err)

		searches := 0

		for _, r := range site.Requests() {
			if r.URL.Path == "/search" {
				searches++
			}
		}

		assert.Equal(t, want, searches, depth)
	}
}

// Issue #1382, B: "items this week" is removed: no reference counts a week, and no decision used it (the cards showed
// 0). No daily item count is kept.
func TestNoDailyItemCountIsKept(t *testing.T) {
	t.Parallel()

	var n int
	require.NoError(t, migrated(t).QueryRowContext(t.Context(),
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'listening_readings'`).Scan(&n))
	assert.Zero(t, n)
}
