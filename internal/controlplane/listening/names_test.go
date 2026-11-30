package listening_test

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #1373: every source a reader sees has its own name and says what it adds, the web client draws each with its
// mark and names each backend, and the Vietnamese forums are read through the web source.

var updateSources = flag.Bool("update-sources", false, "rewrite the web client's list of the listening sources")

// sourcesFile is the list of the sources, their names, what they add and their backends, that the web client's tests
// read (web/src/features/listening, web/tests/listening.spec.ts), so that a source added here without its mark or its
// backends' names fails there.
const sourcesFile = "../../../web/src/features/listening/sources.json"

type listedSource struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Adds     string   `json:"adds"`
	Backends []string `json:"backends"`
}

// registered are every source the control plane registers, as controlplane.go assembles them.
func registered() []listening.Platform {
	out := listening.Sources(listening.Endpoints{}, siteClient)
	out = append(out, listening.MuseSources(nil, siteClient)...)
	out = append(out, listening.SignedSources(listening.Endpoints{}, siteClient)...)

	return append(out, listening.SignedChineseSources(listening.Endpoints{}, siteClient)...)
}

func TestEverySourceHasItsNameAndSaysWhatItAdds(t *testing.T) {
	t.Parallel()

	for _, p := range registered() {
		assert.True(t, listening.Named(p.Name), "%s has a name of its own, not its id capitalised", p.Name)
		assert.NotEmpty(t, p.Adds, "%s says what it adds", p.Name)
	}

	for source, label := range map[string]string{
		listening.SourceYouTube: "YouTube", listening.SourceGooglePlay: "Google Play",
		listening.SourceAppStore: "App Store", listening.SourceHackerNews: "Hacker News",
		listening.SourceGitHub: "GitHub", listening.SourceArxiv: "arXiv", listening.SourceDevTo: "DEV",
	} {
		assert.Equal(t, label, listening.Label(source))
	}

	assert.Equal(t, "Sources_gone", listening.Label("sources_gone"), "an unknown id keeps the fallback")
	assert.Contains(t, listening.Fix(listening.SourceGooglePlay, listening.CodeTimeout, start), "Google Play did not",
		"a failure names the source as the card does")
}

func TestTheWebClientListsEveryRegisteredSource(t *testing.T) {
	t.Parallel()

	var want []listedSource

	for _, p := range registered() {
		s := listedSource{Name: p.Name, Label: listening.Label(p.Name), Adds: p.Adds}
		for _, b := range p.Backends {
			s.Backends = append(s.Backends, b.Name)
		}

		want = append(want, s)
	}

	if *updateSources {
		b, err := json.MarshalIndent(want, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(sourcesFile, append(b, '\n'), 0o600))
	}

	b, err := os.ReadFile(sourcesFile)
	require.NoError(t, err)

	var got []listedSource

	require.NoError(t, json.Unmarshal(b, &got))
	assert.Equal(t, want, got, "run go test ./internal/controlplane/listening -run %s -update-sources and pnpm --dir "+
		"web exec oxfmt --write src/features/listening/sources.json, then give the web client the new source's mark "+
		"and its backends' names", t.Name())
}

func TestTheForumsAreNoSourcesOfTheirOwn(t *testing.T) {
	t.Parallel()

	var names []string
	for _, p := range registered() {
		names = append(names, p.Name)
	}

	s := listening.New(listening.Config{Platforms: registered()})

	for _, gone := range []string{"voz", "tinhte", "otofun"} {
		assert.NotContains(t, names, gone)

		_, err := s.Search(t.Context(), plan([]string{gone}, "VETC"), listening.Caller{})
		require.ErrorIs(t, err, listening.ErrInvalid, gone)
		assert.Contains(t, err.Error(), `"`+gone+`" is not a source`)
	}
}

// A voz.vn thread the web search found keeps the search's excerpt and link, and its page is never asked: voz.vn's
// robots.txt says use=reference (read 2026-11-28; owner, 2026-11-29). Another site's page is read as before.
func TestAVozThreadIsNeverReadInFull(t *testing.T) {
	t.Parallel()

	voz := webPost("https://voz.vn/t/vetc-tru-tien.1283658/", "VETC trừ tiền hai lần", "", 1)
	voz.Text = "Thớt: VETC trừ tiền hai lần ở trạm Long Thành"
	www := webPost("https://www.voz.vn/t/vetc-nap-tien.1283700/", "VETC nạp tiền chậm", "", 2)
	www.Text = "Nạp tiền VETC mất cả ngày"
	// A host written with its root's trailing dot is the same site (RFC 1034 §3.1; review round 1 of PR #1388).
	dotted := webPost("https://VOZ.vn./t/vetc-hoan-tien.1283800/", "VETC hoàn tiền sau một tuần", "", 4)
	dotted.Text = "Hoàn tiền VETC mất một tuần"
	other := webPost("https://news.example/vetc", "VETC ra mắt thẻ dán", "", 3)

	for _, it := range []*listening.Item{&voz, &www, &dotted, &other} {
		it.URL = it.NativeID
	}

	var (
		mu    sync.Mutex
		asked []string
	)

	fetch := func(ctx context.Context, address string) (websearch.Page, error) {
		mu.Lock()
		asked = append(asked, address)
		mu.Unlock()

		return pages{other.URL: {Content: "VETC ra mắt thẻ dán cho xe con."}}.fetch(ctx, address)
	}

	m := &fakeModel{answer: steps(nil, nil, readsAll(nil))}
	p := plan([]string{listening.SourceWeb}, "VETC")

	a, err := withModel(newClock(), listening.ModelOff, "", webSource(voz, www, dotted, other)).
		Search(t.Context(), p, listening.Caller{Model: m.Model, Fetch: fetch})
	require.NoError(t, err)

	assert.Equal(t, []string{other.URL}, asked, "only the other site's page is asked")

	byURL := map[string]listening.Item{}
	for _, it := range a.Items {
		byURL[it.URL] = it
	}

	for _, it := range []listening.Item{voz, www, dotted} {
		got, ok := byURL[it.URL]
		require.True(t, ok, "%s is kept", it.URL)
		assert.Equal(t, it.Text, got.Text, "%s keeps the search's excerpt", it.URL)
		assert.Empty(t, got.Quotes, "%s has no quote: nothing of its page was read", it.URL)
	}

	assert.NotEmpty(t, byURL[other.URL].Quotes, "the other page was read in full")
	assert.Contains(t, a.Pass.Read.Detail, "reference use")
}

// Each reserved social site keeps the search card, even when the hostname is written differently.
func TestSocialWebCardsAreNeverReadInFull(t *testing.T) {
	t.Parallel()

	hosts := []string{"ｘ。ｃｏｍ", "posts.x.com"}
	for _, domain := range []string{
		"x.com", "twitter.com", "linkedin.com", "tiktok.com", "zhihu.com", "weibo.com", "weibo.cn",
		"douyin.com", "xiaohongshu.com", "facebook.com", "fb.com", "fb.watch", "instagram.com", "instagr.am",
		"threads.com", "threads.net", "reddit.com", "redd.it", "youtube.com", "youtu.be",
	} {
		hosts = append(hosts, domain, strings.ToUpper("posts."+domain)+".:8443")
	}
	for _, host := range hosts {
		t.Run(host, func(t *testing.T) {
			t.Parallel()

			address := "https://" + host + "/post/1"
			it := webPost(address, "VETC trừ tiền hai lần", "", 1)
			it.URL, it.Text = address, "Thớt: VETC trừ tiền hai lần ở trạm Long Thành"
			m := &fakeModel{answer: steps(nil, nil, readsAll(nil))}
			fetch := func(context.Context, string) (websearch.Page, error) {
				t.Error("the social site's page was sent to the fetcher")

				return websearch.Page{Content: "This is the full page."}, nil
			}

			a, err := withModel(newClock(), listening.ModelOff, "", webSource(it)).
				Search(t.Context(), plan([]string{listening.SourceWeb}, "VETC"),
					listening.Caller{Model: m.Model, Fetch: fetch})
			require.NoError(t, err)
			require.Len(t, a.Items, 1)
			assert.Equal(t, address, a.Items[0].URL)
			assert.Equal(t, it.Text, a.Items[0].Text)
			assert.Equal(t, listening.EvidenceSearchCard, a.Items[0].Evidence)
			assert.Empty(t, a.Items[0].Quotes)
			assert.Contains(t, a.Pass.Read.Detail, "excerpt and link are kept")
		})
	}
}

// A removed source's stored switch and backends are left out of the page, and break nothing.
func TestARemovedSourcesRowsBreakNothing(t *testing.T) {
	t.Parallel()

	db := migrated(t)
	for _, q := range []string{
		`INSERT INTO listening_sources (source, off, last_result, last_error_at, last_error_code, updated_at)
		 VALUES ('voz', 1, 'failed', 1, 'refused', 1)`,
		`INSERT INTO listening_backends (source, backend, position, updated_at) VALUES ('voz', 'web_thread', 1, 1)`,
	} {
		_, err := db.ExecContext(t.Context(), q)
		require.NoError(t, err)
	}

	s := listening.New(listening.Config{
		DB: db, Platforms: listening.Sources(listening.Endpoints{}, siteClient), Now: newClock().Now,
	})

	states, err := s.States(t.Context())
	require.NoError(t, err)

	on, err := s.On(t.Context())
	require.NoError(t, err)

	for _, st := range states {
		assert.NotEqual(t, "voz", st.Name)
	}

	assert.NotContains(t, on, "voz")
	assert.Contains(t, on, listening.SourceWeb)
}
