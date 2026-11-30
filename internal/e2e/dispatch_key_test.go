package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

type gatewayRunner struct {
	*fakeRunner
	started chan statedb.Dispatch
	running chan struct{}
}

func (r *gatewayRunner) Start(ctx context.Context, d statedb.Dispatch, w daemon.Reporter) error {
	if err := r.fakeRunner.Start(ctx, d, w); err != nil {
		return err
	}
	r.started <- d
	close(r.running)

	return nil
}

func TestWorkerCanUseItsFirstOfferKeyAfterReconnect(t *testing.T) {
	t.Run("resend before accept", func(t *testing.T) {
		testOfferReconnect(t, false)
	})
	t.Run("resend after worker starts", func(t *testing.T) {
		testOfferReconnect(t, true)
	})
}

func testOfferReconnect(t *testing.T, late bool) {
	t.Helper()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	t.Cleanup(upstream.Close)

	w := newWorldWithGateway(t, upstream.URL)
	target, err := url.Parse(w.url)
	require.NoError(t, err)
	httpProxy := httputil.NewSingleHostReverseProxy(target)
	gatewayURL := w.url

	offers := make(chan nodeproto.Offer, 2)
	runner := &gatewayRunner{
		fakeRunner: newFakeRunner(), started: make(chan statedb.Dispatch, 1), running: make(chan struct{}),
	}
	proxy := &offerReconnectProxy{offers: offers}
	if late {
		proxy.holdUntil = runner.running
	}
	proxyServer := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		if req.URL.Path == nodeproto.PathSocket {
			proxy.socket(resp, req, "ws"+strings.TrimPrefix(gatewayURL, "http")+req.URL.Path)
			return
		}
		httpProxy.ServeHTTP(resp, req)
	}))
	t.Cleanup(proxyServer.Close)
	w.url = proxyServer.URL

	w.startNode(runner, w.token)
	task := w.task()

	ctx, cancel := context.WithTimeout(t.Context(), 3*wait)
	defer cancel()

	first := receive(t, ctx, offers)
	second := receive(t, ctx, offers)
	started := receive(t, ctx, runner.started)
	require.Equal(t, first.DispatchID, second.DispatchID)
	require.Equal(t, first.DispatchID, started.ID)
	require.True(t, first.ModelKey != "" && second.ModelKey != "" && first.ModelKey != second.ModelKey,
		"reconnecting sends a distinct key for the same Dispatch")
	require.Equal(t, first.ModelKey, started.Offer.ModelKey, "the daemon uses the key it stored before disconnecting")
	require.NotNil(t, started.Accepted, "the worker starts after a committed accept")

	postGatewayChat(t, ctx, gatewayURL, started.Offer.ModelKey, started.Offer.Model)
	postGatewayChat(t, ctx, gatewayURL, second.ModelKey, started.Offer.Model)

	usage, err := w.svc.TaskUsage(ctx, task.ID)
	require.NoError(t, err)
	require.EqualValues(t, 2, usage.Requests, "one request on each key counts for this Dispatch")
	require.EqualValues(t, 6, usage.Prompt)
	require.EqualValues(t, 4, usage.Completion)
}

func postGatewayChat(t *testing.T, ctx context.Context, gatewayURL, key, model string) {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL+"/v1/chat/completions",
		strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hello"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "request with an offer key: %s", body)
}

func fakeGatewayProvider(baseURL string) modelgateway.Providers {
	return func(_ context.Context, name string) (modelgateway.ProviderInfo, error) {
		return modelgateway.ProviderInfo{
			Name: name, Kind: "openai_compatible", BaseURL: baseURL + "/v1", APIKeyRef: "vault:fake",
			Models: []string{"fake-upstream"},
		}, nil
	}
}

func receive[T any](t *testing.T, ctx context.Context, values <-chan T) T {
	t.Helper()

	select {
	case value := <-values:
		return value
	case <-ctx.Done():
		t.Fatal("timed out waiting for the reconnect scenario")
		var zero T
		return zero
	}
}

// offerReconnectProxy cuts the first connection after the daemon has written
// its durable accept, before the control plane sees it. On reconnect the
// control plane sends a new offer before the proxy forwards the accept.
// holdUntil delays delivery of that offer until the worker has started.
type offerReconnectProxy struct {
	connections atomic.Int32
	offers      chan<- nodeproto.Offer
	holdUntil   <-chan struct{}
}

func (p *offerReconnectProxy) socket(w http.ResponseWriter, r *http.Request, target string) {
	down, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = down.CloseNow() }()

	up, resp, err := websocket.Dial(r.Context(), target, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": r.Header.Values("Authorization")},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return
	}
	defer func() { _ = up.CloseNow() }()

	connection := p.connections.Add(1)
	offerReady := make(chan struct{})
	group, ctx := errgroup.WithContext(r.Context())
	group.Go(func() error {
		var held *nodeproto.Message
		for {
			var msg nodeproto.Message
			if err := wsjson.Read(ctx, up, &msg); err != nil {
				return err
			}
			if msg.Type == nodeproto.TypeOffer && connection == 2 && p.holdUntil != nil {
				held = &msg
				close(offerReady)
				continue
			}
			if err := p.deliver(ctx, down, msg); err != nil {
				return err
			}
			if msg.Type == nodeproto.TypeOffer && connection == 2 {
				close(offerReady)
			}
			if msg.Type == nodeproto.TypeReportAck && held != nil {
				select {
				case <-p.holdUntil:
				case <-ctx.Done():
					return ctx.Err()
				}
				if err := p.deliver(ctx, down, *held); err != nil {
					return err
				}
				held = nil
			}
		}
	})
	group.Go(func() error {
		for {
			var msg nodeproto.Message
			if err := wsjson.Read(ctx, down, &msg); err != nil {
				return err
			}
			if msg.Type == nodeproto.TypeReport {
				var report nodeproto.Report
				if err := json.Unmarshal(msg.Payload, &report); err != nil {
					return err
				}
				if report.Kind == nodeproto.ReportAccept {
					if connection == 1 {
						return errors.New("test dropped the first accept")
					}
					if connection == 2 {
						select {
						case <-offerReady:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
				}
			}
			if err := wsjson.Write(ctx, up, msg); err != nil {
				return err
			}
		}
	})
	_ = group.Wait()
}

func (p *offerReconnectProxy) deliver(ctx context.Context, down *websocket.Conn, msg nodeproto.Message) error {
	if err := wsjson.Write(ctx, down, msg); err != nil {
		return err
	}
	if msg.Type == nodeproto.TypeOffer {
		var offer nodeproto.Offer
		if err := json.Unmarshal(msg.Payload, &offer); err != nil {
			return err
		}
		select {
		case p.offers <- offer:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return nil
}
