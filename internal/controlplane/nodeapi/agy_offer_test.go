package nodeapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: an agy worker's Dispatch (issue #1956). Its offer names the Antigravity account it runs under and carries
// that account's token pair, read as it is sent, and no gateway key: agy signs in from the node. Its worker meets a
// ban and reports it rate_limited with the code auth: the account cools under its own runtime for the gateway's day.
func TestAnAgyOfferCarriesItsAccountsTokenPair(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	p.runtimes = []nodeproto.RuntimeInfo{{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.5.23"}}

	asked := make(chan string, 4)
	p.api.WithAgyCredentials(func(_ context.Context, accountID string) (nodeproto.AgyCredentials, error) {
		asked <- accountID

		return nodeproto.AgyCredentials{AccessToken: "ya29.worker", RefreshToken: "1//refresh"}, nil
	})

	_, err := p.svc.Profiles().ApplyProvider(t.Context(), "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
	require.NoError(t, err)
	_, _, err = p.svc.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: gemini-4-neon-high}\n")
	require.NoError(t, err)

	account, err := p.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
		Runtime: "antigravity", ExternalID: "g-1", Email: "me@example.com",
	}, func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)

	conn := p.connect()
	task := p.task()

	var offer nodeproto.Offer
	require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
	assert.Equal(t, task.ID, offer.TaskID)
	assert.Equal(t, "agy", offer.Runtime)
	assert.Equal(t, account.ID, offer.AccountRef)
	assert.Equal(t, "gemini-4-neon-high", offer.Model)
	assert.Empty(t, offer.ModelKey, "no gateway between agy and Google")
	require.NotNil(t, offer.AgyCredentials)
	assert.Equal(t, "ya29.worker", offer.AgyCredentials.AccessToken)
	assert.Equal(t, account.ID, <-asked)

	ack := p.report(conn, nodeproto.Report{ReportID: "rep_a", Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	ack = p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(t, nodeproto.Started{ProcessRef: "pid:42@1", CLISessionRef: "s-1"}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	before := time.Now()
	ack = p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportFinished, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(t, nodeproto.Finished{
			Class: "rate_limited", CoolingCode: "auth", Summary: "agy: disabled in this account for violation of ToS",
			Exit: nodeproto.Exit{Kind: "exited"},
		}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	accounts, err := p.svc.ListAccounts(t.Context())
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, "auth", accounts[0].CoolingCode)
	require.NotNil(t, accounts[0].CoolingUntil)
	assert.WithinDuration(t, before.Add(orchestration.SuspendedCooldown), *accounts[0].CoolingUntil, time.Minute)
}
