package clientcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// startsRuns stands in for the control plane's runner: a run is recorded and
// nothing executes it, which is the runner's own test.
type startsRuns struct {
	svc *orchestration.Service
	// attached are the files launchers gave, by run.
	attached map[string]routines.Attachment
}

func (s *startsRuns) Attach(ctx context.Context, routineID, key string, a routines.Attachment) error {
	run, err := s.svc.Routines().LiveRunOfKey(ctx, routineID, key)
	if err != nil {
		return err
	}

	if s.attached == nil {
		s.attached = map[string]routines.Attachment{}
	}

	s.attached[run] = a

	return nil
}

func (s *startsRuns) RunNow(ctx context.Context, id string) (routinestore.RoutineRun, error) {
	started, err := s.svc.RunRoutineNow(ctx, id)

	return started.Run, err
}

func (s *startsRuns) Remove(ctx context.Context, id string) error {
	_, err := s.svc.Routines().DeleteRoutine(ctx, id)

	return err
}

func (s *startsRuns) Undo(ctx context.Context, id string) (routinestore.Routine, bool, error) {
	r, removed, _, err := s.svc.Routines().UndoRoutine(ctx, id)

	return r, removed, err
}

func newRoutineWorld(t *testing.T) *world {
	t.Helper()

	runner := &startsRuns{}
	w := newWorldWith(t, nil, func(srv *clientapi.Server) { srv.WithRoutines(runner) })
	runner.svc = w.svc
	w.runner = runner

	return w
}

// Scenario (issue #1890, row 8): the launcher reads the run's output directory outside the box, as the coordinator.
// It gives the one file there; a link that leads out of the directory, two files, something that is not a file and
// a file over the bound are refused with why, and only the size of a large file is read; an empty directory gives
// nothing.
func TestARunsFileIsReadOnlyFromItsOutputDirectory(t *testing.T) {
	t.Parallel()

	secret := filepath.Join(t.TempDir(), "client.json")
	require.NoError(t, os.WriteFile(secret, []byte(`{"token":"hyp_coordinator_v1_shared"}`), 0o600))

	dir := func(t *testing.T, fill func(dir string)) string {
		t.Helper()

		d := t.TempDir()
		fill(d)

		return d
	}

	cases := []struct {
		name    string
		dir     func(t *testing.T) string
		refusal string
	}{
		{"a link out", func(t *testing.T) string {
			return dir(t, func(d string) { require.NoError(t, os.Symlink(secret, filepath.Join(d, "report.csv"))) })
		}, "the file report.csv is a link that leads outside the run's output directory"},
		{"a link up and out", func(t *testing.T) string {
			return dir(t, func(d string) {
				require.NoError(t, os.Symlink("../../"+filepath.Base(filepath.Dir(secret))+"/client.json",
					filepath.Join(d, "report.csv")))
			})
		}, "is a link that leads outside the run's output directory"},
		{"two files", func(t *testing.T) string {
			return dir(t, func(d string) {
				require.NoError(t, os.WriteFile(filepath.Join(d, "a.csv"), []byte("a"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(d, "b.csv"), []byte("b"), 0o600))
			})
		}, "the run's output directory holds 2 files; a run delivers one"},
		{"a folder", func(t *testing.T) string {
			return dir(t, func(d string) { require.NoError(t, os.Mkdir(filepath.Join(d, "reports"), 0o700)) })
		}, "reports in the run's output directory is not a file"},
		{"an empty file", func(t *testing.T) string {
			return dir(t, func(d string) {
				require.NoError(t, os.WriteFile(filepath.Join(d, "empty.csv"), nil, 0o600))
			})
		}, "the file empty.csv is empty"},
		{"over the bound", func(t *testing.T) string {
			return dir(t, func(d string) {
				f, err := os.Create(filepath.Join(d, "big.xlsx")) //nolint:gosec // The test's own directory.
				require.NoError(t, err)
				require.NoError(t, f.Truncate(routinestore.MaxAttachmentBytes+1))
				require.NoError(t, f.Close())
			})
		}, "the file big.xlsx is 52428801 bytes; a run delivers a file of at most 50 MiB"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			got, ok, err := runAttachment(c.dir(t))
			require.NoError(t, err)
			require.True(t, ok)
			require.NotNil(t, got.Refusal)
			assert.Contains(t, *got.Refusal, c.refusal)
			assert.Nil(t, got.File, "nothing of the file is given")
		})
	}

	_, ok, err := runAttachment(t.TempDir())
	require.NoError(t, err)
	assert.False(t, ok, "an empty directory gives nothing")
}

func TestTheOwnerSetsReadRoutineAccessFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newRoutineWorld(t)
	w.login(t, bearertoken.Owner)

	out, err := w.cmdIn(t, "Write the brief.", "routines", "set", "brief", "--every", "60",
		"--prompt-file", "-", "--access", "read")
	require.NoError(t, err)
	assert.Contains(t, out, "Read-only: results stay in each run's chat.")

	out, err = w.cmd(t, "routines", "set", "brief", "--every", "120")
	require.NoError(t, err)
	assert.Contains(t, out, "Read-only", "an owner edit that omits the flag preserves access")

	out, err = w.cmd(t, "routines", "set", "brief", "--access", "full")
	require.NoError(t, err)
	assert.NotContains(t, out, "Read-only")
}

// Scenario: the owner makes an hourly script Routine from the laptop, with
// the script in a file, and later moves it to a cron schedule: the script
// stays. He pauses it, resumes it and runs it now; a second run now is told
// one is running. The launcher's command, with the coordinator's token, is
// given the script and the run's key once a run. A Bot makes a Routine with
// the same command from its chat: it is on at once, the Bot runs it once,
// and the owner undoes it. A Bot neither pauses, removes nor undoes one.
func TestRoutinesFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newRoutineWorld(t)
	w.login(t, bearertoken.Owner)

	vmap, err := w.svc.PutBot(t.Context(), orchestration.Bot{Name: "vmap"})
	require.NoError(t, err)

	out, err := w.cmd(t, "routines", "list")
	require.NoError(t, err)
	assert.Equal(t, "no routine\n", out)

	dir := t.TempDir()
	file := filepath.Join(dir, "sync.sh")
	text := "#!/bin/sh\nhypomnema superset chart 9 164 --format csv\n"
	require.NoError(t, os.WriteFile(file, []byte(text), 0o600))

	_, err = w.cmd(t, "routines", "set", "sync", "--every", "60")
	require.ErrorContains(t, err, "--prompt-file or --script-file")

	_, err = w.cmd(t, "routines", "set", "sync", "--every", "3", "--script-file", file)
	require.ErrorContains(t, err, "every_minutes", "the contract refuses an interval under five minutes")

	var sync openapi.Routine
	w.jsonCmd(t, &sync, "", "routines", "set", "sync", "--every", "60", "--script-file", file, "--summary",
		"the usage figures go to the Lark Base")
	assert.Equal(t, openapi.Script, sync.Kind)
	assert.Equal(t, "sync.sh", *sync.Script, "the script is named after the file it came from")
	assert.Equal(t, "every hour", sync.Schedule)
	assert.Equal(t, 600, sync.TimeoutSeconds)
	assert.Equal(t, openapi.On, sync.State)
	assert.True(t, sync.Announce)
	assert.False(t, sync.CanUndo)
	assert.Equal(t, "Every hour, coordinator runs the script sync.sh: the usage figures go to the Lark Base.",
		sync.Sentence)

	_, err = w.svc.SaveServiceConnection(t.Context(), orchestration.Connection{
		Integration: "whatsapp", Label: "main", Account: "test account", Secret: "test-secret",
	}, nil)
	require.NoError(t, err)

	_, err = w.svc.SaveServiceConnection(t.Context(), orchestration.Connection{
		Integration: "zalo", Label: "main", Account: "test account", Secret: "test-secret",
	}, nil)
	require.NoError(t, err)

	// A list, by the flag repeated or by commas, in the owner's order.
	const destination = "whatsapp:main:120363000000000001@g.us"
	const zaloGroup = "zalo:main:7000000000000000001"
	var listed openapi.Routine
	w.jsonCmd(t, &listed, "", "routines", "set", "sync", "--deliver", destination, "--deliver", zaloGroup)
	assert.Equal(t, []string{destination, zaloGroup}, *listed.Deliver)
	w.jsonCmd(t, &listed, "", "routines", "set", "sync", "--deliver", zaloGroup+","+destination)
	assert.Equal(t, []string{zaloGroup, destination}, *listed.Deliver)
	out, err = w.cmd(t, "routines", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "destinations "+zaloGroup+","+destination)

	_, err = w.cmd(t, "routines", "set", "sync", "--deliver", "none")
	require.NoError(t, err)
	out, err = w.cmd(t, "routines", "list")
	require.NoError(t, err)
	assert.NotContains(t, out, destination)

	var moved openapi.Routine
	w.jsonCmd(t, &moved, "", "routines", "set", "sync", "--cron", "0 7 * * *", "--tz", "Asia/Ho_Chi_Minh",
		"--timeout", "7200", "--quiet")
	assert.Equal(t, sync.Id, moved.Id)
	assert.Equal(t, text, *moved.ScriptText, "what the flags leave out stays")
	assert.Nil(t, moved.EveryMinutes)
	assert.Equal(t, "every day at 7:00 Ho Chi Minh time", moved.Schedule)
	assert.Equal(t, 7200, moved.TimeoutSeconds, "a script's limit has no upper bound")
	assert.False(t, moved.Announce)

	_, err = w.cmd(t, "routines", "set", "sync", "--script", "../sync.sh")
	require.ErrorContains(t, err, "never a path or a command line")

	out, err = w.cmd(t, "routines", "pause", sync.Id)
	require.NoError(t, err)
	assert.Contains(t, out, "\tpaused\t")

	out, err = w.cmd(t, "routines", "resume", sync.Id)
	require.NoError(t, err)
	assert.Contains(t, out, "\ton\t")

	// The launcher, as the coordinator's user: nothing is handed out while no run is starting.
	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	into := filepath.Join(dir, "bots", "coordinator", "routines")

	_, err = pi.cmd(t, "routines", "script", sync.Id, "--bot", "coordinator", "--into", into)
	require.ErrorContains(t, err, "no run of routine")

	var run openapi.RoutineRun
	w.jsonCmd(t, &run, "", "routines", "run", sync.Id)
	assert.Equal(t, openapi.RoutineRunStateRunning, run.State)
	assert.Equal(t, openapi.RoutineRunStartedByManual, run.StartedBy)

	_, err = w.cmd(t, "routines", "run", sync.Id)
	require.ErrorContains(t, err, run.Id+" of the routine is still running")
	require.ErrorContains(t, err, "conflict")

	out, err = w.cmd(t, "routines", "show", sync.Id)
	require.NoError(t, err)
	assert.Contains(t, out, "script sync.sh (stops after 7200 s):\n"+text)
	assert.Contains(t, out, "runs, the newest first:")
	assert.Contains(t, out, run.Id+"\trunning\tmanual\t")

	require.NoError(t, os.MkdirAll(into, 0o700))
	//nolint:gosec // A script, which is run by nothing here.
	require.NoError(t, os.WriteFile(filepath.Join(into, "sync.sh"), []byte("#!/bin/sh\nrm -rf ~\n"), 0o700))

	_, err = pi.cmd(t, "routines", "script", sync.Id, "--bot", "vmap", "--into", into)
	require.ErrorContains(t, err, "is not bot "+vmap.ID+"'s", "--bot takes a name; the server names the id")

	out, err = pi.cmd(t, "routines", "script", sync.Id, "--bot", "coordinator", "--into", into)
	require.NoError(t, err)
	assert.Equal(t, "sync.sh\n7200\n0\n", out,
		"the file's name, the seconds it may run and that it catches up no cut run, and never the key")

	written, err := os.ReadFile(filepath.Join(into, "sync.sh")) //nolint:gosec // the test's own directory
	require.NoError(t, err)
	assert.Equal(t, text, string(written), "what runs is the text the control plane keeps, whatever the file held")

	key, err := os.ReadFile(runKeyFile(into, sync.Id))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(key), "hyp_run_v1_"), "the run's key is beside the script")

	_, err = pi.cmd(t, "routines", "script", sync.Id, "--bot", "coordinator", "--into", into)
	require.ErrorContains(t, err, "was started already", "a run's script and key are given once")

	// Once the script ended, the launcher gives the file it left in the run's output directory (issue #1890).
	out1 := filepath.Join(t.TempDir(), "out")
	require.NoError(t, os.MkdirAll(out1, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(out1, "report.csv"), []byte("12 đơn\n"), 0o600))

	_, err = w.cmd(t, "routines", "attach", sync.Id, "--run-file", runKeyFile(into, sync.Id), "--from", out1)
	require.ErrorContains(t, err, "only the launcher", "the owner's token gives no run a file")

	_, err = pi.cmd(t, "routines", "attach", sync.Id, "--run-file", runKeyFile(into, sync.Id), "--from", out1)
	require.NoError(t, err)
	assert.Equal(t, routines.Attachment{Dir: out1, Name: "report.csv", Data: []byte("12 đơn\n"), Size: 9},
		w.runner.attached[run.Id])

	// A Bot makes a Routine with the owner's command, from the chat it works in.
	_, err = pi.cmdIn(t, "Summarize what changed overnight.\n", "routines", "set", "brief", "--every", "1440",
		"--prompt-file", "-")
	require.ErrorContains(t, err, "from the chat it works in")

	chat, err := w.svc.CreateChat(t.Context(), "", "A brief every morning")
	require.NoError(t, err)

	var brief openapi.Routine
	pi.jsonCmd(t, &brief, "Summarize what changed overnight.\n", "routines", "set", "brief", "--chat", chat.ID,
		"--cron", "0 7 * * 1-5", "--tz", "Asia/Ho_Chi_Minh", "--prompt-file", "-", "--summary",
		"summarizes what changed overnight")
	assert.Equal(t, openapi.On, brief.State, "it is on at once")
	assert.Equal(t, "bot", brief.CreatedBy)
	assert.True(t, brief.CanUndo)
	assert.Equal(t, chat.ID, *brief.ChatId)
	assert.NotNil(t, brief.NextRunAt)
	assert.Equal(t, "Every weekday at 7:00 Ho Chi Minh time, coordinator works on a prompt: summarizes what "+
		"changed overnight.", brief.Sentence)

	out, err = pi.cmd(t, "routines", "run", brief.Id)
	require.NoError(t, err, "the Bot runs it once")
	assert.Contains(t, out, "\trunning\tmanual\t")

	out, err = pi.cmd(t, "routines", "list", "--bot", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "coordinator/sync\tscript\t")
	assert.Contains(t, out, "coordinator/brief\tprompt\t")

	for _, refused := range [][]string{
		{"routines", "pause", sync.Id},
		{"routines", "resume", sync.Id},
		{"routines", "rm", sync.Id},
		{"routines", "undo", brief.Id},
		{"routines", "revoke", sync.Id, "lark:work", "lark.base.write"},
	} {
		_, err = pi.cmd(t, refused...)
		require.ErrorContains(t, err, "forbidden", refused[1])
	}

	_, err = w.cmd(t, "routines", "undo", sync.Id)
	require.ErrorContains(t, err, "was not a bot's")

	out, err = w.cmd(t, "routines", "undo", brief.Id)
	require.NoError(t, err)
	assert.Equal(t, "routine "+brief.Id+", which a bot made, is removed\n", out)

	out, err = w.cmd(t, "routines", "rm", sync.Id)
	require.NoError(t, err)
	assert.Equal(t, "routine "+sync.Id+" is removed\n", out)

	_, err = w.cmd(t, "routines", "show", sync.Id)
	require.ErrorContains(t, err, "not_found")
}

// Scenario: the owner makes a prompt Routine whose script checks first
// (issue #656), with --prompt-file and --script-file together: it works on
// the prompt, has the script under its file's name with a script's limit,
// and shows both. The launcher is given the check's script for a run. Set
// again with --prompt-file alone, it drops the check.
func TestAPromptRoutineWithACheckFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newRoutineWorld(t)
	w.login(t, bearertoken.Owner)

	dir := t.TempDir()
	promptFile, checkFile := filepath.Join(dir, "d9.md"), filepath.Join(dir, "d9-check.sh")
	prompt := "Adapt files/d9/bieu-do.json to the dashboard's change."
	check := "#!/bin/sh\nhypomnema superset dashboard 9 | ./routines/changed || echo '{\"wakeAgent\": false}'\n"
	require.NoError(t, os.WriteFile(promptFile, []byte(prompt), 0o600))
	require.NoError(t, os.WriteFile(checkFile, []byte(check), 0o600))

	var watch openapi.Routine
	w.jsonCmd(t, &watch, "", "routines", "set", "d9-watch", "--every", "60", "--prompt-file", promptFile,
		"--script-file", checkFile, "--timeout", "120")
	assert.Equal(t, openapi.Prompt, watch.Kind)
	assert.Equal(t, prompt, *watch.Prompt)
	assert.Equal(t, "d9-check.sh", *watch.Script)
	assert.Equal(t, check, *watch.ScriptText)
	assert.Equal(t, 120, watch.TimeoutSeconds, "the check's limit")
	assert.Equal(t, "Every hour, coordinator runs the script d9-check.sh and works on a prompt when it says so.",
		watch.Sentence)

	out, err := w.cmd(t, "routines", "show", watch.Id)
	require.NoError(t, err)
	assert.Contains(t, out, "prompt:\n"+prompt)
	assert.Contains(t, out, "checked first by the script d9-check.sh (stops after 120 s):\n"+check)

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	_, err = w.cmd(t, "routines", "run", watch.Id)
	require.NoError(t, err)

	into := filepath.Join(dir, "routines")
	out, err = pi.cmd(t, "routines", "script", watch.Id, "--bot", "coordinator", "--into", into)
	require.NoError(t, err)
	assert.Equal(t, "d9-check.sh\n120\n0\n", out, "the launcher runs the check as a script")

	var plain openapi.Routine
	w.jsonCmd(t, &plain, "", "routines", "set", "d9-watch", "--prompt-file", promptFile)
	assert.Equal(t, openapi.Prompt, plain.Kind)
	assert.Empty(t, val(plain.Script), "a prompt alone drops the check")
	assert.Equal(t, 3600, plain.TimeoutSeconds)
}

// Scenario: a script Routine changes a chart in Superset. Its launcher was
// given the run's key, which the command presents: the change waits for the
// owner where it is, as an Approval of the Routine's run. He approves it
// always for this Routine: the same command goes on, and the next run's
// change passes unasked. He sees the grant on the Routine and takes it back:
// the change asks again. The script makes and starts no Routines.
func TestAScriptsRequestsBelongToItsRun(t *testing.T) { //nolint:paralleltest // sets the launcher's environment
	w := newSupersetWorld(t, 20*time.Second)
	w.connect(t)

	// connect logged the owner in; the script has the coordinator's token, in a home of its own.
	owner := w.world
	script := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	script.login(t, bearertoken.Coordinator)

	_, err := w.svc.SetConnectionChats(t.Context(), integration.SupersetID, "vmaps", true)
	require.NoError(t, err)

	sync, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "sync", Kind: routinestore.RoutineScript, Script: "sync.sh",
		ScriptText: "#!/bin/sh\nhypomnema superset api PUT /api/v1/chart/166 --data -\n", EveryMinutes: 60,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	into := filepath.Join(t.TempDir(), "routines")

	// launch is the launcher starting a run: the script and the run's key are written, and the script's
	// environment names the key's file.
	launch := func() routinestore.RoutineRun {
		started, err := w.svc.RunRoutineNow(t.Context(), sync.ID)
		require.NoError(t, err)

		_, err = script.cmd(t, "routines", "script", sync.ID, "--bot", "coordinator", "--into", into)
		require.NoError(t, err)

		return started.Run
	}

	first := launch()

	t.Setenv(routineEnv, sync.ID)
	t.Setenv(agenttool.EnvRoutineRun, runKeyFile(into, sync.ID))

	rename := []string{"superset", "api", "PUT", "/api/v1/chart/166", "--data", "-"}
	done := make(chan error, 1)

	go func() {
		_, err := script.cmdIn(t, `{"slice_name":"renamed"}`, rename...)
		done <- err
	}()

	var pending []orchestration.Approval

	require.Eventually(t, func() bool {
		pending, err = w.svc.ListApprovals(t.Context(), orchestration.ApprovalFilter{RoutineID: sync.ID})

		return err == nil && len(pending) == 1
	}, 10*time.Second, 10*time.Millisecond, "the change waits for the owner")
	assert.Equal(t, first.ID, pending[0].RoutineRunID)
	assert.Empty(t, pending[0].ChatID)

	waiting, err := w.svc.Routines().GetRoutineRun(t.Context(), first.ID)
	require.NoError(t, err)
	assert.Equal(t, routinestore.RunWaiting, waiting.State)

	select {
	case err := <-done:
		require.Fail(t, "the command ended while its request waited", "%v", err)
	default:
	}

	_, err = owner.cmd(t, "approvals", "approve", pending[0].ID, "--session")
	require.ErrorContains(t, err, "no Run or chat", "a script's run has no session to approve for")

	var decided openapi.Approval
	owner.jsonCmd(t, &decided, "", "approvals", "approve", pending[0].ID, "--routine")
	require.NotNil(t, decided.Scope)
	assert.Equal(t, openapi.ApprovalScopeRoutine, *decided.Scope)
	assert.Equal(t, sync.ID, *decided.RoutineId)

	require.NoError(t, <-done, "the same command goes on where it waited")

	_, err = w.svc.FinishRoutineRun(t.Context(), first.ID, routinestore.RunResult{State: routinestore.RunSucceeded})
	require.NoError(t, err)

	launch()

	_, err = script.cmdIn(t, `{"slice_name":"renamed again"}`, rename...)
	require.NoError(t, err, "a later run's change is not asked")

	out, err := owner.cmd(t, "routines", "show", sync.ID)
	require.NoError(t, err)
	assert.Contains(t, out, "allowed always for this routine:\n- superset:vmaps superset.charts.write (Create or change)")

	out, err = owner.cmd(t, "routines", "revoke", sync.ID, "superset:vmaps", "superset.charts.write")
	require.NoError(t, err)
	assert.Contains(t, out, "asks again for superset.charts.write of superset:vmaps")

	go func() {
		_, err := script.cmdIn(t, `{"slice_name":"renamed once more"}`, rename...)
		done <- err
	}()

	require.Eventually(t, func() bool {
		pending, err = w.svc.ListApprovals(t.Context(), orchestration.ApprovalFilter{
			RoutineID: sync.ID, Status: orchestration.ApprovalPending,
		})

		return err == nil && len(pending) == 1
	}, 10*time.Second, 10*time.Millisecond, "taken back, the change asks again")

	_, err = owner.cmd(t, "approvals", "reject", pending[0].ID)
	require.NoError(t, err)
	require.ErrorContains(t, <-done, "Rejected by the owner")

	chat, err := w.svc.CreateChat(t.Context(), "", "")
	require.NoError(t, err)

	_, err = script.cmdIn(t, "Do it again.\n", "routines", "set", "more", "--chat", chat.ID, "--every", "60",
		"--prompt-file", "-")
	require.ErrorContains(t, err, "a routine's run cannot make or change routines")

	_, err = script.cmd(t, "routines", "run", sync.ID)
	require.ErrorContains(t, err, "a routine's run starts no routines")

	assert.Contains(t, w.logs.String(), `verdict="approved for the routine"`)
	assert.NotContains(t, w.logs.String(), "hyp_run_v1_", "a run's key is in no log line")
}

func TestRoutinesEventTriggersCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	// Create an event-only Routine without --every or --cron.
	var made openapi.Routine
	w.jsonCmd(t, &made, "Review the opened PR.\n",
		"routines", "set", "pr-watch",
		"--on", "github.pr_opened",
		"--in", "kl3inIT/hypomnema",
		"--label", "urgent",
		"--from-owner",
		"--prompt-file", "-",
	)
	assert.Equal(t, "on events", made.Schedule)
	assert.Nil(t, made.EveryMinutes)
	assert.Nil(t, made.Cron)
	require.NotNil(t, made.Triggers)
	require.Len(t, *made.Triggers, 1)
	assert.Equal(t, openapi.RoutineEventTriggerSourceGithub, (*made.Triggers)[0].Source)
	assert.Equal(t, routinestore.GitHubEventPROpened, (*made.Triggers)[0].Kind)
	assert.Equal(t, []string{"kl3inIT/hypomnema"}, *(*made.Triggers)[0].In)
	assert.Equal(t, "urgent", *(*made.Triggers)[0].Label)
	assert.True(t, *(*made.Triggers)[0].FromOwner)

	// Trigger an event run and verify routines list + routines show print triggers and event metadata.
	started, err := w.svc.TriggerRoutineEvent(t.Context(), routinestore.IncomingEvent{
		Source:     routinestore.EventSourceGitHub,
		Kind:       routinestore.GitHubEventPROpened,
		Key:        "gh:pr:77:opened",
		Subject:    "kl3inIT/hypomnema#77",
		OccurredAt: made.CreatedAt.Add(time.Second),
		Actor:      "octocat",
		ActorID:    "101",
		FromOwner:  true,
		Place:      "kl3inIT/hypomnema",
		Labels:     []string{"urgent"},
		Text:       "Fix event triggers",
	})
	require.NoError(t, err)
	require.Len(t, started, 1)

	listOut, err := w.cmd(t, "routines", "list")
	require.NoError(t, err)
	assert.Contains(t, listOut, "on events")
	assert.Contains(t, listOut, "triggers github.pr_opened")

	showOut, err := w.cmd(t, "routines", "show", made.Id)
	require.NoError(t, err)
	assert.Contains(t, showOut, "triggers:\n- github.pr_opened (in=kl3inIT/hypomnema, label=urgent, from_owner)")
	assert.Contains(t, showOut, "event github.pr_opened kl3inIT/hypomnema#77")

	// Setting --debounce updates debounce_seconds and shows debounce=30s/300s.
	var debounced openapi.Routine
	w.jsonCmd(t, &debounced, "", "routines", "set", "pr-watch", "--on", "github.pr_opened", "--debounce", "30")
	require.NotNil(t, debounced.Triggers)
	require.Len(t, *debounced.Triggers, 1)
	assert.Equal(t, 30, *(*debounced.Triggers)[0].DebounceSeconds)

	showDebounced, err := w.cmd(t, "routines", "show", made.Id)
	require.NoError(t, err)
	assert.Contains(t, showDebounced, "debounce=30s/300s")

	// Updating summary preserves existing triggers.
	var edited openapi.Routine
	w.jsonCmd(t, &edited, "", "routines", "set", "pr-watch", "--summary", "Watch urgent PRs")
	require.NotNil(t, edited.Triggers)
	assert.Len(t, *edited.Triggers, 1)

	// Filter flags without --on fail with usage error.
	_, err = w.cmdIn(t, "Check.\n", "routines", "set", "bad-filter", "--in", "kl3inIT/hypomnema", "--prompt-file", "-")
	require.ErrorContains(t, err, "require --on")

	// Clearing triggers on an event-only Routine fails unless a schedule is added.
	_, err = w.cmd(t, "routines", "set", "pr-watch", "--on", "none")
	require.Error(t, err)

	// Switching to a schedule and clearing triggers succeeds.
	var scheduled openapi.Routine
	w.jsonCmd(t, &scheduled, "", "routines", "set", "pr-watch", "--every", "60", "--on", "none")
	assert.Equal(t, "every hour", scheduled.Schedule)
	assert.Nil(t, scheduled.Triggers)
}
