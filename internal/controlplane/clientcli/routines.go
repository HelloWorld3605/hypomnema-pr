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
	fs.Int("every", 0, "run every this many minutes, 5 to 1440")
	fs.String("cron", "", "run by this 5-field cron expression; needs --tz")
	fs.String("tz", "", "the IANA time zone of the cron expression, such as Asia/Ho_Chi_Minh")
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
			Summary: have.Summary, ChatId: have.ChatId, Announce: &have.Announce,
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

	fs.Visit(func(f *flag.Flag) {
		v := f.Value.String()

		switch f.Name {
		case "every":
			n := number(fs, "every")
			set.EveryMinutes, set.Cron, set.Timezone = &n, nil, nil
		case "cron":
			set.Cron, set.EveryMinutes = &v, nil
		case "tz":
			set.Timezone = &v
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

	if set.Kind == "" {
		return set, fmt.Errorf("%w: say what the routine runs with --prompt-file or --script-file", ErrUsage)
	}

	return set, nil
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

	e.printf("%s\t%s/%s\t%s\t%s\t%s\tnext %s\t%s%s\n", r.Id, nameOf(bots, r.Bot), r.Name, r.Kind, r.Schedule,
		r.State, when(r.NextRunAt), last, delivery)
}

func printRun(e *env, r openapi.RoutineRun) {
	line := fmt.Sprintf("%s\t%s\t%s\t%s", r.Id, r.State, r.StartedBy, when(&r.StartedAt))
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
