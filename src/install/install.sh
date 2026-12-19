#!/bin/sh
# hivemind agent installer (macOS + linux).
# Served personalized by the hive server: URL, token, and identity are baked in.
# Installs the binary, writes ~/.config/hivemind/config, sets up a service
# (launchd / systemd), installs the Claude Code skill, and verifies the agent
# came online. With uninstall=1 it removes all of that; with upgrade=1 it
# refreshes a running install without touching the service (see UPGRADE below).
set -eu

URL="__URL__"
TOKEN='__TOKEN__'
NAME="__NAME__"       # empty → short hostname
ACCOUNT="__ACCOUNT__" # empty → personal
TAGS="__TAGS__"
ACCEPT="__ACCEPT__"   # set → guarded: only tasks labeled with these accounts
MODULES="__MODULES__"
UNINSTALL="__UNINSTALL__" # set (uninstall=1) → remove the agent from this machine
# set (upgrade=1) → the agent is running this and restarts itself afterwards:
# refresh everything, but never stop or start the service. Nothing here may
# kill the process that is executing this script.
UPGRADE="__UPGRADE__"
# Where the dotfiles live, so `hivemind config pull` works on a new machine
# without being told. Baked in from the server's DOTFILES_REPO.
DOTFILES_REPO="__DOTFILES_REPO__"

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  arm64 | aarch64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
case "$os" in
  darwin | linux) ;;
  *) echo "unsupported OS: $os (on windows, use install.ps1)" >&2; exit 1 ;;
esac
[ -n "$NAME" ] || NAME=$(hostname | cut -d. -f1)

# --- uninstall (…&uninstall=1): stop the service, deregister, remove files ---
if [ -n "$UNINSTALL" ]; then
  echo "==> removing hivemind agent '$NAME' from this machine"
  SUDO=""
  command -v sudo >/dev/null 2>&1 && SUDO="sudo"

  # 1. Stop and remove the service first — a live agent re-registers itself.
  if [ "$os" = darwin ]; then
    plist="$HOME/Library/LaunchAgents/com.hivemind.agent.plist"
    launchctl unload "$plist" 2>/dev/null || true
    rm -f "$plist"
  elif command -v systemctl >/dev/null 2>&1 && [ -f /etc/systemd/system/hivemind-agent.service ]; then
    $SUDO systemctl disable --now hivemind-agent 2>/dev/null || true
    $SUDO rm -f /etc/systemd/system/hivemind-agent.service
    $SUDO rm -rf /etc/systemd/system/hivemind-agent.service.d
    $SUDO rm -f /etc/sudoers.d/hivemind-agent # management-node grant, if any
    $SUDO systemctl daemon-reload
  fi
  if [ -f /tmp/hivemind-agent.pid ]; then
    kill "$(cat /tmp/hivemind-agent.pid)" 2>/dev/null || true
  fi
  pkill -f "hivemind agent" 2>/dev/null || true
  echo "==> service stopped and removed"

  # 2. Deregister from the server so the dashboard forgets the machine.
  if curl -fsS -X DELETE -H "Authorization: Bearer $TOKEN" \
    "$URL/api/agents/$NAME" >/dev/null 2>&1; then
    echo "==> deregistered '$NAME' from the hive"
  else
    echo "==> ! could not deregister '$NAME' (offline? already removed?)" >&2
  fi

  # 3. Remove binary, config, skill, logs.
  for b in /usr/local/bin/hivemind "$HOME/.local/bin/hivemind"; do
    [ -f "$b" ] || continue
    if [ -w "$(dirname "$b")" ]; then rm -f "$b"; else $SUDO rm -f "$b"; fi
  done
  rm -rf "$HOME/.config/hivemind" "$HOME/.claude/skills/hivemind"
  rm -f /tmp/hivemind-agent.log /tmp/hivemind-agent.pid
  echo "==> done — '$NAME' removed"
  exit 0
fi

echo "==> hivemind agent '$NAME' ($os/$arch) ← $URL"

# --- 1. binary --------------------------------------------------------------
bin_dir=/usr/local/bin
SUDO=""
if [ ! -w "$bin_dir" ]; then
  # `command -v sudo` is not enough: sudo that needs a password fails outright
  # when nothing can prompt (running under the agent's shell runner, cron, ssh
  # without a tty). Only use sudo when it works non-interactively, or when
  # there is a terminal it can ask on.
  if command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
    SUDO="sudo"
    echo "==> installing to $bin_dir (sudo)"
  elif command -v sudo >/dev/null 2>&1 && { [ -t 0 ] || [ -t 1 ] || [ -t 2 ]; }; then
    SUDO="sudo"
    echo "==> installing to $bin_dir (sudo may prompt)"
  else
    # A root-owned unit already running from /usr/local/bin can't be updated or
    # stopped from here; installing to ~/.local/bin anyway would leave two
    # daemons registered under the same name, fighting over one registration.
    if [ -f /etc/systemd/system/hivemind-agent.service ]; then
      echo "! '$NAME' has a system service at /usr/local/bin/hivemind, and sudo needs a password here." >&2
      echo "! Re-run this same command in a terminal on that machine (sudo can prompt there)." >&2
      exit 1
    fi
    bin_dir="$HOME/.local/bin"
    mkdir -p "$bin_dir"
  fi
fi
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
if ! curl -fsSL -H "Authorization: Bearer $TOKEN" "$URL/bin/hivemind-$os-$arch" -o "$tmp"; then
  echo "download failed: $URL/bin/hivemind-$os-$arch" >&2
  echo "(the server needs bundled binaries: docker image has them; bare server needs 'make release' + BIN_DIR)" >&2
  exit 1
fi
# install(1) unlinks the destination first, so replacing a running binary is
# safe (no ETXTBSY) — re-running this installer is idempotent.
$SUDO install -m 0755 "$tmp" "$bin_dir/hivemind"
# A previous run without sudo may have installed to ~/.local/bin; remove it so
# a stale binary can't shadow this one on PATH.
if [ "$bin_dir" != "$HOME/.local/bin" ] && [ -f "$HOME/.local/bin/hivemind" ]; then
  rm -f "$HOME/.local/bin/hivemind"
fi
echo "==> binary: $bin_dir/hivemind"

# --- 2. config (read by the CLI and sourced by the service) -----------------
mkdir -p "$HOME/.config/hivemind"
umask 077
{
  echo "HIVEMIND_URL=$URL"
  echo "HIVEMIND_TOKEN=$TOKEN"
  echo "HIVEMIND_AGENT_NAME=$NAME"
  [ -n "$ACCOUNT" ] && echo "HIVEMIND_ACCOUNT=$ACCOUNT"
  [ -n "$TAGS" ] && echo "HIVEMIND_TAGS=$TAGS"
  [ -n "$ACCEPT" ] && echo "HIVEMIND_ACCEPT_ACCOUNTS=$ACCEPT"
  [ -n "$MODULES" ] && echo "HIVEMIND_MODULES=$MODULES"
  [ -n "$DOTFILES_REPO" ] && echo "HIVEMIND_DOTFILES_REPO=$DOTFILES_REPO"
  true
} > "$HOME/.config/hivemind/config"
echo "==> config: ~/.config/hivemind/config"

# --- 3. service -------------------------------------------------------------
if [ "$os" = darwin ]; then
  plist="$HOME/Library/LaunchAgents/com.hivemind.agent.plist"
  mkdir -p "$HOME/Library/LaunchAgents"
  cat > "$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.hivemind.agent</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string>-c</string>
    <string>export PATH="/usr/local/bin:/opt/homebrew/bin:\$HOME/.local/bin:\$PATH"; set -a; . "\$HOME/.config/hivemind/config"; exec "$bin_dir/hivemind" agent</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>/tmp/hivemind-agent.log</string>
  <key>StandardErrorPath</key><string>/tmp/hivemind-agent.log</string>
</dict>
</plist>
PLIST
  if [ -n "$UPGRADE" ]; then
    echo "==> service: launchd plist refreshed (the agent restarts itself)"
  else
    launchctl unload "$plist" 2>/dev/null || true
    launchctl load -w "$plist"
    echo "==> service: launchd com.hivemind.agent (log: /tmp/hivemind-agent.log)"
  fi
elif command -v systemctl >/dev/null 2>&1 && { [ "$(id -u)" = 0 ] || [ -n "$SUDO" ]; }; then
  unit=/etc/systemd/system/hivemind-agent.service
  $SUDO tee "$unit" >/dev/null <<UNIT
[Unit]
Description=hivemind worker agent
After=network-online.target
Wants=network-online.target

[Service]
User=$(id -un)
EnvironmentFile=$HOME/.config/hivemind/config
ExecStart=$bin_dir/hivemind agent
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
  $SUDO systemctl daemon-reload
  $SUDO systemctl enable hivemind-agent >/dev/null 2>&1 || true
  if [ -n "$UPGRADE" ]; then
    echo "==> service: systemd unit refreshed (the agent restarts itself)"
  else
    $SUDO systemctl restart hivemind-agent
    echo "==> service: systemd hivemind-agent (logs: journalctl -u hivemind-agent)"
  fi
elif [ -n "$UPGRADE" ]; then
  echo "==> service: none found; the running agent restarts itself"
else
  # No systemd or no root: at least get it running now. Stop a previous run's
  # daemon by its recorded pid (it may live at another path), then any daemon
  # at the current path — makes re-running this installer idempotent.
  if [ -f /tmp/hivemind-agent.pid ]; then
    kill "$(cat /tmp/hivemind-agent.pid)" 2>/dev/null || true
  fi
  pkill -f "$bin_dir/hivemind agent" 2>/dev/null || true
  (
    set -a
    . "$HOME/.config/hivemind/config"
    nohup "$bin_dir/hivemind" agent > /tmp/hivemind-agent.log 2>&1 &
    echo $! > /tmp/hivemind-agent.pid
  )
  echo "==> started with nohup (pid $(cat /tmp/hivemind-agent.pid); no service manager found)"
fi

# --- 4. Claude Code skill (best-effort) -------------------------------------
if "$bin_dir/hivemind" skill install >/dev/null 2>&1; then
  echo "==> claude skill: ~/.claude/skills/hivemind/"
fi

# --- 5. verify --------------------------------------------------------------
if [ -n "$UPGRADE" ]; then
  echo "==> ✓ refreshed — the agent restarts itself now"
  exit 0
fi
i=0
while [ $i -lt 15 ]; do
  sleep 1
  if curl -fsS -H "Authorization: Bearer $TOKEN" "$URL/api/agents" 2>/dev/null | grep -q "\"name\":\"$NAME\""; then
    echo "==> ✓ '$NAME' is registered — check the dashboard"
    exit 0
  fi
  i=$((i + 1))
done
echo "==> ! installed, but '$NAME' not visible yet — check the log noted above" >&2
exit 1
