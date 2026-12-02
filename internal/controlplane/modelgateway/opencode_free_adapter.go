package modelgateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/opencodefree"
)

// OpenCode Free (issue #1706): OpenCode's free models, a built-in provider served as opencode-free/<model> with no
// account and no key. The free tier answers only OpenCode's own CLI, sent by Bun's fetch, so the gateway sends each
// request as the CLI would (opencodefree: body, headers) to a Bun relay on the control plane's host, loopback only,
// which re-sends it to opencode.ai unchanged (deploy/controlplane/opencode-free-relay.ts, copied from OmniRoute's
// scripts/ops/opencode-free-relay.ts). Issue #1706's design, decision by decision, with what each is learned from:
//
//   - chat completions only, at /inference/v1/chat/completions under the relay (decision 3; OmniRoute
//     opencodeFreeTierContract.ts prepareRelayRequest serves only the openai format, opencodeRelay.ts
//     freeTierDispatchBase);
//   - the answer, always a stream upstream, has the calls to the CLI's injected tools taken out (decision 6,
//     OmniRoute opencodeInjectedToolFilter.ts) and is rebuilt as one completion for a caller that asked for JSON
//     (decision 7, OmniRoute rebuildJsonFromForcedStream; translated here);
//   - a 429 FreeUsageLimitError or 403 FreeTierError rests the model, not an account, which there is none of, and
//     the request moves on to the next target and the Bot's fallbacks, never sent again in the same shape (decision
//     8, OmniRoute opencodeFreeTierRetry.ts handleLoopFreeTierRefusal: "the request, not the account, was
//     rejected"; this gateway's botFallbacks);
//   - its usage is recorded at cost 0 (decision 9, usage_cost.go).

const (
	// openCodeFreeKind is the provider kind (profilestore.ProviderOpenCodeFree).
	openCodeFreeKind = "opencode_free"
	// openCodeFreeRelayURL is where the relay listens: OmniRoute's relay's defaults, OPENCODE_FREE_RELAY_HOST
	// 127.0.0.1 and OPENCODE_FREE_RELAY_PORT 20199 (scripts/ops/opencode-free-relay.ts), which the relay's unit keeps
	// (deploy/controlplane/setup-controlplane.sh).
	openCodeFreeRelayURL = "http://127.0.0.1:20199"
	// freeModelRest is how long a refused free model rests when OpenCode names no reset: 9router-go's cooldown for a
	// refusal (refusedCooldown), as long as an account rests after a 401, 402 or 403.
	freeModelRest = refusedCooldown
)

// openCodeFree serves chat from OpenCode's free models through the relay.
type openCodeFree struct{}

func (openCodeFree) declared() bool { return false }

func (openCodeFree) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	model := call.upstream.Model
	now := s.svc.clock.Now()

	if rest := s.freeRests.of(model, now); !rest.Until.IsZero() {
		// No account rests, the model does: the next target is tried, as for a model every account of which rests.
		return nil, &CoolingError{Until: rest.Until, Code: rest.Code, Reason: rest.Reason}
	}

	raw, err := call.req.forUpstream(model)
	if err != nil {
		return nil, err
	}

	body, injected, err := opencodefree.Body(raw, model, now)
	if err != nil {
		return openAIError(http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error(), 0), nil
	}

	request, err := opencodefree.RequestID(now, rand.Reader)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.freeRelayURL+opencodefree.Path,
		bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request to provider %q: %w", call.upstream.Provider, err)
	}

	req.Header = opencodefree.Header(opencodefree.Session(chatSession(call), now), request)

	resp, err := doChatHTTP(s.chatClient(true), req)
	if err != nil {
		return nil, fmt.Errorf("provider %q, through OpenCode Free's relay: %w", call.upstream.Provider, err)
	}

	if resp.StatusCode != http.StatusOK {
		return s.openCodeFreeRefused(ctx, model, resp), nil
	}

	stream := opencodefree.NewStream(injected)

	return s.translated(ctx, call, resp, translation{
		event: stream.Event, finished: stream.Finished, failed: stream.Failed, completion: stream.Completion,
		// No account or key rests here, so a client that left gets the same refusal (issue #1621).
		refusal: func(bool) *http.Response {
			message := stream.Failure()
			if message == "" {
				message = "OpenCode Free ended its answer early"
			}

			return openAIError(http.StatusBadGateway, typeServer, "upstream_truncated", message, 0)
		},
	})
}

// openCodeFreeRefused passes on a request OpenCode refused, its status and its body. A refusal of the free tier
// rests the model (freeTierRefusal): until the reset OpenCode names, at most maxProviderReset, else freeModelRest.
// Its code is the gateway's for that answer (classifyFailure: usage_limit for FreeUsageLimitError, auth for a 403),
// which moves the request on to the next target and the Bot's fallbacks (codeMovesOn).
func (s *Server) openCodeFreeRefused(ctx context.Context, model string, resp *http.Response) *http.Response {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()

	out := &http.Response{
		StatusCode: resp.StatusCode, Header: http.Header{"Content-Type": {resp.Header.Get("Content-Type")}},
		Body: io.NopCloser(bytes.NewReader(body)),
	}
	if out.Header.Get("Content-Type") == "" {
		out.Header.Set("Content-Type", "application/json")
	}

	if !freeTierRefusal(resp.StatusCode, body) {
		return out
	}

	now := s.svc.clock.Now()

	until := now.Add(freeModelRest)
	if reset := providerReset(resp.Header, body, now); reset.After(now) {
		until = reset
		if latest := now.Add(maxProviderReset); until.After(latest) {
			until = latest
		}
	}

	code := classifyFailure(resp.StatusCode, providerCodes(body), string(body))
	s.freeRests.rest(model, Rest{Until: until, Code: code, Reason: providerMessage(body)})
	s.logger.WarnContext(ctx, "a free model rests after OpenCode refused it",
		slog.String("event", "modelgateway.free_model_rests"), slog.String("model", model),
		slog.Int("status", resp.StatusCode), slog.Time("until", until), slog.String("code", string(code)))

	out.Header.Set("Retry-After", strconv.Itoa(int(until.Sub(now).Seconds())+1))

	return out
}

// freeTierRefusal says OpenCode refused the free tier's request (decision 8 of issue #1706): a 429
// FreeUsageLimitError or a 403 FreeTierError, by its code or its words (OmniRoute opencodeGeoBlock.ts
// isOpencodeFreeTierRefusal reads the words).
func freeTierRefusal(status int, body []byte) bool {
	var want string

	switch status {
	case http.StatusTooManyRequests:
		want = "freeusagelimiterror"
	case http.StatusForbidden:
		want = "freetiererror"
	default:
		return false
	}

	for _, code := range providerCodes(body) {
		if strings.EqualFold(code, want) {
			return true
		}
	}

	return strings.Contains(strings.ToLower(string(body)), want)
}

// freeRests are the free models that rest after OpenCode refused them, while the gateway runs.
type freeRests struct {
	mu    sync.Mutex
	rests map[string]Rest
}

func newFreeRests() *freeRests { return &freeRests{rests: map[string]Rest{}} }

// of is the rest of a model now; zero when it does not rest.
func (r *freeRests) of(model string, now time.Time) Rest {
	r.mu.Lock()
	defer r.mu.Unlock()

	rest, ok := r.rests[model]
	if !ok || !rest.Until.After(now) {
		delete(r.rests, model)

		return Rest{}
	}

	return rest
}

// rest keeps a model out of use until rest.Until.
func (r *freeRests) rest(model string, rest Rest) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.rests[model] = rest
}
