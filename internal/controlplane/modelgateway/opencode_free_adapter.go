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

	// Each attempt takes the next node (issue #1825): a free-tier refusal is one egress IP's, not the model's,
	// so it parks that node for this provider and the same request retries the next one. Direct only when every
	// node is excluded or cooling, as 9router-go's errNoUsablePool asks.
	excluded := map[string]bool{}

	for range 64 {
		node, err := s.nextFreeNode(ctx, call.upstream.Provider, excluded)
		if err != nil {
			return nil, err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.freeRelayURL+opencodefree.Path,
			bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("building the request to provider %q: %w", call.upstream.Provider, err)
		}

		req.Header = opencodefree.Header(opencodefree.Session(chatSession(call), now), request)
		if node != "" && s.egressRelayProxy != nil {
			if proxy := s.egressRelayProxy(node); proxy != "" {
				req.Header.Set("X-Opencode-Relay-Proxy", proxy)
			}
		}

		resp, err := doChatHTTP(s.chatClient(true), req)
		if err != nil {
			if node != "" && ctx.Err() == nil {
				// A node that fails at the transport layer is skipped for five minutes (9router-go
				// deadProxyCooldown), for this provider only.
				s.parkEgress(ctx, call.upstream.Provider, node, s.egressNow().Add(egressDeadCooldown),
					CoolingUnknown, "egress transport failure")
				excluded[node] = true

				continue
			}

			return nil, fmt.Errorf("provider %q, through OpenCode Free's relay: %w", call.upstream.Provider, err)
		}

		if resp.StatusCode == http.StatusOK {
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

		refusal, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(refusal))

		if freeTierRefusal(resp.StatusCode, refusal) && node != "" {
			s.parkEgress(ctx, call.upstream.Provider, node, s.freeTierParkUntil(resp.Header, refusal, now),
				classifyFailure(resp.StatusCode, providerCodes(refusal), string(refusal)), "free-tier refusal")
			excluded[node] = true

			continue
		}

		return s.openCodeFreeRefused(ctx, model, resp), nil
	}

	return openAIError(http.StatusServiceUnavailable, typeServer, "egress_unavailable",
		"every egress node was tried", 0), nil
}

// egressDeadCooldown parks a node after a transport failure: 9router-go deadProxyCooldown.
const egressDeadCooldown = 5 * time.Minute

// openCodeEgressMaxCooldown caps a free-tier park: 9router-go openCodeProxyMaxCooldown. OpenCode's real reset is
// about 21.5 h, so six hours returns the node the same day rather than writing it off until tomorrow.
const openCodeEgressMaxCooldown = 6 * time.Hour

// freeTierParkUntil is how long a free-tier refusal parks the node: the reset OpenCode names, at most six hours,
// else the transport cooldown 9router-go uses for a refusal that names no window.
func (s *Server) freeTierParkUntil(header http.Header, body []byte, now time.Time) time.Time {
	until := providerReset(header, body, now)
	if !until.After(now) {
		return now.Add(egressDeadCooldown)
	}

	if latest := now.Add(openCodeEgressMaxCooldown); until.After(latest) {
		until = latest
	}

	return until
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
	s.freeRests.rest(model, Rest{Until: until, Code: code, Reason: persistedUpstreamText(ctx, providerMessage(body))})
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
