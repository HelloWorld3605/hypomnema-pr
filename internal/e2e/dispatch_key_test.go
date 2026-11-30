package e2e

import (
	"context"
	"encoding/json"
	"fmt"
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
}

func (r *gatewayRunner) Start(ctx context.Context, d statedb.Dispatch, w daemon.Reporter) error {
	r.started <- d

	return r.fakeRunner.Start(ctx, d, w)
}

func TestWorkerCanUseItsFirstOfferKeyAfterReconnect(t *testing.T) {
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
	proxy := &offerReconnectProxy{offers: offers}
	proxyServer := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		if req.URL.Path == nodeproto.PathSocket {
			proxy.socket(resp, req, "ws"+strings.TrimPrefix(gatewayURL, "http")+req.URL.Path)
			return
		}
		httpProxy.ServeHTTP(resp, req)
	}))
	t.Cleanup(proxyServer.Close)
	w.url = proxyServer.URL

	runner := &gatewayRunner{fakeRunner: newFakeRunner(), started: make(chan statedb.Dispatch, 1)}
	w.startNode(runner, w.token)
	w.task()

	ctx, cancel := context.WithTimeout(t.Context(), 3*wait)
	defer cancel()

	first := receive(t, ctx, offers)
	second := receive(t, ctx, offers)
	started := receive(t, ctx, runner.started)
	require.Equal(t, first.DispatchID, second.DispatchID)
	require.Equal(t, first.DispatchID, started.ID)
	require.True(t, first.ModelKey != "" && second.ModelKey != "" && first.ModelKey != second.ModelKey,
		"reconnecting sends a distinct key for the same Dispatch")
	require.True(t, started.Offer.ModelKey == first.ModelKey, "the daemon uses the key it stored before disconnecting")
	require.NotNil(t, started.Accepted, "the worker starts after a committed accept")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL+"/v1/chat/completions",
		strings.NewReader(`{"model":"`+started.Offer.Model+`","messages":[{"role":"user","content":"hello"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+started.Offer.ModelKey)
	resp, err := proxyServer.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "the worker's first offer key: %s", body)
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
// its durable accept, before the control plane sees it. On the second
// connection, the resent offer goes to the daemon before the replayed accept
// goes to the control plane.
type offerReconnectProxy struct {
	connections atomic.Int32
	offers      chan<- nodeproto.Offer
}

func (p *offerReconnectProxy) socket(w http.ResponseWriter, r *http.Request, target string) {
	down, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer down.CloseNow()

	up, resp, err := websocket.Dial(r.Context(), target, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": r.Header.Values("Authorization")},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return
	}
	defer up.CloseNow()

	connection := p.connections.Add(1)
	sentOffer := make(chan struct{}, 1)
	group, ctx := errgroup.WithContext(r.Context())
	group.Go(func() error {
		for {
			var msg nodeproto.Message
			if err := wsjson.Read(ctx, up, &msg); err != nil {
				return err
			}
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
				sentOffer <- struct{}{}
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
						return fmt.Errorf("test dropped the first accept")
					}
					select {
					case <-sentOffer:
					case <-ctx.Done():
						return ctx.Err()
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
