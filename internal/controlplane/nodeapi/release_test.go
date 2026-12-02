package nodeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// helloAnswer posts a hello whose body is given as it goes on the wire, and returns its answer as it came on the
// wire.
func (p *plane) helloAnswer(body map[string]any) map[string]any {
	p.t.Helper()

	raw, err := json.Marshal(body)
	require.NoError(p.t, err)

	req, err := http.NewRequestWithContext(p.t.Context(), http.MethodPost, p.srv.URL+nodeproto.PathHello,
		bytes.NewReader(raw))
	require.NoError(p.t, err)
	req.Header.Set("Authorization", "Bearer "+p.token)

	resp, err := p.srv.Client().Do(req)
	require.NoError(p.t, err)

	defer func() { _ = resp.Body.Close() }()

	require.Equal(p.t, http.StatusOK, resp.StatusCode)

	var out map[string]any
	require.NoError(p.t, json.NewDecoder(resp.Body).Decode(&out))

	return out
}

// Scenario (issues #1548 and #1553, N2 and Q6): the hello's answer says this control plane finds a question asked
// again at a later epoch, whatever the node said; a node that does not know the field reads the rest as before.
func TestHelloSaysAQuestionIsFoundAcrossEpochs(t *testing.T) {
	t.Parallel()

	p := newPlane(t)

	for _, body := range []map[string]any{
		{"instance_id": "inst_1", "daemon_version": "old", "worktree_root": "/srv/wt"},
		{"instance_id": "inst_1", "daemon_version": "new", "worktree_root": "/srv/wt", "confirms_exits": true},
	} {
		answer := p.helloAnswer(body)
		assert.Equal(t, true, answer["asks_across_epochs"])
		assert.Equal(t, p.node.ID, answer["node_id"])
	}
}

// Scenario (issue #1548, N2): a stop the node did not confirm in time is stop_unknown, and the node then reports the
// worker exited. Only a node that said at hello that it reports an exit only once it is confirmed settles the stop
// with it, and the Task is canceled; from a node of an earlier release, which did not say so, the exit is refused and
// the Dispatch stays stop_unknown, as before.
func TestAnExitConfirmsAnUnconfirmedStopOnlyFromANodeThatConfirmsItsExits(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		confirms bool
	}{
		{name: "a node of an earlier release", confirms: false},
		{name: "a node that confirms its exits", confirms: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newPlane(t)

			body := map[string]any{"instance_id": "inst_1", "daemon_version": "test", "worktree_root": "/srv/wt",
				"runtimes": []any{map[string]any{"runtime": "claude", "path": "/usr/local/bin/claude", "version": "2.1.319"}},
				"system":   map[string]any{"os": "linux", "arch": "arm64"}}
			if tc.confirms {
				body["confirms_exits"] = true
			}

			require.Equal(t, http.StatusOK, p.rawHello(body))

			conn, _, err := p.dial(p.token)
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.CloseNow() })

			task := p.task()

			var offer nodeproto.Offer
			require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
			require.Equal(t, nodeproto.AckCommitted,
				p.report(conn, nodeproto.Report{Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID}).Status)
			require.Equal(t, nodeproto.AckCommitted, p.report(conn, nodeproto.Report{
				Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
				Payload: payload(t, nodeproto.Started{ProcessRef: "pid:42@1", CLISessionRef: "sess_1"}),
			}).Status)

			require.NoError(t, p.svc.CancelTask(t.Context(), task.ID))

			// The lease runs out before the stop is confirmed.
			p.exec("UPDATE dispatches SET lease_expires_at = 1 WHERE id = '" + offer.DispatchID + "'")
			reaped, err := p.svc.Reap(t.Context())
			require.NoError(t, err)
			require.Equal(t, []string{offer.DispatchID}, reaped.StopUnknown)

			ack := p.report(conn, nodeproto.Report{Kind: nodeproto.ReportExited, DispatchID: offer.DispatchID, Epoch: 1})

			d, err := p.svc.GetDispatch(t.Context(), offer.DispatchID)
			require.NoError(t, err)

			if !tc.confirms {
				assert.Equal(t, nodeproto.AckRejected, ack.Status)
				assert.Equal(t, orchestration.DispatchStopUnknown, d.Status)
				assert.Equal(t, orchestration.TaskBlocked, p.taskStatus(task.ID))

				return
			}

			require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)
			assert.Equal(t, orchestration.DispatchCanceled, d.Status)
			assert.Equal(t, orchestration.TaskCanceled, p.taskStatus(task.ID))
		})
	}
}

// stopUnknown takes the next offer on conn, starts its worker, has the owner cancel its Task, and lets the lease run
// out before the stop is confirmed: the Dispatch is stop_unknown at epoch 1.
func (p *plane) stopUnknown(conn *websocket.Conn) (orchestration.Task, string) {
	p.t.Helper()

	task := p.task()

	var offer nodeproto.Offer
	require.NoError(p.t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
	require.Equal(p.t, task.ID, offer.TaskID)
	require.Equal(p.t, nodeproto.AckCommitted,
		p.report(conn, nodeproto.Report{Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID}).Status)
	require.Equal(p.t, nodeproto.AckCommitted, p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(p.t, nodeproto.Started{ProcessRef: "pid:42@1", CLISessionRef: "sess_1"}),
	}).Status)

	require.NoError(p.t, p.svc.CancelTask(p.t.Context(), task.ID))
	p.exec("UPDATE dispatches SET lease_expires_at = 1 WHERE id = '" + offer.DispatchID + "'")
	reaped, err := p.svc.Reap(p.t.Context())
	require.NoError(p.t, err)
	require.Equal(p.t, []string{offer.DispatchID}, reaped.StopUnknown)

	return task, offer.DispatchID
}

// Scenario (issue #1548, review round 2 of PR #1709): a node holds two Dispatches whose stops were not confirmed
// before their leases ran out. An exit its earlier release queued for one waits in its outbox, so its hello does not
// say it confirms its exits; the exit it queued now for the other says in its payload that it was confirmed. The
// confirmed one settles its stop and cancels its Task; the earlier one is refused and its Dispatch stays
// stop_unknown. The confirmed exit sent again without the payload is the same receipt, as a control plane that does
// not read the payload hashes none.
func TestAConfirmedExitSettlesItsStopWhateverTheHelloSaid(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	conn := p.connect()

	legacyTask, legacy := p.stopUnknown(conn)
	confirmedTask, confirmed := p.stopUnknown(conn)

	refused := p.report(conn, nodeproto.Report{Kind: nodeproto.ReportExited, DispatchID: legacy, Epoch: 1})
	assert.Equal(t, nodeproto.AckRejected, refused.Status, "an exit an earlier release queued confirms nothing")

	exited := nodeproto.Report{
		ReportID: "rep_confirmed_exit", Kind: nodeproto.ReportExited, DispatchID: confirmed, Epoch: 1,
		Payload: json.RawMessage(`{"confirmed":true}`),
	}
	ack := p.report(conn, exited)
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	exited.Payload = nil
	assert.Equal(t, ack, p.report(conn, exited), "the same receipt with or without the payload")

	got, err := p.svc.GetDispatch(t.Context(), confirmed)
	require.NoError(t, err)
	assert.Equal(t, orchestration.DispatchCanceled, got.Status)
	assert.Equal(t, orchestration.TaskCanceled, p.taskStatus(confirmedTask.ID))

	got, err = p.svc.GetDispatch(t.Context(), legacy)
	require.NoError(t, err)
	assert.Equal(t, orchestration.DispatchStopUnknown, got.Status)
	assert.Equal(t, orchestration.TaskBlocked, p.taskStatus(legacyTask.ID))
}
