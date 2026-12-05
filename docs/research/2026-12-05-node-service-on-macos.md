# Running the node as a service on macOS

On 2026-12-05 the owner asked to add his Mac as a machine. Releases already carry the node for `darwin-amd64` and
`darwin-arm64` (release v0.9.177) and the install script fetches them. However, `hypomnema-node install` only
starts a service on Linux: `startService` returns early unless `runtime.GOOS == "linux"` and `systemctl` is
found (`internal/node/install.go:146-152` on main a53e141). The node also updates itself only when systemd's
`INVOCATION_ID` is set (`internal/node/node.go:419-421`, `internal/node/update.go:29`). So on a Mac the owner runs
`hypomnema-node run` by hand, the node stops at logout or reboot, and it never updates. This note reads how four
agents run as a service on macOS.

Revisions read, cloned into `.tmp/`: Omnara `omnara-ai/omnara` 2ef7f95, Nezha's agent `nezhahq/agent` 7deb8de,
Buildkite agent `buildkite/agent` 23e0692, Gitea act_runner `gitea.com/gitea/act_runner` ff4f626.

## What each does

| Agent | How it is installed on macOS | Restart and update | Source |
|---|---|---|---|
| Omnara (`omnarad install`, the source of the node's install) | Install writes `~/Library/LaunchAgents/com.omnara.omnarad.plist` (a per-user LaunchAgent), checks it with `plutil` when it changes, then runs `launchctl bootstrap gui/<uid>`, then `kickstart -p`, and checks that the job runs. It restarts the job only when the plist changed or a restart was asked. Without launchctl or a GUI domain it runs the daemon directly | `RunAtLoad`, `KeepAlive {SuccessfulExit: false, Crashed: true}`, `ThrottleInterval` set to its restart delay, `ExitTimeOut` 30, stdout and stderr to a log in its home, its home in `EnvironmentVariables`. It updates by re-executing the new binary in place (`syscall.Exec`), so the restart does not depend on the manager | `internal/omnarad/service_launchd.go:24-70`, `:93-210`; `internal/omnarad/update.go:712-745` |
| Nezha's agent (the source of the node's self-update) | `agent service install` uses its fork of kardianos/service (`github.com/nezhahq/service`), which writes a launchd plist on macOS and a systemd unit on Linux | After an update it ends with `os.Exit(1)` and the service manager starts the new binary, as the node does | `cmd/agent/main.go:236-248`, `:347-365` |
| Buildkite agent | Ships a plist template that the user copies in by hand | `KeepAlive {SuccessfulExit: false}`, `RunAtLoad`, `ThrottleInterval` 30, log to a file, `PATH` and its config set in `EnvironmentVariables` | `templates/launchd.plist` |
| Gitea act_runner | Ships a plist and a README; the user copies it to `~/Library/LaunchAgents` and runs `launchctl bootstrap gui/$(id -u)` | The README notes two macOS limits: a LaunchAgent runs only while its user is logged in, so after a reboot it needs automatic login, which macOS does not allow while FileVault is on; and macOS local network privacy blocks such a job from other hosts on the Mac's own subnet | `examples/launchd/README.md`, `examples/launchd/com.gitea.runner.plist` |

## What they share

- **A per-user LaunchAgent in `~/Library/LaunchAgents`**, loaded in the `gui/<uid>` domain. None of them installs a
  system-wide LaunchDaemon for the default path.
- **Restart on failure, not on success**: `KeepAlive` with `SuccessfulExit: false` (Omnara, Buildkite), plus a
  throttle interval between restarts. This matches the node's systemd unit, `Restart=on-failure` with
  `RestartSec=3` (`internal/node/node.go:465-482`).
- **Logs go to a file** named in the plist, because a LaunchAgent has no journal.
- **The environment is set in the plist**, because launchd does not give a job the user's shell environment.

## What it means for Hypomnema

- Follow Omnara, which the node's install already follows: `startService` gets a darwin branch that writes a
  LaunchAgent plist, bootstraps it in `gui/<uid>`, kickstarts it and checks that it runs. When `launchctl` is
  missing, the node prints how to run it by hand, as it does today.
- Self-update needs no new mechanism. The node already ends with a failure after replacing its binary, as Nezha
  does. With `SuccessfulExit: false`, launchd starts the new binary. The node only has to know that a manager runs
  it on macOS as well as under systemd.
- Workers survive a daemon restart under systemd through `KillMode=process`. On macOS the shims start in their own
  session (`internal/node/shim/proc_unix.go:15`, `Setsid`), so launchd's cleanup of the job's process group should
  not reach them. This is inferred and must be checked when the change is built.
- The two act_runner limits go into the install output and the docs: the node runs only while the owner is logged
  in, and macOS may block it from hosts on the local network.
