package listening

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // The quota resets at midnight Pacific Time; the server may have no zoneinfo.
)

// YouTube through the YouTube Data API v3 with the owner's key (issue #1293, owner's scope of 2026-11-29): asked
// before yt-dlp, which stays the fallback. One search a stream, the window passed as publishedAfter and
// publishedBefore (harken sources/youtube.py:36-46), then the found videos' statistics and full descriptions in one
// videos.list, then the top comments of the most watched (obsei sources/youtube.py:58-66, commentThreads with
// textFormat=plainText), as the yt-dlp backend reads them (youtube.go). Captions are not read: captions.download
// needs OAuth with the right to edit the video, not an API key (Google's captions/download reference, read
// 2026-11-29).
//
// Quota, from Google's official pages read on 2026-11-29 (developers.google.com/youtube/v3/determine_quota_cost and
// getting-started#quota): search.list and videos.insert each have their own bucket of 100 calls a day, each call
// costing 1; every other method draws from 10,000 units a day at its own cost, videos.list and commentThreads.list 1
// unit each; every request, an invalid one too, costs at least 1; the quotas reset at midnight Pacific Time. A stream thus spends 1 search call and at most 1+youtubeCommented units:
// the search bucket is the limit, about 100 YouTube streams a day, the daily live test among them. No paid quota and
// no billing are used (owner, 2026-11-29); a spent quota is limit_reached until that midnight.

const (
	// BackendYouTubeAPI is the Data API's backend.
	BackendYouTubeAPI = "data_api"
	// YouTubeAPISecret is the vault secret the owner's key is kept in, a generic secret (owner, 2026-11-29).
	YouTubeAPISecret = "youtube-data-api"
	youtubeAPIURL    = "https://www.googleapis.com/youtube/v3"
	// youtubeAPIHost is the turn the Data API's calls wait for, one at a time. It is not youtube.com's: the quota is
	// the key's project's, so a spent quota or a refused key leaves yt-dlp to be asked (Backend.Host).
	youtubeAPIHost = "googleapis.com/youtube"
	// pacificZone is where the Data API's daily quotas reset, at midnight (determine_quota_cost, read 2026-11-29).
	pacificZone = "America/Los_Angeles"
)

// youtubeAPIKey is the key's card: where to get one and what it adds (last30days setup wizard, issue #1293).
var youtubeAPIKey = &APIKey{
	Secret: YouTubeAPISecret,
	Get:    "https://console.cloud.google.com/apis/library/youtube.googleapis.com",
	Adds: "YouTube's own search through the YouTube Data API v3, with each video's views, likes and number of " +
		"comments and the top comments of the most watched, before yt-dlp. Its free daily quota allows about 100 " +
		"searches; no billing is used.",
}

// youtubeAPIBackend reads YouTube through the Data API with the owner's key, sent in the X-goog-api-key header,
// never in the address (Google Cloud's "Use API keys": the key parameter exposes the key in URLs; harken
// sources/youtube.py:48-50; owner, 2026-11-29).
func youtubeAPIBackend(e Endpoints, client *http.Client) Backend {
	base := e.YouTubeAPIURL

	return Backend{
		Name: BackendYouTubeAPI, Host: youtubeAPIHost, Key: youtubeAPIKey,
		Search: func(ctx context.Context, r Request) (Result, error) {
			if r.Key == nil {
				return Result{}, Fail(CodeBroken, "this control plane cannot read the YouTube Data API's key")
			}

			key, err := r.Key(ctx, YouTubeAPISecret)
			if err != nil {
				return Result{}, Fail(CodeBroken, "the YouTube Data API's key could not be read from the vault")
			}

			api := youtubeAPI{base: base, client: client, key: key, r: r}

			videos, err := api.search(ctx, strings.Join(strings.Fields(r.Query), " "))
			if err != nil {
				return Result{}, err
			}

			if len(videos) == 0 {
				return Result{Detail: "the search listed no video"}, nil
			}

			var (
				notes []string
				// failed is a part not read: the read is partial, never ok (review round 1 of PR #1385); blocked, a
				// spent quota or a refusal, stops this search's other calls and rests the backend.
				failed  *SourceError
				blocked bool
			)

			// The statistics and full descriptions, the search's snippets kept when they are not read; without
			// them the most watched cannot be told apart, so the read is partial (Result.Failed).
			if err := api.details(ctx, videos); err != nil {
				f := AsFailure(err)
				blocked = stopsHost(f.Code)
				failed = &SourceError{Code: f.Code, Detail: "the videos' statistics: " + f.Detail, Until: f.Until,
					restBackend: blocked, own: true}
			}

			items := make([]Item, 0, len(videos))
			for _, v := range videos {
				items = append(items, v.item)
			}

			// The most watched first, their comments read (last30days search_youtube's order, youtube.go).
			slices.SortStableFunc(items, func(a, b Item) int { return cmp.Compare(watched(b), watched(a)) })

			channels := map[string]string{}
			for _, v := range videos {
				channels[v.item.NativeID] = v.channel
			}

			out := make([]Item, 0, len(items))

			for i, v := range items {
				out = append(out, v)

				if i >= youtubeCommented || blocked || !inDays(v.PublishedAt, r.From, r.To) {
					continue
				}

				comments, err := api.comments(ctx, v, channels[v.NativeID])
				if err != nil {
					f := AsFailure(err)
					notes = append(notes, "comments of "+v.NativeID+" not read: "+f.Error())

					// A spent quota or a refusal stops this search's other calls and rests the backend, its videos
					// kept (radar collection-pacing-contract.md:12, as the yt-dlp backend's block, youtube.go). It is
					// the backend's own failure, as the statistics' is: a backend resting for its quota never shows
					// a success (issue #1395).
					if stopsHost(f.Code) {
						blocked = true
						failed = worse(failed, &SourceError{Code: f.Code, Detail: "the comments: " + f.Detail,
							Until: f.Until, restBackend: true, own: true})
					}

					continue
				}

				out = append(out, comments...)
			}

			return Result{Items: out, Detail: strings.Join(notes, "; "), Failed: failed}, nil
		},
	}
}

// youtubeAPI is one search's calls to the Data API with the owner's key.
type youtubeAPI struct {
	base   string
	client *http.Client
	key    string
	r      Request
}

// apiVideo is a video found, as an item, and its channel, whose own comments are left out.
type apiVideo struct {
	item    Item
	channel string
}

// get reads one Data API answer: the key in its header, the cause of a failure read from Google's error body.
func (a youtubeAPI) get(ctx context.Context, method string, q url.Values, out any,
	cause func(reason string) *SourceError,
) error {
	return callJSON(ctx, a.client, a.r, call{
		host: youtubeAPIHost, address: a.base + "/" + method + "?" + q.Encode(), userAgent: pageUserAgent,
		header: http.Header{"X-Goog-Api-Key": {a.key}},
		failureBody: func(status int, header http.Header, body []byte, now time.Time) *SourceError {
			return youtubeAPIFailure(status, header, body, now, a.key, cause)
		},
	}, out)
}

// search is search.list: videos only, by relevance, in the window. Relevance and not harken's order=date: Google's
// reference warns that another order with publishedAfter or publishedBefore may give a smaller or incomplete set
// (search/list, read 2026-11-29). As many as the yt-dlp backend reads (youtubeVideos, last30days' default depth): a
// call costs 1 whatever maxResults asks.
func (a youtubeAPI) search(ctx context.Context, query string) ([]apiVideo, error) {
	q := url.Values{
		"part": {"snippet"}, "type": {"video"}, "q": {query}, "maxResults": {strconv.Itoa(youtubeVideos)},
		"order": {"relevance"},
	}

	if !a.r.From.IsZero() {
		q.Set("publishedAfter", a.r.From.UTC().Truncate(24*time.Hour).Format(time.RFC3339))
	}

	if !a.r.To.IsZero() {
		// The window's last UTC day whole (inDays): publishedBefore is "before or at" its time.
		q.Set("publishedBefore", a.r.To.UTC().Truncate(24*time.Hour).Add(24*time.Hour-time.Second).Format(time.RFC3339))
	}

	var page struct {
		Items []struct {
			ID struct {
				VideoID string `json:"videoId"`
			} `json:"id"`
			Snippet apiSnippet `json:"snippet"`
		} `json:"items"`
	}

	if err := a.get(ctx, "search", q, &page, nil); err != nil {
		return nil, err
	}

	var out []apiVideo

	seen := map[string]bool{}

	for _, it := range page.Items {
		id := it.ID.VideoID
		if !ytVideoID.MatchString(id) || seen[id] {
			continue
		}

		seen[id] = true

		// The search's snippet is HTML-escaped (harken strips its HTML, sources/youtube.py:65-67).
		v := Item{
			NativeID: id, URL: "https://www.youtube.com/watch?v=" + id, Title: html.UnescapeString(it.Snippet.Title),
			Text: html.UnescapeString(it.Snippet.Description), Author: html.UnescapeString(it.Snippet.ChannelTitle),
			Engagement: map[string]float64{}, Evidence: EvidenceSearchCard,
		}

		if t, err := time.Parse(time.RFC3339, it.Snippet.PublishedAt); err == nil {
			v.PublishedAt = &t
		}

		out = append(out, apiVideo{item: v, channel: it.Snippet.ChannelID})
	}

	return out, nil
}

type apiSnippet struct {
	PublishedAt  string `json:"publishedAt"`
	ChannelID    string `json:"channelId"`
	ChannelTitle string `json:"channelTitle"`
	Title        string `json:"title"`
	Description  string `json:"description"`
}

// details is videos.list of every video found in one call (1 unit): its statistics and its whole description, which
// the search's snippet cuts.
func (a youtubeAPI) details(ctx context.Context, videos []apiVideo) error {
	ids := make([]string, 0, len(videos))
	for _, v := range videos {
		ids = append(ids, v.item.NativeID)
	}

	var page struct {
		Items []struct {
			ID         string     `json:"id"`
			Snippet    apiSnippet `json:"snippet"`
			Statistics struct {
				Views    string `json:"viewCount"`
				Likes    string `json:"likeCount"`
				Comments string `json:"commentCount"`
			} `json:"statistics"`
		} `json:"items"`
	}

	// No maxResults: Google's videos.list does not support it with id (videos/list reference, read 2026-11-29; review
	// round 1 of PR #1385); the ids, at most youtubeVideos, are under its 50.
	q := url.Values{"part": {"snippet,statistics"}, "id": {strings.Join(ids, ",")}}
	if err := a.get(ctx, "videos", q, &page, nil); err != nil {
		return err
	}

	for _, d := range page.Items {
		i := slices.IndexFunc(videos, func(v apiVideo) bool { return v.item.NativeID == d.ID })
		if i < 0 {
			continue
		}

		v := &videos[i].item
		v.Title = cmp.Or(d.Snippet.Title, v.Title)
		v.Text = cmp.Or(d.Snippet.Description, v.Text)
		// The video's own details were read: no longer the search's card (issue #1610).
		v.Evidence = EvidenceDirectPost

		for name, n := range map[string]string{
			"views": d.Statistics.Views, "likes": d.Statistics.Likes, "comments": d.Statistics.Comments,
		} {
			if f, err := strconv.ParseFloat(n, 64); err == nil {
				v.Engagement[name] = f
			}
		}
	}

	return nil
}

// comments is commentThreads.list of a video (1 unit): its top-level comments by relevance, as plain text (obsei
// sources/youtube.py:58-66 asks plainText; relevance is yt-dlp's comment_sort=top, youtube.go), the channel's own
// left out, youtubeComments of them. A video whose comments are off, or that is gone, has none: not a failure
// (owner, 2026-11-29; commentThreads/list's commentsDisabled and videoNotFound).
func (a youtubeAPI) comments(ctx context.Context, v Item, channel string) ([]Item, error) {
	var page struct {
		Items []struct {
			Snippet struct {
				TopLevelComment struct {
					ID      string `json:"id"`
					Snippet struct {
						TextOriginal    string  `json:"textOriginal"`
						TextDisplay     string  `json:"textDisplay"`
						AuthorName      string  `json:"authorDisplayName"`
						LikeCount       float64 `json:"likeCount"`
						PublishedAt     string  `json:"publishedAt"`
						AuthorChannelID struct {
							Value string `json:"value"`
						} `json:"authorChannelId"`
					} `json:"snippet"`
				} `json:"topLevelComment"`
			} `json:"snippet"`
		} `json:"items"`
	}

	q := url.Values{
		"part": {"snippet"}, "videoId": {v.NativeID}, "order": {"relevance"}, "textFormat": {"plainText"},
		"maxResults": {strconv.Itoa(youtubeComments + 2)},
	}

	err := a.get(ctx, "commentThreads", q, &page, func(reason string) *SourceError {
		if reason == "commentsDisabled" || reason == "videoNotFound" {
			return errNoComments
		}

		return nil
	})

	switch {
	case errors.Is(err, errNoComments):
		return nil, nil
	case err != nil:
		return nil, err
	}

	var out []Item

	for _, t := range page.Items {
		c := t.Snippet.TopLevelComment
		text := cmp.Or(c.Snippet.TextOriginal, c.Snippet.TextDisplay)

		if c.ID == "" || strings.TrimSpace(text) == "" || channel != "" && c.Snippet.AuthorChannelID.Value == channel {
			continue
		}

		it := Item{
			NativeID: c.ID, URL: v.URL + "&lc=" + c.ID, Author: c.Snippet.AuthorName, Text: text, Parent: v.NativeID,
			Container: v.Title, Engagement: map[string]float64{"likes": c.Snippet.LikeCount},
			Evidence: EvidenceDirectPost,
		}

		if at, err := time.Parse(time.RFC3339, c.Snippet.PublishedAt); err == nil {
			it.PublishedAt = &at
		}

		out = append(out, it)

		if len(out) == youtubeComments {
			break
		}
	}

	return out, nil
}

// errNoComments is a video without comments to read: they are off, or the video is gone.
var errNoComments = Fail(CodeNotFound, "the video has no comments to read")

// youtubeAPIFailure reads a Data API failure from Google's error body (error.errors[].reason, the errors reference
// read 2026-11-29): quotaExceeded is a spent daily quota, limit_reached until the next midnight Pacific Time;
// rateLimitExceeded and a 429 a rate limit; a key that is not valid, expired or not allowed this API a refusal of
// the key, which only a new key fixes; the rest as its status (HTTPFailure). cause, when it gives a failure, is the
// method's own reading of a reason. Google's reason and message are kept with the key cut out, should they name it.
func youtubeAPIFailure(status int, header http.Header, body []byte, now time.Time, key string,
	cause func(reason string) *SourceError,
) *SourceError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}

	_ = json.Unmarshal(body, &e)

	var reasons []string
	for _, r := range e.Error.Errors {
		reasons = append(reasons, r.Reason)
	}

	for _, d := range e.Error.Details {
		reasons = append(reasons, d.Reason)
	}

	reason := ""
	if len(reasons) > 0 {
		reason = reasons[0]
	}

	if cause != nil {
		for _, r := range reasons {
			if f := cause(r); f != nil {
				return f
			}
		}
	}

	message := oneLine(e.Error.Message)

	detail := "HTTP " + strconv.Itoa(status)
	if reason != "" {
		detail += " " + reason
	}

	if message != "" {
		detail += ": " + message
	}

	// The key is cut out of everything Google answered, its reason as its message (review round 2 of PR #1385).
	if key != "" {
		detail = strings.ReplaceAll(detail, key, "…")
	}

	has := func(names ...string) bool {
		return slices.ContainsFunc(reasons, func(r string) bool { return slices.Contains(names, r) })
	}

	switch {
	case has("quotaExceeded", "dailyLimitExceeded"):
		return &SourceError{
			Code: CodeLimitReached, Until: pacificMidnight(now),
			Detail: "the YouTube Data API's daily quota is spent (" + detail + "); it resets at midnight Pacific Time",
		}
	case has("rateLimitExceeded", "userRateLimitExceeded", "RATE_LIMIT_EXCEEDED") ||
		status == http.StatusTooManyRequests:
		f := HTTPFailure(http.StatusTooManyRequests, header, now)
		f.Detail = detail

		return f
	case has("keyInvalid", "keyExpired", "API_KEY_INVALID", "API_KEY_EXPIRED", "API_KEY_SERVICE_BLOCKED",
		"API_KEY_HTTP_REFERRER_BLOCKED", "API_KEY_IP_ADDRESS_BLOCKED", "accessNotConfigured", "SERVICE_DISABLED",
		"ipRefererBlocked"):
		return Fail(CodeRefused, "the YouTube Data API refused the key (%s): replace it on the Social listening page",
			detail)
	default:
		f := HTTPFailure(status, header, now)
		f.Detail = detail

		return f
	}
}

// pacificMidnight is the next midnight Pacific Time after now, when the Data API's daily quotas reset.
func pacificMidnight(now time.Time) time.Time {
	zone, err := time.LoadLocation(pacificZone)
	if err != nil {
		zone = time.FixedZone("PST", -8*60*60)
	}

	y, m, d := now.In(zone).Date()

	return time.Date(y, m, d+1, 0, 0, 0, 0, zone)
}
