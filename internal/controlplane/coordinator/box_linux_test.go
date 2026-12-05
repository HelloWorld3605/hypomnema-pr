//go:build linux

package coordinator

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The launcher's box (issue #260), run for real: the launcher is the file
// that is installed, with the four lines that say where things are pointed
// at a directory of the test's own, and pi is a script that reports what it
// sees. Where HYPOMNEMA_BOX_TEST=required (CI, after setup-box.sh), a machine
// that cannot make a box fails the test instead of skipping it.

const (
	boxRequired = "HYPOMNEMA_BOX_TEST"
	launcher    = "../../../deploy/coordinator/hypomnema-pi"
	bwrapPath   = "/usr/bin/bwrap"
)

// needBox skips, or fails where the box is required, when bubblewrap cannot
// make a box on this machine.
func needBox(t *testing.T) {
	t.Helper()

	why := ""

	if _, err := os.Stat(bwrapPath); err != nil {
		why = "bubblewrap is not installed at " + bwrapPath
	} else {
		out, err := exec.CommandContext(t.Context(), bwrapPath, "--unshare-user", "--unshare-pid",
			"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib",
			"--symlink", "usr/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev", "/usr/bin/true").CombinedOutput()
		if err != nil {
			why = "bubblewrap cannot make a box here (" + strings.TrimSpace(string(out)) + ")"
		}
	}

	if why == "" {
		return
	}

	if os.Getenv(boxRequired) == "required" {
		t.Fatalf("%s; deploy/coordinator/setup-box.sh sets it up", why)
	}

	t.Skipf("%s; deploy/coordinator/setup-box.sh sets it up (%s=required makes this a failure)", why, boxRequired)
}

// boxWorld is a coordinator's home laid out as the setup script and earlier
// launchers left it, in a directory of the test's own.
type boxWorld struct {
	root, userHome, home, script string
	// bot is the id of the Bot pi starts for: the main one unless a test names another.
	bot string
	// outside is a host temp file which the box must not see.
	outside string
}

func newBoxWorld(t *testing.T, bwrap string) *boxWorld {
	t.Helper()

	root := t.TempDir()
	w := &boxWorld{root: root, userHome: filepath.Join(root, "home", "coordinator"), bot: orchestration.DefaultBotID}
	w.home = filepath.Join(w.userHome, ".hypomnema-coordinator")

	files := map[string]string{
		"agent/AGENTS.md":     "rules for every bot",
		"agent/models.json":   "the models another chat's pi was given",
		"agent/settings.json": "settings another pi wrote",
		"bots/other/notes":    "another bot's notes",
		"sessions/cht_mine/2026-11-01T00-00-00-000Z_cht_mine.jsonl":     `{"type":"session","id":"cht_mine"}`,
		"sessions/cht_theirs/2026-11-01T00-00-00-000Z_cht_theirs.jsonl": `{"type":"session","id":"cht_theirs"}`,
		"work/README":       "the first bot's directory",
		"tools/bin/gws":     "#!/bin/sh\n",
		"pi/node_modules/x": "pi's code",
	}
	for name, content := range files {
		write(t, filepath.Join(w.home, name), content, 0o600)
	}

	write(t, filepath.Join(w.userHome, ".hypomnema", "client.json"),
		"{\n  \"url\": \"http://127.0.0.1:18990\",\n  \"token\": \"hyp_coordinator_v1_shared\"\n}\n", 0o600)
	write(t, filepath.Join(w.userHome, ".agents", "skills", "hypomnema-coordinator", "SKILL.md"), "skill", 0o600)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "node", "bin"), 0o700))

	// pi's image extension, which the launcher gives pi (issue #675).
	write(t, filepath.Join(root, "lib", "pi-image-eviction.mts"), "export default function () {}\n", 0o600)
	write(t, filepath.Join(root, "lib", "pi-read-run.mts"), "export default function () {}\n", 0o600)
	write(t, filepath.Join(root, "lib", "pi-background.mts"), "export default function () {}\n", 0o600)
	write(t, filepath.Join(root, "lib", "pi-secret-mask.mts"), "export default function () {}\n", 0o600)
	write(t, filepath.Join(root, "lib", "pi-compaction.mts"), "export default function () {}\n", 0o600)

	// The control plane's CLI, as the launcher calls it before pi starts. `bots show` names the main Bot as
	// coordinator and the Bot of the id `+otherBot+` as other, whose directory had that name before ids.
	write(t, filepath.Join(root, "bin", "hypomnema"), `#!/bin/sh
case "$1 $2 $3" in
  "bots show `+orchestration.DefaultBotID+`") printf '%s\tcoordinator (main)\tpi\n' "$3"; exit 0 ;;
  "bots show `+otherBot+`") printf '%s\tother\tpi\n' "$3"; exit 0 ;;
esac
case "$1" in
  bots) shift 2; echo "persona of $*" ;;
  skills) mkdir -p "$6" ;;
  pi-models) echo '{"providers":{"model-gateway":{}}}' ;;
  pi-settings) echo "{\"from\":\"$2\"}" ;;
  pi-mcp) echo "{\"command\":\"$2\"}" ;;
  *) exit 9 ;;
esac
`, 0o700)

	w.outside = filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.WriteFile(w.outside, nil, 0o600))

	// pi reports what it sees, a line each.
	write(t, filepath.Join(w.home, "pi", "node_modules", ".bin", "pi"), `#!/bin/sh
H='`+w.home+`'
IFS= read -r first || true
echo "stdin=$first"
echo "args=$*"
prompt=""
while [ $# -gt 0 ]; do
  if [ "$1" = --append-system-prompt ]; then prompt=$2; fi
  shift
done
echo "prompt=$(cat "$prompt")"
echo "cwd=$(pwd)"
echo "pid=$$"
echo "client=$(tr -d '\n ' < "$HOME/.hypomnema/client.json")"
echo "agents=$(cat "$PI_CODING_AGENT_DIR/AGENTS.md")"
echo "models=$(cat "$PI_CODING_AGENT_DIR/models.json")"
echo "settings=$(cat "$PI_CODING_AGENT_DIR/settings.json")"
echo "mcp=$(cat "$PI_CODING_AGENT_DIR/mcp.json")"
if (echo x > "$PI_CODING_AGENT_DIR/mcp.json") 2> /dev/null; then echo servers=writable; else echo servers=read-only; fi
if (echo x > "$PI_CODING_AGENT_DIR/settings.json") 2> /dev/null; then echo own=writable; else echo own=read-only; fi
if ls "$H/bots/other" > /dev/null 2>&1; then echo other=seen; else echo other=hidden; fi
echo "sessions=$(ls "$H/sessions" | tr '\n' ' ')"
echo "mine=$(ls "$H/sessions/cht_mine" | tr '\n' ' ')"
if echo hi > "$PWD/written"; then echo bot=writable; fi
if touch "$H/sessions/cht_mine/new.jsonl"; then echo session=writable; fi
if (echo x > "$PI_CODING_AGENT_DIR/AGENTS.md") 2> /dev/null; then echo shared=writable; else echo shared=read-only; fi
if echo '{}' > "$PI_CODING_AGENT_DIR/auth.json"; then echo agent=writable; fi
if [ -e '`+w.outside+`' ]; then echo tmp=shared; else echo tmp=private; fi
echo "skills=$(ls "$HOME/.agents/skills")"
echo "env=$(env | cut -d= -f1 | sort | tr '\n' ' ')"
echo "python=$(command -v python || true)"
if touch "$H/tools/envs/documents/x" 2> /dev/null; then echo documents=writable; else echo documents=read-only; fi
`, 0o700)

	script, err := os.ReadFile(launcher)
	require.NoError(t, err)

	text := string(script)
	for from, to := range map[string]string{
		"user_home=/home/coordinator":        "user_home=" + w.userHome,
		"hypomnema=/usr/local/bin/hypomnema": "hypomnema=" + filepath.Join(root, "bin", "hypomnema"),
		"node=/opt/hypomnema-node":           "node=" + filepath.Join(root, "node"),
		"bwrap=/usr/bin/bwrap":               "bwrap=" + bwrap,
		"images=/usr/local/lib/hypomnema/pi-image-eviction.mts": "images=" + filepath.Join(root, "lib",
			"pi-image-eviction.mts"),
		"read_files=/usr/local/lib/hypomnema/pi-read-run.mts": "read_files=" + filepath.Join(root, "lib", "pi-read-run.mts"),
		"background=/usr/local/lib/hypomnema/pi-background.mts": "background=" + filepath.Join(root, "lib",
			"pi-background.mts"),
		"secrets=/usr/local/lib/hypomnema/pi-secret-mask.mts": "secrets=" + filepath.Join(root, "lib",
			"pi-secret-mask.mts"),
		"compaction=/usr/local/lib/hypomnema/pi-compaction.mts": "compaction=" + filepath.Join(root, "lib",
			"pi-compaction.mts"),
	} {
		require.Equal(t, 1, strings.Count(text, "\n"+from+"\n"), "the launcher says %s once", from)
		text = strings.Replace(text, "\n"+from+"\n", "\n"+to+"\n", 1)
	}

	w.script = filepath.Join(root, "hypomnema-pi")
	write(t, w.script, text, 0o700)

	return w
}

// documents lays out a documents environment as `hypomnema tool install`
// leaves it (issue #401), an older generation beside the one active.json
// selects, and returns the selected generation's bin.
func (w *boxWorld) documents(t *testing.T) string {
	t.Helper()

	docs := filepath.Join(w.home, "tools", "envs", "documents")
	selected := "gen-0123456789abcdef0123456789abcdef"

	for _, generation := range []string{"gen-ffffffffffffffffffffffffffffffff", selected} {
		write(t, filepath.Join(docs, generation, "venv", "pyvenv.cfg"), "version_info = 3.14.9\n", 0o600)
		write(t, filepath.Join(docs, generation, "venv", "bin", "python"), "#!/bin/sh\n", 0o700)
	}

	write(t, filepath.Join(docs, "active.json"), `{"generation":"`+selected+`","inputs":"x"}`+"\n", 0o600)

	return filepath.Join(docs, selected, "venv", "bin")
}

// write writes a file of the test's own, an executable as often as not. A parallel test that forks while the file is
// open for writing hands its child that descriptor until the child execs, and running the file meanwhile fails
// with "text file busy" (golang/go#22315). The file is written holding syscall.ForkLock for reading, which a fork
// takes for writing (syscall/exec_unix.go), so no child of this process ever holds it.
func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))

	syscall.ForkLock.RLock()
	err := os.WriteFile(path, []byte(content), mode) //nolint:gosec // A path of the test's own.
	syscall.ForkLock.RUnlock()

	require.NoError(t, err)
}

// start runs the launcher for chat cht_mine with stdin and flags after the
// Bot's, and returns what it printed and how it ended.
func (w *boxWorld) start(t *testing.T, stdin string, flags ...string) (map[string]string, string, error) {
	t.Helper()

	args := append(append([]string{w.script, "cht_mine", "--bot", w.bot}, flags...), "--model", "gpt-sol")
	//nolint:gosec // The test's own copy of the launcher.
	cmd := exec.CommandContext(t.Context(), "sh", args...)
	cmd.Env = append(os.Environ(), "HYPOMNEMA_SECRET_OF_THE_CALLER=x")
	cmd.Stdin = strings.NewReader(stdin)

	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()

	seen := map[string]string{}
	for line := range strings.Lines(out.String()) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		seen[key] = value
	}

	return seen, errOut.String(), err
}

// Scenario: the control plane starts pi for a chat with its own token on the
// first line of stdin. pi runs in a box: it is alone in its PID namespace,
// works in its Bot's directory, sees only its chat's sessions, reads its
// token in its client configuration and not the coordinator's, and sees no
// other Bot's directory and no host temp files. It writes its
// Bot's directory and its sessions; the shared instructions it only reads.
func TestPiRunsInItsBoxWithItsOwnToken(t *testing.T) {
	t.Parallel()
	needBox(t)

	w := newBoxWorld(t, bwrapPath)
	documents := w.documents(t)
	seen, stderr, err := w.start(t, "hyp_bot_v1_mine\n{\"type\":\"get_state\"}\n")
	require.NoError(t, err, stderr)

	work := filepath.Join(w.home, "work")
	sessions := filepath.Join(w.home, "sessions", "cht_mine")

	assert.JSONEq(t, `{"type":"get_state"}`, seen["stdin"], "pi reads its commands; the token line is the launcher's")
	assert.Equal(t, "--mode rpc --session-dir "+sessions+" --session-id cht_mine --model gpt-sol "+
		"--append-system-prompt "+filepath.Join(w.home, "run", "cht_mine", "prompt.md")+
		" --skill "+filepath.Join(w.home, "run", "cht_mine", "skills")+
		" --extension "+filepath.Join(w.root, "lib", "pi-background.mts")+
		" --extension "+filepath.Join(w.root, "lib", "pi-secret-mask.mts")+
		" --extension "+filepath.Join(w.root, "lib", "pi-image-eviction.mts")+
		" --extension "+filepath.Join(w.root, "lib", "pi-compaction.mts"), seen["args"])
	assert.Equal(t, "persona of "+orchestration.DefaultBotID, seen["prompt"])
	assert.Equal(t, work, seen["cwd"], "the main Bot works where pi always worked, the path its sessions record")

	pid, err := strconv.Atoi(seen["pid"])
	require.NoError(t, err)
	assert.LessOrEqual(t, pid, 3, "pi has a PID namespace of its own")

	assert.JSONEq(t, `{"url":"http://127.0.0.1:18990","token":"hyp_bot_v1_mine"}`, seen["client"])
	assert.Equal(t, "rules for every bot", seen["agents"])
	assert.JSONEq(t, `{"providers":{"model-gateway":{}}}`, seen["models"], "this chat's models.json, not another's")
	assert.JSONEq(t, `{"from":"`+filepath.Join(w.home, "run", "cht_mine", "models.json")+`"}`, seen["settings"],
		"this chat's settings, made from its models.json (issue #395)")
	assert.Equal(t, "read-only", seen["own"], "the Bot cannot change its own settings")
	assert.JSONEq(t, `{"command":"`+filepath.Join(w.root, "bin", "hypomnema")+`"}`, seen["mcp"],
		"pi's mcp.json starts this machine's hypomnema (issue #492)")
	assert.Equal(t, "read-only", seen["servers"], "nor its MCP servers")
	assert.Equal(t, "hidden", seen["other"], "another Bot's directory")
	assert.Equal(t, "cht_mine ", seen["sessions"], "another chat's sessions")
	assert.Equal(t, "2026-11-01T00-00-00-000Z_cht_mine.jsonl ", seen["mine"], "the chat's own session")
	assert.Equal(t, "writable", seen["bot"])
	assert.Equal(t, "writable", seen["session"])
	assert.Equal(t, "read-only", seen["shared"])
	assert.Equal(t, "writable", seen["agent"], "pi locks files in its agent directory")
	assert.Equal(t, "private", seen["tmp"])
	assert.Equal(t, "hypomnema-coordinator", seen["skills"])
	assert.Equal(t, filepath.Join(documents, "python"), seen["python"],
		"python is the selected generation's, first on PATH (issue #401)")
	assert.Equal(t, "read-only", seen["documents"], "the documents environment is the tools', read-only")
	assert.Contains(t, seen["env"], "HYPOMNEMA_CHAT_ID ")
	assert.NotContains(t, seen["env"], "HYPOMNEMA_SECRET_OF_THE_CALLER", "nothing of the caller's environment")

	written, err := os.ReadFile(filepath.Join(work, "written")) //nolint:gosec // A path of the test's own.
	require.NoError(t, err)
	assert.Equal(t, "hi\n", string(written), "what pi writes in its Bot's directory stays")
	assert.FileExists(t, filepath.Join(sessions, "new.jsonl"))
	assert.FileExists(t, filepath.Join(w.home, "sessions", "cht_theirs", "2026-11-01T00-00-00-000Z_cht_theirs.jsonl"))
	assert.NoFileExists(t, filepath.Join(w.home, "agent", "auth.json"), "pi's agent directory is its own")

	shared, err := os.ReadFile(filepath.Join(w.userHome, ".hypomnema", "client.json"))
	require.NoError(t, err)
	assert.Contains(t, string(shared), "hyp_coordinator_v1_shared", "the coordinator's login is left as it was")
}

func TestReadRunLauncherMountsPrivateNotesAndNoShell(t *testing.T) {
	t.Parallel()
	needBox(t)
	w := newBoxWorld(t, bwrapPath)
	seen, stderr, err := w.start(t, "hyp_bot_v1_mine\n{}\n", "--read-run")
	require.NoError(t, err, stderr)
	assert.Equal(t, "persona of "+orchestration.DefaultBotID, seen["prompt"],
		"a read-only Run gets the same Bot prompt as a direct chat")
	assert.Contains(t, seen["args"], "--no-approve --no-extensions")
	assert.Contains(t, seen["args"], "--extension builtin:mcp --extension builtin:codemode ")
	assert.Contains(t, seen["args"], "--tools routine_read,routine_write,routine_edit,codemode,mcp__hypomnema__*")
	assert.Contains(t, seen["args"], " --extension "+filepath.Join(w.root, "lib", "pi-secret-mask.mts"),
		"a read run's session keeps values out too")
	assert.Contains(t, seen["args"], " --extension "+filepath.Join(w.root, "lib", "pi-compaction.mts"),
		"a read run's compaction keeps instruction scope too (issue #2176)")
	assert.NotContains(t, seen["args"], " --skill ")
	assert.NoFileExists(t, filepath.Join(w.home, "work", "written"))
	assert.FileExists(t, filepath.Join(w.home, "run", "cht_mine", "notes", "written"))
}

// Scenario: a Lark group's chat (issue #246) is started with --group. Its
// prompt is asked for as a group's, and its pi runs in the same box with its
// own token.
func TestALarkGroupsPiRunsInItsBoxToo(t *testing.T) {
	t.Parallel()
	needBox(t)

	w := newBoxWorld(t, bwrapPath)
	seen, stderr, err := w.start(t, "hyp_bot_v1_group\n", "--group")
	require.NoError(t, err, stderr)

	assert.Equal(t, "persona of --group "+orchestration.DefaultBotID, seen["prompt"])
	assert.NotContains(t, seen["args"], "--group", "the flag is the launcher's, not pi's")
	assert.JSONEq(t, `{"url":"http://127.0.0.1:18990","token":"hyp_bot_v1_group"}`, seen["client"])
	assert.Equal(t, "hidden", seen["other"])
	assert.Equal(t, "private", seen["tmp"])
	assert.NotContains(t, seen["python"], "/tools/", "without a documents environment pi starts all the same")
}

// otherBot is the id of a Bot whose name, other, names a directory from before ids (issue #466).
const otherBot = "bot_otheraaaaaaaaaaaaaaaaaaaaa"

// Scenario (issue #1220): a Bot starts in the directory of its id. A directory of its name from before ids is no
// longer linked to: the links of such Bots were made once, and a new one is never made.
func TestABotStartsInTheDirectoryOfItsID(t *testing.T) {
	t.Parallel()
	needBox(t)

	w := newBoxWorld(t, bwrapPath)
	w.bot = otherBot
	seen, stderr, err := w.start(t, "hyp_bot_v1_other\n")
	require.NoError(t, err, stderr)

	assert.Equal(t, filepath.Join(w.home, "bots", otherBot), seen["cwd"])

	info, err := os.Lstat(filepath.Join(w.home, "bots", otherBot))
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "a directory of its own, not a link to the old name's")
}

// Scenario: pi does not start without its token, nor without a box.
func TestPiDoesNotStartWithoutItsTokenOrItsBox(t *testing.T) {
	t.Parallel()

	w := newBoxWorld(t, bwrapPath)

	seen, stderr, err := w.start(t, "{\"type\":\"get_state\"}\n")
	require.Error(t, err)
	assert.Contains(t, stderr, "is not pi's token")
	assert.Empty(t, seen["args"], "pi did not run")

	unboxed := newBoxWorld(t, filepath.Join(t.TempDir(), "no-bwrap"))

	seen, stderr, err = unboxed.start(t, "hyp_bot_v1_mine\n")
	require.Error(t, err)
	assert.Contains(t, stderr, "bubblewrap is not installed")
	assert.Empty(t, seen["args"], "pi did not run outside a box")
}

// Scenario (issue #1813): when $home/pi/current points to a versioned pi directory, hypomnema-pi resolves the
// symlink once before entering bwrap and binds that versioned directory read-only so switching current mid-chat
// leaves the running chat pinned to its version.
func TestVersionedPiResolvesCurrentSymlink(t *testing.T) {
	t.Parallel()
	needBox(t)

	w := newBoxWorld(t, bwrapPath)
	verDir := filepath.Join(w.home, "pi", "versions", "1.8.0")
	write(t, filepath.Join(verDir, "node_modules", ".bin", "pi"), "#!/bin/sh\necho \"pi_bin=$(command -v pi)\"\n", 0o700)
	require.NoError(t, os.Symlink(filepath.Join("versions", "1.8.0"), filepath.Join(w.home, "pi", "current")))

	seen, stderr, err := w.start(t, "hyp_bot_v1_mine\n")
	require.NoError(t, err, stderr)
	assert.Equal(t, filepath.Join(verDir, "node_modules", ".bin", "pi"), seen["pi_bin"])
}
