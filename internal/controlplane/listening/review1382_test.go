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

// Issue #1382, B, measured on 15 Vietnamese companies' careers pages (the pull request's table): the
// Vietnamese words added to last30days' were dropped. "tuyen-dung" in a result's address picked a page that gave no
// role where last30days' words found one, and "tuyen-dung"/"viec-lam" in a link read 74 category, city, paging and
// site pages and no role; "giám đốc" and "trưởng phòng" flagged none of the roles read. Following a careers page's role
// links stays: no role was found without it.
func TestCareersFollowLast30daysWordsOnly(t *testing.T) {
	t.Parallel()

	site, base := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		switch r.URL.Path {
		case "/careers":
			_, _ = io.WriteString(w, `<a href="/tuyen-dung/kho-van">Kho vận</a><a href="/viec-lam-ha-noi">Hà Nội</a>`+
				`<a href="/jobs/director">Director</a>`)
		case "/jobs/director":
			_, _ = io.WriteString(w, jobPage("Giám đốc Kinh doanh", "Hà Nội", "2026-11-20", "Dẫn dắt đội kinh doanh"))
		default:
			http.NotFound(w, r)
		}
	})

	web := func(_ context.Context, query string, _ int) (websearch.Answer, error) {
		return websearch.Answer{Provider: "duckduckgo", Results: []websearch.Result{
			{Title: "Tuyển dụng", URL: base + "/tuyen-dung"},
			{Title: "Careers", URL: base + "/careers"},
		}}, nil
	}

	a, err := keyless(newClock(), listening.Endpoints{}).Search(t.Context(),
		plan([]string{listening.SourceCareers}, "VETC"), listening.Caller{Web: web})
	require.NoError(t, err)

	for _, r := range site.Requests() {
		assert.NotEqual(t, "/tuyen-dung", r.URL.Path, "a result whose address has only Vietnamese words is not the page")
		assert.NotContains(t, r.URL.Path, "/tuyen-dung/", "a link with only Vietnamese words is not followed")
		assert.NotEqual(t, "/viec-lam-ha-noi", r.URL.Path)
	}

	require.Len(t, a.Items, 1)
	assert.Equal(t, "Giám đốc Kinh doanh", a.Items[0].Title)
	assert.Empty(t, a.Items[0].Signals, "last30days' leadership terms are English")
}

// Issue #1382, A: an item joins a cluster at last30days-skill-cn's 0.40, the topic's words taken out
// (cluster.py:47, dedupe.event_similarity). Measured on six real Vietnamese searches, pairs labelled by hand (review round 1
// of PR #1398): with the model off, 70 of the 174 pairs 0.20 joined told two stories, none of the 9 at 0.40; with
// the model's review the thresholds differed no more than two runs of one. These pairs are from a real search of
// the first round, whose data was not kept: an app's store page
// and a how-to that names the app (0.22, two stories), and two articles on where to stick the toll tag (0.44).
func TestItemsJoinAClusterAtTheReferencesThreshold(t *testing.T) {
	t.Parallel()

	at := start.AddDate(0, 0, -1)
	item := func(id, title, text string) listening.Item {
		return listening.Item{NativeID: id, URL: "https://example.com/" + id, Title: title, Text: text, PublishedAt: &at}
	}

	items := []listening.Item{
		item("store", "VETC App Store", "- Nạp/rút/chuyển tiền linh hoạt trên tài khoản VETC. - Mua vé tháng/quý. - "+
			"Tra cứu thông tin tài khoản, lịch sử xe qua trạm, biến động số dư. - Thanh toán ..."),
		item("lookup", "Cách tra cứu tài khoản VETC qua biển số xe cực kỳ đơn giản", "Tra cứu tài khoản VETC qua "+
			"biển số xe cực kỳ đơn giản và dễ áp dụng · iOS: Tìm kiếm “VETC” trên App Store. · Mở ứng dụng và chọn "+
			"mục “Đăng ký mở tài khoản/Dán thẻ ..."),
		item("where", "Dán thẻ thu phí không dừng ở đâu? Mất bao nhiêu tiền?", "Dán thẻ thu phí không dừng ở đâu? "+
			"Mất bao nhiêu tiền? Thứ Hai, 09/11/2026, 09:00 Tăng giảm cỡ chữ: # Dán thẻ thu phí không dừng ở đâu? "+
			"Mất bao nhiêu tiền? Tác giả: Bảo Nhi Tham vấn bởi: Luật sư Nguyễn Văn Tuấn Dán thẻ thu phí không dừng ở "+
			"đâu, chi phí bao nhiêu và cần chuẩn bị giấy"),
		item("which", "Dán thẻ thu phí tự động: Nên chọn thẻ ePass hay VETC?", "Dán thẻ thu phí tự động: Nên chọn "+
			"thẻ ePass hay VETC? Thứ Hai, 09/11/2026, 09:00 Tăng giảm cỡ chữ: # Dán thẻ thu phí tự động: Nên chọn "+
			"thẻ ePass hay VETC? Tác giả: Bảo Nhi Tham vấn bởi: Luật sư Hoàng Tuấn Vũ VETC và ePass đều là các dịch "+
			"vụ thu phí tự động nhưng được cung cấp bởi cá"),
	}

	s := service(newClock(), forum("web", items...))
	p := plan([]string{"web"}, "VETC")
	p.Topic = "VETC"

	a, err := s.Search(t.Context(), p, listening.Caller{})
	require.NoError(t, err)

	clusterOf := map[string]string{}
	for _, it := range a.Items {
		clusterOf[it.NativeID] = it.Cluster
	}

	require.Len(t, clusterOf, 4)
	assert.Equal(t, clusterOf["where"], clusterOf["which"], "one story")
	assert.NotEqual(t, clusterOf["store"], clusterOf["lookup"], "two stories")
}

// Review round 1 of PR #1398, P1: a reviewed cluster read from one source whose audit failed is thin evidence, its
// evidence confidence capped (radar clustering-contract.md:29, scoring-contract.md:32), and keeps its rank score: the
// single-source tag, last30days' first label (cluster.py:338-346), must not hide the failed audit.
func TestAFailedAuditShowsOnASingleSourceCluster(t *testing.T) {
	t.Parallel()

	p := plan([]string{"forum"}, "VETC trừ tiền", "VETC đăng nhập")
	p.Topic = "VETC"

	scores := map[string]float64{}
	for _, st := range vetcStories {
		scores[st.title] = map[string]float64{"double": 90, "login": 98}[st.story]
	}

	m := &fakeModel{answer: steps(scoresBy(scores), byStory, nil)}
	a, err := withModel(newClock(), "", listening.ModelOff, forum("forum", vetcItems()...)).
		Search(t.Context(), p, listening.Caller{Model: m.Model})
	require.NoError(t, err)
	require.Equal(t, listening.StepModel, a.Pass.Clusters.State, a.Pass.Clusters.Reason)
	require.Len(t, a.Clusters, 2)

	login, double := a.Clusters[0], a.Clusters[1]
	require.NotNil(t, login.Audit)
	assert.Equal(t, listening.AuditFailed, login.Audit.Status)
	assert.Equal(t, []string{"forum"}, login.Sources)
	assert.Equal(t, listening.ThinEvidence, login.Uncertainty, "the failed audit is shown on a single-source cluster")
	assert.Greater(t, login.Score, double.Score, "its rank keeps its score")
	assert.Equal(t, listening.AuditPassed, double.Audit.Status)
	assert.Equal(t, listening.SingleSource, double.Uncertainty)
}
