package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// errBadPayload marks a report whose payload does not decode; it can never apply.
var errBadPayload = errors.New("bad payload")

// apply runs one report as a node call and answers it.
func (s *Server) apply(ctx context.Context, nodeID string, r nodeproto.Report) nodeproto.ReportAck {
	call := orchestration.NodeCall{
		NodeID: nodeID, DispatchID: r.DispatchID, Epoch: r.Epoch, RequestID: r.ReportID,
		ConfirmsExits: s.confirmsExitsOf(nodeID),
	}

	resp, err := s.call(ctx, call, r)
	ack := nodeproto.ReportAck{ReportID: r.ReportID, Status: nodeproto.AckCommitted}

	switch {
	case err == nil:
		if resp != nil {
			raw, encErr := json.Marshal(resp)
			if encErr != nil {
				return nodeproto.ReportAck{ReportID: r.ReportID, Status: nodeproto.AckTransient, Error: encErr.Error()}
			}

			ack.Response = raw
		}
	case permanent(err):
		ack.Status, ack.Error = nodeproto.AckRejected, err.Error()
	default:
		ack.Status, ack.Error = nodeproto.AckTransient, err.Error()
		s.logger.WarnContext(ctx, "report failed",
			slog.String("event", "nodeapi.report_failed"), slog.String("node_id", nodeID),
			slog.String("kind", r.Kind), slog.String("dispatch_id", r.DispatchID), slog.String("error", err.Error()))
	}

	return ack
}

// permanent reports whether an error means the report can never apply.
func permanent(err error) bool {
	for _, e := range []error{
		errBadPayload, orchestration.ErrInvalid, orchestration.ErrConflict, orchestration.ErrNotFound,
		orchestration.ErrCoolingDown, orchestration.ErrUnavailable,
	} {
		if errors.Is(err, e) {
			return true
		}
	}

	return false
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}

	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("%w: %w", errBadPayload, err)
	}

	return v, nil
}

func (s *Server) call(ctx context.Context, call orchestration.NodeCall, r nodeproto.Report) (any, error) {
	svc := s.svc

	switch r.Kind {
	case nodeproto.ReportAccept:
		acc, err := svc.AcceptDispatch(ctx, call)

		return s.acceptedFor(call.NodeID, acc), err
	case nodeproto.ReportLowDisk:
		disk, err := decode[nodeproto.DiskSpace](r.Payload)
		if err != nil {
			return nil, err
		}

		return nil, svc.DeclineLowDisk(ctx, call, disk)
	case nodeproto.ReportHeartbeat:
		p, err := decode[nodeproto.DispatchHeartbeat](r.Payload)
		if err != nil {
			return nil, err
		}

		call.BackgroundWork = p.BackgroundWork

		beat, err := svc.Heartbeat(ctx, call)
		for i, a := range beat.Answers {
			beat.Answers[i] = s.questionFor(call.NodeID, a)
		}

		return beat, err
	case nodeproto.ReportExited:
		p, err := decode[nodeproto.Exited](r.Payload)
		if err != nil {
			return nil, err
		}

		// The report's own word that its exit was confirmed counts whatever the hello said (issue #1548).
		call.ConfirmsExits = call.ConfirmsExits || p.Confirmed
		call.Checkpoint = checkpointOf(p.Checkpoint)

		return nil, svc.ReportExited(ctx, call)
	case nodeproto.ReportStopped:
		p, err := decode[nodeproto.Stopped](r.Payload)
		if err != nil {
			return nil, err
		}
		call.Checkpoint = checkpointOf(p.Checkpoint)

		return nil, svc.ReportStopped(ctx, call)
	case nodeproto.ReportStarted:
		p, err := decode[nodeproto.Started](r.Payload)
		if err != nil {
			return nil, err
		}
		call.Checkpoint = checkpointOf(p.Checkpoint)

		return nil, svc.ReportStarted(ctx, call, p.ProcessRef, p.CLISessionRef)
	case nodeproto.ReportEffect:
		p, err := decode[nodeproto.Effect](r.Payload)
		if err != nil {
			return nil, err
		}

		return nil, svc.RecordEffect(ctx, call, orchestration.Effect{
			Seq: p.Seq, Kind: p.Kind, Ref: p.Ref, Phase: orchestration.EffectPhase(p.Phase), Payload: p.Payload,
		})
	case nodeproto.ReportPublishedHead:
		p, err := decode[nodeproto.PublishedHead](r.Payload)
		if err != nil {
			return nil, err
		}

		return nil, svc.RecordPublishedHead(ctx, call, orchestration.PublishedHead{Branch: p.Branch, SHA: p.SHA})
	case nodeproto.ReportQuestion:
		p, err := decode[nodeproto.Ask](r.Payload)
		if err != nil {
			return nil, err
		}

		id, err := svc.AskQuestion(ctx, call, askOf(p))

		return map[string]string{"question_id": id}, err
	case nodeproto.ReportAnswerAck:
		p, err := decode[nodeproto.AnswerAck](r.Payload)
		if err != nil {
			return nil, err
		}

		return nil, svc.AckAnswer(ctx, call, p.QuestionID)
	case nodeproto.ReportMessageAck:
		p, err := decode[nodeproto.MessageAck](r.Payload)
		if err != nil {
			return nil, err
		}

		return nil, svc.AckMessage(ctx, call, p.MessageID, p.Fallback, p.Reason)
	case nodeproto.ReportFinished:
		p, err := decode[nodeproto.Finished](r.Payload)
		if err != nil {
			return nil, err
		}
		call.Checkpoint = checkpointOf(p.Checkpoint)

		return nil, svc.ReportFinished(ctx, call, outcomeOf(p))
	case nodeproto.ReportTurnUsage:
		p, err := decode[nodeproto.TurnUsage](r.Payload)
		if err != nil {
			return nil, err
		}

		return nil, s.recordWorkerUsage(ctx, call, p)
	case nodeproto.ReportReattach:
		p, err := decode[nodeproto.Reattach](r.Payload)
		if err != nil {
			return nil, err
		}

		acc, err := svc.ReattachDispatch(ctx, call, p.ProcessRef)

		return s.acceptedFor(call.NodeID, acc), err
	default:
		return nil, fmt.Errorf("%w: unknown report kind %q", errBadPayload, r.Kind)
	}
}

func checkpointOf(cp *nodeproto.Checkpoint) *orchestration.ReportedCheckpoint {
	if cp == nil {
		return nil
	}

	return &orchestration.ReportedCheckpoint{
		Phase:     orchestration.CheckpointPhase(cp.Phase),
		RefName:   cp.Ref,
		CommitOID: cp.CommitOID,
		HeadOID:   cp.HeadOID,
	}
}

// askOf is a node's question for orchestration. A node before issue #1219
// sends no header, more or description, so its question is one decision.
func askOf(a nodeproto.Ask) orchestration.Ask {
	out := orchestration.Ask{
		Header: a.Header, Text: a.Text, Options: optionsOf(a.Options), To: orchestration.Addressee(a.To),
	}
	for _, p := range a.More {
		out.More = append(out.More, orchestration.Part{Header: p.Header, Text: p.Text, Options: optionsOf(p.Options)})
	}

	return out
}

func optionsOf(given []nodeproto.Option) []orchestration.Option {
	var out []orchestration.Option
	for _, o := range given {
		out = append(out, orchestration.Option{Label: o.Label, Description: o.Description, AllowsText: o.AllowsText})
	}

	return out
}

func steerMessageOf(m orchestration.DispatchMessage) nodeproto.SteerMessage {
	return nodeproto.SteerMessage{
		ID:         m.ID,
		Seq:        m.Seq,
		DispatchID: m.DispatchID,
		SenderKind: string(m.SenderKind),
		SenderID:   m.SenderID,
		Body:       m.Body,
	}
}

func outcomeOf(f nodeproto.Finished) orchestration.Outcome {
	out := orchestration.Outcome{
		Class: orchestration.FailureClass(f.Class), ResetsAt: f.ResetsAt,
		ContextOverflow: f.ContextOverflow, ResumeFailed: f.ResumeFailed,
		Result: orchestration.Result{
			Summary: f.Summary, CoolingCode: f.CoolingCode,
			Exit: orchestration.Exit{
				Kind: f.Exit.Kind, Code: f.Exit.Code, Signal: f.Exit.Signal, Reason: f.Exit.Reason,
			},
		},
	}

	for _, e := range f.Evidence {
		out.Result.Evidence = append(out.Result.Evidence, orchestration.Evidence{Kind: e.Kind, Ref: e.Ref})
	}

	if f.Usage != nil {
		out.Result.Usage = &orchestration.Usage{
			Input: f.Usage.Input, Output: f.Usage.Output, CacheRead: f.Usage.CacheRead, CacheWrite: f.Usage.CacheWrite,
			Reasoning: f.Usage.Reasoning,
		}
	}

	if f.Gate != nil {
		g := askOf(*f.Gate)
		out.Gate = &g
	}

	return out
}

// recordWorkerUsage records a turn a worker reports as it ends when it called its model from its node, with no
// gateway between (issue #2118): a Dispatch of the calling node whose runtime signs in itself (agy) under an account,
// not the gateway. The turn is recorded whatever the Dispatch's epoch or state: its tokens were spent. A worker whose
// model the gateway serves has each request recorded there, so its turns would count twice; they are passed over.
func (s *Server) recordWorkerUsage(ctx context.Context, call orchestration.NodeCall, turn nodeproto.TurnUsage) error {
	if s.workerUsage == nil {
		return nil
	}

	if turn.Turn < 1 {
		return fmt.Errorf("%w: a turn's number starts at 1", errBadPayload)
	}

	d, err := s.svc.GetDispatch(ctx, call.DispatchID)
	if err != nil {
		return err
	}

	if d.NodeID != call.NodeID {
		return fmt.Errorf("%w: dispatch %s is not this node's", orchestration.ErrConflict, d.ID)
	}

	conv, err := s.svc.GetConversation(ctx, d.ConversationID)
	if err != nil {
		return err
	}

	accounts, signsIn := profilestore.SignsInWith(conv.Runtime)
	if !signsIn || conv.AccountRef == profilestore.GatewayAccountRef {
		return nil
	}

	return s.workerUsage(ctx, WorkerUsage{
		DispatchID: d.ID, AccountID: conv.AccountRef, AccountRuntime: accounts, Model: d.Model, Turn: turn,
	})
}

// items stores a batch of a worker's transcript and answers with the newest
// item held, so the node moves its cursor (issue #43).
func (s *Server) items(ctx context.Context, nodeID string, b nodeproto.Items) nodeproto.ItemsAck {
	items := make([]orchestration.Item, 0, len(b.Items))
	for _, it := range b.Items {
		items = append(items, orchestration.Item{
			Seq: it.Seq, Kind: orchestration.ItemKind(it.Kind), Text: it.Text, CallID: it.CallID, Tool: it.Tool,
			Input: it.Input, Failed: it.Failed,
		})
	}

	seq, err := s.svc.AddItems(ctx, nodeID, b.DispatchID, items)

	switch {
	case err == nil:
		return nodeproto.ItemsAck{DispatchID: b.DispatchID, Seq: seq, Status: nodeproto.AckCommitted}
	case permanent(err):
		return nodeproto.ItemsAck{DispatchID: b.DispatchID, Status: nodeproto.AckRejected, Error: err.Error()}
	default:
		s.logger.WarnContext(ctx, "transcript items failed",
			slog.String("event", "nodeapi.items_failed"), slog.String("node_id", nodeID),
			slog.String("dispatch_id", b.DispatchID), slog.String("error", err.Error()))

		return nodeproto.ItemsAck{DispatchID: b.DispatchID, Status: nodeproto.AckTransient, Error: err.Error()}
	}
}
