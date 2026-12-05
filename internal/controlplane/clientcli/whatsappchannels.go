package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The WhatsApp Channels, from the terminal (issue #2153): a number of the bot's own each, linked by scanning a QR
// code with the bot's phone, which the terminal draws as OpenClaw's `channels login` does
// (extensions/whatsapp/src/login.ts:74-90).

// linkPoll is how often a linking's code is read again: WhatsApp changes it about every 20 seconds.
const linkPoll = 2 * time.Second

func whatsAppChannelState(c *openapi.WhatsAppChannel) string {
	switch {
	case c.Enabled && c.Connected:
		return "on, connected"
	case c.Enabled && c.LastError != nil:
		return "on, not connected: " + *c.LastError
	case c.Enabled:
		return "on, not connected yet"
	default:
		return "off"
	}
}

func whatsAppChannelLink(c *openapi.WhatsAppChannel) string {
	if c.WebLink {
		return "web link on"
	}

	return "web link off"
}

func whatsAppGroupState(g openapi.WhatsAppChannelGroup) string {
	switch {
	case !g.Enabled:
		return "off"
	case g.Always:
		return "on, answers every message"
	default:
		return "on, answers a mention or a reply"
	}
}

func printWhatsAppChannel(e *env, c *openapi.WhatsAppChannel, bots map[string]string) {
	e.printf("%s\tbot %s\tnumber %s\t%s\tmode %s\t%s\towner %s\n", c.Name, nameOf(bots, c.Bot), c.Number,
		whatsAppChannelState(c), c.Mode, whatsAppChannelLink(c), c.Owner)

	if c.ConnectedNumber != nil {
		e.printf("connected as %s until the control plane starts again\n", *c.ConnectedNumber)
	}

	for _, p := range c.People {
		e.printf("%s\t%s\n", p.Number, p.Name)
	}

	for _, g := range c.Groups {
		e.printf("group %s\t%s\t%s\n", g.ChatId, g.Name, whatsAppGroupState(g))
	}
}

func whatsAppChannelsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListWhatsAppChannelsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing the WhatsApp channels: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing the WhatsApp channels", resp.StatusCode(), resp.JSONDefault)
	}

	bots := botNames(ctx, e)

	return e.print(fs, resp.JSON200, func() {
		for i := range resp.JSON200.Data {
			c := &resp.JSON200.Data[i]
			e.printf("%s\tbot %s\tnumber %s\t%s\tmode %s\t%s\n", c.Name, nameOf(bots, c.Bot), c.Number,
				whatsAppChannelState(c), c.Mode, whatsAppChannelLink(c))
		}
	})
}

func whatsAppChannelShow(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	resp, err := e.api.GetWhatsAppChannelWithResponse(ctx, channel)
	if err != nil {
		return fmt.Errorf("reading WhatsApp channel %s: %w", channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("reading WhatsApp channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printWhatsAppChannel(e, resp.JSON200, botNames(ctx, e)) })
}

// whatsAppSettingsOf reads the settings flags; only those given change the Channel.
func whatsAppSettingsOf(ctx context.Context, e *env, fs *flag.FlagSet) (openapi.WhatsAppChannelSettings, error) {
	var set openapi.WhatsAppChannelSettings

	if ref := str(fs, "bot"); ref != "" {
		bot, err := botIDOf(ctx, e, ref)
		if err != nil {
			return set, err
		}

		set.Bot = &bot
	}

	if owner := str(fs, "owner"); owner != "" {
		set.Owner = &owner
	}

	if mode := str(fs, "mode"); mode != "" {
		m := openapi.WhatsAppChannelMode(mode)
		set.Mode = &m
	}

	on, off := boolean(fs, "on"), boolean(fs, "off")

	switch {
	case on && off:
		return set, errors.New("pass --on or --off, not both")
	case on || off:
		set.Enabled = &on
	}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "web-link" {
			link := boolean(fs, "web-link")
			set.WebLink = &link
		}
	})

	return set, nil
}

func whatsAppChannelSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	set, err := whatsAppSettingsOf(ctx, e, fs)
	if err != nil {
		return err
	}

	resp, err := e.api.PutWhatsAppChannelWithResponse(ctx, channel, set)
	if err != nil {
		return fmt.Errorf("setting WhatsApp channel %s: %w", channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting WhatsApp channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printWhatsAppChannel(e, resp.JSON200, botNames(ctx, e)) })
}

// whatsAppChannelLinkCmd links a Channel's number: it draws the code to scan, and a new one each time WhatsApp
// changes it, until the phone scanned one.
func whatsAppChannelLinkCmd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	set, err := whatsAppSettingsOf(ctx, e, fs)
	if err != nil {
		return err
	}

	begun, err := e.api.BeginWhatsAppChannelLinkWithResponse(ctx, channel, set)
	if err != nil {
		return fmt.Errorf("starting to link WhatsApp channel %s: %w", channel, err)
	}

	if begun.JSON200 == nil {
		return apiError("starting to link WhatsApp channel "+channel, begun.StatusCode(), begun.JSONDefault)
	}

	link := begun.JSON200
	shown := val(link.QrCode)
	e.printf("On the bot's phone, open WhatsApp › Settings › Linked devices › Link a device and scan this "+
		"code, within %d minutes:\n\n", max(1, link.ExpiresInSeconds/60))
	e.drawQR(shown)

	polling, stop := context.WithCancel(ctx)

	var wg sync.WaitGroup

	wg.Go(func() {
		tick := time.NewTicker(linkPoll)
		defer tick.Stop()

		for {
			select {
			case <-polling.Done():
				return
			case <-tick.C:
			}

			resp, err := e.api.GetWhatsAppChannelLinkWithResponse(polling, channel, link.Id)
			if err != nil || resp.JSON200 == nil || val(resp.JSON200.QrCode) == "" {
				continue
			}

			if code := val(resp.JSON200.QrCode); code != shown {
				shown = code
				e.printf("WhatsApp changed the code; scan this one:\n\n")
				e.drawQR(code)
			}
		}
	})

	done, err := e.api.CompleteWhatsAppChannelLinkWithResponse(ctx, channel, link.Id)

	stop()
	wg.Wait()

	if err != nil {
		return fmt.Errorf("linking WhatsApp channel %s: %w", channel, err)
	}

	if done.JSON200 == nil {
		return apiError("linking WhatsApp channel "+channel, done.StatusCode(), done.JSONDefault)
	}

	return e.print(fs, done.JSON200, func() {
		e.printf("WhatsApp channel %s is linked to %s\n", channel, done.JSON200.Number)
		printWhatsAppChannel(e, done.JSON200, botNames(ctx, e))
	})
}

// drawQR draws a code to scan. It is written as it is, not through printf: the terminal is given only the blocks
// and colors terminalQR makes, or the code's text made plain.
func (e *env) drawQR(code string) {
	_, _ = fmt.Fprint(e.out, terminalQR(code)+"\n")
}

// terminalQR draws a QR code in a terminal, two rows of modules a line in half blocks, dark on a light ground with
// a quiet zone of one module: OpenClaw's renderQrTerminal in its small mode (src/media/qr-terminal.ts, MIT,
// Copyright (c) 2026 OpenClaw Foundation), over rsc.io/qr.
func terminalQR(text string) string {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return plain(text)
	}

	const (
		margin       = 1
		blackOnWhite = "\x1b[47m\x1b[30m"
		reset        = "\x1b[0m"
	)

	dark := func(x, y int) bool {
		return x >= 0 && y >= 0 && x < code.Size && y < code.Size && code.Black(x, y)
	}

	var b strings.Builder

	for y := -margin; y < code.Size+margin; y += 2 {
		b.WriteString(blackOnWhite)

		for x := -margin; x < code.Size+margin; x++ {
			top, bottom := dark(x, y), dark(x, y+1)

			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}

		b.WriteString(reset + "\n")
	}

	return b.String()
}

func whatsAppChannelRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	resp, err := e.api.DeleteWhatsAppChannelWithResponse(ctx, channel)
	if err != nil {
		return fmt.Errorf("forgetting WhatsApp channel %s: %w", channel, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("forgetting WhatsApp channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"removed": channel}, func() {
		e.printf("WhatsApp channel %s is forgotten and its number logged out\n", channel)
	})
}

func whatsAppChannelPersonAdd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel, who := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.AddWhatsAppChannelPersonWithResponse(ctx, channel, openapi.NewWhatsAppChannelPerson{Who: who})
	if err != nil {
		return fmt.Errorf("adding %s to WhatsApp channel %s: %w", who, channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("adding "+who+" to WhatsApp channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	p := resp.JSON200

	return e.print(fs, p, func() { e.printf("%s may talk through WhatsApp channel %s\n", p.Number, channel) })
}

func whatsAppChannelPersonRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel, who := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.RemoveWhatsAppChannelPersonWithResponse(ctx, channel, who)
	if err != nil {
		return fmt.Errorf("removing %s from WhatsApp channel %s: %w", who, channel, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("removing "+who+" from WhatsApp channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"removed": who}, func() {
		e.printf("%s is off the list of WhatsApp channel %s\n", who, channel)
	})
}

// whatsAppChannelGroup switches a group on or off and sets whether it answers every message or a mention only.
func whatsAppChannelGroup(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel, group := fs.Arg(0), fs.Arg(1)

	var set openapi.WhatsAppChannelGroupSettings

	on, off := boolean(fs, "on"), boolean(fs, "off")
	always, mention := boolean(fs, "always"), boolean(fs, "mention")

	switch {
	case on && off:
		return errors.New("pass --on or --off, not both")
	case always && mention:
		return errors.New("pass --always or --mention, not both")
	case !on && !off && !always && !mention:
		return errors.New("pass --on or --off, or --always or --mention")
	}

	if on || off {
		set.Enabled = &on
	}

	if always || mention {
		set.Always = &always
	}

	resp, err := e.api.SetWhatsAppChannelGroupWithResponse(ctx, channel, group, set)
	if err != nil {
		return fmt.Errorf("setting group %s of WhatsApp channel %s: %w", group, channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting group "+group+" of WhatsApp channel "+channel, resp.StatusCode(),
			resp.JSONDefault)
	}

	g := resp.JSON200

	return e.print(fs, g, func() { e.printf("group %s\t%s\t%s\n", g.ChatId, g.Name, whatsAppGroupState(*g)) })
}

// whatsAppChannelFlags are the settings a link or a change gives.
func whatsAppChannelFlags(fs *flag.FlagSet) {
	fs.String("bot", "", "the bot the channel talks to, by id or name; the main bot for a new channel")
	fs.String("owner", "", "your own WhatsApp number with its country code, by which your messages are known")
	fs.String("mode", "", "who may talk through the channel: owner, allowlist or everyone; owner for a new one")
	fs.Bool("on", false, "switch the channel on")
	fs.Bool("off", false, "switch the channel off")
	fs.Bool("web-link", false, "end a direct chat's reply with a link to the chat in the web client; "+
		"-web-link=false takes it off")
}

func whatsAppChannelsCommands() []command {
	return []command{
		{
			name: "channels whatsapp list", summary: "the WhatsApp channels: each a number of the bot's own, the bot it " +
				"talks to and whether it is connected (owner)",
			flags: jsonFlag, run: whatsAppChannelsList,
		},
		{
			name: "channels whatsapp show", args: "<channel>", min: 1, max: 1,
			summary: "a WhatsApp channel, who may talk through it, its groups and whether it is connected (owner)",
			flags:   jsonFlag, run: whatsAppChannelShow,
		},
		{
			name: "channels whatsapp link", args: "<channel>", min: 1, max: 1, long: true,
			summary: "link a WhatsApp channel's number, the bot's own and never yours, by scanning the QR code drawn " +
				"here with the bot's phone; a new channel needs your own number. Linking a channel again replaces " +
				"its device (owner)",
			flags: func(fs *flag.FlagSet) {
				whatsAppChannelFlags(fs)
				jsonFlag(fs)
			},
			run: whatsAppChannelLinkCmd,
		},
		{
			name: "channels whatsapp set", args: "<channel>", min: 1, max: 1,
			summary: "change a linked WhatsApp channel: the bot it talks to, your own number, who may talk through it, " +
				"whether it is on, and whether a reply ends with a link to the web client (owner)",
			flags: func(fs *flag.FlagSet) {
				whatsAppChannelFlags(fs)
				jsonFlag(fs)
			},
			run: whatsAppChannelSet,
		},
		{
			name: "channels whatsapp rm", args: "<channel>", min: 1, max: 1,
			summary: "forget a WhatsApp channel and its people, and log its number out (owner)",
			flags:   jsonFlag, run: whatsAppChannelRemove,
		},
		{
			name: "channels whatsapp allow", args: "<channel> <number>", min: 2, max: 2,
			summary: "add someone, by their WhatsApp number with its country code, who may talk through a WhatsApp " +
				"channel when its mode is allowlist (owner)",
			flags: jsonFlag, run: whatsAppChannelPersonAdd,
		},
		{
			name: "channels whatsapp disallow", args: "<channel> <number>", min: 2, max: 2,
			summary: "take someone off a WhatsApp channel's list (owner)",
			flags:   jsonFlag, run: whatsAppChannelPersonRemove,
		},
		{
			name: "channels whatsapp group", args: "<channel> <group>", min: 2, max: 2,
			summary: "switch a WhatsApp group on or off, and set whether the bot answers there every message or only a " +
				"mention of it or a reply to it, which is the default (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("on", false, "answer in the group")
				fs.Bool("off", false, "say nothing in the group")
				fs.Bool("always", false, "answer every message in the group")
				fs.Bool("mention", false, "answer only a mention of the bot or a reply to it")
				jsonFlag(fs)
			},
			run: whatsAppChannelGroup,
		},
	}
}
