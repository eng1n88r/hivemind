#!/bin/sh
# hivemind agent installer (macOS + linux).
# Served personalized by the hive server: URL, token, and identity are baked in.
# Installs the binary, finds claude/herdr/git, writes ~/.config/hivemind/config
# (keeping settings it does not manage), sets up a service (launchd / systemd),
# installs the Claude Code skill, and verifies the agent came online. With uninstall=1 it removes all of that; with upgrade=1 it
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

# Config keys this script writes from its own parameters on every run. A key
# listed here and not given this run is removed from the config.
OWNED_KEYS="HIVEMIND_URL HIVEMIND_TOKEN HIVEMIND_AGENT_NAME HIVEMIND_ACCOUNT HIVEMIND_TAGS HIVEMIND_ACCEPT_ACCOUNTS HIVEMIND_MODULES"
# Config keys this script works out by looking for the tools.
TOOL_KEYS="HIVEMIND_CLAUDE_BIN HIVEMIND_HERDR_BIN HIVEMIND_PATH"
# Where tools are looked for when they are not on PATH, in this order.
USER_BIN_DIRS=".local/bin bin .cargo/bin .npm-global/bin .claude/local .nix-profile/bin"
SYSTEM_BIN_DIRS="/opt/homebrew/bin /usr/local/bin /snap/bin"
# Already on every service PATH: never added to HIVEMIND_PATH.
BASE_PATH_DIRS="/usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /sbin /bin"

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

# --- 2. tools and config (read by the CLI, the agent and the service) --------
cfg_dir="$HOME/.config/hivemind"
cfg="$cfg_dir/config"
mkdir -p "$cfg_dir"
umask 077

# line_key LINE: sets key and val for a KEY=VALUE line (an "export " prefix is
# allowed); key is empty for anything else.
line_key() {
  key=""
  val=""
  l=$1
  l=${l#"${l%%[! 	]*}"}
  case "$l" in
    "export "*) l=${l#export }; l=${l#"${l%%[! 	]*}"} ;;
  esac
  case "$l" in
    [A-Za-z_]*=*) ;;
    *) return 0 ;;
  esac
  k=${l%%=*}
  case "$k" in
    *[!A-Za-z0-9_]*) return 0 ;;
  esac
  key=$k
  val=${l#*=}
}

in_list() {
  case " $2 " in
    *" $1 "*) return 0 ;;
  esac
  return 1
}

# The config is also sourced by sh, so only plain paths can be written to it.
plain_path() {
  case "$1" in
    "" | *[!A-Za-z0-9_./@+=,-]*) return 1 ;;
  esac
  return 0
}

# tool_usable VALUE: an absolute path to an executable file, or a bare name
# that resolves on PATH.
tool_usable() {
  case "$1" in
    "") return 1 ;;
    /*) [ -f "$1" ] && [ -x "$1" ] ;;
    */*) return 1 ;;
    *) command -v "$1" >/dev/null 2>&1 ;;
  esac
}

# find_tool NAME: prints the absolute path of NAME, or nothing.
find_tool() {
  p=$(command -v "$1" 2>/dev/null || true)
  case "$p" in
    /*)
      if [ -f "$p" ] && [ -x "$p" ]; then
        printf '%s\n' "$p"
        return 0
      fi
      ;;
  esac
  for d in $search_dirs; do
    if [ -f "$d/$1" ] && [ -x "$d/$1" ]; then
      printf '%s\n' "$d/$1"
      return 0
    fi
  done
  return 0
}

# add_path_dir DIR: appends DIR to extra_path once, unless it is a base dir.
add_path_dir() {
  [ -d "$1" ] || return 0
  plain_path "$1" || return 0
  in_list "$1" "$BASE_PATH_DIRS" && return 0
  case ":$extra_path:" in
    *":$1:"*) return 0 ;;
  esac
  extra_path="${extra_path:+$extra_path:}$1"
}

old_claude=""
old_herdr=""
old_path=""
old_dotfiles=""
if [ -f "$cfg" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line_key "$line"
    case "$key" in
      HIVEMIND_CLAUDE_BIN) old_claude=$val ;;
      HIVEMIND_HERDR_BIN) old_herdr=$val ;;
      HIVEMIND_PATH) old_path=$val ;;
      HIVEMIND_DOTFILES_REPO) old_dotfiles=$val ;;
    esac
  done < "$cfg"
fi

search_dirs=""
for d in $USER_BIN_DIRS; do
  if plain_path "$HOME/$d"; then
    search_dirs="$search_dirs $HOME/$d"
  fi
done
if command -v npm >/dev/null 2>&1; then
  npm_prefix=$(npm config get prefix 2>/dev/null || true)
  if plain_path "$npm_prefix"; then
    search_dirs="$search_dirs $npm_prefix/bin"
  fi
fi
search_dirs="$search_dirs $SYSTEM_BIN_DIRS"
old_ifs=$IFS
IFS=:
for d in $old_path; do
  if plain_path "$d"; then
    search_dirs="$search_dirs $d"
  fi
done
IFS=$old_ifs

# pick_tool NAME OLD: sets picked (the value to write, may be empty) and
# picked_note (for the summary). A previous value that still works is kept.
pick_tool() {
  picked=""
  if tool_usable "$2"; then
    picked=$2
    picked_note="$2 (kept from the existing config)"
    return 0
  fi
  found=$(find_tool "$1")
  if [ -z "$found" ]; then
    picked_note="not found"
    [ -n "$2" ] && picked_note="not found (the configured $2 no longer exists)"
    return 0
  fi
  if ! plain_path "$found"; then
    picked_note="$found (not written: the path has characters the config cannot hold)"
    return 0
  fi
  picked=$found
  picked_note=$found
}

pick_tool claude "$old_claude"
claude_bin=$picked
claude_note=$picked_note
pick_tool herdr "$old_herdr"
herdr_bin=$picked
herdr_note=$picked_note
git_bin=$(find_tool git)
git_note=${git_bin:-not found}

extra_path=""
old_ifs=$IFS
IFS=:
for d in $old_path; do
  IFS=$old_ifs
  add_path_dir "$d"
done
IFS=$old_ifs
for t in "$claude_bin" "$herdr_bin" "$git_bin"; do
  case "$t" in
    /*) add_path_dir "${t%/*}" ;;
    ?*)
      p=$(command -v "$t" 2>/dev/null || true)
      case "$p" in
        /*) add_path_dir "${p%/*}" ;;
      esac
      ;;
  esac
done

dotfiles=$DOTFILES_REPO
[ -n "$dotfiles" ] || dotfiles=$old_dotfiles

carried=""
other_lines=0
{
  printf '%s\n' "HIVEMIND_URL=$URL"
  printf '%s\n' "HIVEMIND_TOKEN=$TOKEN"
  printf '%s\n' "HIVEMIND_AGENT_NAME=$NAME"
  [ -n "$ACCOUNT" ] && printf '%s\n' "HIVEMIND_ACCOUNT=$ACCOUNT"
  [ -n "$TAGS" ] && printf '%s\n' "HIVEMIND_TAGS=$TAGS"
  [ -n "$ACCEPT" ] && printf '%s\n' "HIVEMIND_ACCEPT_ACCOUNTS=$ACCEPT"
  [ -n "$MODULES" ] && printf '%s\n' "HIVEMIND_MODULES=$MODULES"
  [ -n "$dotfiles" ] && printf '%s\n' "HIVEMIND_DOTFILES_REPO=$dotfiles"
  [ -n "$claude_bin" ] && printf '%s\n' "HIVEMIND_CLAUDE_BIN=$claude_bin"
  [ -n "$herdr_bin" ] && printf '%s\n' "HIVEMIND_HERDR_BIN=$herdr_bin"
  [ -n "$extra_path" ] && printf '%s\n' "HIVEMIND_PATH=$extra_path"
  true
} > "$cfg.new"
if [ -f "$cfg" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line_key "$line"
    if [ -z "$key" ]; then
      case "$line" in
        *[!\ \	]*)
          printf '%s\n' "$line" >> "$cfg.new"
          other_lines=$((other_lines + 1))
          ;;
      esac
      continue
    fi
    in_list "$key" "$OWNED_KEYS $TOOL_KEYS HIVEMIND_DOTFILES_REPO" && continue
    printf '%s\n' "$line" >> "$cfg.new"
    in_list "$key" "$carried" || carried="${carried:+$carried }$key"
  done < "$cfg"
fi
mv -f "$cfg.new" "$cfg"
echo "==> config: ~/.config/hivemind/config"

desks=""
case ",$MODULES," in
  *,desks,*) desks=1 ;;
esac
if [ -n "$desks" ] && [ -z "$herdr_bin" ]; then
  echo "==> note: herdr was not found - the desks module shows sessions, but prompt actions (answer, recap) will not work"
fi
if [ -n "$desks" ] && [ -z "$git_bin" ]; then
  echo "==> note: git was not found - the desks module will not show repository state"
fi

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
    <string>export PATH="${extra_path:+$extra_path:}/usr/local/bin:/opt/homebrew/bin:\$HOME/.local/bin:\$PATH"; set -a; . "\$HOME/.config/hivemind/config"; exec "$bin_dir/hivemind" agent</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>/tmp/hivemind-agent.log</string>
  <key>StandardErrorPath</key><string>/tmp/hivemind-agent.log</string>
</dict>
</plist>
PLIST
  if [ -n "$UPGRADE" ]; then
    service_note="launchd com.hivemind.agent (plist refreshed)"
    echo "==> service: launchd plist refreshed (the agent restarts itself)"
  else
    launchctl unload "$plist" 2>/dev/null || true
    launchctl load -w "$plist"
    service_note="launchd com.hivemind.agent"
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
Environment="PATH=${extra_path:+$extra_path:}/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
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
    service_note="systemd hivemind-agent (unit refreshed)"
    echo "==> service: systemd unit refreshed (the agent restarts itself)"
  else
    $SUDO systemctl restart hivemind-agent
    service_note="systemd hivemind-agent"
    echo "==> service: systemd hivemind-agent (logs: journalctl -u hivemind-agent)"
  fi
elif [ -n "$UPGRADE" ]; then
  service_note="none (the running agent restarts itself)"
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
    PATH="${extra_path:+$extra_path:}$PATH"
    set -a
    . "$HOME/.config/hivemind/config"
    nohup "$bin_dir/hivemind" agent > /tmp/hivemind-agent.log 2>&1 &
    echo $! > /tmp/hivemind-agent.pid
  )
  service_note="none (started with nohup; it will not survive a reboot)"
  echo "==> started with nohup (pid $(cat /tmp/hivemind-agent.pid); no service manager found)"
fi

# --- 4. Claude Code skill (best-effort) -------------------------------------
if "$bin_dir/hivemind" skill install >/dev/null 2>&1; then
  echo "==> claude skill: ~/.claude/skills/hivemind/"
fi

# --- 5. verify and summary --------------------------------------------------
summary() {
  version=$("$bin_dir/hivemind" version 2>/dev/null || true)
  version=${version#hivemind }
  echo
  echo "  binary      $bin_dir/hivemind${version:+ ($version)}"
  echo "  service     $service_note"
  echo "  claude      $claude_note"
  echo "  herdr       $herdr_note"
  echo "  git         $git_note"
  echo "  modules     ${MODULES:-none}"
  if [ -n "$carried" ] || [ "$other_lines" -gt 0 ]; then
    kept=${carried:-none}
    [ "$other_lines" -gt 0 ] && kept="$kept (+$other_lines other line(s))"
    echo "  kept        $kept"
  else
    echo "  kept        nothing to keep"
  fi
  echo "  registered  $1"
  echo
}

if [ -n "$UPGRADE" ]; then
  summary "not checked (the agent restarts itself now)"
  echo "==> ✓ refreshed — the agent restarts itself now"
  exit 0
fi
i=0
while [ $i -lt 15 ]; do
  sleep 1
  if curl -fsS -H "Authorization: Bearer $TOKEN" "$URL/api/agents" 2>/dev/null | grep -q "\"name\":\"$NAME\""; then
    summary "yes"
    echo "==> ✓ '$NAME' is registered — check the dashboard"
    exit 0
  fi
  i=$((i + 1))
done
summary "not visible yet"
echo "==> ! installed, but '$NAME' not visible yet — check the log noted above" >&2
exit 1
