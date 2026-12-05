package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/cloudcode"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/antigravity"
)

// The Antigravity subscription (issue #20, step 4): a built-in provider kind
// that serves Gemini, Claude and gpt-oss models from a Google account the
// owner logged in on the control plane. The translation is package
// antigravity's; this file is the call itself and what an account's health
// needs: the project and the IDE's user agent, a limit on requests in
// flight, a model that waits for its quota, and an account Google suspended.
//
// Antigravity's terms name this use as a breach that may end the account;
// the owner chose to build it knowing that. The call sends what the
// references and Google's own client send, with nothing added to pass for the
// IDE beyond its user agent. Followed: Google's Gemini CLI
// (utils/googleQuotaErrors.ts, the kinds of 429), omp and the opencode
// plugin (their waits), 9router-go (the limit of requests in flight,
// internal/connlimit; a suspended account, providers/errorclassify.go).

const (
	antigravityRuntime = "antigravity"
	// An account runs one request at once; up to antigravityQueueDepth more
	// wait their turn, each at most antigravityQueueWait, and the rest are
	// refused. Parallel calls on one account were answered 429
	// RESOURCE_EXHAUSTED, which parks the account for every model; in
	// sequence they never fail (9router-go internal/handlers/chat/
	// antigravity_connlimit.go, issue #1959).
	antigravityQueueDepth = 8
	antigravityQueueWait  = 2 * time.Minute
	// How long a model of an account waits when the backend does not say:
	// omp's and the opencode plugin's numbers.
	antigravityQuotaWait = 30 * time.Minute
	antigravityRateWait  = 30 * time.Second
	// A wait this long or longer is a quota that is used up, not a rate
	// limit (Google's client, MAX_RETRYABLE_DELAY_SECONDS).
	antigravityLongWait = 5 * time.Minute
	// antigravitySuspended is how long a suspended account is left alone
	// before it is tried again (9router-go).
	antigravitySuspended = 24 * time.Hour
	// antigravityVerify is how long an account Google wants verified is left
	// alone when the accounts keep no mark of it (the opencode plugin); the
	// control plane's do, on a growing schedule (verifications).
	antigravityVerify = 10 * time.Minute
)

// antigravitySubscription serves chat from Google's Cloud Code backend.
type antigravitySubscription struct{}

func (antigravitySubscription) declared() bool { return false }

// antigravityState is what the gateway remembers of Antigravity accounts
// while it runs: the models that wait, and the requests in flight. It is in
// memory, as in every reference: a restart forgets it and the backend says it
// again.
type antigravityState struct {
	identity *cloudcode.Identity

	mu        sync.Mutex
	waiting   map[string]Rest             // account and quota group (gemini, 3p, all) to when it is free, and why it waits
	slots     map[string]*antigravitySlot // account to the request running and those waiting
	queueWait time.Duration
	// refusals are request bodies Antigravity refused with 429, by fingerprint, until when they are answered
	// locally instead of sent again (issue #1841).
	refusals map[string]antigravityRefusal
}

func newAntigravityState(manifestURL string, now func() time.Time) *antigravityState {
	return &antigravityState{
		identity: cloudcode.NewIdentity(manifestURL, now), waiting: map[string]Rest{},
		slots: map[string]*antigravitySlot{}, queueWait: antigravityQueueWait,
		refusals: map[string]antigravityRefusal{},
	}
}

// antigravitySlot is one account's single place and the requests waiting for it, in arrival order.
type antigravitySlot struct {
	queue []chan struct{} // each is closed when the place passes to its request
}

// antigravityEntry is how enter ended.
type antigravityEntry int

const (
	antigravityEntered antigravityEntry = iota
	antigravityCooling                  // the model waits: until says when
	antigravityQueueFull
	antigravityTimedOut // it waited its whole time and the place did not come
	antigravityGone     // the client went away
	antigravityWorker   // a native agy worker runs the account
)

// enter takes the account's place for a request on a model: at once when it is free, else after the requests ahead
// of it, or it says why not (the model waits, the queue is full, the client left).
func (a *antigravityState) enter(
	ctx context.Context, account, model string, now func() time.Time,
) (until time.Time, result antigravityEntry) {
	if until = a.cooling(account, model, now()); !until.IsZero() {
		return until, antigravityCooling
	}

	if result = a.acquire(ctx, account); result != antigravityEntered {
		return time.Time{}, result
	}

	// It may have waited while the model began to rest: the next account serves it.
	if until = a.cooling(account, model, now()); !until.IsZero() {
		a.leave(account)

		return until, antigravityCooling
	}

	return time.Time{}, antigravityEntered
}

func (a *antigravityState) cooling(account, model string, now time.Time) time.Time {
	return a.groupRest(account, antigravityQuotaGroup(model), now).Until
}

// groupRest returns the active cooldown for (account, group), checking the
// account-wide "all" bucket too; when group is "all", any cooling group blocks
// (From: Orca f696224dc28, src/main/antigravity/agy-quota-group.ts:68-87).
func (a *antigravityState) groupRest(account string, group agyQuotaGroup, now time.Time) Rest {
	a.mu.Lock()
	defer a.mu.Unlock()

	active := func(g agyQuotaGroup) Rest {
		key := agyCooldownKey(account, g)
		rest := a.waiting[key]
		if !rest.Until.After(now) {
			delete(a.waiting, key)

			return Rest{}
		}

		return rest
	}

	best := active(agyGroupAll)

	if group == agyGroupAll {
		for _, g := range []agyQuotaGroup{agyGroupGemini, agyGroup3P} {
			if r := active(g); r.Until.After(best.Until) {
				best = r
			}
		}

		return best
	}

	if r := active(group); r.Until.After(best.Until) {
		best = r
	}

	return best
}

func (a *antigravityState) acquire(ctx context.Context, account string) antigravityEntry {
	a.mu.Lock()

	slot := a.slots[account]
	if slot == nil {
		a.slots[account] = &antigravitySlot{}
		a.mu.Unlock()

		return antigravityEntered
	}

	if len(slot.queue) >= antigravityQueueDepth {
		a.mu.Unlock()

		return antigravityQueueFull
	}

	turn := make(chan struct{})
	slot.queue = append(slot.queue, turn)
	a.mu.Unlock()

	// A request that must wait first frees the places of other accounts it still holds for its breaker outcome:
	// held while it waits, two requests moving on to each other's account would wait for each other to the timeout
	// (review of PR #1978).
	freeHeldSlots(ctx)

	timer := time.NewTimer(a.queueWait)
	defer timer.Stop()

	select {
	case <-turn:
		return antigravityEntered
	case <-ctx.Done():
	case <-timer.C:
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	select {
	case <-turn:
		// The place passed just now: it is this request's.
		return antigravityEntered
	default:
	}

	if slot := a.slots[account]; slot != nil {
		slot.queue = slices.DeleteFunc(slot.queue, func(c chan struct{}) bool { return c == turn })
	}

	if ctx.Err() == nil {
		return antigravityTimedOut
	}

	return antigravityGone
}

// leave gives the account's place to the request that has waited longest, or frees it.
func (a *antigravityState) leave(account string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.passLocked(account)
}

func (a *antigravityState) passLocked(account string) {
	slot := a.slots[account]
	if slot == nil {
		return
	}

	if len(slot.queue) == 0 {
		delete(a.slots, account)

		return
	}

	next := slot.queue[0]
	slot.queue = slot.queue[1:]
	close(next)
}

func (a *antigravityState) wait(account, model string, rest Rest) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if key := agyCooldownKey(account, antigravityQuotaGroup(model)); rest.Until.After(a.waiting[key].Until) {
		a.waiting[key] = rest
	}
}

func (a *antigravityState) modelReset(account, model string, now time.Time) Rest {
	return a.groupRest(account, antigravityQuotaGroup(model), now)
}

func (antigravitySubscription) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: provider %q has no accounts to run under", ErrNoAccount, call.upstream.Provider)
	}

	model := call.upstream.Model
	now := s.svc.clock.Now()

	// An account near the end of its quota for this model is used after the others.
	nearQuota := func(token AccountToken) bool { return s.accountState.nearQuota(token.AccountID, model, now) }
	modelReset := func(account string) Rest { return s.antigravity.modelReset(account, model, s.svc.clock.Now()) }

	// Antigravity carries no per-account prompt cache through the gateway, so it
	// round-robins (session empty) and leans on nearQuota ranking instead.
	// A provider whose mode is agy has its turns run by the official CLI on the nodes (issue #1867); the accounts,
	// their order and their waits are the same.
	var attempt func(ctx context.Context, call chatCall, token AccountToken) (*http.Response, error)

	if s.usesAgy(ctx, call.upstream.Provider) {
		attempt = s.agyAttempt
	} else {
		// A body Google already refused with 429 is answered locally until its
		// block ends, whichever account is next in turn: the budget below spans
		// the accounts, so its block does too (issue #1841, OmniRoute's
		// antigravity429Guard.ts:17-26).
		fingerprint := antigravity429Fingerprint(call.upstream.Provider, model, call.req.raw)
		if remaining, strikes, blocked := s.antigravity.blocked(fingerprint, now); blocked {
			return antigravityRefusalAnswer(remaining, strikes), nil
		}

		// One request spends a budget of upstream 429s before the refusal goes
		// back to the caller (OmniRoute's antigravity429Guard.ts).
		budget := &antigravity429Spent{max: antigravity429Budget, fingerprint: fingerprint}
		attempt = func(ctx context.Context, call chatCall, token AccountToken) (*http.Response, error) {
			return s.antigravityAttempt(ctx, call, token, budget)
		}
	}

	resp, err := s.underModelAccounts(ctx, antigravityRuntime, listedModel(model), "", nearQuota, modelReset,
		func(token AccountToken) (*http.Response, error) {
			return attempt(ctx, call, token)
		})
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", call.upstream.Provider, err)
	}

	return resp, nil
}

// antigravityEnter takes the account's place for a request, waiting its turn. It says entered once the request
// may go; else the answer to give: 429 when the model rests, the queue is full or a native agy worker runs the
// account, an error when the client left.
func (s *Server) antigravityEnter(
	ctx context.Context, accountID, model string,
) (entered bool, resp *http.Response, err error) {
	until, entry := s.admit(ctx, accountID, model)
	switch entry {
	case antigravityEntered:
		return true, nil, nil
	case antigravityCooling:
		// The clock is read after the wait: the time it spent in the queue is not the model's rest.
		return false, openAIError(http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded",
			"the Antigravity account's quota for this model is used up", until.Sub(s.svc.clock.Now())), nil
	case antigravityGone:
		return false, nil, ctx.Err()
	case antigravityTimedOut:
		return false, openAIError(http.StatusTooManyRequests, "rate_limit_error", "queue_timeout",
			"the request waited its turn on the Antigravity account too long", time.Second), nil
	case antigravityWorker:
		return false, openAIError(http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded",
			"a native agy worker runs the Antigravity account", time.Second), nil
	default:
		return false, openAIError(http.StatusTooManyRequests, "rate_limit_error", "queue_full",
			"the Antigravity account's queue of requests is full", time.Second), nil
	}
}

// antigravityAttempt serves a request under one account.
func (s *Server) antigravityAttempt(
	ctx context.Context, call chatCall, token AccountToken, budget *antigravity429Spent,
) (*http.Response, error) {
	model := call.upstream.Model
	accountID := token.AccountID

	if entered, resp, err := s.antigravityEnter(ctx, accountID, model); !entered {
		return resp, err
	}

	release := sync.OnceFunc(func() { s.antigravity.leave(accountID) })

	// The breaker was read before the wait; it may have opened while this request queued, so it is read again
	// now that the place is held (review of PR #1978).
	if retryAfter, open := s.modelBreakers.blocked(call.upstream.Provider, model); open {
		release()

		return openAIError(http.StatusServiceUnavailable, typeServer, codeModelCircuitOpen,
			"the model's circuit breaker is open", retryAfter), nil
	}

	built, err := antigravity.BuildRequest(call.req.raw, antigravity.Options{
		Model: model, Project: token.Project, RequestID: "agent-" + cacheKey(s.svc.newID("req")),
		SystemReplacements: s.svc.antigravityReplacements(ctx),
	})
	if err != nil {
		release()

		// A request that cannot be translated is the client's to fix: it
		// gets a 400, not a failover.
		return openAIError(http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error(), 0), nil
	}

	resp, err := s.antigravityPost(ctx, call.upstream.Provider, token, built)
	// A token the backend refuses is refreshed once, and the request sent again.
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		resp, err = s.retryRefusedAccount(ctx, resp, &token, listedModel(model), true,
			func(fresh AccountToken) (*http.Response, error) {
				return s.antigravityPost(ctx, call.upstream.Provider, fresh, built)
			})
	}

	if err != nil {
		slotsAfterOutcome(ctx, release)
		if errors.Is(err, ErrAccountResting) {
			// Marked meanwhile by another request (issue #822): the next account serves this one.
			return antigravityResting(), nil
		}

		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		_ = resp.Body.Close()

		// The place is kept until the refusal is recorded, so the request next in line sees the account rest.
		// The breaker is told the outcome before the next request takes the place (slotsAfterOutcome).
		defer slotsAfterOutcome(ctx, release)

		failure := antigravity.ParseFailure(resp.StatusCode, body)
		if failure.Status == http.StatusTooManyRequests {
			// The wait Google names in its headers comes first, its words after (issue #1841, OmniRoute's
			// executors/antigravity.ts:1816-1835, parseRetryHeaders).
			if at := headerReset(resp.Header, s.svc.clock.Now()); !at.IsZero() {
				failure.RetryAfter = at.Sub(s.svc.clock.Now())
			}
		}

		// After two upstream 429s the refusal goes back to the caller, and the
		// body is blocked until its next try, so an identical re-send reaches
		// Google zero times (issue #1841, OmniRoute's antigravity429Guard.ts).
		if failure.Status == http.StatusTooManyRequests && budget.spend() {
			drain(s.antigravityRefused(ctx, token, model, failure))

			block, strikes := s.antigravity.rememberRefusal(budget.fingerprint, failure.RetryAfter,
				s.svc.clock.Now())

			return antigravityRefusalAnswer(block, strikes), nil
		}

		return s.antigravityRefused(ctx, token, model, failure), nil
	}

	// The account's quota orders the accounts: it is read at the 200, apart from its failures in a row, which are
	// forgotten once the answer is over (issue #1621, review of PR #1627).
	s.readQuota(ctx, token.AccountID)

	stream := antigravity.NewStream(s.svc.newID("chatcmpl"), s.svc.clock.Now().Unix(), call.model, built.Names)

	return s.translated(ctx, call, resp, translation{
		event: stream.Event, finished: stream.Finished, completion: stream.Completion,
		failed:  func() bool { return stream.Failed() != nil },
		release: release,
		opened:  func() { s.accountState.served(token.AccountID) },
		// A 200 is not yet a success: the mark of an account to verify is
		// cleared only once its answer has ended well (issue #822), and so is
		// the appeal link of one Google suspended (issue #1841).
		succeeded: func() { s.antigravitySucceeded(ctx, token) },
		refusal: func(rest bool) *http.Response {
			failure := stream.Failed()
			if failure == nil {
				failure = &antigravity.Failure{
					Status: http.StatusBadGateway, Code: "upstream_truncated", Message: "Antigravity ended its answer early",
				}
			}

			if !rest {
				// What antigravityRefused answers for an answer that ended early, with nothing rested (issue #1621).
				return openAIError(failure.Status, typeServer, failure.Code, failure.Message, 0)
			}

			return s.antigravityRefused(ctx, token, model, failure)
		},
	})
}

// antigravityPost sends a built request under an account, with the IDE's
// user agent and no other Google header.
func (s *Server) antigravityPost(
	ctx context.Context, provider string, token AccountToken, built antigravity.Request,
) (*http.Response, error) {
	address := s.antigravityURL + "/" + cloudcode.APIVersion + ":streamGenerateContent?alt=sse"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(built.Body))
	if err != nil {
		return nil, fmt.Errorf("building the request to Antigravity: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", s.antigravity.identity.UserAgent(ctx))
	cloudcode.ScrubHeaders(req.Header)

	if err := s.checkAntigravityVerification(ctx, token); err != nil {
		return nil, err
	}

	resp, err := s.doAccount(ctx, provider, antigravityRuntime, token, s.client, req)
	if err != nil {
		return nil, fmt.Errorf("calling Antigravity: %w", err)
	}

	return resp, nil
}

// antigravityRefused does what a refusal calls for and gives the client the
// error in OpenAI's shape.
//
//   - A window of the model's group that the account's limits say is used
//     up (issue #576): the model waits until the window resets.
//   - A quota that is used up: that model of that account waits until the
//     reset, half an hour when the backend names none.
//   - A rate limit: the model waits as long as the backend asks.
//   - No capacity at Google: nothing waits; the model's next target is tried.
//   - A suspended account: the account is taken out of use and its cooldown
//     says why, with Google's link, for `accounts list`. One to verify is
//     marked with the link, and rests until its next try (issue #822). The
//     answer is a 503, so the next account, or the model's next target, serves
//     the request.
func (s *Server) antigravityRefused(
	ctx context.Context, token AccountToken, model string, f *antigravity.Failure,
) *http.Response {
	now := s.svc.clock.Now()
	wait := f.RetryAfter

	var usedUp time.Time
	if f.Status == http.StatusTooManyRequests {
		// A window at or below two percent remaining is a cutoff until its reset (issue #1841, OmniRoute's
		// quotaPreflight.ts); a fully used-up window does the same (issue #576).
		if q, ok := s.accounts.(quotaCutoff); ok {
			usedUp = q.QuotaCutoffUntil(ctx, token.AccountID, model)
		}

		if usedUp.IsZero() {
			if q, ok := s.accounts.(groupQuota); ok {
				usedUp = q.UsedUpUntil(ctx, token.AccountID, model)
			}
		}
	}

	switch {
	case f.UntypedDenial && f.Reason == "":
		// A legacy reason-only denial proves the refusal only: the request
		// stops here and nothing of the account changes (issue #1841,
		// CLIProxyAPI's parseAntigravityTOSViolationForStatus).
		return openAIRequestScopedError(f.Status, f.Code, f.Message)
	case f.Reason == antigravity.ReasonTermsViolation:
		s.antigravitySuspended(ctx, token, f)

		return openAIError(http.StatusServiceUnavailable, typeServer, "account_suspended",
			"Google has suspended the Antigravity account", 0)
	case f.Reason == antigravity.ReasonVerification:
		s.antigravityNeedsVerification(ctx, token, f)

		return antigravityResting()
	case !usedUp.IsZero():
		wait = usedUp.Sub(now)
		s.antigravity.wait(token.AccountID, model, Rest{Until: usedUp, Code: antigravityRestCode(f, CoolingUsageLimit),
			Reason: f.Message})
	case f.Reason == antigravity.ReasonNoCapacity:
		// Nothing of the account's is used up: Google has no room for the model.
	case f.Status != http.StatusTooManyRequests:
		// Not a limit of a model: the account cools down as any account
		// does after such a failure (accounts.go).
		s.cool(ctx, antigravityRuntime, token, f.Status, false, time.Time{}, antigravityCode(f), f.Message)
	case f.Reason == antigravity.ReasonQuotaExhausted || wait >= antigravityLongWait:
		// A quota used up, as omp reads QUOTA_EXHAUSTED and a RATE_LIMIT_EXCEEDED of five minutes or more
		// (packages/ai/src/error/rate-limit.ts; test rate-limit-utils.test.ts:338-348): a usage limit.
		if wait <= 0 {
			wait = antigravityQuotaWait
		}

		code := antigravityRestCode(f, CoolingUsageLimit)
		if ownersToFix(code) {
			// The credits balance spent: the usage wait, however long the delay Google names (issue #1335, row 4;
			// review round 2 of PR #1342).
			wait = ownersWait(now, now.Add(wait))
		}

		s.antigravity.wait(token.AccountID, model, Rest{Until: now.Add(wait), Code: code, Reason: f.Message})
	default:
		if wait <= 0 {
			wait = antigravityRateWait
		}

		code := antigravityRestCode(f, CoolingRateLimit)
		if ownersToFix(code) {
			// The credits balance spent: the usage wait, as any rest only the owner ends (issue #1335, row 4).
			wait = ownersWait(now, now.Add(wait))
		}

		s.antigravity.wait(token.AccountID, model, Rest{Until: now.Add(wait), Code: code, Reason: f.Message})
	}

	kind := typeServer
	if f.Status == http.StatusTooManyRequests {
		kind = "rate_limit_error"
	} else if f.Status < http.StatusInternalServerError {
		kind = typeInvalidRequest
	}

	return openAIError(f.Status, kind, f.Code, f.Message, wait)
}

// antigravityCode is why an Antigravity refusal rests the account (classifyFailure): Google's status word and the
// reason of its details, then the HTTP status and the message.
func antigravityCode(f *antigravity.Failure) CoolingCode {
	return classifyFailure(f.Status, []string{f.Code, f.Reason}, f.Message)
}

// antigravityLimitCode is why an Antigravity refusal rests, read as antigravityRefused labels its waits: on a 429 a
// used-up quota (QUOTA_EXHAUSTED, or a delay of antigravityLongWait or more, as omp reads a long RATE_LIMIT_EXCEEDED,
// rate-limit-utils.test.ts:338-348), else a throttle, either billing when the credits balance is spent; any other
// refusal as classifyFailure reads it.
func antigravityLimitCode(f *antigravity.Failure, wait time.Duration) CoolingCode {
	if f.Status != http.StatusTooManyRequests {
		return antigravityCode(f)
	}

	if f.Reason == antigravity.ReasonQuotaExhausted || wait >= antigravityLongWait {
		return antigravityRestCode(f, CoolingUsageLimit)
	}

	return antigravityRestCode(f, CoolingRateLimit)
}

// antigravityRestCode is why a model of an Antigravity account waits after a 429: what the wait's own branch says
// (fallback, a used-up quota or a throttle), unless the shared reading finds the credits balance spent
// (INSUFFICIENT_G1_CREDITS_BALANCE, omp rate-limit-utils.test.ts:357-363), which is billing whatever the wait. The
// wait itself is the branch's, as before #1305 (row 8).
func antigravityRestCode(f *antigravity.Failure, fallback CoolingCode) CoolingCode {
	if code := antigravityCode(f); code == CoolingBilling {
		return code
	}

	return fallback
}

// groupQuota is what the accounts can tell of Antigravity's groups (issue #576): until when a window of a model's
// group is used up, zero when none is or nothing is known. 9router-go blocks a group's models the same way
// (internal/handlers/chat/antigravity_quota.go, IsAntigravityModelBlocked).
type groupQuota interface {
	UsedUpUntil(ctx context.Context, accountID, model string) time.Time
}

// verifications is what the accounts keep of an account Google wants verified
// (issue #822): a mark with Google's link, which keeps the account out of use
// until its next try on a growing schedule, and its clearing once a call works.
type verifications interface {
	NeedsVerification(ctx context.Context, token AccountToken, url, message string) (time.Time, error)
	Verified(ctx context.Context, token AccountToken) error
}

// appeals is what the accounts keep of an account Google suspended for its
// terms (issue #1841): the link to appeal it, shown on the accounts page, and
// its clearing once a call works. It is never written to a log.
type appeals interface {
	Appeal(ctx context.Context, token AccountToken, url string) error
	AppealCleared(ctx context.Context, token AccountToken) error
}

// quotaCutoff is what the accounts say of a window of a model's quota that is
// nearly used up (issue #1841): until its reset, when the model of that
// account rests. Zero when no window is at or below the cutoff, or nothing is
// known.
type quotaCutoff interface {
	QuotaCutoffUntil(ctx context.Context, accountID, model string) time.Time
}

type verificationChecker interface {
	CheckVerification(ctx context.Context, token AccountToken) error
}

func (s *Server) checkAntigravityVerification(ctx context.Context, token AccountToken) error {
	if accounts, ok := s.accounts.(verificationChecker); ok {
		return accounts.CheckVerification(ctx, token)
	}

	return nil
}

// antigravityNeedsVerification marks an account Google wants verified, so the
// gateway passes it over until its next try; accounts that keep no mark park
// it for ten minutes instead.
func (s *Server) antigravityNeedsVerification(ctx context.Context, token AccountToken, f *antigravity.Failure) {
	v, ok := s.accounts.(verifications)
	if !ok {
		s.antigravityPark(ctx, token, s.svc.clock.Now().Add(antigravityVerify),
			"Google asks for the account to be verified", f)

		return
	}

	if _, err := v.NeedsVerification(context.WithoutCancel(ctx), token, f.ValidationURL, f.Message); err != nil {
		s.logger.ErrorContext(ctx, "marking an Antigravity account to verify",
			slog.String("event", "modelgateway.antigravity_verify_mark_failed"),
			slog.String("account_id", token.AccountID), slog.String("error", err.Error()))
	}
}

// antigravitySucceeded clears what a call that works says is no longer true of
// an account: the mark of one Google wanted verified (issue #822) and the
// appeal link of one it suspended (issue #1841).
func (s *Server) antigravitySucceeded(ctx context.Context, token AccountToken) {
	s.antigravityVerified(ctx, token)

	if token.AppealURL == "" {
		return
	}

	a, ok := s.accounts.(appeals)
	if !ok {
		return
	}

	if err := a.AppealCleared(context.WithoutCancel(ctx), token); err != nil {
		s.logger.ErrorContext(ctx, "clearing an Antigravity account's appeal link",
			slog.String("event", "modelgateway.antigravity_appeal_clear_failed"),
			slog.String("account_id", token.AccountID), slog.String("error", err.Error()))
	}
}

// antigravityAppeal keeps Google's link to appeal an account it suspended, for
// the accounts page. It is never logged.
func (s *Server) antigravityAppeal(ctx context.Context, token AccountToken, url string) {
	if url == "" {
		return
	}

	a, ok := s.accounts.(appeals)
	if !ok {
		return
	}

	if err := a.Appeal(context.WithoutCancel(ctx), token, url); err != nil {
		s.logger.ErrorContext(ctx, "keeping an Antigravity account's appeal link",
			slog.String("event", "modelgateway.antigravity_appeal_failed"),
			slog.String("account_id", token.AccountID), slog.String("error", err.Error()))
	}
}

// antigravityVerified clears the mark of an account Google wanted verified,
// on the first call that works under it.
func (s *Server) antigravityVerified(ctx context.Context, token AccountToken) {
	v, ok := s.accounts.(verifications)
	if !ok || !(token.Verifying || token.VerificationRetry != nil && token.VerificationRetry.Load() != 0) {
		return
	}

	if err := v.Verified(context.WithoutCancel(ctx), token); err != nil {
		s.logger.ErrorContext(ctx, "clearing an Antigravity account's verification",
			slog.String("event", "modelgateway.antigravity_verify_clear_failed"),
			slog.String("account_id", token.AccountID), slog.String("error", err.Error()))
	}
}

// antigravityResting is the answer of an account that may not be used before
// its next try: a 503, so the next account, or the model's next target, serves.
func antigravityResting() *http.Response {
	return openAIError(http.StatusServiceUnavailable, typeServer, "account_verification_required",
		"Google asks for the Antigravity account to be verified", 0)
}

// antigravitySuspended takes an account Google suspended for its terms
// (a typed TOS_VIOLATION) out of use until the owner turns it on again, with
// its appeal link kept on it, as CLIProxyAPI keeps the credential disabled
// across restarts until the operator re-enables it
// (sdk/cliproxy/auth/antigravity_tos_filestore_test.go:118; issue #1841,
// review of PR #1862). Accounts that cannot be taken off rest a day instead
// (9router-go).
func (s *Server) antigravitySuspended(ctx context.Context, token AccountToken, f *antigravity.Failure) {
	const reason = "suspended by Google for its terms of service"

	if _, ok := s.accounts.(RefusedAccounts); ok {
		// The link is kept on the account and shown there, never in the reason
		// or a log (OmniRoute's antigravityVerification.ts).
		s.antigravityAppeal(ctx, token, f.URL)

		if s.takeAccountOff(ctx, antigravityRuntime, token, antigravity.ReasonTermsViolation+": "+reason) {
			return
		}
	}

	// antigravityPark keeps the link too.
	s.antigravityPark(ctx, token, s.svc.clock.Now().Add(antigravitySuspended), reason, f)
}

// antigravityPark takes an account out of use until a time, with the reason
// the owner will read.
func (s *Server) antigravityPark(
	ctx context.Context, token AccountToken, until time.Time, reason string, f *antigravity.Failure,
) {
	// The link is kept on the account and shown there, never in the reason or
	// a log (issue #1841, OmniRoute's antigravityVerification.ts).
	s.antigravityAppeal(ctx, token, f.URL)

	// Suspended, or to be verified: Google refuses the account itself (403), a refused sign-in as classifyFailure
	// reads a 403.

	s.logger.ErrorContext(ctx, "an Antigravity account was taken out of use",
		slog.String("event", "modelgateway.antigravity_account_parked"), slog.String("account_id", token.AccountID),
		slog.String("reason", f.Reason), slog.Time("until", until))

	err := s.accounts.CoolDown(context.WithoutCancel(ctx), antigravityRuntime, token.AccountID, until, CoolingAuth,
		reason)
	if err != nil {
		s.logger.ErrorContext(ctx, "parking an Antigravity account",
			slog.String("event", "modelgateway.antigravity_park_failed"), slog.String("account_id", token.AccountID),
			slog.String("error", err.Error()))
	}
}

// antigravityRefusalAnswer is the local 429 for a body Antigravity refused
// with 429, until its block ends (issue #1841, OmniRoute's
// buildAntigravityRefusalReplayResponse). cooling_code unknown tells the
// gateway this is a verdict on the request, not on the account: the next
// account is not tried and nothing cools.
func antigravityRefusalAnswer(block time.Duration, strikes int) *http.Response {
	seconds := max(1, int((block+time.Second-1)/time.Second))

	var body errorBody

	body.Error.Code, body.Error.Type = antigravityRequestRefusedCode, "rate_limit_error"
	body.Error.CoolingCode = CoolingUnknown
	body.Error.Message = fmt.Sprintf(
		"Antigravity refused this exact request with 429 RESOURCE_EXHAUSTED and the gateway is not resending it "+
			"to Antigravity for another %ds (repeat %d), to avoid hammering the upstream. If the account still has "+
			"quota, the upstream is refusing the request content itself; change the request or use another provider.",
		seconds, strikes)

	encoded, _ := json.Marshal(body) //nolint:errchkjson // A struct of strings always encodes.

	return &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"Content-Type": {"application/json"}, "Retry-After": {strconv.Itoa(seconds)},
		},
		Body: io.NopCloser(bytes.NewReader(encoded)),
	}
}

// openAIRequestScopedError is a refusal of the request itself: it is given to
// the caller with cooling_code unknown, so no other account is tried and
// nothing of the account changes (issue #1841).
func openAIRequestScopedError(status int, code, message string) *http.Response {
	if status < http.StatusBadRequest || status > 599 {
		status = http.StatusForbidden
	}

	kind := typeInvalidRequest
	if status >= http.StatusInternalServerError {
		kind = typeServer
	}

	var body errorBody

	body.Error.Message, body.Error.Type, body.Error.Code = message, kind, code
	body.Error.CoolingCode = CoolingUnknown

	encoded, _ := json.Marshal(body) //nolint:errchkjson // A struct of strings always encodes.

	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(encoded)),
	}
}

// openAIError is an error as an answer in OpenAI's shape, with the wait the
// client should observe when there is one.
func openAIError(status int, kind, code, message string, retryAfter time.Duration) *http.Response {
	var body errorBody

	body.Error.Message, body.Error.Type, body.Error.Code = message, kind, code

	encoded, _ := json.Marshal(body) //nolint:errchkjson // A struct of strings always encodes.
	resp := &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(encoded)),
	}

	if retryAfter > 0 {
		resp.Header.Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
	}

	return resp
}
