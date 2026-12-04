package modelgateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
)

// The Claude subscription (issue #20, step 5): a built-in provider kind. The
// client speaks chat completions; the backend takes Anthropic's Messages API,
// always as a stream, under a Claude Pro/Max account the owner logged in on
// the control plane. The translation and the disguise are package claude's;
// this file is the call itself: the account's token, the headers Anthropic
// requires of Claude Code, a token it refuses, a usage limit, and an error
// inside the stream. It follows 9router-go (internal/providers/providers.go
// the "claude" entry, internal/proxy/executor/claude_messages.go).

const (
	// claudeBaseURL is the backend Claude Code calls with a subscription token.
	claudeBaseURL = "https://api.anthropic.com"
	// claudeAccountRuntime is the kind of account the provider runs under.
	claudeAccountRuntime = "claude"
	// claudeAnthropicVersion is the API version Claude Code pins.
	claudeAnthropicVersion = "2023-06-01"
	// claudeUserAgent and claudeApp are how Claude Code names itself. The whole set below is what Claude Code
	// 2.1.321 (with @anthropic-ai/sdk 0.128.0 on Node 26.12.1, macOS arm64) sends, as CLIProxyAPI's
	// helps/claude_device_profile.go:23-27,630-725 and claude_executor_request.go:1840-1955 read it; a bump is one
	// edit here, and TestClaudeSendsTheFullClaudeCodeHeaderSet pins every value.
	claudeUserAgent = "claude-cli/" + claude.CLIVersion + " (external, cli)"
	claudeApp       = "cli"
	// claudePackageVersion is the SDK shipped with that Claude Code, claudeRuntimeVersion the Node it runs on, and
	// claudeStainlessTimeout the seconds the stream is given.
	claudePackageVersion   = "0.128.0"
	claudeRuntimeVersion   = "v26.12.1"
	claudeStainlessTimeout = "600"
	claudeStainlessOS      = "MacOS"
	claudeStainlessArch    = "arm64"
	// claudeBeta is the beta set Claude Code sends; oauth-2025-04-20 is what
	// lets a subscription OAuth token stand in a Bearer header (9router-go
	// providers.go, the "claude" StaticHeaders); extended-cache-ttl-2025-04-11
	// goes with the one-hour breakpoints (CLIProxyAPI, issue #397).
	claudeBeta = "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14," +
		"context-management-2025-06-27,prompt-caching-scope-2026-01-05,advanced-tool-use-2025-11-20," +
		"effort-2025-11-24,structured-outputs-2025-12-15,fast-mode-2026-02-01,redact-thinking-2026-02-12," +
		"token-efficient-tools-2026-03-28,extended-cache-ttl-2025-04-11"
)

// claudeSubscription serves chat from the Anthropic Messages backend.
type claudeSubscription struct{}

func (claudeSubscription) declared() bool { return false }

func (claudeSubscription) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: provider %q has no accounts to run under", ErrNoAccount, call.upstream.Provider)
	}

	built, err := claude.BuildRequest(call.req.raw, claude.Options{
		Model: call.upstream.Model, Session: claudeSession(call.keyID),
	})
	if err != nil {
		//nolint:nilerr // A request that cannot be translated is the client's to fix: a 400, not a failover.
		return claudeRefusal(&claude.Failure{
			Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "invalid_request", Message: err.Error(),
		}, s.svc.clock.Now()), nil
	}

	resp, err := s.underModelAccounts(
		ctx, claudeAccountRuntime, unlistedModel(call.upstream.Model), built.Session, nil, nil,
		func(token AccountToken) (*http.Response, error) {
			resp, stood, err := s.claudeCall(ctx, call.upstream.Provider, &token, built)
			if err != nil {
				return nil, err
			}

			if resp.StatusCode != http.StatusOK {
				return s.claudeRefused(ctx, token, resp, stood), nil
			}

			return s.claudeAnswer(ctx, call, token, built, resp)
		})
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", call.upstream.Provider, err)
	}

	return resp, nil
}

// claudeSession is the session a request without one is sent under, so one
// client keeps one prompt cache and one metadata session id.
func claudeSession(keyID string) string {
	if keyID == "" {
		return ""
	}

	return "claude:" + keyID
}

// claudeCall sends a built request under an account. A token Anthropic refuses
// is refreshed once and the request sent again; token is then the new one.
// stood says a 401 stood after the refresh (retryRefused).
func (s *Server) claudeCall(
	ctx context.Context, provider string, token *AccountToken, built claude.Request,
) (resp *http.Response, stood bool, err error) {
	resp, err = s.claudePost(ctx, provider, *token, built)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, false, err
	}

	return s.retryRefused(ctx, resp, token, forModel{}, true, func(fresh AccountToken) (*http.Response, error) {
		return s.claudePost(ctx, provider, fresh, built)
	})
}

// claudePost sends a built request under an account, as Claude Code would. The
// subscription token stands in the Bearer header; the body already carries the
// billing block and the fake user id (package claude).
func (s *Server) claudePost(
	ctx context.Context, provider string, token AccountToken, built claude.Request,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, s.claudeURL+"/v1/messages?beta=true", bytes.NewReader(built.Body))
	if err != nil {
		return nil, fmt.Errorf("building the request to Claude: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", claudeUserAgent)
	req.Header.Set("Anthropic-Version", claudeAnthropicVersion)
	req.Header.Set("Anthropic-Beta", claudeBeta)
	req.Header.Set("Anthropic-Dangerous-Direct-Browser-Access", "true")
	req.Header.Set("X-App", claudeApp)
	req.Header.Set("X-Stainless-Helper-Method", "stream")
	req.Header.Set("X-Stainless-Retry-Count", "0")
	req.Header.Set("X-Stainless-Lang", "js")
	req.Header.Set("X-Stainless-Runtime", "node")
	req.Header.Set("X-Stainless-Runtime-Version", claudeRuntimeVersion)
	req.Header.Set("X-Stainless-Package-Version", claudePackageVersion)
	req.Header.Set("X-Stainless-Os", claudeStainlessOS)
	req.Header.Set("X-Stainless-Arch", claudeStainlessArch)
	req.Header.Set("X-Stainless-Timeout", claudeStainlessTimeout)
	req.Header.Set("X-Client-Request-Id", claudeRequestID())

	return s.claudeDo(ctx, provider, token, req, s.client)
}

// claudeRequestID is a fresh UUIDv4 per request, as Claude Code's x-client-request-id.
func claudeRequestID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// A request id is not a secret; a time-derived one still names the request.
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", timeNowUnixNano()&0xffffffffffff)
	}

	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

// timeNowUnixNano is the clock, only for the request id's fallback.
func timeNowUnixNano() int64 { return time.Now().UnixNano() }

// claudeDo sends a request to the backend under an account and notes what the
// answer's headers say of the account's limits.
func (s *Server) claudeDo(
	ctx context.Context, provider string, token AccountToken, req *http.Request, client *http.Client,
) (*http.Response, error) {
	resp, err := s.doAccount(ctx, provider, claudeAccountRuntime, token, client, req)
	if err != nil {
		return nil, fmt.Errorf("calling Claude: %w", err)
	}

	if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Content-Type") == "application/json" {
		// The gateway's own "no node" answer: not the account's, no note of its limits.
		return resp, nil
	}

	s.noteQuota(token, resp.Header, claudeQuotaLeft)
	s.accounts.NoteAnswer(claudeAccountRuntime, token.AccountID, resp.Header)

	return resp, nil
}

// claudeRefused passes on a request Anthropic refused: its status and its body.
// The account cools down for as long as the kind of failure calls for, or, refused for good, is taken out of use
// (claudeRefusedForGood; stood says a 401 stood after the refresh).
func (s *Server) claudeRefused(
	ctx context.Context, token AccountToken, resp *http.Response, stood bool,
) *http.Response {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()

	failure := claude.ParseFailure(resp.StatusCode, body)
	code := claudeCode(failure, resp.Header)
	var windowReset bool
	failure.ResetsAt, windowReset = claudeResetsAt(resp, body, failure, s.svc.clock.Now(), code)

	if reason, ok := claudeRefusedForGood(resp.StatusCode, body, stood); !ok ||
		!s.takeAccountOff(ctx, claudeAccountRuntime, token, reason) {
		s.claudeCool(ctx, token, failure, code, windowReset)

		// A used-up window that names no reset is read now, throttled, so the
		// next request is not spent on an account still out (issue #1826):
		// 9router-go refreshes the Codex quota from wham/usage when the 429
		// carries no reset (internal/handlers/chat/fallback.go:1624-1626).
		if code == CoolingUsageLimit && !windowReset {
			s.refreshLimits(ctx, token.AccountID)
		}
	}

	out := &http.Response{
		StatusCode: failure.Status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(body)),
	}

	if retry := claudeRetryAfter(failure, s.svc.clock.Now()); retry != "" {
		out.Header.Set("Retry-After", retry)
	}

	return out
}

// claudeCool rests an account by why Anthropic refused it (issue #1335, row 3): a used-up window (usage_limit) until
// its reset, or the usage wait when none is named; a throttle (rate_limit) for the short doubling wait, or the
// Retry-After it names; anything else as every account rests (cool). A used-up window whose reset Anthropic itself
// gave rests until exactly then, past the two hours other named waits are held to (issue #1826), as 9router-go keeps
// a named quota end (internal/handlers/chat/codex_quota.go:88-95; retry_after.go:50-67: clamping a real reset
// "defeats the purpose of reporting it"). It was every 429 resting as a used-up window, an hour when no reset was
// named. opencode's classifyProviderFailure, which #1305 follows, and OmniRoute's isClaudeUsageWall
// (open-sse/services/claudeLowPriority.ts:241-246) tell the two apart the same way.
func (s *Server) claudeCool(
	ctx context.Context, token AccountToken, failure *claude.Failure, code CoolingCode, windowReset bool,
) {
	usageLimit := code == CoolingUsageLimit
	if usageLimit && windowReset && failure.ResetsAt.After(s.svc.clock.Now()) {
		s.park(ctx, claudeAccountRuntime, token, failure.ResetsAt, code, failure.Message)

		return
	}

	s.cool(ctx, claudeAccountRuntime, token, failure.Status, usageLimit, failure.ResetsAt, code, failure.Message)
}

// claudeWindowText is a Claude refusal naming one of its subscription's windows: the 5-hour or the weekly limit.
var claudeWindowText = regexp.MustCompile(
	`(?i)\b(?:5-hour|five[- ]hour|weekly|7-day|seven[- ]day)\s+(?:usage\s+)?limit`)

// The same windows named on their own, to tell which reset a refusal means.
var (
	claudeFiveHourText = regexp.MustCompile(`(?i)\b(?:5-hour|five[- ]hour)\b`)
	claudeWeeklyText   = regexp.MustCompile(`(?i)\b(?:weekly|7-day|seven[- ]day)\b`)
)

// claudeCode is why an Anthropic refusal rests the account: its 5-hour or weekly window used up when the 429 says
// `anthropic-ratelimit-unified-status: rejected` (OmniRoute open-sse/services/claudeLowPriority.ts:241-246
// isClaudeUsageWall), else what classifyFailure reads of its type, status and message. h is nil for a failure inside
// the stream.
func claudeCode(failure *claude.Failure, h http.Header) CoolingCode {
	if failure.Status == http.StatusTooManyRequests && h != nil &&
		strings.EqualFold(strings.TrimSpace(h.Get("Anthropic-Ratelimit-Unified-Status")), "rejected") {
		return CoolingUsageLimit
	}

	// A 429 whose words name the window it used up, its 5-hour or weekly limit (issue #1335, row 3, "or a named
	// window"; review of PR #1342).
	if failure.Status == http.StatusTooManyRequests && claudeWindowText.MatchString(failure.Message) {
		return CoolingUsageLimit
	}

	return classifyFailure(failure.Status, []string{failure.Type}, failure.Message)
}

// claudeAnswer turns the backend's event stream into the answer.
func (s *Server) claudeAnswer(
	ctx context.Context, call chatCall, token AccountToken, built claude.Request, resp *http.Response,
) (*http.Response, error) {
	now := s.svc.clock.Now()
	stream := claude.NewStream(s.svc.newID("chatcmpl"), now.Unix(), call.model, built.Names)

	return s.translated(ctx, call, resp, translation{
		event: stream.Event, finished: stream.Finished, completion: stream.Completion,
		failed: func() bool { return stream.Failed() != nil },
		opened: func() { s.accountState.served(token.AccountID) },
		refusal: func(rest bool) *http.Response {
			failure := stream.Failed()
			if failure == nil {
				failure = &claude.Failure{
					Status: http.StatusBadGateway, Type: typeServer, Code: "upstream_truncated",
					Message: "Claude ended its answer early",
				}
			}

			if rest {
				s.claudeCool(ctx, token, failure, claudeCode(failure, nil), false)
			}

			return claudeRefusal(failure, now)
		},
	})
}

// claudeRefusal is an error of the backend as an answer in OpenAI's shape.
func claudeRefusal(failure *claude.Failure, now time.Time) *http.Response {
	var body errorBody

	body.Error.Message, body.Error.Type, body.Error.Code = failure.Message, failure.Type, failure.Code
	if body.Error.Type == "" {
		body.Error.Type = typeServer
	}

	encoded, _ := json.Marshal(body) //nolint:errchkjson // A struct of strings always encodes.
	resp := &http.Response{
		StatusCode: failure.Status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(encoded)),
	}

	if retry := claudeRetryAfter(failure, now); retry != "" {
		resp.Header.Set("Retry-After", retry)
	}

	return resp
}

// claudeResetsAt reads when a refusal ends: for a used-up window (usage_limit), the end of the window Anthropic names,
// and windowReset says so; else the reset the other headers or the words name, as every adapter reads one
// (providerReset). Anthropic names the window's reset on every answer, so a throttle reading it would rest to the
// window's end (issue #1335, row 3).
func claudeResetsAt(
	resp *http.Response, body []byte, failure *claude.Failure, now time.Time, code CoolingCode,
) (time.Time, bool) {
	if code == CoolingUsageLimit {
		if at, ok := claudeWindowReset(resp.Header, failure.Message, now); ok {
			return at, true
		}
	}

	return providerReset(resp.Header, body, now), false
}

// claudeWindowReset is the end of the used-up window, from the unified reset
// and the 5-hour and weekly windows' own resets (Unix seconds, as
// LimitsInHeaders reads them). The latest of them is kept: when both windows
// are spent the account stays out until the later one starts again, which is
// the weekly reset (issue #1826). A window counts when its utilization is
// 100 % or when the refusal names it, so a weekly refusal with the unified
// reset naming the sooner 5-hour window still rests to the week; zero when
// Anthropic names none.
func claudeWindowReset(h http.Header, message string, now time.Time) (time.Time, bool) {
	var at time.Time

	consider := func(value string) {
		if secs, ok := claude.RetrySeconds(value); ok {
			if reset := time.Unix(int64(secs), 0); reset.After(now) && reset.After(at) {
				at = reset
			}
		}
	}

	consider(h.Get("Anthropic-Ratelimit-Unified-Reset"))

	for _, window := range []struct {
		prefix string
		text   *regexp.Regexp
	}{
		{"Anthropic-Ratelimit-Unified-5h-", claudeFiveHourText},
		{"Anthropic-Ratelimit-Unified-7d-", claudeWeeklyText},
	} {
		used, err := strconv.ParseFloat(strings.TrimSpace(h.Get(window.prefix+"Utilization")), 64)
		if (err == nil && used >= 1) || window.text.MatchString(message) {
			consider(h.Get(window.prefix + "Reset"))
		}
	}

	return at, !at.IsZero()
}

func claudeRetryAfter(failure *claude.Failure, now time.Time) string {
	if failure.ResetsAt.IsZero() || !failure.ResetsAt.After(now) {
		return ""
	}

	return strconv.Itoa(int(failure.ResetsAt.Sub(now).Seconds()) + 1)
}
