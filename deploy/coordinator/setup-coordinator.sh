#!/bin/sh
# Sets up pi, the coordinator, on the control plane's machine (issue #41, PR 3). The owner runs it once with sudo:
#
#   sudo sh setup-coordinator.sh <control plane user> <this directory, with the hypomnema binary added>
#
# It creates the coordinator user, sets up bubblewrap/AppArmor, lingering and Node, installs /usr/local/bin/hypomnema,
# delegates the root-owned launchers, extensions, AGENTS.md and versioned pi install to
# `/usr/local/bin/hypomnema update coordinator` (issue #1813), writes the sudoers rule limited to those launchers and
# `hypomnema files serve`, creates the initial coordinator token (0600), and installs the coordinator tools and skills.
# Subsequent updates of launchers, extensions, AGENTS.md and pi are handled automatically by the control plane and
# `hypomnema-update.timer` (`internal/controlplane/coordinatorsync`). This script stays for first-time host setup only.
#
# pi reaches its model through the control plane's model gateway (issue #20). Nothing of that is set up here
# (issue #204): the launcher writes pi's models.json as pi starts, from the providers that are the gateway, and the
# control plane makes a gateway key for each pi it starts. A Bot names one of those providers and one of its models.
set -eu

cp_user="${1:?the control plane user, such as dat}"
src=$(cd "${2:?this directory, with the hypomnema binary added}" && pwd)
# Commands run as the coordinator, who cannot enter the caller's directory.
cd /
cp_home=$(getent passwd "$cp_user" | cut -d: -f6)
node_src="${NODE_SRC:-$cp_home/.hermes/node}"
cp_addr="${CP_ADDR:-127.0.0.1:18990}"
home=/home/coordinator/.hypomnema-coordinator

echo "== user"
id coordinator >/dev/null 2>&1 || useradd --create-home --shell /bin/bash coordinator
install -d -o coordinator -g coordinator -m 0700 "$home" "$home/agent" "$home/sessions" "$home/work" "$home/pi" \
  "$home/bots" "$home/run"

echo "== the box"
# Each Bot's pi runs in a bubblewrap box (issue #260): bubblewrap, and the AppArmor profile Ubuntu needs for it.
sh "$src/setup-box.sh" coordinator

echo "== the coordinator's user manager"
# A Bot's background command runs as a systemd user unit of the coordinator (issue #1084, hypomnema-background), so
# that a restart of the control plane, which stops every process of its service, leaves it running, as OpenClaw's
# durable commands are units of the Gateway user's manager (docs/gateway/background-process.md:150-160). The
# coordinator never logs in, so its manager runs only while it lingers; OpenClaw leaves lingering to its user.
loginctl enable-linger coordinator

echo "== node"
if [ ! -x /opt/hypomnema-node/bin/node ]; then
  cp -a "$node_src" /opt/hypomnema-node
  chown -R root:root /opt/hypomnema-node
  chmod -R a+rX /opt/hypomnema-node
fi

echo "== binary, launchers, extensions, instructions, and versioned pi"
install -o root -g root -m 0755 "$src/hypomnema" /usr/local/bin/hypomnema
cp_cp_home="${CP_HOME:-$cp_home/hypomnema-cp}"
if [ -d "$cp_cp_home/data" ]; then
  /usr/local/bin/hypomnema update coordinator --user "$cp_user" --home "$cp_cp_home"
else
  /usr/local/bin/hypomnema update coordinator
fi

echo "== tools of the integrations and the documents environment"
# The pinned tools (gws for Google), checked against their checksums, and the scripts pi calls them by. Installed as
# the coordinator, under its own home, so that pi can read them and nothing else of the machine changes. With them
# uv, pinned the same way, builds the documents environment of the document skills (issue #401) under the tools: a
# uv-managed Python and the packages of its lock, so neither sudo nor the system's python3-venv is needed. A run
# whose pins did not change builds nothing.
sudo -u coordinator -H /usr/local/bin/hypomnema tool install --dir "$home"

echo "== sudoers"
rule=/etc/sudoers.d/hypomnema-coordinator
{
  printf '%s ALL=(coordinator) NOPASSWD: /usr/local/bin/hypomnema-pi, /usr/local/bin/hypomnema-routine, %s, %s\n' \
    "$cp_user" /usr/local/bin/hypomnema-chat-rm /usr/local/bin/hypomnema-background
  printf '%s ALL=(coordinator) NOPASSWD: /usr/local/bin/hypomnema files serve --root %s/bots\n' "$cp_user" "$home"
} > "$rule.new"
chmod 0440 "$rule.new"
visudo -cf "$rule.new" >/dev/null
mv "$rule.new" "$rule"

echo "== coordinator token and skill"
if [ ! -s /home/coordinator/.hypomnema/client.json ]; then
  token_file=$(sudo -u coordinator mktemp)
  # The control plane's own CLI makes the token; only its last line, the token, goes into the file.
  sudo -u "$cp_user" -H sh -c '. ~/hypomnema-cp/env; ~/hypomnema-cp/bin/hypomnema tokens add pi-coordinator --kind coordinator' \
    | tail -1 | sudo -u coordinator tee "$token_file" >/dev/null
  sudo -u coordinator -H /usr/local/bin/hypomnema login --url "http://$cp_addr" --token-file "$token_file"
  sudo -u coordinator rm -f "$token_file"
fi
# The built-in skills' stubs into ~/.agents/skills, which every Bot's box binds read-only. The stub of a skill no
# longer shipped is taken out (web-search and images, issue #492), and so are the pdf, slides and pages folders, which
# the skills store now places (issues #492, #536). A copy the owner edited is left alone.
sudo -u coordinator -H /usr/local/bin/hypomnema skills install --agent agents

echo "pi's models are the providers that are the model gateway: a Bot names one of them and one of its models"
echo "the Files panel reads the Bots' folders with HYPOMNEMA_BOT_FILES_COMMAND='[\"sudo\",\"-n\",\"-u\",\"coordinator\",\"/usr/local/bin/hypomnema\",\"files\",\"serve\",\"--root\",\"$home/bots\"]' in the control plane's env"
echo "done: add HYPOMNEMA_COORDINATOR_COMMAND='[\"sudo\",\"-n\",\"-u\",\"coordinator\",\"/usr/local/bin/hypomnema-pi\"]' to the control plane's env and restart it"
echo "for script routines also add HYPOMNEMA_ROUTINE_COMMAND='[\"sudo\",\"-n\",\"-u\",\"coordinator\",\"/usr/local/bin/hypomnema-routine\"]'"
echo "for a deleted chat's files to go also add HYPOMNEMA_CHAT_RM_COMMAND='[\"sudo\",\"-n\",\"-u\",\"coordinator\",\"/usr/local/bin/hypomnema-chat-rm\"]'"
echo "a Bot's background commands (issue #1084) run through /usr/local/bin/hypomnema-background, beside hypomnema-pi in HYPOMNEMA_COORDINATOR_COMMAND; HYPOMNEMA_BACKGROUND_COMMAND names another launcher"
