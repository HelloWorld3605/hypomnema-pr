package listening_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/browser/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// refusalSite is a news site whose pages answer each status issue #1573 names, a made-up Jina Reader, and the
// address of a server that is gone, with the paths each was asked for.
type refusalSite struct {
	mu           sync.Mutex
	direct, jina map[string]int
	site, closed string
	web          *websearch.Service
}

func newRefusalSite(t *testing.T) *refusalSite {
	t.Helper()

	s := &refusalSite{direct: map[string]int{}, jina: map[string]int{}}

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.direct[r.URL.Path]++
		s.mu.Unlock()

		switch r.URL.Path {
		case "/login":
			w.WriteHeader(http.StatusUnauthorized)
		case "/walled":
			w.WriteHeader(http.StatusForbidden)
		case "/busy":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/moved":
			http.Redirect(w, r, "/walled", http.StatusFound)
		case "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/removed":
			w.WriteHeader(http.StatusGone)
		case "/shell":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body><div></div></body></html>")
		default:
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = io.WriteString(w, "Bài viết: VETC trừ tiền hai lần ở trạm Long Thành, tài xế phản ánh.")
		}
	}))
	t.Cleanup(site.Close)

	reader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, err := url.Parse(strings.TrimPrefix(r.URL.Path, "/")); err == nil {
			s.mu.Lock()
			s.jina[u.Path]++
			s.mu.Unlock()
		}

		_, _ = io.WriteString(w, "Title: x\n\nMarkdown Content:\n"+strings.Repeat("Jina đọc trang này thay. ", 10))
	}))
	t.Cleanup(reader.Close)

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	var hosts []string
	for _, address := range []string{site.URL, reader.URL, closed.URL} {
		u, err := url.Parse(address)
		require.NoError(t, err)
		hosts = append(hosts, u.Host)
	}

	allow, err := egress.ParseAllow(hosts)
	require.NoError(t, err)

	s.site, s.closed = site.URL, closed.URL
	s.web = websearch.New(websearch.Config{Rules: egress.Rules{Allow: allow}, JinaURL: reader.URL})

	return s
}

// asked is how many times a path was asked for directly and through Jina.
func (s *refusalSite) asked(path string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.direct[path], s.jina[path]
}

// Issue #1573: the web source's full read of a page whose final direct answer is 401, 403 or 429, directly or after a
// redirect, never asks Jina Reader; its failure has the code HTTPFailure gives the status and says Jina was not
// asked. Every other case reads as before: a 5xx and a page with nothing readable go to Jina, a 404, a 410 and a
// failed connection do not, a readable page is read directly.
func TestListeningReadsNoRefusedPageThroughJina(t *testing.T) {
	t.Parallel()

	s := newRefusalSite(t)
	read := listening.Sources(listening.Endpoints{}, nil)[0].Read

	for _, tc := range []struct {
		path string
		code listening.Code
		jina int
	}{
		{"/login", listening.CodeNeedLogin, 0},
		{"/walled", listening.CodeRefused, 0},
		{"/busy", listening.CodeRateLimited, 0},
		{"/moved", listening.CodeRefused, 0},
		{"/broken", "", 1},
		{"/down", "", 1},
		{"/shell", "", 1},
		{"/missing", listening.CodeBroken, 0},
		{"/removed", listening.CodeBroken, 0},
		{"/article", "", 0},
	} {
		doc, err := read(t.Context(), listening.Request{Fetch: s.web.Fetch}, listening.Item{URL: s.site + tc.path})

		_, jina := s.asked(tc.path)
		assert.Equal(t, tc.jina, jina, "%s: Jina asked", tc.path)

		if tc.code == "" {
			require.NoError(t, err, tc.path)
			assert.NotEmpty(t, doc.Text, tc.path)

			continue
		}

		require.Error(t, err, tc.path)
		f := listening.AsFailure(err)
		assert.Equal(t, tc.code, f.Code, "%s: %s", tc.path, err)
		assert.True(t, f.Until.IsZero(), "%s: a page's answer rests nothing", tc.path)

		if tc.code != listening.CodeBroken {
			assert.Contains(t, err.Error(), "Jina Reader was not asked", tc.path)
		}
	}

	_, err := read(t.Context(), listening.Request{Fetch: s.web.Fetch}, listening.Item{URL: s.closed + "/offline"})
	require.Error(t, err)
	_, jina := s.asked("/offline")
	assert.Zero(t, jina, "Jina is not asked for a page that did not connect")
}

// Issue #1573, through a whole search: a refused page stays the search's card, its excerpt and link, not direct, with
// a note that gives its code; the other page is still read in full, the search does not fail, the web source is not
// marked failed, and the next search asks the same pages again: nothing rests.
func TestARefusedPageStaysASearchCard(t *testing.T) {
	t.Parallel()

	s := newRefusalSite(t)

	var items []listening.Item
	for i, p := range []struct{ path, title string }{
		{"/walled", "Trạm thu phí chặn trang"},
		{"/busy", "Diễn đàn báo quá tải"},
		{"/article", "Bài viết đọc được"},
	} {
		it := webPost(s.site+p.path, p.title, "", i+1)
		it.URL, it.Text = it.NativeID, "Đoạn trích: "+p.title
		items = append(items, it)
	}

	search := withModel(newClock(), listening.ModelOff, "", webSource(items...))
	p := plan([]string{listening.SourceWeb}, "VETC")
	p.Topic = "VETC"

	for round := 1; round <= 2; round++ {
		m := &fakeModel{answer: steps(nil, nil, readsAll(nil))}
		a, err := search.Search(t.Context(), p, listening.Caller{Model: m.Model, Fetch: s.web.Fetch})
		require.NoError(t, err, "a refused page does not fail the search")
		require.Equal(t, listening.StepModel, a.Pass.Read.State, a.Pass.Read.Reason)

		web := coverageOf(t, a, listening.SourceWeb)
		assert.Equal(t, listening.StateOK, web.State, "round %d", round)
		assert.Empty(t, web.Code, "round %d: a page's refusal is no failure of the source", round)

		assert.Equal(t, listening.EvidenceDirectPost, itemByTitle(t, a, "Bài viết đọc được").Evidence,
			"round %d: the other page is read", round)

		for _, card := range []struct {
			path, title string
			code        listening.Code
		}{
			{"/walled", "Trạm thu phí chặn trang", listening.CodeRefused},
			{"/busy", "Diễn đàn báo quá tải", listening.CodeRateLimited},
		} {
			it := itemByTitle(t, a, card.title)
			assert.Equal(t, listening.EvidenceSearchCard, it.Evidence, "round %d %s", round, card.path)
			assert.Equal(t, s.site+card.path, it.URL)
			assert.Equal(t, "Đoạn trích: "+card.title, it.Text, "%s keeps its excerpt", card.path)
			assert.Contains(t, a.Pass.Read.Detail, it.ID+" not read: "+string(card.code)+": ", card.path)

			direct, jina := s.asked(card.path)
			assert.Equal(t, round, direct, "round %d: %s is asked again", round, card.path)
			assert.Zero(t, jina, "round %d: %s", round, card.path)
		}
	}
}
