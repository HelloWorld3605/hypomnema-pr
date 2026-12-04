package nodeapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestSteerMessagePushedOverSocketAndAcked(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	conn := p.connect()
	task := p.task()
	var offer nodeproto.Offer
	require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))

	require.Equal(t, nodeproto.AckCommitted, p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID,
	}).Status)
	require.Equal(t, nodeproto.AckCommitted, p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(t, nodeproto.Started{ProcessRef: "pid:99@1", CLISessionRef: "sess_99"}),
	}).Status)

	sent, err := p.svc.SendTaskMessage(t.Context(), task.ID, orchestration.SendMessageInput{
		SenderKind: orchestration.SenderOwner,
		Body:       "Please add unit tests before finishing.",
		Mode:       orchestration.MessageModeAuto,
	})
	require.NoError(t, err)

	var steer nodeproto.SteerMessage
	require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeSteer).Payload, &steer))
	assert.Equal(t, sent.ID, steer.ID)
	assert.Equal(t, offer.DispatchID, steer.DispatchID)
	assert.Equal(t, "Please add unit tests before finishing.", steer.Body)

	require.Equal(t, nodeproto.AckCommitted, p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportMessageAck, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(t, nodeproto.MessageAck{MessageID: steer.ID}),
	}).Status)

	msgs, err := p.svc.ListTaskMessages(t.Context(), task.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, orchestration.MessageAcked, msgs[0].Status)
}
