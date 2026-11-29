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

// The OLD Vietnamese parts that issue #1382 measured, as they were at 7a066e15 (careers.go:29-38, signals.go:24-29):
// careersWordsVi and roleLinkVi add "tuyen-dung", "tuyendung" and "viec-lam" to the current careersWords and roleLink,
// which are last30days' words; viLeadership are the titles added to last30days' LEADERSHIP_TERMS.
var (
	careersWordsVi = append(slices.Clone(careersWords), "tuyen-dung", "tuyendung")
	roleLinkVi     = regexp.MustCompile(`(?i)job|position|opening|vacanc|role|career|tuyen-dung|viec-lam`)
	viLeadership   = []string{"giám đốc", "trưởng phòng"}
)

// roleLinksWith is roleLinks with a role-link pattern of its own, so the old and the current pattern read the same
// page.
func roleLinksWith(page, at string, pattern *regexp.Regexp) []string {
	base, err := url.Parse(at)
	if err != nil {
		return nil
	}

	var out []string

	seen := map[string]bool{}

	for _, m := range href.FindAllStringSubmatch(page, -1) {
		link, err := base.Parse(strings.TrimSpace(m[1]))
		if err != nil || link.Hostname() != base.Hostname() || link.RawQuery != "" ||
			strings.TrimRight(link.Path, "/") == strings.TrimRight(base.Path, "/") || !pattern.MatchString(link.Path) {
			continue
		}

		if s := link.String(); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	return out
}

// roleFlags are a role title's flags with the current terms and with the old Vietnamese titles added.
func roleFlags(title string) string {
	old := slices.Contains(titleFlags(title, nil), SignalLeadership) || containsAny(strings.ToLower(title), viLeadership)

	return fmt.Sprintf("signals %v; old leadership with Vietnamese titles %v", titleFlags(title, nil), old)
}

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

		withVi, withoutVi := pick(careersWordsVi), pick(careersWords)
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
				t.Logf("     role %q %s", j.item.Title, roleFlags(j.item.Title))
			}

			// The old pattern's links; those the current pattern also matches are the ones it still follows.
			all, current := roleLinksWith(body, at, roleLinkVi), roleLinks(body, at)
			t.Logf("   role links: old pattern %d, current pattern %d", len(all), len(current))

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

				t.Logf("     link %s vi-only=%v: %d JobPostings, <title> %q", link, !roleLink.MatchString(u.Path),
					len(posted), title)

				for _, j := range posted[:min(1, len(posted))] {
					t.Logf("       role %q %s", j.item.Title, roleFlags(j.item.Title))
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

// reviewed is what one model review of one search at one threshold gave, as the measurement keeps it: the plan the
// model wrote, word for word, whether the code took it, the clusters (lexical and reviewed) by item ids, and the titles
// the OLD unknown-number check would have refused the plan for (7a066e15:clusterplan.go:231-235 and 375-401).
type reviewed struct {
	Topic     string              `json:"topic"`
	Threshold float64             `json:"threshold"`
	Model     string              `json:"model"`
	Label     string              `json:"label"`
	Raw       string              `json:"raw,omitempty"`
	Failed    string              `json:"failed,omitempty"`
	Lexical   map[string][]string `json:"lexical"`
	Reviewed  map[string][]string `json:"reviewed,omitempty"`
	Titles    map[string]string   `json:"titles,omitempty"`
	OldCheck  []oldNumber         `json:"old_check,omitempty"`
}

// oldNumber is a title the old check flags: its number, absent from every member's title, text and body.
type oldNumber struct {
	Title   string   `json:"title"`
	Number  string   `json:"number"`
	Members []string `json:"members"`
}

// oldNumberCheck is the check removed by issue #1382, as it ran (7a066e15:clusterplan.go:231-235, 375-401): every
// cluster of the plan whose title has a number none of its members' title, text or body has.
func oldNumberCheck(plan clusterPlan, items []Item) []oldNumber {
	var out []oldNumber

	for i := range plan.Clusters {
		title := strings.Join(strings.Fields(plan.Clusters[i].Title), " ")
		if n := numberNotIn(title, memberText(plan, i, items)); n != "" {
			var ids []string
			for _, a := range plan.Clusters[i].Assignments {
				ids = append(ids, strings.TrimSpace(a.ID))
			}

			out = append(out, oldNumber{Title: title, Number: n, Members: ids})
		}
	}

	return out
}

func membership(clusters []Cluster) map[string][]string {
	out := map[string][]string{}
	for _, cl := range clusters {
		out[cl.ID] = cl.Items
	}

	return out
}

// TestMeasureClusters clusters each collected search's pool at 0.20 and at 0.40 (last30days-skill-cn cluster.py:47),
// the topic's words taken out, and, with a model, has the model review each. Each review is written to
// <dir>/review-<HYPOMNEMA_LISTENING_MEASURE_LABEL>-<n>-<threshold>.json (reviewed), with the old unknown-number
// check run on every plan the model gave, so a reviewer can count joined pairs and label them.
func TestMeasureClusters(t *testing.T) {
	dir := measureDir(t)
	run := os.Getenv("HYPOMNEMA_LISTENING_MEASURE_RUN")

	if run == "" {
		run = "answer"
	}

	label := os.Getenv("HYPOMNEMA_LISTENING_MEASURE_LABEL")
	if label == "" {
		label = "review"
	}

	model, modelName := measureModel(t)

	for n, m := range readMeasured(t, dir, run) {
		topic := m.Plan.topic()
		t.Logf("== %s: %d items", topic, len(m.Answer.Items))

		for _, th := range []float64{0.20, 0.40} {
			items := slices.Clone(m.Answer.Items)
			lexical := clusterAt(items, topic, th)
			name := fmt.Sprintf("%.2f", th)
			logClusters(t, name, lexical, items)

			if model == nil {
				continue
			}

			out := reviewed{Topic: topic, Threshold: th, Model: modelName, Label: label, Lexical: membership(lexical)}
			save := func() {
				raw, err := json.MarshalIndent(out, "", "  ")
				require.NoError(t, err)

				file := filepath.Join(dir, fmt.Sprintf("review-%s-%d-%s.json", label, n, name))
				require.NoError(t, os.WriteFile(file, raw, 0o600)) //nolint:gosec // G703: the folder the tester named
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
			out.Raw = text

			if err != nil {
				out.Failed = "the model failed: " + err.Error()
				t.Logf("  [%s+model] %s", name, out.Failed)
				save()

				continue
			}

			var plan clusterPlan
			if err := jsonObject(text, &plan); err != nil {
				out.Failed = "the answer is not a plan: " + err.Error()
				t.Logf("  [%s+model] %s", name, out.Failed)
				save()

				continue
			}

			out.OldCheck = oldNumberCheck(plan, items)
			for _, f := range out.OldCheck {
				t.Logf("  [%s+model] the OLD check flags %q for %s", name, f.Title, f.Number)
			}

			got, err := applyPlan(plan, slices.Clone(items), topic)
			if err != nil {
				out.Failed = "refused: " + err.Error()
				t.Logf("  [%s+model] %s", name, out.Failed)
				save()

				continue
			}

			out.Reviewed, out.Titles = membership(got), map[string]string{}
			for _, cl := range got {
				out.Titles[cl.ID] = cl.Title
			}

			logClusters(t, name+"+model", got, items)
			save()
		}
	}
}

// memberText is the text of a plan cluster's members, as foreignNumber reads it.
func memberText(plan clusterPlan, i int, items []Item) string {
	var b strings.Builder

	for _, a := range plan.Clusters[i].Assignments {
		for _, it := range items {
			if it.ID == strings.TrimSpace(a.ID) {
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
		// The old pattern's links (7a066e15); a link the current pattern also matches is one it still follows, the
		// others came through the Vietnamese words only.
		links := roleLinksWith(body, at, roleLinkVi)
		t.Logf("== %s %s: %d roles listed by their address, %d JobPostings on the page, role links: old pattern %d, "+
			"current %d", c.company, at, len(listed), len(onPage), len(links), len(roleLinks(body, at)))

		type tally struct{ links, rolePages, found, wrong int }

		posted := map[string]int{}
		read := func(link string) int {
			if n, ok := posted[link]; ok {
				return n
			}

			rb, rat, err := measureGet(ctx, link)
			if err == nil {
				posted[link] = len(jobPostings(rb, rat))
			}

			u, _ := url.Parse(link)
			t.Logf("     %s listed=%v vi-only=%v ref-board-word=%v JobPostings=%d err=%v", link, listed[link],
				!roleLink.MatchString(u.Path), jobsLinkWords.MatchString(u.Path), posted[link], err)

			return posted[link]
		}

		follow := func(links []string) tally {
			var x tally

			for _, link := range links[:min(len(links), DefaultResults)] {
				x.links++

				switch {
				case read(link) > 0:
					x.found++
				case listed[link]:
					x.rolePages++
				default:
					x.wrong++
				}
			}

			return x
		}

		old, current := follow(links), follow(roleLinks(body, at))

		t.Logf("   %s: old pattern followed %d links: %d roles found (JobPosting), %d role pages without one, %d wrong; "+
			"current pattern %d links: %d found, %d role pages, %d wrong", c.company, old.links, old.found,
			old.rolePages, old.wrong, current.links, current.found, current.rolePages, current.wrong)
	}
}
