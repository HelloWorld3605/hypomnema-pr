package clientapi

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// slowScan is a WhatsApp Channels' settings whose phone scans the code only after scanAfter.
type slowScan struct {
	WhatsAppChannels

	scanAfter time.Duration
}

func (s slowScan) CompleteLink(ctx context.Context, channel, _ string) (channels.Status, error) {
	select {
	case <-time.After(s.scanAfter):
	case <-ctx.Done():
		return channels.Status{}, ctx.Err()
	}

	return channels.Status{Channel: channelstore.Channel{Name: channel, Kind: channelstore.KindWhatsApp}}, nil
}

// Scenario (issue #2153, review of PR #2184): the client API is served by the control plane's own HTTP server, whose
// write timeout is 30 s (platform.Serve); the owner scans the bot's QR code 31 s after asking. Completing the linking
// waits for the scan, as completing an Integration's sign-in does, so its answer still arrives. The test takes 31 s
// of wall clock: a fake clock cannot move a real server's socket deadlines.
func TestAWhatsAppChannelScannedAfterTheWriteTimeoutStillLinks(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.srv.WithWhatsAppChannels(slowScan{scanAfter: 31 * time.Second})

	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	serving, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- platform.Serve(serving, ln, w.mux, slog.New(slog.DiscardHandler)) }()

	t.Cleanup(func() {
		stop()
		assert.NoError(t, <-done)
	})

	_, secret, err := w.svc.AddToken(t.Context(), "web", bearertoken.Owner)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		"http://"+ln.Addr().String()+BasePath+"/channels/whatsapp/support/links/l1", http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err, "the answer must outlive the write timeout")

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Contains(t, string(body), `"name":"support"`)
}
