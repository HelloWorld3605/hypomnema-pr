package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The alerting layer from the terminal (issue #1757): its sources, switched on and off with their Connection and
// Bot, and its findings. Only the owner reads or changes them.

func alertingSources(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListAlertingSourcesWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing the alerting sources: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing the alerting sources", resp.StatusCode(), resp.JSONDefault)
	}

	bots := botNames(ctx, e)

	return e.print(fs, resp.JSON200, func() {
		for i := range resp.JSON200.Data {
			printAlertingSource(e, &resp.JSON200.Data[i], bots)
		}
	})
}

// printAlertingSource prints a source on one line: its name, on or off, its health, Connection, Bot, the last read
// that succeeded apart from the last attempt and its error, and today's paid requests against the cap.
func printAlertingSource(e *env, s *openapi.AlertingSource, bots map[string]string) {
	onOff := "off"
	if s.Enabled {
		onOff = "on"
	}

	connection, bot := "connection -", "bot -"
	if s.Connection != "" {
		connection = "connection " + s.Connection
	}

	if s.Bot != "" {
		bot = "bot " + nameOf(bots, s.Bot)
	}

	attempt := "last attempt " + when(s.LastAttemptAt)
	if s.LastError != nil {
		attempt += " failed: " + *s.LastError
	}

	paid := "pays nothing"
	if s.PaidCap > 0 {
		paid = fmt.Sprintf("paid today %d/%d", s.PaidToday, s.PaidCap)
	}

	e.printf("%s\t%s\t%s\t%s\t%s\tevery %s\tlast success %s\t%s\t%s\n", s.Name, onOff, s.Health, connection, bot,
		time.Duration(s.EverySeconds)*time.Second, when(s.LastSuccessAt), attempt, paid)
}

func alertingSourceSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)
	on, off := boolean(fs, "on"), boolean(fs, "off")

	if on == off {
		return errors.New("pass --on or --off, one of them")
	}

	set := openapi.AlertingSourceSettings{Enabled: on}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "connection" {
			connection := str(fs, "connection")
			set.Connection = &connection
		}
	})

	ref, noBot := str(fs, "bot"), boolean(fs, "no-bot")

	switch {
	case ref != "" && noBot:
		return errors.New("pass --bot or --no-bot, not both")
	case noBot:
		set.Bot = new("")
	case ref != "":
		bot, err := botIDOf(ctx, e, ref)
		if err != nil {
			return err
		}

		set.Bot = &bot
	}

	resp, err := e.api.SetAlertingSourceWithResponse(ctx, name, set)
	if err != nil {
		return fmt.Errorf("setting alerting source %s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting alerting source "+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		printAlertingSource(e, resp.JSON200, botNames(ctx, e))

		if resp.JSON200.Enabled {
			e.printf("%s is on. Nothing is read or paid now: its first read comes on its schedule, every %s.\n",
				name, time.Duration(resp.JSON200.EverySeconds)*time.Second)
		}
	})
}

func alertingFindings(ctx context.Context, e *env, fs *flag.FlagSet) error {
	open, all := boolean(fs, "open"), boolean(fs, "all")
	if open && all {
		return errors.New("pass --open or --all, not both")
	}

	params := &openapi.ListAlertingFindingsParams{}
	if all {
		params.State = new(openapi.ListAlertingFindingsParamsStateAll)
	}

	if source := str(fs, "source"); source != "" {
		params.Source = &source
	}

	resp, err := e.api.ListAlertingFindingsWithResponse(ctx, params)
	if err != nil {
		return fmt.Errorf("listing the findings: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing the findings", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		for _, f := range resp.JSON200.Data {
			notice := "never told"
			if f.NotifiedAt != nil {
				notice = "told " + when(f.NotifiedAt) + " at " + string(val(f.NotifiedSeverity))
			}

			e.printf("%s/%s/%s\t%s\t%s\t%s\tstarts %s\tends %s\t%s\n", f.Source, f.Subject, f.Rule, f.Severity,
				f.State, f.Title, when(&f.StartsAt), when(f.EndsAt), notice)
		}
	})
}

func alertingCommands() []command {
	return []command{
		{
			name: "alerting sources", summary: "the alerting sources: on or off, health, Connection, Bot, last read " +
				"that succeeded apart from the last attempt, and paid requests today against the cap (owner)",
			flags: jsonFlag, run: alertingSources,
		},
		{
			name: "alerting sources set", args: "<source>", min: 1, max: 1,
			summary: "switch an alerting source on or off and name the Connection it reads and the bot a new or " +
				"escalated finding wakes; switching on reads nothing at once (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("on", false, "switch the source on: its first read comes on its schedule")
				fs.Bool("off", false, "switch the source off")
				fs.String("connection", "", "the Connection it reads as <integration>:<label>, such as aws:main-read")
				fs.String("bot", "", "the bot a new or escalated finding wakes, by id or name")
				fs.Bool("no-bot", false, "wake no bot: the card goes alone")
				jsonFlag(fs)
			},
			run: alertingSourceSet,
		},
		{
			name: "alerting findings", summary: "the alerting findings: fingerprint, severity, state, title, starts and " +
				"ends, and the last notice (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("open", false, "only the open ones, the oldest first (default)")
				fs.Bool("all", false, "the resolved ones too, the newest first, up to 500")
				fs.String("source", "", "only this source's, such as aws-cost")
				jsonFlag(fs)
			},
			run: alertingFindings,
		},
	}
}
