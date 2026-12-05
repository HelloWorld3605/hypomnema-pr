package routines

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging/whatsapp"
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

// Attachment is the one file a script run delivers with its text (issue #1890, row 8): the file the run's launcher
// found in the run's output directory after the script ended and gave the control plane (Runner.Attach), or why it
// gave none. Dir is that directory, as the script saw it, and Name the file's name in it.
type Attachment struct {
	Dir     string
	Name    string
	Data    []byte
	Size    int64
	Refusal string
}

// channel is what a kind of destination takes with a file: how large a file may be, and whether it carries the text
// as its caption.
type channel struct {
	maxFile int64
	caption bool
}

// channels are the kinds of destination. WhatsApp sends a file as a document, an image or a video with the text as
// its caption (messaging/whatsapp/send.go, build), up to OpenClaw's outbound cap for WhatsApp media
// (extensions/whatsapp/src/accounts.ts L48, DEFAULT_WHATSAPP_MEDIA_MAX_MB 50). Zalo sends a file and a text as two
// messages, as zca-js does (bridges/zalo/src/bridge.mjs, send), so the text goes first and the file after it, up to
// the file bound Hypomnema's Zalo takes (messaging/zalo/media.go, maxFileBytes 50 MiB, after zaloclaw).
var channels = map[string]channel{
	"whatsapp": {maxFile: routinestore.MaxAttachmentBytes, caption: true},
	"zalo":     {maxFile: routinestore.MaxAttachmentBytes},
}

// Messaging delivers a Routine's output through the owner's messaging Connection a destination names (issue #1890),
// as whatsapp_send and zalo_send send (agentapi, messaging_tools.go): the service proxy judges the send first by the
// owner's answer for the Connection's "send" action, then it is sent. The owner set the destinations, which is his
// standing approval of the Routine's sends there: an action that asks does not ask, and one he set to never, or that
// the Bot may not do with his accounts, is refused (serviceproxy.Act.Preapproved).
type Messaging struct {
	Judge Judge
	Send  Send
	Bots  Bots
}

// Approved checks that the owner's approval of a Routine's destinations still holds, right before a send.
type Approved func(ctx context.Context) error

// Deliver sends text, and the file when there is one, to one of the Routine's destinations. Each send, the text and
// the file when they go apart, is checked on its own right before it goes: the owner's approval of the list still
// holds (approved), and the service proxy lets it, as OpenClaw checks a standing grant when it is used
// (src/gateway/operator-approval-standing-grants.worker.ts L350-382), so an approval or a policy changed meanwhile
// stops what has not gone yet.
func (m Messaging) Deliver(ctx context.Context, routine routinestore.Routine, to routinestore.Destination,
	runID, text string, file *Attachment, approved Approved,
) error {
	bot, err := m.Bots.GetBot(ctx, routine.Bot)
	if err != nil {
		return err
	}

	send := func(out messaging.Outgoing) error {
		if err := approved(ctx); err != nil {
			return err
		}

		if err := m.Judge.Judge(ctx, act(routine, bot, to, runID, out)); err != nil {
			return err
		}

		_, err := m.Send(ctx, to.Integration, to.Label, out)

		return err
	}

	if file == nil {
		return send(messaging.Outgoing{Chat: to.Chat, Text: text})
	}

	out := messaging.Outgoing{Chat: to.Chat, Text: text, File: file.Data, FileName: file.Name}
	if channels[to.Integration].caption && whatsapp.ValidateCaption(text, file.Name, file.Data) == nil {
		return send(out)
	}

	// The text first, then the file, when the file cannot carry it (issue #1890, row 8).
	if text != "" {
		if err := send(messaging.Outgoing{Chat: to.Chat, Text: text}); err != nil {
			return err
		}
	}

	out.Text = ""
	if err := send(out); err != nil {
		if text == "" {
			return err
		}

		return fmt.Errorf("the text was sent, but not the file: %w", err)
	}

	return nil
}

// act is the service proxy's act for one send of a Routine's delivery: the Connection's "send" action, approved
// standing by the owner's list (serviceproxy.Act.Preapproved), with what it sends.
func act(routine routinestore.Routine, bot orchestration.Bot, to routinestore.Destination, runID string,
	out messaging.Outgoing,
) serviceproxy.Act {
	parts := []string{to.Label, to.Chat, out.Text, runID}
	fields := []orchestration.Field{{Label: "Chat", Value: to.Chat}}

	if out.Text != "" {
		fields = append(fields, orchestration.Field{Label: "Text", Value: out.Text})
	}

	if out.FileName != "" {
		sum := sha256.Sum256(out.File)
		parts = append(parts, out.FileName, hex.EncodeToString(sum[:]))
		fields = append(fields, orchestration.Field{
			Label: "File", Value: fmt.Sprintf("%s (%d bytes)", out.FileName, len(out.File)),
		})
	}

	hash := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	fields = append(fields, orchestration.Field{
		Label: "Routine", Value: routine.Name + " (" + routine.ID + "), run " + runID,
	})

	return serviceproxy.Act{
		Caller: serviceproxy.Caller{
			Name: "routine " + routine.ID + " of bot " + routine.Bot, Bot: routine.Bot,
			OwnerReadOnly: bot.ReadsOwnerAccountsOnly(),
		},
		Integration: to.Integration, Label: to.Label, ChatID: routine.ChatID, Action: to.Integration + ".send",
		Subject: to.Chat, Hash: hex.EncodeToString(hash[:]), Preapproved: true, Fields: fields,
	}
}

// mediaTag starts a line of a script's output that names the file to deliver with it, as Hermes and OpenClaw read
// MEDIA:<path> in what a job printed (Hermes gateway/platforms/base.py extract_media; OpenClaw docs/tools/index.md,
// MEDIA: directives limited to the allowed local roots).
const mediaTag = "MEDIA:"

// splitMedia takes the lines that name a file out of a script's output: the text without them, and the paths they
// name, each once, in order.
func splitMedia(output string) (text string, paths []string) {
	lines := strings.Split(output, "\n")
	kept := lines[:0]

	for _, line := range lines {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), mediaTag)
		if !ok {
			kept = append(kept, line)

			continue
		}

		if path := strings.Trim(strings.TrimSpace(rest), "`\"'"); path != "" && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}

	return strings.Join(kept, "\n"), paths
}

// attached is the file a run's output names, from what its launcher gave (a, nil when it gave nothing), or why it
// is not delivered. Only a file at the top of the run's own output directory is: a path that leads outside it is
// refused here, and a link that does was refused by the launcher, which reads the directory without following one
// out of it.
func attached(paths []string, a *Attachment) (*Attachment, string) {
	switch {
	case len(paths) == 0:
		return nil, ""
	case len(paths) > 1:
		return nil, fmt.Sprintf("the output names %d files; a run delivers one", len(paths))
	}

	named := filepath.Clean(paths[0])
	if filepath.IsAbs(named) && a != nil && a.Dir != "" {
		if rel, err := filepath.Rel(a.Dir, named); err == nil {
			named = rel
		}
	}

	if filepath.IsAbs(named) || named == ".." || strings.HasPrefix(named, "../") {
		return nil, fmt.Sprintf("the file %s is outside the run's output directory ($%s); only a file there is "+
			"delivered", paths[0], OutputEnv)
	}

	switch {
	case a == nil:
		return nil, fmt.Sprintf("the file %s was not found in the run's output directory ($%s)", paths[0], OutputEnv)
	case a.Refusal != "":
		return nil, a.Refusal
	case named != a.Name:
		return nil, fmt.Sprintf("the file %s is not the one file in the run's output directory ($%s), %s",
			paths[0], OutputEnv, a.Name)
	case len(a.Data) == 0:
		return nil, fmt.Sprintf("the file %s is empty", a.Name)
	}

	return a, ""
}

// OutputEnv names, to a script, its run's output directory, where it writes the one file it delivers
// (deploy/coordinator/hypomnema-routine).
const OutputEnv = "HYPOMNEMA_ROUTINE_OUTPUT"

// fileRefusal is why a file is not delivered to a destination: larger than its channel takes.
func fileRefusal(to routinestore.Destination, file *Attachment) string {
	if file == nil {
		return ""
	}

	if limit := channels[to.Integration].maxFile; int64(len(file.Data)) > limit {
		return fmt.Sprintf("the file %s is %d bytes; %s takes a file of at most %d MiB", file.Name, len(file.Data),
			to.Integration, limit>>20)
	}

	return ""
}
