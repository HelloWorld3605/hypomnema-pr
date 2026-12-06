package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestPublishRequiresTheRunRepositoryEvenOverSSH(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		remote string
		valid  bool
	}{
		{"", true},
		{"git@github.com:owner/repo.git", true},
		{"ssh://git@ssh.github.com:443/owner/repo.git", true},
		{"git@github.com:someone/repo.git", false},
		{"git@mirror.example:owner/repo.git", false},
	} {
		offer := nodeproto.Offer{Repo: "owner/repo", RepoHost: "github.com", RepoSSHURL: scenario.remote}
		assert.Equal(t, scenario.valid, githubPushRemote(offer), scenario.remote)
	}
}

// Scenario (issue #690): an offer of a control plane before #690, or of a plain Task, names no branch: the worktree
// starts from the Run's base, the commits go to the Task's own branch and its pull request targets the base. A Task
// that continues another or is stacked on one gets the branches its offer names.
func TestTheOfferNamesTheTasksBranches(t *testing.T) {
	t.Parallel()

	plain := nodeproto.Offer{TaskID: "tsk_1", Base: "main"}
	assert.Equal(t, [3]string{"main", "hyp/tsk_1", "main"},
		[3]string{startBranch(plain), pushBranch(plain), prBase(plain)})

	continued := nodeproto.Offer{TaskID: "tsk_2", Base: "main", PushBranch: "hyp/tsk_1", StartFrom: "hyp/tsk_1"}
	assert.Equal(t, [3]string{"hyp/tsk_1", "hyp/tsk_1", "main"},
		[3]string{startBranch(continued), pushBranch(continued), prBase(continued)})

	stacked := nodeproto.Offer{TaskID: "tsk_3", Base: "main", StartFrom: "hyp/tsk_1", PRBase: "hyp/tsk_1"}
	assert.Equal(t, [3]string{"hyp/tsk_1", "hyp/tsk_3", "hyp/tsk_1"},
		[3]string{startBranch(stacked), pushBranch(stacked), prBase(stacked)})
}

const gitRunTimeout = 30 * time.Second

// gitRun runs git in dir as the test's own setup, with an identity of its own and a per-command deadline.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()

	return gitRunBounded(t, gitRunTimeout, dir, args...)
}

// gitRunBounded runs git in dir under deadline d, failing with the test name and command if it times out.
func gitRunBounded(t testing.TB, d time.Duration, dir string, args ...string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // the test's own git commands
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")

	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("%s: timed out after %s running git %s: %s", t.Name(), d, strings.Join(args, " "),
			strings.TrimSpace(string(out)))
	}
	require.NoError(t, err, string(out))

	return strings.TrimSpace(string(out))
}

func TestGitRunBoundedTimesOutOnStuckGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture")
	}

	binDir := t.TempDir()
	fakeGit := filepath.Join(binDir, "git")
	require.NoError(t, platform.WriteExecutable(fakeGit, "#!/bin/sh\nexec sleep 60\n"))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ft := &captureFatalTB{TB: t, name: t.Name()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		//nolint:testifylint // ft is a fake testing.TB that exits via runtime.Goexit
		gitRunBounded(ft, 150*time.Millisecond, t.TempDir(), "init", "-q")
	}()
	waitDone(t, done, 5*time.Second, "gitRunBounded to time out")

	assert.Contains(t, ft.fatal, t.Name())
	assert.Contains(t, ft.fatal, "git init -q")
	assert.Contains(t, ft.fatal, "timed out after 150ms")
}

// Scenario (issue #991), end to end on the node: the node user's ~/.gitconfig names someone else, as on the node
// where a worker committed as its user. The Supervisor starts the worker of an offer whose token's account is octo
// (id 1): the repository's setup script commits in the new worktree, then the worker's own process commits there,
// with only the environment the node started it with. Both commits are authored and committed by octo.
//
// Not parallel: the test gives the node a HOME of its own.
func TestTheWorkersCommitsNameTheTokensAccount(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"),
		[]byte("[user]\n\tname = tinzisreal\n\temail = 163243197+tinzisreal@users.noreply.github.com\n"), 0o600))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}

	origin := filepath.Join(t.TempDir(), "origin")
	repo := filepath.Join(origin, "kl3inIT", "second-bite")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	gitRun(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, worktree.SetupFile),
		[]byte("scripts:\n  setup: git commit -q --allow-empty -m setup\n"), 0o600))
	gitRun(t, repo, "add", worktree.SetupFile)
	gitRun(t, repo, "commit", "-q", "-m", "first")

	const owner = "octo <1+octo@users.noreply.github.com>"
	const bot = "hypo-bot[bot] <2+hypo-bot[bot]@users.noreply.github.com>"

	for _, scenario := range []struct {
		name  string
		offer string
		want  string
	}{
		{"owner token", `{"repo_token":"ghp_x","git_name":"octo","git_email":"1+octo@users.noreply.github.com"}`,
			owner + " / " + owner},
		{"app token with owner", `{"github_app":true,"git_name":"octo","git_email":"1+octo@users.noreply.github.com",
			"git_committer_name":"hypo-bot[bot]","git_committer_email":"2+hypo-bot[bot]@users.noreply.github.com"}`,
			owner + " / " + bot},
		{"app token without owner", `{"github_app":true,
			"git_committer_name":"hypo-bot[bot]","git_committer_email":"2+hypo-bot[bot]@users.noreply.github.com"}`,
			bot + " / " + bot},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			g := newRig(t, "commit")
			g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}

			d := g.dispatch()
			require.NoError(t, json.Unmarshal([]byte(scenario.offer), &d.Offer))
			d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind, d.Offer.Base = "kl3inIT/second-bite", "github.com", "github",
				"main"

			if d.Offer.GitHubApp {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != agenttool.PathGitHubToken {
						http.NotFound(w, r)

						return
					}

					_ = json.NewEncoder(w).Encode(agenttool.GitHubToken{
						Token: "ghs_fixture", ExpiresAt: time.Now().Add(time.Hour),
					})
				}))
				t.Cleanup(server.Close)
				g.sup.URL, d.Offer.AgentKey = server.URL, "the-dispatch-key"
			}

			report := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), g.rt, d, report))
			t.Cleanup(func() { _ = shim.KillRecorded(g.sup.dir("dsp_1")) })
			require.Eventually(t, func() bool { return report.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

			failed, err := os.ReadFile(filepath.Join(g.worktree, "commit-failed.txt"))
			require.ErrorIs(t, err, os.ErrNotExist, "the worker's commit failed: %s", failed)

			assert.Equal(t, "tinzisreal", gitRun(t, g.worktree, "config", "user.name"))
			who := func(rev string) string {
				return gitRun(t, g.worktree, "log", "-1", "--format=%s: %an <%ae> / %cn <%ce>", rev)
			}
			assert.Equal(t, "worker: "+scenario.want, who("HEAD"))
			assert.Equal(t, "setup: "+scenario.want, who("HEAD~1"))

			g.sup.Stop("dsp_1")
			report.wait(t)
		})
	}
}
