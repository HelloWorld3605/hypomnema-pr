package routines

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// Judge answers an act of the control plane for a Connection: the service proxy's (serviceproxy.Proxy.Judge).
type Judge interface {
	Judge(ctx context.Context, a serviceproxy.Act) error
}

// Send sends a message as the owner through a messaging Connection (integration.Service.Send).
type Send func(ctx context.Context, integration, label string, out messaging.Outgoing) (messaging.Message, error)

// Bots reads a Routine's Bot.
type Bots interface {
	GetBot(ctx context.Context, id string) (orchestration.Bot, error)
}

// Messaging delivers a Routine's output through the owner's messaging Connection its destination names (issue
// #1890), as whatsapp_send sends (agentapi, messaging_tools.go): the service proxy judges the send first by the
// owner's answer for the Connection's "send" action, then it is sent. The owner set the destination, which is his
// standing approval of the Routine's sends there: an action that asks does not ask, and one he set to never, or
// that the Bot may not do with his accounts, is refused (serviceproxy.Act.Preapproved).
type Messaging struct {
	Judge Judge
	Send  Send
	Bots  Bots
}

// Deliver sends text to the Routine's destination.
func (m Messaging) Deliver(ctx context.Context, routine routinestore.Routine, runID, text string) error {
	bot, err := m.Bots.GetBot(ctx, routine.Bot)
	if err != nil {
		return err
	}

	to := routine.Deliver
	hash := sha256.Sum256([]byte(strings.Join([]string{to.Label, to.Chat, text, runID}, "\x00")))

	if err := m.Judge.Judge(ctx, serviceproxy.Act{
		Caller: serviceproxy.Caller{
			Name: "routine " + routine.ID + " of bot " + routine.Bot, Bot: routine.Bot,
			OwnerReadOnly: bot.ReadsOwnerAccountsOnly(),
		},
		Integration: to.Integration, Label: to.Label, ChatID: routine.ChatID, Action: to.Integration + ".send",
		Subject: to.Chat, Hash: hex.EncodeToString(hash[:]), Preapproved: true,
		Fields: []orchestration.Field{
			{Label: "Chat", Value: to.Chat}, {Label: "Text", Value: text},
			{Label: "Routine", Value: routine.Name + " (" + routine.ID + "), run " + runID},
		},
	}); err != nil {
		return err
	}

	_, err = m.Send(ctx, to.Integration, to.Label, messaging.Outgoing{Chat: to.Chat, Text: text})

	return err
}
