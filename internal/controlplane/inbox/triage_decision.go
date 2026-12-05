package inbox

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
)

const (
	triageDecisionQuestion       = "triage"
	triageDecisionTimeout        = 4 * time.Second
	triageDecisionMinProbability = 0.6
	triageDecisionBatch          = 20
	triageDecisionAtOnce         = 4
	triageDecisionRead           = 50
	triageDecisionLineMax        = 500
	triageDecisionBudget         = 6000
	triageDecisionNameMax        = 80
)

const triageDecisionInstructions = "Does the owner need to see `conversation` today? `messages` are its latest " +
	"messages, the oldest first; his own are from `owner`, and `tags_owner` marks one that tags him."

var triageDecisionOptions = map[string]string{
	"reply": "It waits on a reply or work from the owner: a direct question or request to him from someone real.",
	"important": "He must not miss it, though no reply is needed: work he accepted or promised, a deadline, money " +
		"owed or due, a change to his plans, or someone he works with.",
	"done": "It finishes something he was asked or promised: his answer, or work he or someone else delivered.",
	"skip": "It can wait: thanks, greetings and acknowledgements, notifications, ads and automated messages, and " +
		"talk between others that asks nothing of him.",
}

// TriageDecisionConversation is one conversation handed to the decision model (POST /v1/systemone).
type TriageDecisionConversation struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	Direct bool   `json:"direct"`
}

// TriageDecisionMessage is one clipped message in a triage decision request.
type TriageDecisionMessage struct {
	From      string `json:"from"`
	Text      string `json:"text"`
	TagsOwner bool   `json:"tags_owner,omitempty"`
}

// TriageDecisionState is the state block of a triage decision request.
type TriageDecisionState struct {
	Conversation TriageDecisionConversation `json:"conversation"`
	Messages     []TriageDecisionMessage    `json:"messages"`
}

// TriageDecisionQuestion is one choice question in a triage decision request.
type TriageDecisionQuestion struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

// TriageDecisionRequest is the JSON body sent to POST /v1/systemone for one conversation.
type TriageDecisionRequest struct {
	State     TriageDecisionState               `json:"state"`
	Questions map[string]TriageDecisionQuestion `json:"questions"`
}

// TriageChoice is a validated decision model answer for the triage question.
type TriageChoice struct {
	Choice string
	P      float64
}

var spaceRunRE = regexp.MustCompile(`\s+`)

func clipDecision(value string, maxRunes int) string {
	flat := strings.TrimSpace(spaceRunRE.ReplaceAllString(value, " "))
	if utf8.RuneCountInString(flat) <= maxRunes {
		return flat
	}

	runes := []rune(flat)

	return string(runes[:maxRunes-1]) + "…"
}

// BuildTriageDecisionRequest builds the POST /v1/systemone request body for one conversation, keeping the newest
// messages within the character budget (OpenMausBot room-routing.ts recentWithinBudget).
func BuildTriageDecisionRequest(conv TriageDecisionConversation, msgs []TriageDecisionMessage) TriageDecisionRequest {
	kept := make([]TriageDecisionMessage, 0, len(msgs))
	used := 0

	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		text := clipDecision(m.Text, triageDecisionLineMax)
		if text == "" {
			continue
		}

		from := clipDecision(m.From, triageDecisionNameMax)
		n := utf8.RuneCountInString(text) + utf8.RuneCountInString(from)
		if used+n > triageDecisionBudget {
			break
		}

		used += n
		kept = append(kept, TriageDecisionMessage{From: from, Text: text, TagsOwner: m.TagsOwner})
	}

	slices.Reverse(kept)

	return TriageDecisionRequest{
		State: TriageDecisionState{
			Conversation: TriageDecisionConversation{
				Source: conv.Source,
				Name:   clipDecision(conv.Name, triageDecisionNameMax),
				Direct: conv.Direct,
			},
			Messages: kept,
		},
		Questions: map[string]TriageDecisionQuestion{
			triageDecisionQuestion: {
				Type:         "choice",
				Instructions: triageDecisionInstructions,
				Criteria:     triageDecisionOptions,
			},
		},
	}
}

// ReadTriageChoice validates a System One decision response (OpenMausBot jev.ts parseChoice).
func ReadTriageChoice(raw []byte) (TriageChoice, bool) {
	var resp struct {
		Answers map[string]struct {
			Choice        string             `json:"choice"`
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return TriageChoice{}, false
	}

	a, ok := resp.Answers[triageDecisionQuestion]
	if !ok {
		return TriageChoice{}, false
	}

	if _, valid := triageDecisionOptions[a.Choice]; !valid || len(a.Probabilities) == 0 {
		return TriageChoice{}, false
	}

	sum := 0.0
	for k, v := range a.Probabilities {
		if _, valid := triageDecisionOptions[k]; !valid || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			return TriageChoice{}, false
		}

		sum += v
	}

	if math.Abs(sum-1) > 0.1 {
		return TriageChoice{}, false
	}

	p, ok := a.Probabilities[a.Choice]
	if !ok {
		return TriageChoice{}, false
	}

	for k, v := range a.Probabilities {
		if k != a.Choice && v > p+1e-9 {
			return TriageChoice{}, false
		}
	}

	return TriageChoice{Choice: a.Choice, P: p}, true
}

func larkMsgText(m larkMsgItem) string {
	var content map[string]any
	_ = json.Unmarshal([]byte(m.Body.Content), &content)

	if m.MsgType == "" || m.MsgType == "text" {
		if s, ok := content["text"].(string); ok {
			return s
		}

		return ""
	}

	if m.MsgType == "post" {
		var parts []string
		if title, ok := content["title"].(string); ok && title != "" {
			parts = append(parts, title)
		}

		if rows, ok := content["content"].([]any); ok {
			for _, row := range rows {
				if runs, ok := row.([]any); ok {
					for _, run := range runs {
						if obj, ok := run.(map[string]any); ok {
							if t, ok := obj["text"].(string); ok && t != "" {
								parts = append(parts, t)
							}
						}
					}
				}
			}
		}

		return strings.Join(parts, " ")
	}

	return "[" + m.MsgType + "]"
}

var (
	mailThreadExtractRE = regexp.MustCompile(` \(thread ([^\s()]+)\)$`)
	larkThreadExtractRE = regexp.MustCompile(`" thread ([^\s()]+) \(id [^\s()]+\)$`)
)

func (c *TriageCheck) conversationOf(ctx context.Context, f inboxstore.TriageCarriedConversation,
	filters *triageFilters,
) (TriageDecisionConversation, []TriageDecisionMessage, bool, error) {
	direct := f.Rank == RankDirect

	if f.Kind == "mail" {
		if c.cfg.GoogleToken == nil {
			return TriageDecisionConversation{}, nil, false, nil
		}

		account, _, _ := strings.Cut(f.Where, " ")
		_, label, _ := strings.Cut(account, ":")
		m := mailThreadExtractRE.FindStringSubmatch(f.Where)
		if m == nil {
			return TriageDecisionConversation{}, nil, false, nil
		}

		token, err := c.cfg.GoogleToken(ctx, label)
		if err != nil {
			return TriageDecisionConversation{}, nil, false, err
		}

		var thread struct {
			Messages []gmailMessage `json:"messages"`
		}
		path := fmt.Sprintf("/gmail/v1/users/me/threads/%s?format=metadata&metadataHeaders=From&metadataHeaders=Subject",
			url.PathEscape(m[1]))
		if err := c.gmailGet(ctx, token, path, &thread); err != nil {
			return TriageDecisionConversation{}, nil, false, err
		}

		mails := slices.Clone(thread.Messages)
		slices.SortStableFunc(mails, func(a, b gmailMessage) int {
			am, _ := strconv.ParseInt(a.InternalDate, 10, 64)
			bm, _ := strconv.ParseInt(b.InternalDate, 10, 64)

			return cmp.Compare(am, bm)
		})
		if len(mails) > triageDecisionRead {
			mails = mails[len(mails)-triageDecisionRead:]
		}

		subject := ""
		if len(mails) > 0 {
			subject = gmailHeader(mails[0], "Subject")
		}

		msgs := make([]TriageDecisionMessage, 0, len(mails))
		for _, mm := range mails {
			from := gmailHeader(mm, "From")
			if slices.Contains(mm.LabelIDs, "SENT") {
				from = "owner"
			}

			msgs = append(msgs, TriageDecisionMessage{From: from, Text: mm.Snippet})
		}

		return TriageDecisionConversation{Source: "mail", Name: subject, Direct: direct}, msgs, true, nil
	}

	if f.Account == "" || f.Chat == "" {
		return TriageDecisionConversation{}, nil, false, nil
	}

	service, label, _ := strings.Cut(f.Account, ":")
	if service == "lark" {
		if c.cfg.LarkToken == nil {
			return TriageDecisionConversation{}, nil, false, nil
		}

		token, err := c.cfg.LarkToken(ctx, label)
		if err != nil {
			return TriageDecisionConversation{}, nil, false, err
		}

		var me struct {
			OpenID string `json:"open_id"`
		}
		if err := c.larkRequest(ctx, token, http.MethodGet, "/open-apis/authen/v1/user_info", nil, &me); err != nil {
			return TriageDecisionConversation{}, nil, false, err
		}

		containerType, containerID := "chat", f.Chat
		if tm := larkThreadExtractRE.FindStringSubmatch(f.Where); tm != nil {
			containerType, containerID = "thread", tm[1]
		}

		var data struct {
			Items []larkMsgItem `json:"items"`
		}
		path := fmt.Sprintf(
			"/open-apis/im/v1/messages?container_id_type=%s&container_id=%s&page_size=%d&sort_type=ByCreateTimeDesc",
			containerType, url.QueryEscape(containerID), triageDecisionRead)
		if err := c.larkRequest(ctx, token, http.MethodGet, path, nil, &data); err != nil {
			return TriageDecisionConversation{}, nil, false, err
		}

		msgs := make([]TriageDecisionMessage, 0, len(data.Items))
		for i := len(data.Items) - 1; i >= 0; i-- {
			mm := data.Items[i]
			if mm.Deleted || (filters.settings.DropLarkApps && !f.Bot && mm.Sender.SenderType == "app") {
				continue
			}

			from := mm.Sender.ID
			if from == me.OpenID {
				from = "owner"
			}

			tagsOwner := false
			for _, x := range mm.Mentions {
				if x.ID == me.OpenID {
					tagsOwner = true

					break
				}
			}

			msgs = append(msgs, TriageDecisionMessage{From: from, Text: larkMsgText(mm), TagsOwner: tagsOwner})
		}

		return TriageDecisionConversation{Source: "lark", Name: f.Name, Direct: direct}, msgs, true, nil
	}

	if c.cfg.Messages == nil {
		return TriageDecisionConversation{}, nil, false, nil
	}

	raw, err := c.cfg.Messages(ctx, service, label, messaging.Query{Chat: f.Chat, Limit: triageDecisionRead})
	if err != nil {
		return TriageDecisionConversation{}, nil, false, err
	}

	msgs := make([]TriageDecisionMessage, 0, len(raw))
	for i := len(raw) - 1; i >= 0; i-- {
		mm := raw[i]
		if mm.Revoked {
			continue
		}

		from := mm.SenderName
		if from == "" {
			from = mm.Sender
		}

		if mm.FromMe {
			from = "owner"
		}

		text := mm.Text
		if text == "" {
			text = mm.Caption
		}

		if text == "" && mm.MediaType != "" {
			text = "[" + mm.MediaType + "]"
		}

		msgs = append(msgs, TriageDecisionMessage{From: from, Text: text})
	}

	return TriageDecisionConversation{Source: service, Name: f.Name, Direct: direct}, msgs, true, nil
}

func (c *TriageCheck) setAside(ctx context.Context, asked []inboxstore.TriageCarriedConversation,
	filters *triageFilters,
) map[string]bool {
	if len(asked) > triageDecisionBatch {
		asked = asked[:triageDecisionBatch]
	}

	aside := map[string]bool{}
	var mu sync.Mutex

	for i := 0; i < len(asked); i += triageDecisionAtOnce {
		end := min(i+triageDecisionAtOnce, len(asked))
		var wg sync.WaitGroup

		for _, f := range asked[i:end] {
			wg.Add(1)
			go func(item inboxstore.TriageCarriedConversation) {
				defer wg.Done()

				conv, msgs, ok, err := c.conversationOf(ctx, item, filters)
				if err != nil || !ok {
					return
				}

				reqBody, err := json.Marshal(BuildTriageDecisionRequest(conv, msgs))
				if err != nil {
					return
				}

				callCtx, cancel := context.WithTimeout(ctx, c.cfg.DecisionTimeout)
				defer cancel()

				resp, err := c.cfg.Decide(callCtx, reqBody)
				if err != nil {
					return
				}

				if choice, ok := ReadTriageChoice(resp); ok && choice.Choice == "skip" && choice.P >= triageDecisionMinProbability {
					mu.Lock()
					aside[item.Where] = true
					mu.Unlock()
				}
			}(f)
		}

		wg.Wait()
	}

	return aside
}
