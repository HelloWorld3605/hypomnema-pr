package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The limits of a subscription (issue #199, decisions 7 and 8): how much of
// each of its windows an account has used, and when the window starts again.
// Claude and Codex each answer one call made with the account's own token;
// neither address is a published API, so a reading that fails is left out
// and nothing else depends on it.
//
// Read in: 9router-go (internal/codexquota/fetch.go and wire.go,
// internal/handlers/dashboard/usage_claude.go), Orca
// (src/main/rate-limits/providers/claude/claude-oauth-usage-request.ts,
// providers/codex/codex-backend-usage-client.ts) and OpenMausBot
// (server/plan-usage.ts). All three call the same two addresses.

const (
	// limitsKept is how long a reading is given again without asking, and
	// limitsRest how long an account is not asked after a 429 that names no
	// wait: the endpoint of Claude answers 429 when asked often (9router-go
	// usage_claude.go, claudeUsageTTL and claudeUsage429Cooldown).
	limitsKept = 60 * time.Second
	limitsRest = 3 * time.Minute
	// limitsLongestRest bounds a Retry-After that is believed (9router-go: 900 s).
	limitsLongestRest = 15 * time.Minute
	limitsTimeout     = 15 * time.Second
	maxLimitsBytes    = 1 << 20

	// The names of the two windows every subscription has.
	WindowFiveHours = "5 hours"
	WindowWeek      = "week"
)

// Window is one window of a subscription's limits.
type Window struct {
	// Name is "5 hours", "week", or "week (Opus)" for a model's own week.
	Name string
	// UsedPercent is the part used, from 0 to 100.
	UsedPercent float64
	// ResetsAt is when the window starts again; zero when the vendor did not say.
	ResetsAt time.Time
}

// Limits is a reading of an account's windows.
type Limits struct {
	Windows []Window
	// ReadAt is when the vendor answered.
	ReadAt time.Time
	// Resets are the limit resets the account can use (resets.go); none for a
	// vendor that gives none, or when they could not be read.
	Resets Resets
	// Stale is why this is an earlier reading and not one made now (issue
	// #1198): a *LimitsRestingError, an error that is ErrLimitsRefused, or
	// another failure of the call. Nil for a reading just made or under a
	// minute old. CLIProxyAPI shows an account's status_message the same way.
	Stale error
}

// LimitReader is a Vendor that can say how much of an account's limits is used.
type LimitReader interface {
	Limits(ctx context.Context, token Token) ([]Window, error)
}

// ErrNoLimits is returned for an account whose vendor does not say its limits.
var ErrNoLimits = errors.New("this kind of account does not say its limits")

// ErrLimitsResting is returned while an account is not asked after a 429 and
// has no earlier reading to give.
var ErrLimitsResting = errors.New("the vendor asked to wait before its limits are read again")

// LimitsRestingError is ErrLimitsResting with when the vendor is asked again,
// as CLIProxyAPI gives an account's next_retry.
type LimitsRestingError struct {
	Until time.Time
}

func (e *LimitsRestingError) Error() string {
	return ErrLimitsResting.Error() + ", at " + e.Until.UTC().Format(time.RFC3339)
}

func (e *LimitsRestingError) Unwrap() error { return ErrLimitsResting }

// ErrLimitsRefused is what a vendor's 401 or 403 to the limits call is: it
// refused the account's token, which was signed out or whose account was
// disabled (9router-go errclass: authentication_error and permission_error).
var ErrLimitsRefused = errors.New("the vendor refused the account's token for its limits")

// limitsRefusedError is a vendor's answer other than 200 to the limits call.
type limitsRefusedError struct {
	status int
	// wait is the Retry-After of a 429, zero when it named none.
	wait time.Duration
	// said is the vendor's own message, when its answer had one, and code its code (ChatGPT's detail.code) as sent:
	// it is compared exactly, as a model call's code is (codex.Failure.WorkspaceDeactivated), and trimmed only where
	// it is shown (issue #1485, item 2).
	said string
	code string
}

func (e *limitsRefusedError) Error() string {
	switch e.status {
	case http.StatusUnauthorized, http.StatusForbidden:
		// The vendor's words are given, as Orca shows them for a token that
		// lacks the scope (claude-active-usage-fetch.ts, 'missing-scope'): a
		// token pasted by hand serves models and may still not read limits.
		said := ""
		if e.said != "" {
			said = ": " + e.said
		}

		return fmt.Sprintf("the vendor refused the account's token for its limits (%d)%s; a token added by hand may "+
			"lack what this call needs: log the account in with `accounts login` to see its limits", e.status, said)
	default:
		if code := clip(e.code); code != "" {
			return fmt.Sprintf("the vendor answered %d (%s) to the limits call", e.status, code)
		}

		return fmt.Sprintf("the vendor answered %d to the limits call", e.status)
	}
}

func (e *limitsRefusedError) Is(target error) bool {
	switch target {
	case ErrLimitsRefused:
		return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
	case ErrWorkspaceDeactivated:
		return e.code == codeDeactivatedWorkspace
	default:
		return false
	}
}

// codeDeactivatedWorkspace is ChatGPT's code for a deactivated workspace, in detail.code (openai/codex#19756, read
// by sub2api, backend/internal/service/ratelimit_service.go:557-563; issue #1414).
const codeDeactivatedWorkspace = "deactivated_workspace"

// reason is the vendor's code and message, as an account taken off keeps them.
func (e *limitsRefusedError) reason() string {
	if e.said == "" {
		return clip(e.code)
	}

	return clip(e.code) + ": " + e.said
}

// limitsEntry is what the service keeps of an account's limits, in memory as
// the references keep theirs.
type limitsEntry struct {
	limits Limits
	read   bool
	// restUntil is until when the vendor is not asked, after a 429.
	restUntil time.Time
	// refused is the vendor's refusal of the token whose version is
	// refusedVersion: it is not asked again with that token, as Orca ends
	// there for a token without the scope (claude-usage-error-classification.ts,
	// terminal). A new login or a refresh makes a new version.
	refused        error
	refusedVersion int
	// heard is what the vendor said of the windows on an answer served
	// under the account (NoteAnswer).
	heard Limits
	// failedAs is the reason of the last failed call, logged when it changed;
	// empty after a call that succeeded.
	failedAs string
}

// Limits says how much of an account's windows is used. A reading younger
// than a minute is given again unless fresh asks for a new one. When the
// vendor cannot be asked or fails, the last reading is given if there is one,
// as 9router-go does: a failed call does not blank what was known. With no
// reading of the call, what the vendor said on the account's last answer is
// given (NoteAnswer), as omp reads the limits from an answer's headers.
func (s *Service) Limits(ctx context.Context, id string, fresh bool) (Limits, error) {
	ctx = WithAccount(ctx, id)

	a, err := s.Get(ctx, id)
	if err != nil {
		return Limits{}, err
	}

	reader, ok := s.vendors[a.Runtime].(LimitReader)
	if !ok {
		return Limits{}, fmt.Errorf("%w: %s", ErrNoLimits, a.Runtime)
	}

	// An account Google wants verified is not asked before its next try (issue #822).
	if err := s.verifyWaits(a.Verification); err != nil {
		return Limits{}, err
	}

	now := s.clock.Now()

	s.limitsMu.Lock()
	entry := s.limits[id]
	s.limitsMu.Unlock()

	// An account of a deactivated workspace is not asked: its last reading is given with why it is old (issue
	// #1414). Only CheckWorkspace asks, when the owner presses "Check again".
	if a.OffCode == orchestration.OffWorkspaceDeactivated {
		return entry.orElse(ErrWorkspaceDeactivated, now)
	}

	if entry.read && !fresh && now.Sub(entry.limits.ReadAt) < limitsKept {
		return entry.limits, nil
	}

	if now.Before(entry.restUntil) {
		return entry.orElse(&LimitsRestingError{Until: entry.restUntil}, now)
	}

	token, err := s.usableToken(ctx, a)
	if err != nil {
		return Limits{}, err
	}

	if entry.refused != nil && entry.refusedVersion == token.Version {
		return entry.orElse(entry.refused, now)
	}

	var (
		windows []Window
		resets  Resets
	)

	if both, ok := reader.(limitsWithResets); ok {
		windows, resets, err = both.limitsAndResets(ctx, token)
	} else {
		windows, err = reader.Limits(ctx, token)
	}

	readAt := s.clock.Now()

	if err = s.noteVerification(ctx, token, err); err != nil {
		if errors.Is(err, errVerificationSuperseded) {
			return Limits{}, ErrNoLimits
		}
		if verify := (*VerificationError)(nil); errors.As(err, &verify) {
			return Limits{}, err // Not hidden behind an earlier reading: the owner has a link to open.
		}

		var refused *limitsRefusedError

		reason := err

		switch {
		case !errors.As(err, &refused):
		case refused.status == http.StatusTooManyRequests:
			wait := limitsRest
			if refused.wait > 0 && refused.wait <= limitsLongestRest {
				wait = refused.wait
			}

			reason = &LimitsRestingError{Until: now.Add(wait)}
			s.changeLimits(id, func(e *limitsEntry) { e.restUntil = now.Add(wait) })
		case refused.status == http.StatusUnauthorized || refused.status == http.StatusForbidden:
			s.changeLimits(id, func(e *limitsEntry) { e.refused, e.refusedVersion = err, token.Version })
			s.markPlan(ctx, a, refused.status)
		case errors.Is(refused, ErrWorkspaceDeactivated):
			// ChatGPT deactivated the account's workspace: its accounts are taken out of use together (issue #1414).
			if off := s.TakeWorkspaceOff(ctx, a.Runtime, a.ID, refused.reason()); off != nil {
				err = errors.Join(err, off)
			}

			reason = err
		}

		s.logLimitsFailed(ctx, id, err, reason)

		return entry.orElse(reason, now)
	}

	if _, ok := reader.(limitsWithResets); !ok {
		resets = readResets(ctx, s.vendors[a.Runtime], token)
	}

	s.markPlan(ctx, a, http.StatusOK)

	limits := Limits{Windows: windows, ReadAt: readAt, Resets: resets}
	var omitted []string
	s.changeLimits(id, func(e *limitsEntry) {
		prev := latestOf(*e)
		if !e.read || !e.limits.ReadAt.After(limits.ReadAt) {
			e.limits, e.read = limits, true
		}
		e.restUntil, e.refused, e.failedAs = time.Time{}, nil, ""
		if !prev.ReadAt.After(readAt) {
			omitted = omittedExhaustedWindows(prev.Windows, windows, readAt)
		}
	})
	s.noteLimitReading(id, windows, omitted, readAt)

	return limits, nil
}

// logLimitsFailed logs a failed limits call, once each time its reason
// changes, so that an account asked again and again with the same failure
// does not fill the log (omp logs "Claude usage fetch error" as a warning;
// issue #1198). A cached reason, given without a call, is not logged.
func (s *Service) logLimitsFailed(ctx context.Context, id string, err, reason error) {
	status := 0
	if refused := (*limitsRefusedError)(nil); errors.As(err, &refused) {
		status = refused.status
	}

	kind := limitsReason(reason)
	key := kind + " " + strconv.Itoa(status)

	changed := false
	s.changeLimits(id, func(e *limitsEntry) { changed, e.failedAs = e.failedAs != key, key })

	if !changed {
		return
	}

	attrs := []any{
		slog.String("event", "subscription.limits_failed"), slog.String("account_id", id),
		slog.Int("status", status), slog.String("reason", kind), slog.String("error", err.Error()),
	}
	if resting := (*LimitsRestingError)(nil); errors.As(reason, &resting) {
		attrs = append(attrs, slog.Time("retry_at", resting.Until))
	}

	s.logger.WarnContext(ctx, "an account's limits were not read", attrs...)
}

// limitsReason is the kind of a failed limits call: resting after a 429,
// refused on a 401 or 403, or failed.
func limitsReason(err error) string {
	switch {
	case errors.Is(err, ErrLimitsResting):
		return "resting"
	case errors.Is(err, ErrLimitsRefused):
		return "refused"
	default:
		return "failed"
	}
}

// orElse is the last reading of the call, or what was heard on an answer, or
// the error; a reading given in its place says the error as why it is not
// fresh. A window heard whose reset has passed has started again and is left
// out: what it holds now is not known (inferred).
func (e limitsEntry) orElse(err error, now time.Time) (Limits, error) {
	if e.read {
		earlier := e.limits
		earlier.Stale = err

		return earlier, nil
	}

	var still []Window

	for _, w := range e.heard.Windows {
		if w.ResetsAt.IsZero() || w.ResetsAt.After(now) {
			still = append(still, w)
		}
	}

	if len(still) > 0 {
		return Limits{Windows: still, ReadAt: e.heard.ReadAt, Stale: err}, nil
	}

	return Limits{}, err
}

// planMarker is a Vendor whose limits call says whether the account has the
// subscription at all (OpenCode Go: 403).
type planMarker interface {
	limitsPlan(status int, current string) (plan string, change bool)
}

// markPlan sets the plan the vendor gives an account after its limits call
// answered status. A failure to record it is logged: the limits stand.
func (s *Service) markPlan(ctx context.Context, a Account, status int) {
	marker, ok := s.vendors[a.Runtime].(planMarker)
	if !ok {
		return
	}

	plan, change := marker.limitsPlan(status, a.Plan)
	if !change {
		return
	}

	if err := s.accounts.SetAccountPlan(ctx, a.ID, a.Email, plan); err != nil {
		s.logger.WarnContext(ctx, "an account's plan was not recorded",
			slog.String("event", "subscription.plan_failed"), slog.String("account_id", a.ID),
			slog.String("error", err.Error()))
	}
}

func (s *Service) changeLimits(id string, change func(*limitsEntry)) {
	s.limitsMu.Lock()
	defer s.limitsMu.Unlock()

	entry := s.limits[id]
	change(&entry)
	s.limits[id] = entry
}

// LimitHeaders is a Vendor that says an account's windows in the headers of
// each answer it serves.
type LimitHeaders interface {
	LimitsInHeaders(h http.Header) []Window
}

// NoteAnswer keeps what the headers of an answer served under an account say
// of its windows, for when the limits call cannot be made with the account's
// token. An answer that names no window changes nothing.
func (s *Service) NoteAnswer(runtime, accountID string, h http.Header) {
	vendor, ok := s.vendors[runtime].(LimitHeaders)
	if !ok {
		return
	}

	windows := vendor.LimitsInHeaders(h)
	if len(windows) == 0 {
		return
	}

	heard := Limits{Windows: windows, ReadAt: s.clock.Now()}
	var omitted []string
	s.changeLimits(accountID, func(e *limitsEntry) {
		prev := latestOf(*e)
		if !e.heard.ReadAt.After(heard.ReadAt) {
			e.heard = heard
		}
		if !prev.ReadAt.After(heard.ReadAt) {
			omitted = omittedExhaustedWindows(prev.Windows, windows, heard.ReadAt)
		}
	})
	s.noteLimitReading(accountID, windows, omitted, heard.ReadAt)
}

// LimitsInHeaders implements LimitHeaders: Anthropic names each unified
// window on every answer, its used part from 0 to 1 and its reset in seconds
// since 1970 (omp packages/ai/src/usage/claude.ts, parseUnifiedWindow and
// parseClaudeRateLimitHeaders: 5h, 7d, and 7d_oi, the week of one model,
// which omp calls Fable's).
func (c *Claude) LimitsInHeaders(h http.Header) []Window {
	var windows []Window

	for _, w := range []struct{ key, name string }{
		{"5h", WindowFiveHours}, {"7d", WindowWeek}, {"7d_oi", modelWeek("fable")},
	} {
		prefix := "Anthropic-Ratelimit-Unified-" + w.key + "-"

		used, err := strconv.ParseFloat(strings.TrimSpace(h.Get(prefix+"Utilization")), 64)
		if err != nil {
			continue
		}

		windows = append(windows, Window{
			Name: w.name, UsedPercent: percent(used * 100),
			ResetsAt: resetTime(json.RawMessage(strings.TrimSpace(h.Get(prefix + "Reset")))),
		})
	}

	return windows
}

// exhaustedWindow is the used-up 5-hour or weekly window of an account's
// latest reading whose reset is still ahead, the later window when both are;
// zero when neither blocks. The reading is not required to be fresh: a window
// at 100 % with a reset in the future is the vendor's own end of the window,
// as 9router-go keeps its Codex and Antigravity quota caches until the reset
// (internal/handlers/chat/codex_quota.go:88-95 `IsCodexConnectionExhausted`,
// antigravity_quota.go:352-356 `quotaEntryExhausted`: remaining zero with a
// reset still in the future). A window that is absent, names no reset, or
// has passed its reset is not exhausted and blocks nothing (9router-go's
// `HasSession`/`HasWeekly`, codex_quota.go:60-80).
func (s *Service) exhaustedWindow(id string, now time.Time) (Window, bool) {
	latest := s.latestLimits(id)

	var (
		window Window
		found  bool
	)

	for _, w := range latest.Windows {
		if w.Name != WindowFiveHours && w.Name != WindowWeek {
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

// RefreshLimits reads an account's limits after a refusal that named no
// window reset, so a used-up window is known before the next request is spent
// on the account (issue #1826). It is the ordinary read, no fresher than
// limitsKept and rested after the limits endpoint's own 429, as 9router-go's
// RefreshCodexQuota is throttled by MinCodexQuotaRefreshInterval
// (internal/handlers/chat/codex_quota.go:77-82, 191-230). When the fresh
// reading names an exhausted window's reset, an active usage_limit cooldown is
// updated to end at that reset so a shorter exact reset replaces a one-hour
// fallback (issue #1835).
func (s *Service) RefreshLimits(ctx context.Context, id string) error {
	limits, err := s.Limits(ctx, id, false)
	if err != nil || limits.Stale != nil {
		return err
	}

	window, ok := s.exhaustedWindow(id, s.clock.Now())
	if !ok {
		return nil
	}

	a, err := s.Get(ctx, id)
	if err != nil {
		return err
	}

	if a.Runtime != claudeRuntime && a.Runtime != codexRuntime {
		return nil
	}

	return s.accounts.ReplaceUsageCooldown(ctx, a.Runtime, a.ID, window.ResetsAt, exhaustedWindowReason(window.Name))
}

// latestOf returns the newer of an entry's limits reading and heard headers.
func latestOf(entry limitsEntry) Limits {
	latest := entry.heard
	if entry.read && entry.limits.ReadAt.After(latest.ReadAt) {
		latest = entry.limits
	}

	return latest
}

// omittedExhaustedWindows returns blocking window names (5-hour, weekly) that
// were exhausted with a future reset in prev but are absent from next, so a
// restart does not restore a stale exhausted window from an older read (issue #1835).
func omittedExhaustedWindows(prev, next []Window, now time.Time) []string {
	var omitted []string

	for _, w := range prev {
		if (w.Name != WindowFiveHours && w.Name != WindowWeek) || w.UsedPercent < 100 || !w.ResetsAt.After(now) {
			continue
		}

		present := false
		for _, n := range next {
			if n.Name == w.Name {
				present = true

				break
			}
		}

		if !present {
			omitted = append(omitted, w.Name)
		}
	}

	return omitted
}

// usableToken is an account's access token, refreshed first when it is about
// to end.
func (s *Service) usableToken(ctx context.Context, a Account) (Token, error) {
	if err := s.verifyWaits(a.Verification); err != nil {
		return Token{}, err
	}

	if a.State != StateActive {
		return Token{}, fmt.Errorf("%w: account %s is %s", ErrNoTokens, a.ID, cmpState(a.State))
	}

	var retry *atomic.Int64
	if a.Runtime == antigravityRuntime {
		retry = new(atomic.Int64)
	}
	if !a.claudeSetupToken() && a.AccessTokenExpiresAt != nil && a.AccessTokenExpiresAt.Sub(s.clock.Now()) < useLead {
		if err := s.refresh(ctx, a, 0, retry); err != nil {
			return Token{}, err
		}
	}

	return s.tokenOf(ctx, a.Account, retry)
}

// getLimits makes the limits call and returns its body, or a limitsRefusedError.
func getLimits(ctx context.Context, client *http.Client, endpoint string, header http.Header) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limitsTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}

	req.Header = header
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reading the limits: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	if resp.StatusCode != http.StatusOK {
		refused := &limitsRefusedError{status: resp.StatusCode}
		if seconds, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && seconds > 0 {
			refused.wait = time.Duration(seconds) * time.Second
		}

		// The vendor's message, as Orca reads it (claude-oauth-usage-error.ts,
		// describeOAuthUsageError); cut short, since it is shown. ChatGPT gives its code and message under detail,
		// as for a deactivated workspace (openai/codex#19756; issue #1414): only those are kept, never the body.
		var answer struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Detail json.RawMessage `json:"detail"`
		}

		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if json.Unmarshal(raw, &answer) == nil {
			refused.said = clip(strings.TrimSpace(answer.Error.Message))

			var detail struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}

			if json.Unmarshal(answer.Detail, &detail) == nil {
				refused.code = detail.Code
				if refused.said == "" {
					refused.said = clip(strings.TrimSpace(detail.Message))
				}
			}
		}

		return nil, refused
	}

	return io.ReadAll(io.LimitReader(resp.Body, maxLimitsBytes))
}

// claudeUsageWindow is one window of Anthropic's answer: utilization is the
// percent used, and resets_at a time in RFC 3339 or in seconds.
type claudeUsageWindow struct {
	Utilization *float64        `json:"utilization"`
	ResetsAt    json.RawMessage `json:"resets_at"`
}

// Limits implements LimitReader with Anthropic's OAuth usage call, which
// answers Claude Code's own client only: the beta flag and the version are
// what the CLI sends (9router-go usage_claude.go; Orca and OpenMausBot send
// the same beta flag). Besides the two windows of every plan it gives a
// week of its own to some models, as `seven_day_<model>` and as an entry of
// `limits` of kind weekly_scoped (Orca claude-oauth-usage-request.ts,
// mapFableWeeklyWindow; OpenMausBot plan-usage.ts, parseClaudeUsage).
func (c *Claude) Limits(ctx context.Context, token Token) ([]Window, error) {
	windows, _, err := c.limitsAndResets(ctx, token)

	return windows, err
}

// limitsAndResets reads the windows and the account's limit resets with one
// call: asked with cedar_ember=1, as Claude Code asks, the usage answer names
// the resets too (9router open-sse/services/usage/claude.js). The call is
// refused when made often, so the two are not asked for apart.
func (c *Claude) limitsAndResets(ctx context.Context, token Token) ([]Window, Resets, error) {
	windows, answer, err := c.usageWindows(ctx, token)
	if err != nil {
		return nil, Resets{}, err
	}

	return windows, claudeResets(answer[claudeResetProgram], c.clock.Now()), nil
}

func (c *Claude) usageWindows(ctx context.Context, token Token) ([]Window, map[string]json.RawMessage, error) {
	body, err := getLimits(ctx, c.client, c.profileBase+"/api/oauth/usage?"+claudeResetProgram+"=1", c.usageHeader(token))
	if err != nil {
		return nil, nil, err
	}

	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, nil, fmt.Errorf("reading Claude's limits: %w", err)
	}

	var windows []Window

	add := func(name string, raw json.RawMessage) {
		var w claudeUsageWindow
		if json.Unmarshal(raw, &w) != nil || w.Utilization == nil {
			return
		}

		windows = append(windows, Window{Name: name, UsedPercent: percent(*w.Utilization), ResetsAt: resetTime(w.ResetsAt)})
	}

	add(WindowFiveHours, answer["five_hour"])
	add(WindowWeek, answer["seven_day"])

	var scoped []string

	for key := range answer {
		if strings.HasPrefix(key, "seven_day_") {
			scoped = append(scoped, key)
		}
	}

	sort.Strings(scoped)

	for _, key := range scoped {
		add(claudeWindow(key), answer[key])
	}

	var limits []struct {
		Kind     string          `json:"kind"`
		Percent  *float64        `json:"percent"`
		ResetsAt json.RawMessage `json:"resets_at"`
		Scope    struct {
			Model struct {
				DisplayName string `json:"display_name"`
			} `json:"model"`
		} `json:"scope"`
	}

	_ = json.Unmarshal(answer["limits"], &limits)

	for _, l := range limits {
		name := modelWeek(l.Scope.Model.DisplayName)
		if l.Kind != "weekly_scoped" || l.Percent == nil || l.Scope.Model.DisplayName == "" || hasWindow(windows, name) {
			continue
		}

		windows = append(windows, Window{Name: name, UsedPercent: percent(*l.Percent), ResetsAt: resetTime(l.ResetsAt)})
	}

	if len(windows) == 0 {
		return nil, nil, errors.New("Claude's answer named no window") //nolint:staticcheck // Claude is a name
	}

	return windows, answer, nil
}

// claudeLimitsUserAgent is Claude Code's, as 9router-go sends it to this call.
const claudeLimitsUserAgent = "claude-cli/2.1.280 (external, cli)"

// claudeWindow names one of Anthropic's windows as it is called here:
// five_hour, seven_day, and a model's own week as seven_day_<model>.
// seven_day_overage_included is Fable's week (omp claude-reset.ts: "Fable
// launch resets clear the Fable weekly cap, reported as
// seven_day_overage_included"). A name not known is kept as it is.
func claudeWindow(key string) string {
	switch {
	case key == "five_hour":
		return WindowFiveHours
	case key == "seven_day":
		return WindowWeek
	case key == "seven_day_overage_included":
		return modelWeek("fable")
	case strings.HasPrefix(key, "seven_day_"):
		return modelWeek(strings.TrimPrefix(key, "seven_day_"))
	default:
		return key
	}
}

// modelWeek names a model's own week: "week (Opus)".
func modelWeek(model string) string {
	model = strings.TrimSpace(strings.ReplaceAll(model, "_", " "))
	if model == "" {
		return WindowWeek
	}

	return WindowWeek + " (" + strings.ToUpper(model[:1]) + model[1:] + ")"
}

func hasWindow(windows []Window, name string) bool {
	for _, w := range windows {
		if strings.EqualFold(w.Name, name) {
			return true
		}
	}

	return false
}

// codexUsageBase is where ChatGPT answers the usage of a Codex subscription.
const codexUsageBase = "https://chatgpt.com"

// Limits implements LimitReader with ChatGPT's usage call: a bearer token and,
// when the account has one, its ChatGPT account id (Orca codex-backend-auth.ts
// and OpenMausBot plan-usage.ts send it; 9router-go sends the bearer alone).
// The answer has a primary and a secondary window, each with the percent used,
// its length in seconds and its reset in seconds since 1970. Which is the
// 5 hours and which the week is told by the length, as Orca classifies them
// (codex-rate-limit-window-classification.ts); a window with no length is
// taken by its place.
func (c *Codex) Limits(ctx context.Context, token Token) ([]Window, error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token.AccessToken)

	if token.ExternalID != "" {
		header.Set("Chatgpt-Account-Id", token.ExternalID)
	}

	body, err := getLimits(ctx, c.client, c.usageBase+"/backend-api/wham/usage", header)
	if err != nil {
		return nil, err
	}

	type window struct {
		UsedPercent *float64        `json:"used_percent"`
		Seconds     float64         `json:"limit_window_seconds"`
		ResetAt     json.RawMessage `json:"reset_at"`
	}

	var answer struct {
		RateLimit struct {
			Primary   *window `json:"primary_window"`
			Secondary *window `json:"secondary_window"`
		} `json:"rate_limit"`
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("reading Codex's limits: %w", err)
	}

	var windows []Window

	for i, w := range []*window{answer.RateLimit.Primary, answer.RateLimit.Secondary} {
		if w == nil || w.UsedPercent == nil {
			continue
		}

		name := WindowFiveHours
		if w.Seconds > (24*time.Hour).Seconds() || (w.Seconds <= 0 && i == 1) {
			name = WindowWeek
		}

		windows = append(windows, Window{Name: name, UsedPercent: percent(*w.UsedPercent), ResetsAt: resetTime(w.ResetAt)})
	}

	if len(windows) == 0 {
		return nil, errors.New("Codex's answer named no window") //nolint:staticcheck // Codex is a name
	}

	return windows, nil
}

// percent keeps a used part within 0 and 100, as Orca's mapClaudeUsageWindow.
func percent(used float64) float64 {
	return min(100, max(0, used))
}

// resetTime reads a reset written as RFC 3339, or as seconds or milliseconds
// since 1970, a number or a string of one (Orca claude-usage-window.ts,
// parseClaudeUsageResetTimestamp: above 1e10 it is milliseconds).
func resetTime(raw json.RawMessage) time.Time {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = strings.TrimSpace(string(raw))
	}

	if text == "" || text == "null" {
		return time.Time{}
	}

	if n, err := strconv.ParseFloat(text, 64); err == nil {
		if n <= 0 {
			return time.Time{}
		}

		// A reset given to the millisecond keeps it: the same window can be named as a whole Unix second in an
		// answer's header and finer by the limits endpoint, and account selection rests until the finer one
		// (issue #1826).
		if n > 1e10 {
			return time.UnixMilli(int64(math.Round(n))).UTC()
		}

		return time.UnixMilli(int64(math.Round(n * 1000))).UTC()
	}

	return parseResetRFC3339(text)
}

// parseResetRFC3339 reads an RFC 3339 reset timestamp, treating empty, invalid, or non-positive Unix timestamps
// (such as protobuf's zero Timestamp "1970-01-01T00:00:00Z") as absent (issue #1949).
func parseResetRFC3339(text string) time.Time {
	at, err := time.Parse(time.RFC3339, text)
	if err != nil || !at.After(time.Unix(0, 0)) {
		return time.Time{}
	}

	return at.UTC()
}

// CheckWorkspace reads an account's limits once, now, when the owner presses "Check again" on an account of a
// deactivated workspace (issue #1414), and shows him the answer: a reading means ChatGPT answers for the workspace
// again, ErrWorkspaceDeactivated that it still refuses it. It turns nothing on and takes nothing off: whether the
// accounts serve again is the owner's choice (EnableAccount), since the workspace may come back on terms that rule
// out its earlier use (inferred, the issue's row 4). A reading is kept as any other.
func (s *Service) CheckWorkspace(ctx context.Context, id string) (Limits, error) {
	ctx = WithAccount(ctx, id)

	a, err := s.Get(ctx, id)
	if err != nil {
		return Limits{}, err
	}

	reader, ok := s.vendors[a.Runtime].(LimitReader)
	if !ok {
		return Limits{}, fmt.Errorf("%w: %s", ErrNoLimits, a.Runtime)
	}

	token, err := s.usableToken(ctx, a)
	if err != nil {
		return Limits{}, err
	}

	now := s.clock.Now()

	windows, err := reader.Limits(ctx, token)
	if err != nil {
		s.limitsMu.Lock()
		entry := s.limits[id]
		s.limitsMu.Unlock()

		if errors.Is(err, ErrWorkspaceDeactivated) {
			err = ErrWorkspaceDeactivated
		}

		return entry.orElse(err, now)
	}

	readAt := s.clock.Now()
	limits := Limits{Windows: windows, ReadAt: readAt}
	var omitted []string
	s.changeLimits(id, func(e *limitsEntry) {
		prev := latestOf(*e)
		if !e.read || !e.limits.ReadAt.After(limits.ReadAt) {
			e.limits, e.read = limits, true
		}
		e.restUntil, e.refused, e.failedAs = time.Time{}, nil, ""
		if !prev.ReadAt.After(readAt) {
			omitted = omittedExhaustedWindows(prev.Windows, windows, readAt)
		}
	})
	s.noteLimitReading(id, windows, omitted, readAt)

	return limits, nil
}
