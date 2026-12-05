package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

// Routines from the terminal (issue #211): the owner makes, changes, pauses,
// runs and removes them, as `hermes cron` does for Hermes's jobs; a Bot
// makes one with the same command from its chat and runs it once; the
// launcher of a script Routine gets the script here before it runs it.

// routineEnv names the Routine whose script runs, set by its launcher: a
// Routine's run makes and changes no Routines.
const routineEnv = "HYPOMNEMA_ROUTINE"

// runKeyFile is the file, beside a script, that holds the key of the run
// the script runs in, for the Routine named.
func runKeyFile(dir, routineID string) string { return filepath.Join(dir, ".run-"+routineID) }

func routineFlags(fs *flag.FlagSet) {
	fs.String("bot", "", "the bot the routine belongs to, by id or name (default: the bot this is, or the main bot)")
	fs.Int("every", 0, "run every this many minutes, 5 to 1440 (0 clears a schedule when --on is set)")
	fs.String("cron", "", "run by this 5-field cron expression; needs --tz")
	fs.String("tz", "", "the IANA time zone of the cron expression, such as Asia/Ho_Chi_Minh")
	fs.Var(&listFlag{}, "on", "start on an event (<source>.<kind>, e.g. github.pr_opened, inbox.item_created); "+
		"repeat or join with commas; none clears triggers (allows omitting --every/--cron)")
	fs.Var(&listFlag{}, "in", "optional repository or source filter for --on triggers (repeat or join with commas)")
	fs.String("subject", "", "optional subject filter for --on triggers (e.g. owner/repo#42)")
	fs.String("label", "", "optional label filter for --on github triggers")
	fs.String("text-contains", "", "optional case-insensitive substring filter for --on triggers")
	fs.Var(&listFlag{}, "from", "optional actor allow-list for --on triggers (repeat or join with commas)")
	fs.Var(&listFlag{}, "except-from", "optional actor deny-list for --on triggers (repeat or join with commas)")
	fs.Bool("from-owner", false, "opt into matching the owner's own events (github.pr_opened only)")
	fs.Int("debounce", 0, "optional debounce window in seconds for --on triggers")
	fs.Int("max-wait", 0, "optional max coalescing wait in seconds for --on triggers (requires --debounce)")
	fs.String("prompt-file", "", "a file with the prompt the bot works on at each run, or - for standard input")
	fs.String("script-file", "", "a file with the script to run at each run with no model, or - for standard input; "+
		"with --prompt-file, a check that runs first and wakes the bot only when it finds work")
	fs.String("script", "", "the script's file name (default: --script-file's name)")
	fs.String("builtin-check", "", "built-in Go pre-run check key (owner only, mutually exclusive with --script-file)")
	fs.Int("timeout", 0, "seconds a script may run (default 600)")
	fs.String("summary", "", "what the work is, in one line")
	fs.String("access", "", "full or read (owner only; read is for a prompt, and its check reads as its runs do)")
	fs.String("chat", "", "the chat the routine is made in: where its results and a failure are told")
	fs.Bool("quiet", false, "a run's result is not told in that chat")
	fs.Var(&listFlag{}, "deliver", "owner only: send a script routine's output by itself, without asking each "+
		"time, instead of to its chat, to whatsapp:<label>:<chat id> or zalo:<label>:<group id>; repeat it or join "+
		"several with commas for a list, which replaces the one it has; none to stop (default: keep what it has)")
	jsonFlag(fs)
}

// routineBot is the id of the Bot a command is for: the one named, the one
// this process is, or the main one.
func routineBot(ctx context.Context, e *env, fs *flag.FlagSet) (string, error) {
	if bot := str(fs, "bot"); bot != "" {
		return botIDOf(ctx, e, bot)
	}

	if bot := os.Getenv(botEnv); bot != "" {
		return bot, nil
	}

	return mainBotID(ctx, e)
}

// routineSettings reads what the flags say on top of what a Routine has: a
// flag left out keeps it, as `bots set` does. What runs is given whole: a
// prompt, a script, or both, a prompt whose script checks first (issue
// #656). The chat is the one named, or the one pi works in.
func routineSettings(e *env, fs *flag.FlagSet, have *openapi.Routine) (openapi.RoutineSettings, error) {
	var set openapi.RoutineSettings

	if have != nil {
		set = openapi.RoutineSettings{
			Kind: have.Kind, Prompt: have.Prompt, Script: have.Script, ScriptText: have.ScriptText,
			BuiltinCheck: have.BuiltinCheck, EveryMinutes: have.EveryMinutes, Cron: have.Cron, Timezone: have.Timezone,
			Triggers: have.Triggers, Summary: have.Summary, ChatId: have.ChatId, Announce: &have.Announce,
		}

		if val(have.Script) != "" || val(have.BuiltinCheck) != "" {
			set.TimeoutSeconds = &have.TimeoutSeconds
		}
	}

	if chat := os.Getenv(chatEnv); chat != "" {
		set.ChatId = &chat
	}

	if routine := os.Getenv(routineEnv); routine != "" {
		set.FromRoutine = &routine
	}

	var (
		failed             error
		prompt, scriptText *string
	)

	// What runs is applied first, so that --timeout and --script, read after, stay.
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "prompt-file" && f.Name != "script-file" {
			return
		}

		text, err := e.read(f.Value.String())
		if err != nil {
			failed = err
		}

		if f.Name == "prompt-file" {
			prompt = &text
		} else {
			scriptText = &text
		}
	})

	switch {
	case prompt != nil && scriptText != nil:
		set.Kind, set.Prompt, set.ScriptText = openapi.Prompt, prompt, scriptText
	case prompt != nil:
		set.Kind, set.Prompt, set.Script, set.ScriptText, set.TimeoutSeconds = openapi.Prompt, prompt, nil, nil, nil
	case scriptText != nil:
		set.Kind, set.ScriptText, set.Prompt = openapi.Script, scriptText, nil
	}

	if file := str(fs, "script-file"); scriptText != nil && val(set.Script) == "" && file != "-" {
		name := filepath.Base(file)
		set.Script = &name
	}

	var (
		hasOn             bool
		hasTriggerFilters bool
		onRaw             []string
		inFilter          []string
		fromFilter        []string
		exceptFromFilter  []string
		subjectFilter     string
		labelFilter       string
		textFilter        string
		fromOwner         bool
		debounceSeconds   int
		maxWaitSeconds    int
	)

	fs.Visit(func(f *flag.Flag) {
		v := f.Value.String()

		switch f.Name {
		case "every":
			n := number(fs, "every")
			if n == 0 {
				set.EveryMinutes, set.Cron, set.Timezone = nil, nil, nil
			} else {
				set.EveryMinutes, set.Cron, set.Timezone = &n, nil, nil
			}
		case "cron":
			if v == "" {
				set.Cron, set.Timezone = nil, nil
			} else {
				set.Cron, set.EveryMinutes = &v, nil
			}
		case "tz":
			set.Timezone = &v
		case "on":
			hasOn = true
			onRaw = splitListFlag(f.Value.(*listFlag)) //nolint:forcetypeassert // routineFlags made it a listFlag.
		case "in":
			hasTriggerFilters = true
			inFilter = splitListFlag(f.Value.(*listFlag)) //nolint:forcetypeassert // routineFlags made it a listFlag.
		case "subject":
			hasTriggerFilters = true
			subjectFilter = v
		case "label":
			hasTriggerFilters = true
			labelFilter = v
		case "text-contains":
			hasTriggerFilters = true
			textFilter = v
		case "from":
			hasTriggerFilters = true
			fromFilter = splitListFlag(f.Value.(*listFlag)) //nolint:forcetypeassert // routineFlags made it a listFlag.
		case "except-from":
			hasTriggerFilters = true
			exceptFromFilter = splitListFlag(f.Value.(*listFlag)) //nolint:forcetypeassert // routineFlags made it a listFlag.
		case "from-owner":
			hasTriggerFilters = true
			fromOwner = boolean(fs, "from-owner")
		case "debounce":
			hasTriggerFilters = true
			debounceSeconds = number(fs, "debounce")
		case "max-wait":
			hasTriggerFilters = true
			maxWaitSeconds = number(fs, "max-wait")
		case "script":
			set.Script = &v
		case "builtin-check":
			set.BuiltinCheck = &v
			set.Script, set.ScriptText = nil, nil
		case "timeout":
			n := number(fs, "timeout")
			set.TimeoutSeconds = &n
		case "summary":
			set.Summary = &v
		case "access":
			access := openapi.RoutineAccess(v)
			set.Access = &access
		case "chat":
			set.ChatId = &v
		case "quiet":
			announce := !boolean(fs, "quiet")
			set.Announce = &announce
		case "deliver":
			list := []string(*f.Value.(*listFlag)) //nolint:forcetypeassert // routineFlags made it a listFlag.
			set.Deliver = &list
		}
	})

	if failed != nil {
		return set, failed
	}

	if hasOn {
		triggers, err := buildRoutineTriggers(
			onRaw, inFilter, subjectFilter, labelFilter, textFilter,
			fromFilter, exceptFromFilter, fromOwner, debounceSeconds, maxWaitSeconds,
		)
		if err != nil {
			return set, err
		}

		set.Triggers = triggers
	} else if hasTriggerFilters {
		return set, fmt.Errorf("%w: event trigger filter flags require --on", ErrUsage)
	}

	if set.Kind == "" {
		return set, fmt.Errorf("%w: say what the routine runs with --prompt-file or --script-file", ErrUsage)
	}

	return set, nil
}

func splitListFlag(l *listFlag) []string {
	var out []string

	for _, item := range *l {
		for part := range strings.SplitSeq(item, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}

	return out
}

func buildRoutineTriggers(
	onRaw, inFilter []string,
	subjectFilter, labelFilter, textFilter string,
	fromFilter, exceptFromFilter []string,
	fromOwner bool,
	debounceSeconds, maxWaitSeconds int,
) (*[]openapi.RoutineEventTrigger, error) {
	if len(onRaw) == 1 && onRaw[0] == routinestore.DeliverNone {
		return nil, nil //nolint:nilnil // "none" explicitly clears event triggers.
	}

	if len(onRaw) == 0 {
		return nil, fmt.Errorf("%w: --on requires <source>.<kind>, such as github.pr_opened", ErrUsage)
	}

	triggers := make([]openapi.RoutineEventTrigger, 0, len(onRaw))

	for _, raw := range onRaw {
		if raw == routinestore.DeliverNone {
			return nil, fmt.Errorf("%w: none stands alone to clear event triggers", ErrUsage)
		}

		source, kind, ok := strings.Cut(raw, ".")
		source, kind = strings.TrimSpace(source), strings.TrimSpace(kind)
		if !ok || source == "" || kind == "" {
			return nil, fmt.Errorf("%w: event trigger %q must be <source>.<kind>, such as github.pr_opened",
				ErrUsage, raw)
		}

		t := openapi.RoutineEventTrigger{
			Source: openapi.RoutineEventTriggerSource(source),
			Kind:   kind,
		}

		if len(inFilter) > 0 {
			in := append([]string(nil), inFilter...)
			t.In = &in
		}

		if subjectFilter != "" {
			s := subjectFilter
			t.Subject = &s
		}

		if labelFilter != "" {
			l := labelFilter
			t.Label = &l
		}

		if textFilter != "" {
			tx := textFilter
			t.TextContains = &tx
		}

		if len(fromFilter) > 0 {
			f := append([]string(nil), fromFilter...)
			t.From = &f
		}

		if len(exceptFromFilter) > 0 {
			ef := append([]string(nil), exceptFromFilter...)
			t.ExceptFrom = &ef
		}

		if fromOwner {
			v := true
			t.FromOwner = &v
		}

		if debounceSeconds > 0 {
			d := debounceSeconds
			t.DebounceSeconds = &d
		}

		if maxWaitSeconds > 0 {
			m := maxWaitSeconds
			t.MaxWaitSeconds = &m
		}

		triggers = append(triggers, t)
	}

	return &triggers, nil
}

func formatTrigger(t openapi.RoutineEventTrigger) string {
	base := string(t.Source) + "." + t.Kind

	var details []string
	if in := val(t.In); len(in) > 0 {
		details = append(details, "in="+strings.Join(in, ","))
	}

	if s := val(t.Subject); s != "" {
		details = append(details, "subject="+s)
	}

	if l := val(t.Label); l != "" {
		details = append(details, "label="+l)
	}

	if tx := val(t.TextContains); tx != "" {
		details = append(details, "text="+tx)
	}

	if f := val(t.From); len(f) > 0 {
		details = append(details, "from="+strings.Join(f, ","))
	}

	if ef := val(t.ExceptFrom); len(ef) > 0 {
		details = append(details, "except_from="+strings.Join(ef, ","))
	}

	if val(t.FromOwner) {
		details = append(details, "from_owner")
	}

	if d := val(t.DebounceSeconds); d > 0 {
		if mw := val(t.MaxWaitSeconds); mw > 0 {
			details = append(details, fmt.Sprintf("debounce=%ds/%ds", d, mw))
		} else {
			details = append(details, fmt.Sprintf("debounce=%ds", d))
		}
	}

	if len(details) == 0 {
		return base
	}

	return fmt.Sprintf("%s (%s)", base, strings.Join(details, ", "))
}

func when(t *time.Time) string {
	if t == nil {
		return "-"
	}

	return t.Local().Format("2006-01-02 15:04")
}

// printRoutineLine prints a Routine with its Bot's name, from bots (botNames).
func printRoutineLine(e *env, bots map[string]string, r openapi.Routine) {
	last := "never ran"
	if r.LastRun != nil {
		last = fmt.Sprintf("last %s %s", r.LastRun.State, when(&r.LastRun.StartedAt))
	}

	delivery := ""
	if to := val(r.Deliver); len(to) > 0 {
		delivery = "\tdestinations " + strings.Join(to, ",")
		if !val(r.DeliverApproved) {
			delivery += " (approval needed)"
		}
	}

	triggers := ""
	if ts := val(r.Triggers); len(ts) > 0 {
		names := make([]string, len(ts))
		for i, t := range ts {
			names[i] = string(t.Source) + "." + t.Kind
		}

		triggers = "\ttriggers " + strings.Join(names, ",")
	}

	e.printf("%s\t%s/%s\t%s\t%s\t%s\tnext %s\t%s%s%s\n", r.Id, nameOf(bots, r.Bot), r.Name, r.Kind, r.Schedule,
		r.State, when(r.NextRunAt), last, triggers, delivery)
}

func printRun(e *env, r openapi.RoutineRun) {
	line := fmt.Sprintf("%s\t%s\t%s\t%s", r.Id, r.State, r.StartedBy, when(&r.StartedAt))
	if src, kind := val(r.EventSource), val(r.EventKind); src != "" && kind != "" {
		ev := src + "." + kind
		if subj := val(r.EventSubject); subj != "" {
			ev += " " + subj
		}

		line += "\tevent " + ev
	}

	if r.ExitCode != nil {
		line += fmt.Sprintf("\texit %d", *r.ExitCode)
	}

	if chat := val(r.ChatId); chat != "" {
		line += "\tchat " + chat
	}

	e.printf("%s\n", line)

	if r.Error != "" {
		e.printf("  %s\n", r.Error)
	}

	if r.Delivery != nil {
		e.printf("  %s\n", strings.ReplaceAll(string(*r.Delivery), "_", " "))

		for _, d := range val(r.Deliveries) {
			e.printf("  - %s\n", deliveryLine(d))
		}
	}
}

// deliveryLine says how a run went to one destination.
func deliveryLine(d openapi.RoutineDelivery) string {
	line := d.To + ": " + strings.ReplaceAll(string(d.Delivery), "_", " ")
	if failure := val(d.Error); failure != "" {
		line += ": " + failure
	}

	return line
}

func printRoutine(e *env, bots map[string]string, r *openapi.Routine) {
	printRoutineLine(e, bots, *r)
	e.printf("%s\n", r.Sentence)
	if r.Access == openapi.Read {
		e.printf("Read-only: results stay in each run's chat.\n")
	}

	if reason := val(r.PausedReason); reason != "" {
		e.printf("%s\n", reason)
	}

	if r.Failures > 0 {
		e.printf("%d runs failed in a row\n", r.Failures)
	}

	if r.Skipped > 0 {
		e.printf("%d times were skipped while a run was still going; the last at %s\n", r.Skipped, when(r.LastSkippedAt))
	}

	if chat := val(r.ChatId); chat != "" && r.Access != openapi.Read {
		told := "its results are told there"

		switch {
		case len(val(r.Deliver)) > 0:
			told = "an output not delivered is told there"
		case !r.Announce:
			told = "its results are not told there"
		}

		e.printf("made in chat %s; %s\n", chat, told)
	}

	if to := val(r.Deliver); len(to) > 0 {
		list := strings.Join(to, ",")
		if val(r.DeliverApproved) {
			e.printf("delivers its output to %s by itself; a delivered output is not told in its chat\n", list)
		} else {
			e.printf("delivers nothing to %s: it changed since the owner set it; set it again with --deliver %s\n",
				list, list)
		}

		if last := val(r.LastDeliveries); len(last) > 0 {
			e.printf("last delivery (run %s):\n", val(r.LastDeliveryRunId))

			for _, d := range last {
				e.printf("- %s\n", deliveryLine(d))
			}
		}
	}

	if r.CanUndo {
		e.printf("a bot's change; undo it with `hypomnema routines undo %s`\n", r.Id)
	}

	if ts := val(r.Triggers); len(ts) > 0 {
		e.printf("triggers:\n")

		for _, t := range ts {
			e.printf("- %s\n", formatTrigger(t))
		}
	}

	if text := val(r.Prompt); text != "" {
		e.printf("\nprompt:\n%s\n", text)
	}

	if text := val(r.ScriptText); text != "" {
		what := "script"
		if r.Kind == openapi.Prompt {
			what = "checked first by the script"
		}

		e.printf("\n%s %s (stops after %d s):\n%s\n", what, val(r.Script), r.TimeoutSeconds, text)
	}

	if len(r.Grants) > 0 {
		e.printf("\nallowed always for this routine:\n")

		for _, g := range r.Grants {
			e.printf("- %s:%s %s (%s)\n", g.Integration, g.Label, g.Action, g.ActionName)
		}
	}
}

func getRoutine(ctx context.Context, e *env, id string) (*openapi.Routine, error) {
	resp, err := e.api.GetRoutineWithResponse(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading routine %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return nil, apiError("reading routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return resp.JSON200, nil
}

func routinesList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	var bot *string

	if ref := str(fs, "bot"); ref != "" {
		id, err := botIDOf(ctx, e, ref)
		if err != nil {
			return err
		}

		bot = &id
	}

	resp, err := e.api.ListRoutinesWithResponse(ctx, &openapi.ListRoutinesParams{Bot: bot})
	if err != nil {
		return fmt.Errorf("listing routines: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing routines", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if len(resp.JSON200.Data) == 0 {
			e.printf("no routine\n")
		}

		bots := botNames(ctx, e)

		for _, r := range resp.JSON200.Data {
			printRoutineLine(e, bots, r)
		}
	})
}

func routinesShow(ctx context.Context, e *env, fs *flag.FlagSet) error {
	r, err := getRoutine(ctx, e, fs.Arg(0))
	if err != nil {
		return err
	}

	limit := number(fs, "runs")

	runs, err := e.api.ListRoutineRunsWithResponse(ctx, r.Id, &openapi.ListRoutineRunsParams{Limit: &limit})
	if err != nil {
		return fmt.Errorf("listing the runs of routine %s: %w", r.Id, err)
	}

	if runs.JSON200 == nil {
		return apiError("listing the runs of routine "+r.Id, runs.StatusCode(), runs.JSONDefault)
	}

	shown := struct {
		*openapi.Routine

		Runs []openapi.RoutineRun `json:"runs"`
	}{Routine: r, Runs: runs.JSON200.Data}

	return e.print(fs, shown, func() {
		printRoutine(e, botNames(ctx, e), r)

		if len(shown.Runs) > 0 {
			e.printf("\nruns, the newest first:\n")
		}

		for _, run := range shown.Runs {
			printRun(e, run)
		}

		if len(shown.Runs) > 0 && shown.Runs[0].Output != "" {
			e.printf("\nthe end of the last run's output:\n%s\n", shown.Runs[0].Output)
		}
	})
}

// routineNamed finds a Bot's Routine by its name; nil when there is none.
func routineNamed(ctx context.Context, e *env, bot, name string) (*openapi.Routine, error) {
	resp, err := e.api.ListRoutinesWithResponse(ctx, &openapi.ListRoutinesParams{Bot: &bot})
	if err != nil {
		return nil, fmt.Errorf("listing the routines of bot %s: %w", bot, err)
	}

	if resp.JSON200 == nil {
		return nil, apiError("listing the routines of bot "+bot, resp.StatusCode(), resp.JSONDefault)
	}

	for _, r := range resp.JSON200.Data {
		if r.Name == name {
			return &r, nil
		}
	}

	return nil, nil //nolint:nilnil // No Routine of that name is an answer, not a failure.
}

// routinesSet makes a Routine or changes what the flags name. It is on at
// once, for the owner and for a Bot alike.
func routinesSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	bot, err := routineBot(ctx, e, fs)
	if err != nil {
		return err
	}

	have, err := routineNamed(ctx, e, bot, name)
	if err != nil {
		return err
	}

	set, err := routineSettings(e, fs, have)
	if err != nil {
		return err
	}

	resp, err := e.api.PutRoutineWithResponse(ctx, bot, name, set)
	if err != nil {
		return fmt.Errorf("saving routine %s of bot %s: %w", name, bot, err)
	}

	if resp.JSON200 == nil {
		return apiError("saving routine "+name+" of bot "+bot, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printRoutine(e, botNames(ctx, e), resp.JSON200) })
}

func routinesUndo(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.UndoRoutineWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("undoing the change of routine %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("undoing the change of routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if resp.JSON200.Removed || resp.JSON200.Routine == nil {
			e.printf("routine %s, which a bot made, is removed\n", id)

			return
		}

		e.printf("routine %s is what it was before the bot's change:\n", id)
		printRoutine(e, botNames(ctx, e), resp.JSON200.Routine)
	})
}

func routinesPause(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.PauseRoutineWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("pausing routine %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("pausing routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printRoutineLine(e, botNames(ctx, e), *resp.JSON200) })
}

func routinesResume(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.ResumeRoutineWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("resuming routine %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("resuming routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printRoutineLine(e, botNames(ctx, e), *resp.JSON200) })
}

func routinesRun(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	if os.Getenv(routineEnv) != "" {
		return errors.New("a routine's run starts no routines")
	}

	resp, err := e.api.RunRoutineWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("running routine %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("running routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printRun(e, *resp.JSON200) })
}

func routinesRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.DeleteRoutineWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("removing routine %s: %w", id, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("removing routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]bool{"removed": true}, func() { e.printf("routine %s is removed\n", id) })
}

// routinesRevoke takes back an "always for this Routine".
func routinesRevoke(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, action := fs.Arg(0), fs.Arg(2)

	integration, label, err := account(fs.Arg(1))
	if err != nil {
		return err
	}

	resp, err := e.api.RevokeRoutineGrantWithResponse(ctx, id, integration, label, action)
	if err != nil {
		return fmt.Errorf("taking back %s of routine %s: %w", action, id, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("taking back "+action+" of routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]bool{"revoked": true}, func() {
		e.printf("routine %s asks again for %s of %s\n", id, action, fs.Arg(1))
	})
}

// routinesScript is for the launcher of a script Routine
// (deploy/coordinator/hypomnema-routine). It asks the control plane for what
// the Routine's starting run runs, which is given once a run, writes the
// script into the Bot's routines directory and the run's key beside it, and
// prints the file's name, the seconds it may run, and 1 when the run catches
// up a run a restart cut (issue #1170) or 0, one a line. The control
// plane's text is what runs, so the file is what the owner read. The key is
// never printed: the tools a script calls read it from its file.
func routinesScript(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, ref, dir := fs.Arg(0), str(fs, "bot"), str(fs, "into")
	if ref == "" || dir == "" {
		return fmt.Errorf("%w: name the routine's bot with --bot and the directory with --into", ErrUsage)
	}

	bot, err := botIDOf(ctx, e, ref)
	if err != nil {
		return err
	}

	resp, err := e.api.LaunchRoutineScriptWithResponse(ctx, id, openapi.RoutineLaunchRequest{Bot: bot})
	if err != nil {
		return fmt.Errorf("starting the script of routine %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("starting the script of routine "+id, resp.StatusCode(), resp.JSONDefault)
	}

	launch := resp.JSON200

	name := launch.Script
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("routine %s names no file", id)
	}

	if err := writeFile(dir, name, launch.ScriptText, 0o700); err != nil {
		return err
	}

	if err := writeFile(dir, filepath.Base(runKeyFile(dir, id)), launch.Key+"\n", 0o600); err != nil {
		return err
	}

	resumed := 0
	if launch.Resumed != nil && *launch.Resumed {
		resumed = 1
	}

	e.printf("%s\n%d\n%d\n", name, launch.TimeoutSeconds, resumed)

	return nil
}

// routinesAttach is for the launcher of a script Routine (deploy/coordinator/hypomnema-routine), once the script
// ended: it gives the control plane the one file the script left in the run's output directory, for the run's
// delivery (issue #1890, row 8), or why it gives none. It reads the directory outside the box, as the coordinator,
// so it never follows a link out of it: the directory is opened as an os.Root, which refuses a path or a link that
// leads outside (OpenClaw reads MEDIA: files only within its allowed local roots, docs/tools/index.md). An empty
// directory gives nothing.
func routinesAttach(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, runFile, dir := fs.Arg(0), str(fs, "run-file"), str(fs, "from")
	if runFile == "" || dir == "" {
		return fmt.Errorf("%w: name the run's key file with --run-file and its output directory with --from", ErrUsage)
	}

	raw, err := os.ReadFile(runFile) //nolint:gosec // The launcher's own file, which routines script wrote.
	if err != nil {
		return fmt.Errorf("reading the run's key: %w", err)
	}

	body, ok, err := runAttachment(dir)
	if err != nil || !ok {
		return err
	}

	body.Key = strings.TrimSpace(string(raw))

	resp, err := e.api.AttachRoutineFileWithResponse(ctx, id, body)
	if err != nil {
		return fmt.Errorf("giving routine %s's run its file: %w", id, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("giving routine "+id+"'s run its file", resp.StatusCode(), resp.JSONDefault)
	}

	return nil
}

// runAttachment reads the one file of a run's output directory, or says why it gives none; ok is false when the
// directory holds nothing.
func runAttachment(dir string) (openapi.RoutineAttachment, bool, error) {
	out := openapi.RoutineAttachment{Dir: dir}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return out, false, fmt.Errorf("opening the run's output directory: %w", err)
	}
	defer root.Close() //nolint:errcheck // read only

	top, err := root.Open(".")
	if err != nil {
		return out, false, fmt.Errorf("reading the run's output directory: %w", err)
	}

	entries, err := top.ReadDir(-1)
	_ = top.Close()

	if err != nil {
		return out, false, fmt.Errorf("reading the run's output directory: %w", err)
	}

	refuse := func(why string) (openapi.RoutineAttachment, bool, error) {
		out.Refusal = &why

		return out, true, nil
	}

	switch len(entries) {
	case 0:
		return out, false, nil
	case 1:
	default:
		return refuse(fmt.Sprintf("the run's output directory holds %d files; a run delivers one", len(entries)))
	}

	name := entries[0].Name()
	out.Name = &name

	info, err := root.Stat(name)
	switch {
	case err != nil && entries[0].Type()&os.ModeSymlink != 0:
		return refuse(fmt.Sprintf("the file %s is a link that leads outside the run's output directory, or to no "+
			"file", name))
	case err != nil:
		return refuse(fmt.Sprintf("the file %s cannot be read: %v", name, err))
	case !info.Mode().IsRegular():
		return refuse(fmt.Sprintf("%s in the run's output directory is not a file", name))
	case info.Size() == 0:
		size := int64(0)
		out.Size = &size

		return refuse(fmt.Sprintf("the file %s is empty", name))
	case info.Size() > routinestore.MaxAttachmentBytes:
		size := info.Size()
		out.Size = &size

		return refuse(fmt.Sprintf("the file %s is %d bytes; a run delivers a file of at most %d MiB", name, size,
			routinestore.MaxAttachmentBytes>>20))
	}

	f, err := root.Open(name)
	if err != nil {
		return refuse(fmt.Sprintf("the file %s cannot be read: %v", name, err))
	}
	defer f.Close() //nolint:errcheck // read only

	data, err := io.ReadAll(io.LimitReader(f, routinestore.MaxAttachmentBytes+1))
	switch {
	case err != nil:
		return refuse(fmt.Sprintf("the file %s cannot be read: %v", name, err))
	case len(data) == 0:
		size := int64(0)
		out.Size = &size

		return refuse(fmt.Sprintf("the file %s is empty", name))
	case len(data) > routinestore.MaxAttachmentBytes:
		return refuse(fmt.Sprintf("the file %s is larger than %d MiB, the most a run delivers", name,
			routinestore.MaxAttachmentBytes>>20))
	}

	size := int64(len(data))
	out.File, out.Size = &data, &size

	return out, true, nil
}

// writeFile puts a file beside its place and moves it there, so a run never
// reads half of one.
func writeFile(dir, name, text string, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("making %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".new-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}

	_, err = tmp.WriteString(text)
	err = errors.Join(err, tmp.Chmod(mode), tmp.Close())

	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}

	if err != nil {
		_ = os.Remove(tmp.Name())

		return fmt.Errorf("writing %s: %w", name, err)
	}

	return nil
}

func routinesCommands() []command {
	return []command{
		{
			name: "routines list", summary: "the routines: work a bot does on a schedule, a prompt or a script",
			flags: func(fs *flag.FlagSet) {
				fs.String("bot", "", "only this bot's")
				jsonFlag(fs)
			},
			run: routinesList,
		},
		{
			name: "routines show", args: "<routine_id>", min: 1, max: 1,
			summary: "a routine with its prompt or script, what it is always allowed, and its runs",
			flags: func(fs *flag.FlagSet) {
				fs.Int("runs", 10, "how many runs, the newest first")
				jsonFlag(fs)
			},
			run: routinesShow,
		},
		{
			name: "routines set", args: "<name>", min: 1, max: 1,
			summary: "make a routine of a bot, switched on at once, or change it; what is left out stays",
			flags:   routineFlags, run: routinesSet,
		},
		{
			name: "routines undo", args: "<routine_id>", min: 1, max: 1,
			summary: "undo a bot's last change of a routine: one it made is removed, one it changed is as before (owner)",
			flags:   jsonFlag, run: routinesUndo,
		},
		{
			name: "routines pause", args: "<routine_id>", min: 1, max: 1, summary: "stop a routine's schedule (owner)",
			flags: jsonFlag, run: routinesPause,
		},
		{
			name: "routines resume", args: "<routine_id>", min: 1, max: 1,
			summary: "switch a paused routine on again, from now (owner)", flags: jsonFlag, run: routinesResume,
		},
		{
			name: "routines run", args: "<routine_id>", min: 1, max: 1,
			summary: "run a routine now; refused while a run of it still goes or waits",
			flags:   jsonFlag, run: routinesRun,
		},
		{
			name: "routines rm", args: "<routine_id>", min: 1, max: 1,
			summary: "remove a routine with its runs, and stop the run that still goes (owner)",
			flags:   jsonFlag, run: routinesRemove,
		},
		{
			name: "routines revoke", args: "<routine_id> <integration>:<label> <action>", min: 3, max: 3,
			summary: "take back an action a routine was allowed always: it asks again (owner)",
			flags:   jsonFlag, run: routinesRevoke,
		},
		{
			name: "routines script", args: "<routine_id>", min: 1, max: 1,
			summary: "write a script routine's file and its run's key into a directory and print the file's name and " +
				"limit; the launcher runs this, once a run",
			flags: func(fs *flag.FlagSet) {
				fs.String("bot", "", "the bot the routine must belong to")
				fs.String("into", "", "the bot's routines directory")
			},
			run: routinesScript,
		},
		{
			name: "routines attach", args: "<routine_id>", min: 1, max: 1,
			summary: "give the control plane the one file a script run left in its output directory, for its " +
				"delivery; the launcher runs this once the script ended",
			flags: func(fs *flag.FlagSet) {
				fs.String("run-file", "", "the file with the run's key, which routines script wrote")
				fs.String("from", "", "the run's output directory")
			},
			run: routinesAttach,
		},
	}
}
