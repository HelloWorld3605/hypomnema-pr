package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
)

type gmailMessage struct {
	ID           string   `json:"id"`
	ThreadID     string   `json:"threadId"`
	LabelIDs     []string `json:"labelIds"`
	Snippet      string   `json:"snippet"`
	InternalDate string   `json:"internalDate"`
	Payload      struct {
		Headers []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
	} `json:"payload"`
}

func gmailHeader(m gmailMessage, name string) string {
	for _, h := range m.Payload.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}

	return ""
}

func (c *TriageCheck) gmailGet(ctx context.Context, token, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.cfg.GmailURL, "/")+path, nil)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decoding Gmail response: %w", err)
		}
	}

	return nil
}

func (c *TriageCheck) readGmail(ctx context.Context, src TriageSource, st inboxstore.TriageSourceState,
	now time.Time, filters *triageFilters,
) ([]inboxstore.TriageCarriedConversation, inboxstore.TriageSourceState, []string, error) {
	if c.cfg.GoogleToken == nil {
		return nil, st, nil, errors.New("google token reader is not configured")
	}

	token, err := c.cfg.GoogleToken(ctx, src.Label)
	if err != nil {
		return nil, st, nil, err
	}

	spans := make([]inboxstore.TriageSpanGap, 0, 1+len(st.Gaps))
	spans = append(spans, inboxstore.TriageSpanGap{
		After:  st.Mark,
		Before: now.Add(time.Second).Format(time.RFC3339Nano),
	})
	spans = append(spans, st.Gaps...)

	type threadAgg struct {
		subject string
		count   int
		mine    int
		from    []string
		fromS   map[string]bool
		latest  int64
	}

	threads := map[string]*threadAgg{}
	var threadOrder []string
	var gaps []inboxstore.TriageSpanGap
	read := 0

	var headerParams strings.Builder
	for _, h := range filters.settings.ListHeaders {
		headerParams.WriteString("&metadataHeaders=")
		headerParams.WriteString(url.QueryEscape(h))
	}

	for _, span := range spans {
		if read >= filters.settings.PerSource {
			gaps = append(gaps, span)

			continue
		}

		afterT, err := parseTimeISO(span.After)
		if err != nil {
			return nil, st, nil, err
		}

		beforeT, err := parseTimeISO(span.Before)
		if err != nil {
			return nil, st, nil, err
		}

		q := fmt.Sprintf("after:%d before:%d %s",
			afterT.Unix(), int64(math.Ceil(float64(beforeT.UnixMilli())/1000)), filters.settings.GmailQuery)

		var ids []string
		pageToken := ""

		for {
			path := "/gmail/v1/users/me/messages?maxResults=100&q=" + url.QueryEscape(q)
			if pageToken != "" {
				path += "&pageToken=" + url.QueryEscape(pageToken)
			}

			var page struct {
				Messages []struct {
					ID string `json:"id"`
				} `json:"messages"`
				NextPageToken string `json:"nextPageToken"`
			}
			if err := c.gmailGet(ctx, token, path, &page); err != nil {
				return nil, st, nil, fmt.Errorf("%s could not be read: %w", src.Account, err)
			}

			for _, m := range page.Messages {
				ids = append(ids, m.ID)
			}

			if page.NextPageToken == "" {
				break
			}

			pageToken = page.NextPageToken
		}

		idSet := make(map[string]bool, len(ids))
		for _, id := range ids {
			idSet[id] = true
		}

		seen := map[string]bool{}
		for _, id := range span.Seen {
			if idSet[id] {
				seen[id] = true
			}
		}

		for i, id := range ids {
			if i < span.Skip || seen[id] {
				continue
			}

			if read >= filters.settings.PerSource {
				gapSeen := make([]string, 0, len(seen)+span.Skip)
				for sID := range seen {
					gapSeen = append(gapSeen, sID)
				}

				for j := 0; j < span.Skip && j < len(ids); j++ {
					if !seen[ids[j]] {
						gapSeen = append(gapSeen, ids[j])
					}
				}

				slices.Sort(gapSeen)
				gaps = append(gaps, inboxstore.TriageSpanGap{
					After:  span.After,
					Before: span.Before,
					Seen:   gapSeen,
				})

				break
			}

			read++
			seen[id] = true

			path := fmt.Sprintf("/gmail/v1/users/me/messages/%s?format=metadata&metadataHeaders=From&metadataHeaders=Subject%s",
				url.PathEscape(id), headerParams.String())

			var m gmailMessage
			if err := c.gmailGet(ctx, token, path, &m); err != nil {
				return nil, st, nil, fmt.Errorf("%s could not be read: %w", src.Account, err)
			}

			from := gmailHeader(m, "From")
			sent := slices.Contains(m.LabelIDs, "SENT")
			if slices.Contains(m.LabelIDs, "DRAFT") || (!sent && filters.isNoReply(from)) {
				continue
			}

			isList := false
			for _, h := range filters.settings.ListHeaders {
				if gmailHeader(m, h) != "" {
					isList = true

					break
				}
			}

			if isList {
				continue
			}

			t := threads[m.ThreadID]
			if t == nil {
				t = &threadAgg{subject: gmailHeader(m, "Subject"), fromS: map[string]bool{}}
				threads[m.ThreadID] = t
				threadOrder = append(threadOrder, m.ThreadID)
			}

			if sent {
				t.mine++
			} else {
				t.count++
				if from != "" && !t.fromS[from] {
					t.fromS[from] = true
					t.from = append(t.from, from)
				}
			}

			if ms, err := strconv.ParseInt(m.InternalDate, 10, 64); err == nil && ms > t.latest {
				t.latest = ms
			}
		}
	}

	out := make([]inboxstore.TriageCarriedConversation, 0, len(threadOrder))
	for _, tid := range threadOrder {
		t := threads[tid]
		out = append(out, inboxstore.TriageCarriedConversation{
			Where:  fmt.Sprintf(`%s mail thread "%s" (thread %s)`, src.Account, t.subject, tid),
			Kind:   "mail",
			Count:  t.count,
			Mine:   t.mine,
			From:   t.from,
			Latest: time.UnixMilli(t.latest).UTC().Format(time.RFC3339Nano),
			Rank:   RankMail,
		})
	}

	var probs []string
	if len(gaps) > 0 {
		probs = append(probs, fmt.Sprintf("more than %d new mails; the rest are read next time",
			filters.settings.PerSource))
	}

	return out, inboxstore.TriageSourceState{Mark: now.Format(time.RFC3339Nano), Gaps: gaps}, probs, nil
}
