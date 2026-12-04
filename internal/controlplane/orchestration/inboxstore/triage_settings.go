package inboxstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// TriageSettings are the owner's filter rules and caps for the secretary's Inbox triage pre-run check (issue #1814).
// Defaults match deploy/thu-ky/new-messages.mjs before it moved into Go; chat allow/deny choices stay in
// inbox_chat_reads (chatreads.go).
type TriageSettings struct {
	FirstLookBackMinutes int       `json:"first_look_back_minutes"`
	NoReply              []string  `json:"no_reply"`
	GmailQuery           string    `json:"gmail_query"`
	ListHeaders          []string  `json:"list_headers"`
	PerSource            int       `json:"per_source"`
	LarkChats            int       `json:"lark_chats"`
	LarkMessages         int       `json:"lark_messages"`
	DropLarkApps         bool      `json:"drop_lark_apps"`
	LarkIdleStop         int       `json:"lark_idle_stop"`
	LarkSearchPages      int       `json:"lark_search_pages"`
	ScanMessages         int       `json:"scan_messages"`
	PrintBytes           int       `json:"print_bytes"`
	PerRun               int       `json:"per_run"`
	OwnerNames           []string  `json:"owner_names"`
	TriageDecisions      bool      `json:"triage_decisions"`
	UpdatedAt            time.Time `json:"-"`
}

// DefaultTriageSettings returns the default filter rules and caps of the triage pre-check.
func DefaultTriageSettings() TriageSettings {
	return TriageSettings{
		FirstLookBackMinutes: 60,
		NoReply: []string{
			`no-?reply`, `do-?not-?reply`, `mailer-daemon`, `postmaster`, `notifications?@`, `bounces?[@.+-]`,
		},
		GmailQuery:      "-category:promotions -category:social -category:forums -category:updates",
		ListHeaders:     []string{"List-Unsubscribe", "List-Id"},
		PerSource:       200,
		LarkChats:       300,
		LarkMessages:    3000,
		DropLarkApps:    true,
		LarkIdleStop:    10,
		LarkSearchPages: 20,
		ScanMessages:    5000,
		PrintBytes:      14000,
		PerRun:          15,
		OwnerNames:      []string{},
		TriageDecisions: false,
	}
}

func checkTriageSettings(s TriageSettings) (TriageSettings, error) {
	if s.NoReply == nil {
		s.NoReply = []string{}
	}

	if s.ListHeaders == nil {
		s.ListHeaders = []string{}
	}

	if s.OwnerNames == nil {
		s.OwnerNames = []string{}
	}

	s.GmailQuery = strings.TrimSpace(s.GmailQuery)

	for _, b := range []struct {
		name        string
		val, lo, hi int
	}{
		{"first_look_back_minutes", s.FirstLookBackMinutes, 1, 10080},
		{"per_source", s.PerSource, 1, 5000},
		{"lark_chats", s.LarkChats, 1, 5000},
		{"lark_messages", s.LarkMessages, 1, 50000},
		{"lark_idle_stop", s.LarkIdleStop, 1, 500},
		{"lark_search_pages", s.LarkSearchPages, 1, 200},
		{"scan_messages", s.ScanMessages, 1, 50000},
		{"print_bytes", s.PrintBytes, 1000, 16000},
		{"per_run", s.PerRun, 1, 100},
	} {
		if b.val < b.lo || b.val > b.hi {
			return TriageSettings{}, fmt.Errorf("%w: %s must be between %d and %d",
				storeerr.ErrInvalid, b.name, b.lo, b.hi)
		}
	}

	if len(s.NoReply) > 200 || len(s.OwnerNames) > 200 || len(s.ListHeaders) > 50 {
		return TriageSettings{}, fmt.Errorf("%w: too many filter entries", storeerr.ErrInvalid)
	}

	for _, p := range s.NoReply {
		if strings.TrimSpace(p) == "" {
			return TriageSettings{}, fmt.Errorf("%w: no_reply pattern cannot be empty", storeerr.ErrInvalid)
		}

		if _, err := regexp.Compile(`(?i)` + p); err != nil {
			return TriageSettings{}, fmt.Errorf("%w: invalid no_reply pattern %q: %w", storeerr.ErrInvalid, p, err)
		}
	}

	for _, p := range s.OwnerNames {
		if strings.TrimSpace(p) == "" {
			return TriageSettings{}, fmt.Errorf("%w: owner_names pattern cannot be empty", storeerr.ErrInvalid)
		}

		if _, err := regexp.Compile(`(?i)` + p); err != nil {
			return TriageSettings{}, fmt.Errorf("%w: invalid owner_names pattern %q: %w", storeerr.ErrInvalid, p, err)
		}
	}

	headers := make([]string, 0, len(s.ListHeaders))
	for _, h := range s.ListHeaders {
		h = strings.TrimSpace(h)
		if h == "" {
			return TriageSettings{}, fmt.Errorf("%w: list_headers entry cannot be empty", storeerr.ErrInvalid)
		}

		headers = append(headers, h)
	}

	s.ListHeaders = headers
	s.NoReply = slices.Clone(s.NoReply)
	s.OwnerNames = slices.Clone(s.OwnerNames)

	return s, nil
}

// TriageSettings returns the owner's triage filter settings, or DefaultTriageSettings when never saved.
func (s *Store) TriageSettings(ctx context.Context) (TriageSettings, error) {
	row, err := s.read().GetInboxTriageSettings(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultTriageSettings(), nil
	}

	if err != nil {
		return TriageSettings{}, fmt.Errorf("reading inbox triage settings: %w", err)
	}

	out := DefaultTriageSettings()
	if err := json.Unmarshal([]byte(row.SettingsJson), &out); err != nil {
		return TriageSettings{}, fmt.Errorf("decoding inbox triage settings: %w", err)
	}

	if out.NoReply == nil {
		out.NoReply = []string{}
	}

	if out.ListHeaders == nil {
		out.ListHeaders = []string{}
	}

	if out.OwnerNames == nil {
		out.OwnerNames = []string{}
	}

	out.UpdatedAt = time.UnixMilli(row.UpdatedAt).UTC()

	return out, nil
}

// SetTriageSettings validates and saves the owner's triage filter settings.
func (s *Store) SetTriageSettings(ctx context.Context, settings TriageSettings) (TriageSettings, error) {
	clean, err := checkTriageSettings(settings)
	if err != nil {
		return TriageSettings{}, err
	}

	raw, err := json.Marshal(clean)
	if err != nil {
		return TriageSettings{}, fmt.Errorf("encoding inbox triage settings: %w", err)
	}

	var updatedAt time.Time

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		updatedAt = time.UnixMilli(now).UTC()

		return q.UpsertInboxTriageSettings(ctx, store.UpsertInboxTriageSettingsParams{
			SettingsJson: string(raw), Now: now,
		})
	})
	if err != nil {
		return TriageSettings{}, fmt.Errorf("saving inbox triage settings: %w", err)
	}

	clean.UpdatedAt = updatedAt

	return clean, nil
}
