#!/bin/sh
# Runs the control plane under systemd and has it update itself from each release (issue #279). The owner runs it
# once with sudo, after setup-coordinator.sh has installed /usr/local/bin/hypomnema:
#
#   sudo sh setup-controlplane.sh <control plane user> <its folder, such as /home/dat/hypomnema-cp>
#
# It writes three units, as Beszel's install-hub.sh writes beszel-hub.service and its --auto-update timer:
#   hypomnema-cp.service      the control plane, as its user, with its env file, logging to serve.log;
#   hypomnema-update.service  a oneshot, as root, running the root-owned /usr/local/bin/hypomnema update, which puts
#                             a newer release in place with its launchers (internal/controlplane/selfupdate);
#   hypomnema-update.timer    starts it two minutes after boot and every five minutes after.
# And, for OpenCode Free (issue #1706), the relay the model gateway sends a free model's request through, since the free
# tier answers only Bun's fetch (OmniRoute scripts/ops/opencode-free-relay.ts, copied here as opencode-free-relay.ts):
#   Bun, pinned by version and checksum, in the control plane user's ~/.local (install-bun.sh, run as that user);
#   the relay script, root-owned, in /usr/local/lib/hypomnema, as setup-coordinator.sh keeps pi's extensions;
#   hypomnema-opencode-relay.service, a systemd user unit of the control plane's user, bound to 127.0.0.1:20199 only,
#                             where the gateway sends (modelgateway openCodeFreeRelayURL); the user lingers so that its
#                             manager runs without a login, as setup-coordinator.sh lets the coordinator linger. The
#                             unit clears the relay's token, proxy allowlist and upstream, whatever the user's
#                             environment holds, so it never binds off loopback and always sends to opencode.ai; the
#                             gateway never sends the relay's proxy or token header (review of PR #1711).
# Running it again rewrites the units and the relay, and changes nothing else.
set -eu

cp_user="${1:?the control plane user, such as dat}"
cp_dir="${2:?the control plane folder, such as /home/dat/hypomnema-cp}"

if [ "$(id -u)" != 0 ]; then
  echo "run this with sudo" >&2
  exit 1
fi

case "$cp_dir" in
  /*) ;;
  *) echo "the folder must be an absolute path" >&2; exit 1 ;;
esac

test -x "$cp_dir/bin/hypomnema" || { echo "$cp_dir/bin/hypomnema is not there" >&2; exit 1; }
test -f "$cp_dir/env" || { echo "$cp_dir/env is not there" >&2; exit 1; }
test -x /usr/local/bin/hypomnema || { echo "run setup-coordinator.sh first: /usr/local/bin/hypomnema is not there" >&2; exit 1; }
id "$cp_user" >/dev/null

# The relay and Bun's installer are beside this script.
src=$(cd "$(dirname "$0")" && pwd)
test -f "$src/opencode-free-relay.ts" || { echo "$src/opencode-free-relay.ts is not there" >&2; exit 1; }
test -f "$src/install-bun.sh" || { echo "$src/install-bun.sh is not there" >&2; exit 1; }
cp_home=$(getent passwd "$cp_user" | cut -d: -f6)
cp_uid=$(id -u "$cp_user")

cat > /etc/systemd/system/hypomnema-cp.service <<UNIT
[Unit]
Description=Hypomnema control plane
After=network-online.target
Wants=network-online.target

[Service]
User=$cp_user
WorkingDirectory=$cp_dir
ExecStart=/bin/sh -c '. "$cp_dir/env" && exec "$cp_dir/bin/hypomnema" serve'
Restart=on-failure
RestartSec=5
StandardOutput=append:$cp_dir/serve.log
StandardError=append:$cp_dir/serve.log

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/hypomnema-update.service <<UNIT
[Unit]
Description=Put a newer release of the Hypomnema control plane in place
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/bin/hypomnema update --user $cp_user --home $cp_dir
TimeoutStartSec=30min
UNIT

cat > /etc/systemd/system/hypomnema-update.timer <<UNIT
[Unit]
Description=Look for a newer release of the Hypomnema control plane

[Timer]
OnBootSec=2min
OnUnitActiveSec=5min

[Install]
WantedBy=timers.target
UNIT

install -d -o root -g root -m 0700 /var/lib/hypomnema-update

systemctl daemon-reload

echo "== the control plane under systemd"
systemctl enable --now hypomnema-cp.service
systemctl enable --now hypomnema-update.timer

echo "== OpenCode Free's relay"
install -d -o root -g root -m 0755 /usr/local/lib/hypomnema
install -o root -g root -m 0644 "$src/opencode-free-relay.ts" /usr/local/lib/hypomnema/opencode-free-relay.ts
# Read from standard input: the control plane's user may not enter this script's folder.
sudo -u "$cp_user" -H sh -s < "$src/install-bun.sh"
sudo -u "$cp_user" -H mkdir -p "$cp_home/.config/systemd/user"
sudo -u "$cp_user" -H tee "$cp_home/.config/systemd/user/hypomnema-opencode-relay.service" >/dev/null <<'UNIT'
[Unit]
Description=OpenCode Free's relay for the Hypomnema model gateway, on loopback only (issue #1706)

[Service]
Environment=OPENCODE_FREE_RELAY_HOST=127.0.0.1
Environment=OPENCODE_FREE_RELAY_PORT=20199
UnsetEnvironment=OPENCODE_FREE_RELAY_TOKEN OPENCODE_FREE_RELAY_PROXY_ALLOWLIST OPENCODE_FREE_RELAY_UPSTREAM
ExecStart=%h/.local/bin/bun /usr/local/lib/hypomnema/opencode-free-relay.ts
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
UNIT

# The user's manager runs only while the user lingers; it starts a moment after lingering is turned on.
loginctl enable-linger "$cp_user"
bus="/run/user/$cp_uid/bus"
for _ in $(seq 1 30); do
  [ -S "$bus" ] && break
  sleep 1
done
[ -S "$bus" ] || { echo "the systemd user manager of $cp_user did not start" >&2; exit 1; }

as_user() {
  sudo -u "$cp_user" XDG_RUNTIME_DIR="/run/user/$cp_uid" DBUS_SESSION_BUS_ADDRESS="unix:path=$bus" "$@"
}
as_user systemctl --user daemon-reload
as_user systemctl --user enable hypomnema-opencode-relay.service
# A new relay script or Bun is taken at once.
as_user systemctl --user restart hypomnema-opencode-relay.service

echo "done: the control plane runs as hypomnema-cp.service and updates itself from each release"
echo "see what an update did: journalctl -u hypomnema-update.service"
echo "OpenCode Free's relay runs as $cp_user's hypomnema-opencode-relay.service on 127.0.0.1:20199"
