package subscription

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// accountDialer records which account a vendor call left under and dials the test server.
type accountDialer struct {
	mu       sync.Mutex
	accounts []string
	target   string
}

func (d *accountDialer) DialAccount(ctx context.Context, accountID, _, _ string) (net.Conn, error) {
	d.mu.Lock()
	d.accounts = append(d.accounts, accountID)
	d.mu.Unlock()

	return (&net.Dialer{}).DialContext(ctx, "tcp", d.target)
}

// Scenario: a vendor's token refresh and login checks leave through the account's node (issue #1825). The client's
// transport asks the egress dialer for the account the context names; a call naming none goes direct.
func TestAVendorsCallLeavesThroughTheAccountsNode(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "a", "refresh_token": "r"})
	}))
	t.Cleanup(srv.Close)

	host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)

	dialer := &accountDialer{target: net.JoinHostPort(host, port)}

	vendor := NewClaude(ClaudeOptions{TokenBase: srv.URL}, nil)
	New(nil, nil, nil, nil, vendor).WithEgress(dialer)

	var out struct {
		AccessToken string `json:"access_token"`
	}

	body := map[string]string{}
	account := WithAccount(t.Context(), "acc_9")

	require.NoError(t, vendor.postJSON(account, srv.URL+"/token", "refreshing", body, &out, nil))
	require.NoError(t, vendor.postJSON(t.Context(), srv.URL+"/token", "refreshing", body, &out, nil))

	assert.Equal(t, []string{"acc_9"}, dialer.accounts, "only the account's call went through the node")
}
