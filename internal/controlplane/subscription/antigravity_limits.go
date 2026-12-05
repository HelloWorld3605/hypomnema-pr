package subscription

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/cloudcode"
)

// The groups Antigravity counts its quota in (issue #576). Each has a five-hour and a weekly window, and every model
// of a group draws on both: 9router-go reads them from retrieveUserQuotaSummary and blocks a group's models once one
// is used up (internal/handlers/chat/antigravity_quota.go, ParseWeeklyQuotaSummary and IsAntigravityModelBlocked).
const (
	groupGemini    = "Gemini"
	groupClaudeGPT = "Claude & GPT"
	groupArgon     = "Gemini 4 Argon"
)

// Limits implements LimitReader: the windows of each group the account's quota is counted in, as the summary
// gives them.
func (a *Antigravity) Limits(ctx context.Context, token Token) ([]Window, error) {
	// On agy, the quota is agy's own /usage on a node, as Orca reads it, and no Cloud Code call is made (issue #1867).
	if a.usage != nil {
		envelope, ok, err := a.usage.ReadUsage(ctx, token.AccountID)
		if err != nil {
			return nil, err
		}

		if ok {
			return usageWindows(envelope)
		}
	}

	var (
		answer quotaSummary
		failed []error
	)

	for _, host := range a.opt.CodeAssistHosts {
		address := strings.TrimRight(host, "/") + "/" + cloudcode.APIVersion + ":retrieveUserQuotaSummary"

		err := a.call(ctx, http.MethodPost, address, token, map[string]string{"project": token.Project}, &answer)
		if err != nil {
			if verify := (*VerificationError)(nil); errors.As(err, &verify) {
				return nil, err // The other host would say the same.
			}

			failed = append(failed, err)

			continue
		}

		windows := answer.windows()
		if len(windows) == 0 {
			return nil, errors.New("Antigravity's quota summary named no window") //nolint:staticcheck // a name
		}

		return windows, nil
	}

	return nil, fmt.Errorf("reading the account's quota: %w", errors.Join(failed...))
}

// quotaSummary is the answer of retrieveUserQuotaSummary; the groups are at the top or under quotaSummary.
type quotaSummary struct {
	Groups       []quotaGroup `json:"groups"`
	QuotaSummary *struct {
		Groups []quotaGroup `json:"groups"`
	} `json:"quotaSummary"`
}

type quotaGroup struct {
	DisplayName string `json:"displayName"`
	Buckets     []struct {
		BucketID          string   `json:"bucketId"`
		DisplayName       string   `json:"displayName"`
		Window            string   `json:"window"`
		Disabled          bool     `json:"disabled"`
		RemainingFraction *float64 `json:"remainingFraction"`
		ResetTime         string   `json:"resetTime"`
	} `json:"buckets"`
}

// windows reads the summary as 9router-go's ParseWeeklyQuotaSummary does: a group is told by its name; a bucket
// is weekly or a five-hour session by its window or its words; a disabled session bucket is used up (Google
// disables it when the week is), a disabled weekly one is left out, and one with no fraction stays unknown. The
// first bucket of each kind in a group is kept.
func (s quotaSummary) windows() []Window {
	groups := s.Groups
	if len(groups) == 0 && s.QuotaSummary != nil {
		groups = s.QuotaSummary.Groups
	}

	var (
		out  []Window
		seen = map[string]bool{}
	)

	for _, g := range groups {
		group := quotaGroupOf(g.DisplayName)
		if group == "" {
			continue
		}

		for _, b := range g.Buckets {
			words := strings.ToLower(b.BucketID + " " + b.DisplayName)
			window := strings.ToLower(b.Window)
			weekly := window == "weekly" || strings.Contains(words, "weekly")
			session := window == "5h" || window == "daily" || strings.Contains(words, "five hour") ||
				strings.Contains(words, "5h") || strings.Contains(words, "daily")

			var left float64

			switch {
			case !weekly && !session, b.Disabled && weekly:
				continue
			case b.Disabled:
				left = 0
			case b.RemainingFraction == nil:
				continue
			default:
				left = min(max(*b.RemainingFraction, 0), 1)
			}

			name := groupWindow(WindowFiveHours, group)
			if weekly {
				name = groupWindow(WindowWeek, group)
			}

			if seen[name] {
				continue
			}

			seen[name] = true

			out = append(out, Window{
				Name:        name,
				UsedPercent: percent((1 - left) * 100),
				ResetsAt:    parseResetRFC3339(b.ResetTime),
			})
		}
	}

	return out
}

var (
	antigravityGeminiPrefix = regexp.MustCompile(`(?i)^(?:google/)?(?:gemini|gemma)-|^tab_`)
	antigravity3PPrefix     = regexp.MustCompile(`(?i)^(?:anthropic/|openai/)?(?:claude-|gpt-|o[134](?:-|$))`)
)

// quotaGroupOf is the group a summary's group name or a model's name belongs to; "" for none.
// Matches Antigravity's summary display names ("Gemini Models", "Claude and GPT models",
// "Gemini 4 Argon") and Orca's model-to-group patterns (f696224dc28, agy-quota-group.ts:16-28).
func quotaGroupOf(name string) string {
	trimmed := strings.TrimSpace(name)
	lower := strings.ToLower(trimmed)

	switch {
	case strings.Contains(lower, "argon"):
		return groupArgon
	case strings.Contains(lower, "claude"), strings.Contains(lower, "gpt"), antigravity3PPrefix.MatchString(trimmed):
		return groupClaudeGPT
	case strings.Contains(lower, "gemini"), antigravityGeminiPrefix.MatchString(trimmed):
		return groupGemini
	}

	return ""
}

// groupWindow names a group's window: "5 hours (Gemini)", "week (Claude & GPT)".
func groupWindow(window, group string) string { return window + " (" + group + ")" }

// minRemainingPercent is the part of a window at or below which an account is passed over: OmniRoute's quota
// cutoff, "minimum remaining %" (open-sse/services/quotaPreflight.ts, DEFAULT_MIN_REMAINING_PERCENT = 2; issue
// #1841). A window whose reset already passed is not counted: an old reading must not park an account that may
// have reset (usableQuotaSnapshot).
const minRemainingPercent = 2

// QuotaCutoffUntil reports until when an account is nearly out of a window of the model's group, from the last
// reading of its limits: the latest reset among the group's windows at or below minRemainingPercent remaining.
// Zero when no such window is, the reading is stale or failed, or the model's group is unknown. The cutoff is
// checked before a request is sent, so a nearly spent account is switched away from rather than asked once more.
func (s *Service) QuotaCutoffUntil(ctx context.Context, id, model string) time.Time {
	group := quotaGroupOf(model)
	if group == "" {
		return time.Time{}
	}

	limits, err := s.Limits(ctx, id, false)
	if err != nil || limits.Stale != nil {
		return time.Time{}
	}

	now := s.clock.Now()

	var until time.Time

	for _, w := range limits.Windows {
		if !strings.HasSuffix(w.Name, " ("+group+")") || w.UsedPercent < 100-minRemainingPercent ||
			!w.ResetsAt.After(now) {
			continue
		}

		if w.ResetsAt.After(until) {
			until = w.ResetsAt
		}
	}

	return until
}

// antigravityExhaustedWindow returns the latest-resetting used-up window of an
// Antigravity account's cached limits that matches model's quota group (or any
// group when the model's group is unknown). Purely in-memory: makes no network
// call (From: Orca f696224dc28, agy-quota-group.ts:230-258 agyReadingVetoesGroup).
func (s *Service) antigravityExhaustedWindow(id, model string, now time.Time) (Window, bool) {
	latest := s.latestLimits(id)
	group := quotaGroupOf(model)

	var (
		window Window
		found  bool
	)

	for _, w := range latest.Windows {
		if group != "" && !strings.HasSuffix(w.Name, " ("+group+")") {
			continue
		}

		if w.UsedPercent < 100 || !w.ResetsAt.After(now) {
			continue
		}

		if !found || w.ResetsAt.After(window.ResetsAt) {
			window, found = w, true
		}
	}

	return window, found
}

// UsedUpUntil reports until when an account cannot serve a model because a window of the model's group is used
// up (issue #576), from the account's last reading of its limits; zero when none is, or nothing is known.
func (s *Service) UsedUpUntil(ctx context.Context, id, model string) time.Time {
	group := quotaGroupOf(model)
	if group == "" {
		return time.Time{}
	}

	limits, err := s.Limits(ctx, id, false)
	if err != nil {
		return time.Time{}
	}

	now := s.clock.Now()

	var until time.Time

	for _, w := range limits.Windows {
		if !strings.HasSuffix(w.Name, " ("+group+")") || w.UsedPercent < 100 || !w.ResetsAt.After(now) {
			continue
		}

		if w.ResetsAt.After(until) {
			until = w.ResetsAt
		}
	}

	return until
}
