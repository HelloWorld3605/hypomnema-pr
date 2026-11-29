package listening

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	ytdlpinstall "github.com/kl3inIT/hypomnema/internal/controlplane/listening/ytdlp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// The measurements of issue #1382 (owner, 2026-11-29: logic no reference has is measured on real data, with and
// without it). They never run in CI: HYPOMNEMA_LISTENING_MEASURE names a folder; the collection writes the real
// searches' answers there, and the other measurements read them back, so a reviewer measures the same data again.

func measureDir(t *testing.T) string {
	t.Helper()

	dir := os.Getenv("HYPOMNEMA_LISTENING_MEASURE")
	if dir == "" {
		t.Skip("measurement: set HYPOMNEMA_LISTENING_MEASURE to a folder to read the real sources")
	}

	require.NoError(t, os.MkdirAll(dir, 0o750)) //nolint:gosec // G703: the folder the tester named

	return dir
}

// measurePlans are real Vietnamese searches, each about one topic, over the keyless sources that read Vietnamese.
var measurePlans = []Plan{
	{Topic: "VETC", Subqueries: []Subquery{
		{Label: "fee", Query: "VETC thu phí không dừng trừ tiền"},
		{Label: "app", Query: "ứng dụng VETC lỗi nạp tiền"},
	}},
	{Topic: "Cốc Cốc", Subqueries: []Subquery{
		{Label: "browser", Query: "trình duyệt Cốc Cốc"},
		{Label: "ads", Query: "Cốc Cốc quảng cáo người dùng"},
	}},
	{Topic: "VinFast VF3", Subqueries: []Subquery{
		{Label: "drive", Query: "VinFast VF3 trải nghiệm lái"},
		{Label: "price", Query: "VinFast VF3 giá lăn bánh"},
	}},
	{Topic: "giá vàng SJC", Subqueries: []Subquery{
		{Label: "today", Query: "giá vàng SJC hôm nay"},
		{Label: "why", Query: "giá vàng SJC tăng vì sao"},
	}},
	{Topic: "MoMo", Subqueries: []Subquery{
		{Label: "wallet", Query: "ví MoMo lỗi chuyển tiền"},
		{Label: "fee", Query: "MoMo phí rút tiền"},
	}},
	{Topic: "Grab", Subqueries: []Subquery{
		{Label: "fare", Query: "Grab tăng giá cước Hà Nội"},
		{Label: "driver", Query: "tài xế Grab thu nhập"},
	}},
}

func measureService(t *testing.T, dir string) *Service {
	t.Helper()

	return New(Config{
		ReviewModel: ModelOff, ReadModel: ModelOff,
		Platforms: Sources(Endpoints{YtDlp: ytdlpinstall.New(ytdlpinstall.Config{Dir: filepath.Join(dir, "ytdlp")}).Run},
			&http.Client{Timeout: 30 * time.Second}),
	})
}

// measured is what a collection keeps of one search: its plan, its answer, and each item's text before it was cut,
// which the check of a title's numbers reads (foreignNumber).
type measured struct {
	Plan   Plan              `json:"plan"`
	Answer Answer            `json:"answer"`
	Bodies map[string]string `json:"bodies,omitempty"`
}

// TestMeasureCollect runs measurePlans for real, model off, and writes each answer to
// <dir>/<HYPOMNEMA_LISTENING_MEASURE_RUN or "answer">-<n>.json.
func TestMeasureCollect(t *testing.T) {
	dir := measureDir(t)
	name := os.Getenv("HYPOMNEMA_LISTENING_MEASURE_RUN")

	if name == "" {
		name = "answer"
	}
	web := websearch.New(websearch.Config{})
	s := measureService(t, dir)

	for n, plan := range measurePlans {
		plan.Sources = []string{SourceWeb, SourceReddit, SourceYouTube, SourceBluesky}
		plan.WindowDays = 90

		a, err := s.Search(t.Context(), plan, Caller{
			Web: func(ctx context.Context, query string, limit int) (websearch.Answer, error) {
				return web.Search(ctx, query, limit, "")
			},
		})
		require.NoError(t, err)

		for _, c := range a.Coverage {
			t.Logf("%s %s: %s %s, %d items", plan.Topic, c.Source, c.State, c.Code, c.Items)
		}

		kept := map[string]string{}

		for _, it := range a.Items {
			kept[it.ID] = it.body
		}

		raw, err := json.MarshalIndent(measured{Plan: plan, Answer: a, Bodies: kept}, "", "  ")
		require.NoError(t, err)
		file := filepath.Join(dir, fmt.Sprintf("%s-%d.json", name, n))
		require.NoError(t, os.WriteFile(file, raw, 0o600)) //nolint:gosec // G703: the folder the tester named
	}
}

// measureCompanies are Vietnamese companies with a careers page of their own, VETC, Tasco and Cốc Cốc among them.
var measureCompanies = []string{
	"VETC", "Tasco", "Cốc Cốc", "FPT Software", "VNG", "MoMo", "Tiki", "Viettel", "Vietcombank", "Techcombank",
	"VinFast", "Thế Giới Di Động", "Base.vn", "Shopee Việt Nam", "Masan",
}

// careersWordsRef are last30days' words for a careers page's address, without the Vietnamese ones
// (jobs._search_for_careers_url, jobs.py:2040-2071).
var careersWordsRef = []string{
	"career", "/jobs", "ashbyhq", "greenhouse", "lever.co", "workable", "smartrecruiters", "myworkdayjobs",
}

// roleLinkNoVi is roleLink without its Vietnamese words.
var roleLinkNoVi = regexp.MustCompile(`(?i)job|position|opening|vacanc|role|career`)

func measureGet(ctx context.Context, address string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", "", err
	}

	req.Header.Set("User-Agent", pageUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", "", err
	}

	defer resp.Body.Close() //nolint:errcheck // read below

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", "", err
	}

	if resp.StatusCode != http.StatusOK {
		return "", resp.Request.URL.String(), fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	return string(body), resp.Request.URL.String(), nil
}

// TestMeasureCareers reads each company's careers page as careersBackend does, with and without each Vietnamese
// part: the careers page picked with and without "tuyen-dung"/"tuyendung", its JobPostings, and the role links
// followed with and without "tuyen-dung|viec-lam", each link's JobPostings. Pages are written to <dir>/careers/.
func TestMeasureCareers(t *testing.T) {
	dir := filepath.Join(measureDir(t), "careers")
	require.NoError(t, os.MkdirAll(dir, 0o750))

	web := websearch.New(websearch.Config{})
	ctx := t.Context()

	for n, company := range measureCompanies {
		found, err := web.Search(ctx, company+" careers jobs", careersResults, "")
		if err != nil {
			t.Logf("== %s: web search failed: %v", company, err)

			continue
		}

		pick := func(words []string) string {
			for _, res := range found.Results {
				low := strings.ToLower(res.URL)
				if strings.HasPrefix(low, "http") && containsAny(low, words) {
					return res.URL
				}
			}

			return ""
		}

		var urls []string
		for _, res := range found.Results {
			urls = append(urls, res.URL)
		}

		withVi, withoutVi := pick(careersWords), pick(careersWordsRef)
		t.Logf("== %s: results %v", company, urls)
		t.Logf("   page with Vietnamese words: %s; without: %s", withVi, withoutVi)

		for _, page := range slices.Compact([]string{withVi, withoutVi}) {
			if page == "" {
				continue
			}

			body, at, err := measureGet(ctx, page)
			if err != nil {
				t.Logf("   %s: %v", page, err)

				continue
			}

			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d-%s.html", n, hostOf(at))), []byte(body), 0o600)

			jobs := jobPostings(body, at)
			t.Logf("   %s (landed %s): %d JobPostings on the page", page, at, len(jobs))

			for _, j := range jobs {
				t.Logf("     role %q signals %v", j.item.Title, titleFlags(j.item.Title, nil))
			}

			all := roleLinks(body, at)
			noVi := 0

			for _, link := range all {
				u, _ := url.Parse(link)
				if roleLinkNoVi.MatchString(u.Path) {
					noVi++
				}
			}

			t.Logf("   role links: %d (without the Vietnamese words: %d)", len(all), noVi)

			for _, link := range all[:min(len(all), DefaultResults)] {
				rb, rat, err := measureGet(ctx, link)
				if err != nil {
					t.Logf("     link %s: %v", link, err)

					continue
				}

				u, _ := url.Parse(link)
				posted := jobPostings(rb, rat)
				title := ""
				if m := regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`).FindStringSubmatch(rb); m != nil {
					title = clip(stripHTML(m[1]), 80)
				}

				t.Logf("     link %s vi-only=%v: %d JobPostings, <title> %q", link, !roleLinkNoVi.MatchString(u.Path),
					len(posted), title)

				for _, j := range posted[:min(1, len(posted))] {
					t.Logf("       role %q signals %v", j.item.Title, titleFlags(j.item.Title, nil))
				}
			}
		}
	}
}

// readMeasured reads the searches a collection named run wrote.
func readMeasured(t *testing.T, dir, run string) []measured {
	t.Helper()

	var out []measured

	for n := range measurePlans {
		file := filepath.Join(dir, fmt.Sprintf("%s-%d.json", run, n))
		raw, err := os.ReadFile(file) //nolint:gosec // G304: the folder the tester named
		if err != nil {
			continue
		}

		var m measured
		require.NoError(t, json.Unmarshal(raw, &m))

		for i := range m.Answer.Items {
			m.Answer.Items[i].body = m.Bodies[m.Answer.Items[i].ID]
			m.Answer.Items[i].Cluster = ""
		}

		out = append(out, m)
	}

	return out
}

// clusterAt is clusterItems at a threshold.
func clusterAt(items []Item, topic string, threshold float64) []Cluster {
	alike := alikeIn(items, topic)

	var groups [][]int

	for i := range items {
		joined := false

		for g, group := range groups {
			if alike(i, group[0]) >= threshold {
				groups[g] = append(group, i)
				joined = true

				break
			}
		}

		if !joined {
			groups = append(groups, []int{i})
		}
	}

	out := make([]Cluster, 0, len(groups))
	for n, group := range groups {
		out = append(out, makeCluster(fmt.Sprintf("c%d", n+1), group, items, alike))
	}

	return out
}

// logClusters logs every cluster of more than one item with its members' titles.
func logClusters(t *testing.T, label string, clusters []Cluster, items []Item) {
	t.Helper()

	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}

	multi, joined := 0, 0

	for _, cl := range clusters {
		if len(cl.Items) < 2 {
			continue
		}

		multi++
		joined += len(cl.Items)

		audit := ""
		if cl.Audit != nil {
			audit = fmt.Sprintf(" audit %s %v", cl.Audit.Status, cl.Audit.Failed)
		}

		t.Logf("  [%s] %s %q (%d items)%s", label, cl.ID, clip(cl.Title, 70), len(cl.Items), audit)

		for _, id := range cl.Items {
			it := byID[id]
			t.Logf("      - %s %s: %s", it.Source, id, clip(it.Title+" | "+it.Text, 110))
		}
	}

	t.Logf("  [%s] %d clusters, %d of more than one item holding %d of %d items", label, len(clusters), multi,
		joined, len(items))
}

// measureModel is the worker's own gateway model, when HYPOMNEMA_LISTENING_MEASURE_MODEL names it, with the gateway
// and key of ANTHROPIC_BASE_URL and ANTHROPIC_AUTH_TOKEN; nil: the review is not measured.
func measureModel(t *testing.T) (Model, string) {
	t.Helper()

	name := os.Getenv("HYPOMNEMA_LISTENING_MEASURE_MODEL")
	if name == "" {
		return nil, ""
	}

	base, key := os.Getenv("ANTHROPIC_BASE_URL"), os.Getenv("ANTHROPIC_AUTH_TOKEN")
	client := &http.Client{Timeout: 3 * time.Minute}

	return func(ctx context.Context, body []byte) ([]byte, error) {
		address := strings.TrimRight(base, "/") + "/v1/chat/completions"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, //nolint:gosec // G704: the tester's gateway
			bytes.NewReader(body))
		if err != nil {
			return nil, err
		}

		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req) //nolint:gosec // the worker's own gateway
		if err != nil {
			return nil, err
		}

		defer resp.Body.Close() //nolint:errcheck // read below

		out, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the gateway answered %d: %s", resp.StatusCode, out)
		}

		return out, nil
	}, name
}

// TestMeasureClusters clusters each collected search's pool at 0.20 and at 0.40 (last30days-skill-cn cluster.py:47),
// the topic's words taken out, and, with a model, has the model review each: the clusters are logged for judging by
// hand. For each plan the model gives, a title holding a number none of its members says is logged with the
// members, and the plan is applied again with that title's numbers taken out, to tell a wrong number caught from a
// good plan lost.
func TestMeasureClusters(t *testing.T) {
	dir := measureDir(t)
	run := os.Getenv("HYPOMNEMA_LISTENING_MEASURE_RUN")

	if run == "" {
		run = "answer"
	}

	model, modelName := measureModel(t)

	for _, m := range readMeasured(t, dir, run) {
		topic := m.Plan.topic()
		t.Logf("== %s: %d items", topic, len(m.Answer.Items))

		for _, th := range []float64{0.20, 0.40} {
			items := slices.Clone(m.Answer.Items)
			lexical := clusterAt(items, topic, th)
			label := fmt.Sprintf("%.2f", th)
			logClusters(t, label, lexical, items)

			if model == nil {
				continue
			}

			user := fenced("Items", candidateBlock(items, true))

			body, err := chatRequest(modelName, clusterSystem(topic), user)
			require.NoError(t, err)

			// The gateway's default output cap cut two plans of 37 and 40 items short in the first run: the
			// measurement asks for room, which the control plane's call leaves to the gateway.
			var req map[string]any
			require.NoError(t, json.Unmarshal(body, &req))
			req["max_tokens"] = 32000
			body, err = json.Marshal(req)
			require.NoError(t, err)

			text, err := ask(t.Context(), model, body, 3*time.Minute, 1, &tally{})
			if err != nil {
				t.Logf("  [%s+model] the model failed: %v", label, err)

				continue
			}

			var plan clusterPlan
			if err := jsonObject(text, &plan); err != nil {
				t.Logf("  [%s+model] the answer is not a plan: %v", label, err)

				continue
			}

			reviewed, err := applyPlan(plan, slices.Clone(items), topic)
			if err != nil {
				t.Logf("  [%s+model] REFUSED: %v", label, err)

				if strings.Contains(err.Error(), "which none of its items says") {
					for i := range plan.Clusters {
						if n := numberNotIn(plan.Clusters[i].Title, memberText(plan, i, items)); n != "" {
							t.Logf("    title %q has %s; its members:", plan.Clusters[i].Title, n)

							for _, a := range plan.Clusters[i].Assignments {
								for _, it := range items {
									if it.ID == a.ID {
										t.Logf("      - %s", clip(it.Title+" | "+it.body, 160))
									}
								}
							}

							plan.Clusters[i].Title = strings.TrimSpace(numbers.ReplaceAllString(plan.Clusters[i].Title, ""))
						}
					}

					again, err := applyPlan(plan, slices.Clone(items), topic)
					t.Logf("    without the title's numbers the plan is refused=%v %v", err != nil, err)

					if err == nil {
						logClusters(t, label+"+model,no-number-check", again, items)
					}
				}

				continue
			}

			logClusters(t, label+"+model", reviewed, items)
		}
	}
}

// memberText is the text of a plan cluster's members, as foreignNumber reads it.
func memberText(plan clusterPlan, i int, items []Item) string {
	var b strings.Builder

	for _, a := range plan.Clusters[i].Assignments {
		for _, it := range items {
			if it.ID == a.ID {
				b.WriteString(" " + it.Title + " " + it.Text + " " + it.body)
			}
		}
	}

	return b.String()
}

// TestMeasurePlanCache compares the cluster review's cache keys of two collections of the same searches: a key equal
// in both is a hit the kept plan would have served.
func TestMeasurePlanCache(t *testing.T) {
	dir := measureDir(t)
	first, second := os.Getenv("HYPOMNEMA_LISTENING_MEASURE_A"), os.Getenv("HYPOMNEMA_LISTENING_MEASURE_B")
	a, b := readMeasured(t, dir, first), readMeasured(t, dir, second)
	require.Len(t, b, len(a))

	key := func(m measured) (string, string, []string) {
		items := slices.Clone(m.Answer.Items)
		clusterItems(items, m.Plan.topic())

		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ID)
		}

		user := fenced("Items", candidateBlock(items, true))
		sorted := slices.Clone(items)
		slices.SortFunc(sorted, func(x, y Item) int { return strings.Compare(x.ID, y.ID) })

		return cacheKey("clusters", clusterPrompt, "m", m.Plan.topic(), user),
			cacheKey(fenced("Items", candidateBlock(sorted, false))), ids
	}

	hits, setHits := 0, 0

	for i := range a {
		ka, sa, ia := key(a[i])
		kb, sb, ib := key(b[i])
		same := 0

		for _, id := range ia {
			if slices.Contains(ib, id) {
				same++
			}
		}

		t.Logf("%s: key equal %v, same items in any order and cluster %v; %d and %d items, %d in both",
			a[i].Plan.topic(), ka == kb, sa == sb, len(ia), len(ib), same)

		if ka == kb {
			hits++
		}

		if sa == sb {
			setHits++
		}
	}

	t.Logf("hits %d of %d searches repeated; %d with the same items whatever their order", hits, len(a), setHits)
}

// relevanceBefore is relevance as it was before issue #1382 (text.go at b1ee80de): every word informative, no
// generic-only cap, and a Chinese run one word.
func relevanceBefore(query, text string) float64 {
	old := func(normalized string) map[string]bool {
		out := map[string]bool{}

		for w := range strings.FieldsSeq(normalized) {
			if len([]rune(w)) > 1 && !map[string]bool{
				"the": true, "a": true, "an": true, "to": true, "for": true, "how": true, "is": true, "in": true,
				"of": true, "on": true, "and": true, "with": true, "from": true, "by": true, "at": true, "this": true,
				"that": true, "it": true, "what": true, "are": true, "do": true, "can": true,
			}[w] {
				out[w] = true
			}
		}

		return out
	}

	nq, nt := normalize(query), normalize(text)
	q, t := old(nq), old(nt)

	if len(q) == 0 {
		return 0.5
	}

	overlap := 0

	for w := range q {
		if t[w] {
			overlap++
		}
	}

	if overlap == 0 {
		return 0
	}

	coverage := float64(overlap) / float64(len(q))
	precision := float64(overlap) / float64(max(1, min(len(t), len(q)+4)))

	bonus := 0.0
	if nq != "" && strings.Contains(" "+nt+" ", " "+nq+" ") {
		bonus = 0.16
		if strings.Contains(nq, " ") {
			bonus = 0.12
		}
	}

	return min(1, 0.55*math.Pow(coverage, 1.35)+0.25*coverage+0.20*precision+bonus)
}

// TestMeasureBilibiliRelevance reads Bilibili's real search for Chinese queries, model off, and logs each item's
// relevance to its query before and after issue #1382's segmentation, with how many clear the relevance floor.
func TestMeasureBilibiliRelevance(t *testing.T) {
	dir := measureDir(t)
	s := measureService(t, dir)

	for _, q := range []string{"国产大模型 测评", "新能源汽车 续航", "小米汽车 事故", "VinFast 越南电动车"} {
		p := Plan{Topic: q, Subqueries: []Subquery{{Query: q}}, Sources: []string{SourceBilibili}, WindowDays: 90}

		a, err := s.Search(t.Context(), p, Caller{})
		require.NoError(t, err)

		before, after, total := 0, 0, 0

		for _, it := range a.Items {
			b, n := relevanceBefore(q, it.Title+" "+it.Text), relevance(q, it.Title+" "+it.Text)
			total++

			if b >= relevanceFloor {
				before++
			}

			if n >= relevanceFloor {
				after++
			}

			t.Logf("  %q: before %.2f after %.2f — %s", q, b, n, clip(it.Title, 60))
		}

		t.Logf("== %q: %d items (%s); at or above the floor %.2f: before %d, after %d", q, total,
			coverageOf(a, SourceBilibili), relevanceFloor, before, after)
	}
}

func coverageOf(a Answer, source string) string {
	for _, c := range a.Coverage {
		if c.Source == source {
			return c.State + " " + string(c.Code)
		}
	}

	return ""
}

// careerPage is a company's own careers page as read by hand (2026-11-29), and the address form of its role pages,
// which counts the roles the page lists: the truth the readers are measured against.
type careerPage struct {
	company, page string
	role          *regexp.Regexp
}

var measureCareerPages = []careerPage{
	{"VETC", "https://vetc.com.vn/tuyen-dung.html", regexp.MustCompile(`-r\d+\.html$`)},
	{"Tasco", "https://www.tasco.com.vn/career", regexp.MustCompile(`/career-detail/[^/]+$`)},
	{"Tasco Auto", "https://tascoauto.com/tuyen-dung/", regexp.MustCompile(`/tuyen-dung/[^/]+/?$`)},
	{"Cốc Cốc", "https://careers.coccoc.com/jobs", regexp.MustCompile(`/jobs/[^/]+$`)},
	{"VNG", "https://career.vng.com.vn/en/job-search", regexp.MustCompile(`/job-detail/|/jobs/[^/]+$`)},
	{"MoMo", "https://momo.careers/jobs-opening", regexp.MustCompile(`/jobs?/[^/]+$|/job-detail`)},
	{"Tiki", "https://tuyendung.tiki.vn/", regexp.MustCompile(`/job/|/jobs/[^/]+$`)},
	{"Vietcombank", "https://tuyendung.vietcombank.com.vn/viewalljobs/", regexp.MustCompile(`/job/[^/]+/\d+/?$`)},
	{"Techcombank", "https://www.techcombankjobs.com/viewalljobs/", regexp.MustCompile(`/job/[^/]+/\d+/?$`)},
	{"Viettel", "https://jobs.viettel.vn/", regexp.MustCompile(`/job/[^/]+/\d+/?$`)},
	{
		"Thế Giới Di Động", "https://vieclam.thegioididong.com/",
		regexp.MustCompile(`/tuyen-dung/[^/]+/\d+|-\d+$|/viec-lam/[^/]+-\d+`),
	},
	{
		"Viettel Customer Service", "https://viettelcustomerservice.com.vn/en/career",
		regexp.MustCompile(`/career/[^/]+-\d+$`),
	},
	{"FPT Software", "https://career.fpt-software.com/jobs-search", regexp.MustCompile(`/jobs/[^/]+$`)},
}

// jobsLinkWords are last30days' words for a link to a jobs board, not a role (jobs._JOBS_LINK_WORDS, jobs.py:1935).
var jobsLinkWords = regexp.MustCompile(`(?i)job|position|opening|vacanc|search|board|role`)

// TestMeasureCareerPages reads each company's own careers page and measures the parts careersBackend adds to
// last30days: the role links followed (roleLinks, its Vietnamese words or not), each link read counted as a role
// page (it has a JobPosting) or a wrong link, against the roles the page lists by its role address form.
func TestMeasureCareerPages(t *testing.T) {
	dir := filepath.Join(measureDir(t), "careers")
	require.NoError(t, os.MkdirAll(dir, 0o750))

	ctx := t.Context()

	for n, c := range measureCareerPages {
		body, at, err := measureGet(ctx, c.page)
		if err != nil {
			t.Logf("== %s %s: %v", c.company, c.page, err)

			continue
		}

		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("own-%02d-%s.html", n, hostOf(at))), []byte(body), 0o600)

		base, _ := url.Parse(at)
		listed := map[string]bool{}

		for _, m := range href.FindAllStringSubmatch(body, -1) {
			if link, err := base.Parse(strings.TrimSpace(m[1])); err == nil && link.Hostname() == base.Hostname() &&
				c.role.MatchString(link.Path) {
				listed[link.String()] = true
			}
		}

		onPage := jobPostings(body, at)
		links := roleLinks(body, at)
		t.Logf("== %s %s: %d roles listed by their address, %d JobPostings on the page, %d role links", c.company,
			at, len(listed), len(onPage), len(links))

		var roles, wrong, roleNoVi, wrongNoVi, roleVi, wrongVi int

		for _, link := range links[:min(len(links), DefaultResults)] {
			u, _ := url.Parse(link)
			viOnly := !roleLinkNoVi.MatchString(u.Path)

			rb, rat, err := measureGet(ctx, link)
			posted := 0

			if err == nil {
				posted = len(jobPostings(rb, rat))
			}

			isRole := posted > 0

			switch {
			case isRole && viOnly:
				roles++
				roleVi++
			case isRole:
				roles++
				roleNoVi++
			case viOnly:
				wrong++
				wrongVi++
			default:
				wrong++
				wrongNoVi++
			}

			t.Logf("     %s listed=%v vi-only=%v ref-board-word=%v JobPostings=%d err=%v", link, listed[link], viOnly,
				jobsLinkWords.MatchString(u.Path), posted, err)
		}

		t.Logf("   %s: followed %d links: %d role pages, %d wrong; through the Vietnamese words only: %d role pages, "+
			"%d wrong; without them: %d role pages, %d wrong", c.company, min(len(links), DefaultResults), roles,
			wrong, roleVi, wrongVi, roleNoVi, wrongNoVi)
	}
}
