package listening

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// A company's careers page (issue #1289): what it hires for hints at what it builds. As last30days' jobs lane reads it
// (jobs.py), cut to the tiers a Vietnamese company's own page has: the page found by a web search for its careers
// (_search_for_careers_url), its roles read from the schema.org JobPosting the page carries (extract_jsonld_jobs,
// jobs.py:963; most careers pages emit it for Google Jobs, jobs.py:16-18), else from the role pages it links.
// Following the role links is no reference's: last30days follows a careers page's links only to find its board
// (_board_page, jobs.py:1943-1983) and reads a role page's JobPosting for a role a board already listed
// (jsonld_role_text, jobs.py:3109). No reference; kept on evidence (owner, 2026-11-29): on 15 Vietnamese companies'
// careers pages found by the web search and 11 of their own pages, 13 of the 14 roles found came from a role page
// a careers page linked, the other from an aggregator's role page picked as the careers page (issue #1382, review
// round 1 of PR #1398). The hosted
// boards' APIs (Greenhouse, Lever, Workday…), the job sitemaps and the guessed domains are left out: none of the
// owner's companies (VETC, Cốc Cốc) uses one, checked 2026-11-28, so they wait for one that does.

const (
	// careersResults is how many results the web search for the careers page is asked (inferred: last30days takes
	// the first matching result of its backend's page).
	careersResults = 10
)

var (
	// careersWords mark a careers page's address (last30days jobs._search_for_careers_url, jobs.py:2063-2068). The
	// Vietnamese "tuyen-dung"/"tuyendung" once added were dropped on evidence (issue #1382, 15 companies): they
	// changed the page picked for 3 companies and found no role there, where these words found 1.
	careersWords = []string{
		"career", "/jobs", "ashbyhq", "greenhouse", "lever.co", "workable", "smartrecruiters", "myworkdayjobs",
	}
	// roleLink marks a link to a role's page. last30days' words (jobs._JOBS_LINK_WORDS, jobs.py:1935) find a link to
	// a jobs board, not to a role, and "career" is its careers page's word (jobs.py:2063). The Vietnamese
	// "tuyen-dung"/"viec-lam" once added were dropped on evidence (issue #1382): they led to 48 links on 15 companies'
	// careers pages and 26 on 11 of their own pages, category, city, paging and site pages, and no role.
	roleLink = regexp.MustCompile(`(?i)job|position|opening|vacanc|role|career`)
	href     = regexp.MustCompile(`(?i)<a\b[^>]*\bhref\s*=\s*["']([^"'#]+)["']`)
	jsonLD   = regexp.MustCompile(`(?is)<script[^>]*type\s*=\s*["']application/ld\+json["'][^>]*>(.*?)</script>`)
)

// careersBackend reads the company the query names: its careers page, found by the web search `<query> careers jobs`,
// then the roles on it.
func careersBackend(pages *http.Client) Backend {
	return Backend{
		Name: BackendCareers, Host: BackendCareers, Probe: needsWeb,
		Search: func(ctx context.Context, r Request) (Result, error) {
			found, err := r.Web(ctx, strings.TrimSpace(r.Query)+" careers jobs", careersResults)
			if errors.Is(err, websearch.ErrNoResults) {
				return Result{}, Fail(CodeNotFound, "the web search found no careers page for %q", r.Query)
			}

			if err != nil {
				return Result{}, webFailure(err)
			}

			page := ""

			for _, res := range found.Results {
				low := strings.ToLower(res.URL)
				if strings.HasPrefix(low, "http") && containsAny(low, careersWords) {
					page = res.URL

					break
				}
			}

			if page == "" {
				return Result{}, Fail(CodeNotFound, "the web search found no careers page for %q", r.Query)
			}

			a, err := readPage(ctx, pages, r, page)
			if err != nil {
				return Result{}, err
			}

			jobs := jobPostings(string(a.body), a.url)

			var failed *SourceError
			detail := "careers page " + a.url

			if len(jobs) == 0 {
				links := roleLinks(string(a.body), a.url)
				read := 0

				for _, link := range links[:min(len(links), r.Limit)] {
					role, err := readPage(ctx, pages, r, link)
					if err != nil {
						// A role page not read makes the read partial, its code kept (last30days doctor.py:128-161);
						// after a refusal or a rate limit its site rests and the other roles are not asked.
						f := AsFailure(err)
						failed = worse(failed, &SourceError{Code: f.Code, Detail: "role page " + link + ": " + f.Detail,
							Until: f.Until})

						if stopsHost(f.Code) {
							break
						}

						continue
					}

					read++

					if posted := jobPostings(string(role.body), role.url); len(posted) > 0 {
						jobs = append(jobs, posted[0])
					}
				}

				detail += fmt.Sprintf("; %d role pages read", read)
			}

			if len(jobs) == 0 {
				if failed != nil {
					return Result{}, failed
				}

				return Result{}, Fail(CodeNotFound, "the careers page %s lists no role with JobPosting data", a.url)
			}

			return Result{Items: markSignals(jobs), Detail: detail, Failed: failed}, nil
		},
	}
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}

	return false
}

// readPage reads a page of a host a web search named, in its turn at that host, through the page client, which dials
// public addresses only. Its redirects are followed one hop at a time, and each read rests its host's pages after a
// refusal or a rate limit, so the next search sends nothing there until the rest ends, Retry-After included (the
// core's rests, rest.go; review round 1 of PR #1321).
func readPage(ctx context.Context, client *http.Client, r Request, address string) (answer, error) {
	for hop := 0; hop <= maxRedirects; hop++ {
		if _, err := url.Parse(address); err != nil {
			return answer{}, Fail(CodeBroken, "%s", err.Error())
		}

		host := hostOf(address)

		a, err := call{
			host: host, path: host + "/pages", address: address, accept: "text/html,application/xhtml+xml",
			userAgent: pageUserAgent, redirect: true, siteRests: true,
		}.do(ctx, client, r)
		if err != nil {
			return answer{}, err
		}

		if a.location == "" {
			return a, nil
		}

		address = a.location
	}

	return answer{}, Fail(CodeBroken, "the page redirected more than %d times", maxRedirects)
}

// roleLinks are the links of a careers page to pages of roles on its own site, each once, in the page's order; a
// link with a query is a filter of the board, not a role (inferred).
func roleLinks(page, at string) []string {
	base, err := url.Parse(at)
	if err != nil {
		return nil
	}

	var out []string

	seen := map[string]bool{}

	for _, m := range href.FindAllStringSubmatch(page, -1) {
		link, err := base.Parse(strings.TrimSpace(m[1]))
		if err != nil || link.Hostname() != base.Hostname() || link.RawQuery != "" ||
			strings.TrimRight(link.Path, "/") == strings.TrimRight(base.Path, "/") || !roleLink.MatchString(link.Path) {
			continue
		}

		if s := link.String(); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	return out
}

// posting is a role read from a JobPosting, with its place, which the signals compare.
type posting struct {
	item     Item
	location string
}

// jobPostings are the schema.org JobPostings a page's JSON-LD holds, each title once (last30days
// extract_jsonld_jobs: title, url, description, datePosted, occupationalCategory, jobLocation).
func jobPostings(page, at string) []posting {
	var out []posting

	seen := map[string]bool{}

	for _, m := range jsonLD.FindAllStringSubmatch(page, -1) {
		for _, obj := range ldObjects(m[1]) {
			if !isType(obj["@type"], "JobPosting") {
				continue
			}

			title := strings.TrimSpace(str(obj["title"]))
			if title == "" {
				title = strings.TrimSpace(str(obj["name"]))
			}

			if title == "" || seen[title] {
				continue
			}

			seen[title] = true

			link := strings.TrimSpace(str(obj["url"]))
			if link == "" {
				link = at
			}

			org, _ := obj["hiringOrganization"].(map[string]any)
			location := jobLocation(obj["jobLocation"])
			text := stripHTML(str(obj["description"]))

			if location != "" {
				text = location + " — " + text
			}

			out = append(out, posting{location: location, item: Item{
				NativeID: NormalizeURL(link) + "#" + title, URL: link, Title: title, Text: text,
				Container: strings.TrimSpace(str(org["name"])), PublishedAt: parseDate(str(obj["datePosted"])),
				Evidence: EvidenceDirectPost,
			}})
		}
	}

	return out
}

// ldObjects are the objects of a JSON-LD script; none when it is not JSON.
func ldObjects(script string) []map[string]any {
	var doc any
	if json.Unmarshal([]byte(strings.TrimSpace(script)), &doc) != nil {
		return nil
	}

	return walkLD(doc)
}

// walkLD is every object in a JSON-LD document: the document, its lists and its @graph.
func walkLD(doc any) []map[string]any {
	switch v := doc.(type) {
	case map[string]any:
		out := []map[string]any{v}
		if g, ok := v["@graph"]; ok {
			out = append(out, walkLD(g)...)
		}

		return out
	case []any:
		var out []map[string]any
		for _, x := range v {
			out = append(out, walkLD(x)...)
		}

		return out
	default:
		return nil
	}
}

func isType(t any, want string) bool {
	switch v := t.(type) {
	case string:
		return v == want
	case []any:
		for _, x := range v {
			if str(x) == want {
				return true
			}
		}
	}

	return false
}

func str(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case nil:
		return ""
	default:
		return fmt.Sprint(s)
	}
}

// jobLocation is a JobPosting's place: its city, region and country (last30days jobs._jsonld_location).
func jobLocation(v any) string {
	places := walkLD(v)
	for _, p := range places {
		addr, _ := p["address"].(map[string]any)
		if addr == nil {
			continue
		}

		var parts []string

		for _, k := range []string{"addressLocality", "addressRegion", "addressCountry"} {
			if s := strings.TrimSpace(str(addr[k])); s != "" && !strings.HasPrefix(s, "map[") {
				parts = append(parts, s)
			}
		}

		if len(parts) > 0 {
			return strings.Join(parts, ", ")
		}
	}

	return ""
}
