package inbox

import (
	"bytes"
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

type larkChatItem struct {
	ChatID        string `json:"chat_id"`
	Name          string `json:"name"`
	ChatMode      string `json:"chat_mode"`
	P2PTargetType string `json:"p2p_target_type"`
}

func larkBotChat(ch larkChatItem) bool {
	return ch.ChatMode == "bot" || (ch.ChatMode == "p2p" && (ch.P2PTargetType == "app" || ch.P2PTargetType == "bot"))
}

type larkMsgItem struct {
	MessageID  string `json:"message_id"`
	RootID     string `json:"root_id"`
	ThreadID   string `json:"thread_id"`
	CreateTime string `json:"create_time"`
	MsgType    string `json:"msg_type"`
	Deleted    bool   `json:"deleted"`
	Sender     struct {
		ID         string `json:"id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Body struct {
		Content string `json:"content"`
	} `json:"body"`
	Mentions []struct {
		ID string `json:"id"`
	} `json:"mentions"`
}

func (c *TriageCheck) larkRequest(ctx context.Context, token, method, path string, body any, dst any) error {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}

		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.cfg.LarkURL, "/")+path, bodyReader)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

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

	var envelope struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("decoding Lark response: %w", err)
	}

	if envelope.Code != 0 {
		return fmt.Errorf("HTTP %d (Lark code %d: %s)", resp.StatusCode, envelope.Code, envelope.Msg)
	}

	if dst != nil && len(envelope.Data) > 0 {
		if err := json.Unmarshal(envelope.Data, dst); err != nil {
			return fmt.Errorf("decoding Lark data: %w", err)
		}
	}

	return nil
}

func (c *TriageCheck) readLark(ctx context.Context, src TriageSource, st inboxstore.TriageSourceState,
	now time.Time, filters *triageFilters,
) ([]inboxstore.TriageCarriedConversation, inboxstore.TriageSourceState, []string, error) {
	if c.cfg.LarkToken == nil {
		return nil, st, nil, errors.New("lark token reader is not configured")
	}

	token, err := c.cfg.LarkToken(ctx, src.Label)
	if err != nil {
		return nil, st, nil, err
	}

	var userInfo struct {
		OpenID string `json:"open_id"`
	}
	if err := c.larkRequest(ctx, token, http.MethodGet, "/open-apis/authen/v1/user_info", nil, &userInfo); err != nil {
		return nil, st, nil, fmt.Errorf("%s could not be read: %w", src.Account, err)
	}

	me := userInfo.OpenID

	type larkSpan struct {
		inboxstore.TriageSpanGap
		fresh bool
	}

	spans := make([]larkSpan, 0, 1+len(st.Gaps))
	spans = append(spans, larkSpan{
		TriageSpanGap: inboxstore.TriageSpanGap{After: st.Mark, Before: now.Format(time.RFC3339Nano)},
		fresh:         true,
	})
	for _, g := range st.Gaps {
		spans = append(spans, larkSpan{TriageSpanGap: g})
	}

	type larkEntry struct {
		where  string
		chat   string
		name   string
		bot    bool
		count  int
		mine   int
		from   []string
		fromS  map[string]bool
		latest int64
		rank   int
	}

	out := map[string]*larkEntry{}
	var outOrder []string
	var gaps []inboxstore.TriageSpanGap
	problems := map[string]bool{}
	var problemOrder []string
	addProblem := func(p string) {
		if !problems[p] {
			problems[p] = true
			problemOrder = append(problemOrder, p)
		}
	}

	chatsRead := 0
	messagesRead := 0
	capped := func() bool {
		return chatsRead >= filters.settings.LarkChats || messagesRead >= filters.settings.LarkMessages
	}

	for _, span := range spans {
		done := make(map[string]bool, len(span.Done))
		for _, id := range span.Done {
			done[id] = true
		}

		threads := map[string]string{}
		var threadOrder []string
		addThread := func(tid, cid string) {
			if _, ok := threads[tid]; !ok {
				threads[tid] = cid
				threadOrder = append(threadOrder, tid)
			}
		}

		for _, pair := range span.Threads {
			addThread(pair[0], pair[1])
		}

		keep := func(part *inboxstore.TriageLarkPart) {
			var left [][2]string
			for _, tid := range threadOrder {
				if !done[tid] {
					left = append(left, [2]string{tid, threads[tid]})
				}
			}

			doneList := make([]string, 0, len(done))
			for id := range done {
				doneList = append(doneList, id)
			}

			slices.Sort(doneList)

			gaps = append(gaps, inboxstore.TriageSpanGap{
				After:   span.After,
				Before:  span.Before,
				Done:    doneList,
				Part:    part,
				Threads: left,
			})
		}

		if capped() {
			keep(span.Part)

			continue
		}

		chats, err := c.larkListChats(ctx, token)
		if err != nil {
			return nil, st, nil, fmt.Errorf("%s could not be read: %w", src.Account, err)
		}

		chatMap := make(map[string]larkChatItem, len(chats))
		for _, ch := range chats {
			chatMap[ch.ChatID] = ch
		}

		chatOf := func(id string) larkChatItem {
			if ch, ok := chatMap[id]; ok {
				return ch
			}

			return larkChatItem{ChatID: id}
		}

		skipChat := func(ch larkChatItem) bool {
			return filters.isSkipped(src.Account, ch.ChatID, ch.Name, larkBotChat(ch))
		}

		afterT, err := parseTimeISO(span.After)
		if err != nil {
			return nil, st, nil, err
		}

		beforeT, err := parseTimeISO(span.Before)
		if err != nil {
			return nil, st, nil, err
		}

		sinceMs := afterT.UnixMilli()
		beforeMs := beforeT.UnixMilli()

		var part *inboxstore.TriageLarkPart

		readIn := func(ch larkChatItem, threadID string) (int, error) {
			id := ch.ChatID
			if threadID != "" {
				id = threadID
			}

			bot := larkBotChat(ch)
			until := beforeMs
			seen := map[string]bool{}
			if span.Part != nil && span.Part.Chat == id {
				until = span.Part.Before
				for _, mid := range span.Part.Seen {
					seen[mid] = true
				}
			}

			var basePath string
			if threadID != "" {
				basePath = fmt.Sprintf("/open-apis/im/v1/messages?container_id_type=thread&container_id=%s"+
					"&page_size=50&sort_type=ByCreateTimeDesc", url.QueryEscape(threadID))
			} else {
				basePath = fmt.Sprintf("/open-apis/im/v1/messages?container_id_type=chat&container_id=%s"+
					"&start_time=%d&end_time=%d&page_size=50&sort_type=ByCreateTimeDesc",
					url.QueryEscape(ch.ChatID), sinceMs/1000, int64(math.Ceil(float64(until)/1000)))
			}

			inSpan := 0
			oldest := until
			atOldest := make([]string, 0, len(seen))
			for mid := range seen {
				atOldest = append(atOldest, mid)
			}

			pageToken := ""
			for {
				path := basePath
				if pageToken != "" {
					path += "&page_token=" + url.QueryEscape(pageToken)
				}

				var data struct {
					Items     []larkMsgItem `json:"items"`
					HasMore   bool          `json:"has_more"`
					PageToken string        `json:"page_token"`
				}
				if err := c.larkRequest(ctx, token, http.MethodGet, path, nil, &data); err != nil {
					return 0, fmt.Errorf("%s could not be read: %w", src.Account, err)
				}

				messagesRead += len(data.Items)
				older := false

				for _, m := range data.Items {
					at, _ := strconv.ParseInt(m.CreateTime, 10, 64)
					if at <= sinceMs {
						older = true

						continue
					}

					if at > until || (at == until && seen[m.MessageID]) {
						continue
					}

					if at < oldest {
						oldest = at
						atOldest = atOldest[:0]
					}

					atOldest = append(atOldest, m.MessageID)
					inSpan++

					if threadID != "" && m.RootID == "" {
						continue
					}

					if threadID == "" && m.ThreadID != "" {
						addThread(m.ThreadID, ch.ChatID)
					}

					if m.Deleted || (filters.settings.DropLarkApps && !bot && m.Sender.SenderType == "app") {
						continue
					}

					entry := out[id]
					if entry == nil {
						name := ch.Name
						if name == "" {
							name = ch.ChatID
						}

						threadSuffix := ""
						if threadID != "" {
							threadSuffix = " thread " + threadID
						}

						rank := RankGroup
						if ch.ChatMode == "p2p" {
							rank = RankDirect
						}

						entry = &larkEntry{
							where: fmt.Sprintf(`%s chat "%s"%s (id %s)`, src.Account, name, threadSuffix, ch.ChatID),
							chat:  ch.ChatID,
							name:  name,
							bot:   bot,
							fromS: map[string]bool{},
							rank:  rank,
						}
						out[id] = entry
						outOrder = append(outOrder, id)
					}

					if m.Sender.ID == me {
						entry.mine++
					} else {
						entry.count++
						mentioned := false
						for _, x := range m.Mentions {
							if x.ID == me {
								mentioned = true

								break
							}
						}

						if mentioned || filters.isNamed(m.Body.Content) {
							entry.rank = RankDirect
						}

						if m.Sender.ID != "" && !entry.fromS[m.Sender.ID] {
							entry.fromS[m.Sender.ID] = true
							entry.from = append(entry.from, m.Sender.ID)
						}
					}

					if at > entry.latest {
						entry.latest = at
					}
				}

				if !data.HasMore || (threadID != "" && older) {
					break
				}

				if messagesRead >= filters.settings.LarkMessages {
					part = &inboxstore.TriageLarkPart{Chat: id, Before: oldest, Seen: slices.Clone(atOldest)}

					break
				}

				pageToken = data.PageToken
			}

			return inSpan, nil
		}

		type searchHit struct {
			ChatID   string `json:"chat_id"`
			ThreadID string `json:"thread_id"`
		}

		search := func(what string, filter map[string]any) []searchHit {
			startSec := time.Unix(sinceMs/1000, 0).UTC().Format(time.RFC3339)
			endSec := time.Unix(int64(math.Ceil(float64(beforeMs)/1000)), 0).UTC().Format(time.RFC3339)

			fmap := make(map[string]any, len(filter)+1)
			for k, v := range filter {
				fmap[k] = v
			}

			fmap["time_range"] = map[string]string{"start_time": startSec, "end_time": endSec}
			reqBody := map[string]any{"query": "", "filter": fmap}

			var hits []searchHit
			pageToken := ""

			for page := 0; ; page++ {
				if page >= filters.settings.LarkSearchPages {
					addProblem(fmt.Sprintf("more than %d pages of %s; the rest are not searched",
						filters.settings.LarkSearchPages, what))

					break
				}

				path := "/open-apis/im/v1/messages/search?page_size=30"
				if pageToken != "" {
					path += "&page_token=" + url.QueryEscape(pageToken)
				}

				var data struct {
					Items []struct {
						MetaData searchHit `json:"meta_data"`
					} `json:"items"`
					HasMore   bool   `json:"has_more"`
					PageToken string `json:"page_token"`
				}

				if err := c.larkRequest(ctx, token, http.MethodPost, path, reqBody, &data); err != nil {
					addProblem(fmt.Sprintf("the search of %s failed (%v); its threads may be missed", what, err))

					break
				}

				for _, item := range data.Items {
					hits = append(hits, item.MetaData)
				}

				if !data.HasMore || data.PageToken == "" {
					break
				}

				pageToken = data.PageToken
			}

			return hits
		}

		stopped := false
		idle := 0

		for _, ch := range chats {
			if done[ch.ChatID] || skipChat(ch) {
				continue
			}

			if span.fresh && idle >= filters.settings.LarkIdleStop {
				break
			}

			if capped() {
				stopped = true

				break
			}

			chatsRead++
			inSpan, err := readIn(ch, "")
			if err != nil {
				return nil, st, nil, err
			}

			if part != nil {
				stopped = true

				break
			}

			done[ch.ChatID] = true
			if inSpan > 0 {
				idle = 0
			} else {
				idle++
			}
		}

		if !stopped {
			tagged := search("the messages that tag the owner", map[string]any{"is_at_me": true})
			spanFilter := map[string]any{}
			if filters.settings.DropLarkApps {
				spanFilter["exclude_from_types"] = []string{"bot"}
			}

			foundHits := search("the span's messages", spanFilter)

			// Order: tagged threads first, then roots' threads, then remaining search hits.
			newThreads := map[string]string{}
			var newOrder []string
			putThread := func(tid, cid string) {
				if tid == "" {
					return
				}

				if _, ok := newThreads[tid]; !ok {
					newThreads[tid] = cid
					newOrder = append(newOrder, tid)
				}
			}

			for _, h := range tagged {
				putThread(h.ThreadID, h.ChatID)
			}

			for _, tid := range threadOrder {
				putThread(tid, threads[tid])
			}

			for _, h := range foundHits {
				putThread(h.ThreadID, h.ChatID)
			}

			threads = newThreads
			threadOrder = newOrder

			for _, h := range tagged {
				if h.ThreadID != "" || h.ChatID == "" || done[h.ChatID] {
					continue
				}

				ch := chatOf(h.ChatID)
				if skipChat(ch) {
					continue
				}

				if capped() {
					stopped = true

					break
				}

				chatsRead++
				if _, err := readIn(ch, ""); err != nil {
					return nil, st, nil, err
				}

				if part != nil {
					stopped = true

					break
				}

				done[ch.ChatID] = true
			}
		}

		if !stopped {
			for _, tid := range threadOrder {
				ch := chatOf(threads[tid])
				if done[tid] || skipChat(ch) {
					continue
				}

				if capped() {
					stopped = true

					break
				}

				if _, err := readIn(ch, tid); err != nil {
					return nil, st, nil, err
				}

				if part != nil {
					stopped = true

					break
				}

				done[tid] = true
			}
		}

		if stopped {
			keepPart := part
			if keepPart == nil && span.Part != nil && !done[span.Part.Chat] {
				keepPart = span.Part
			}

			keep(keepPart)
		}
	}

	if len(gaps) > 0 {
		addProblem(fmt.Sprintf("more than %d chats or %d messages; the rest are read next time",
			filters.settings.LarkChats, filters.settings.LarkMessages))
	}

	res := make([]inboxstore.TriageCarriedConversation, 0, len(outOrder))
	for _, id := range outOrder {
		e := out[id]
		res = append(res, inboxstore.TriageCarriedConversation{
			Where:   e.where,
			Account: src.Account,
			Chat:    e.chat,
			Name:    e.name,
			Bot:     e.bot,
			Count:   e.count,
			Mine:    e.mine,
			From:    e.from,
			Latest:  time.UnixMilli(e.latest).UTC().Format(time.RFC3339Nano),
			Rank:    rankOf(e.count, e.rank),
		})
	}

	return res, inboxstore.TriageSourceState{Mark: now.Format(time.RFC3339Nano), Gaps: gaps}, problemOrder, nil
}

func (c *TriageCheck) larkListChats(ctx context.Context, token string) ([]larkChatItem, error) {
	var all []larkChatItem
	pageToken := ""

	for {
		path := "/open-apis/im/v1/chats?types=p2p,group&sort_type=ByActiveTimeDesc&page_size=100"
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}

		var data struct {
			Items     []larkChatItem `json:"items"`
			HasMore   bool           `json:"has_more"`
			PageToken string         `json:"page_token"`
		}
		if err := c.larkRequest(ctx, token, http.MethodGet, path, nil, &data); err != nil {
			return nil, err
		}

		all = append(all, data.Items...)
		if !data.HasMore || data.PageToken == "" {
			return all, nil
		}

		pageToken = data.PageToken
	}
}
