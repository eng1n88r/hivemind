#!/bin/sh
# Publish the latest hivemind to a bare-binary server install, in place:
# pull → build all release binaries → install → restart the service → verify.
#
#   make upgrade          (or: deploy/upgrade-server.sh)
#
# Assumes the layout from deploy/hivemind-server.service: binary on PATH and a
# systemd unit hivemind-server. The unit's BIN_DIR (the dir the one-liner
# installer serves agent binaries from) is read back from the unit and
# refreshed, wherever it points.
# Override with env vars: HIVEMIND_BIN, HIVEMIND_UNIT, HIVEMIND_BIN_DIR, PORT.
set -eu

# Run as your normal user: git pulls with that user's credentials, and sudo is
# invoked only for the two steps that need it (install + service restart).
# Run as root, the pull fails when root has no credentials for the remote.
if [ "$(id -u)" = 0 ]; then
  echo "don't run this with sudo — it escalates only where needed" >&2
  exit 1
fi

# Building needs Go; find it even when the service shell has a minimal PATH.
if ! command -v go >/dev/null 2>&1; then
  for d in /usr/local/go/bin "$HOME/go/bin" /snap/bin; do
    if [ -x "$d/go" ]; then
      PATH="$PATH:$d"
      export PATH
      break
    fi
  done
fi
if ! command -v go >/dev/null 2>&1; then
  cat >&2 <<'MSG'
Go is not installed (or not on PATH). Install it once:

  curl -fsSL https://go.dev/dl/go1.26.12.linux-amd64.tar.gz | sudo tar -C /usr/local -xz
  # then add it to your shell's PATH (~/.zshrc for zsh, ~/.profile for bash):
  echo 'export PATH=$PATH:/usr/local/go/bin' >> ~/.zshrc

(apt's golang-go also works — modern Go auto-fetches the toolchain go.mod asks for.)
MSG
  exit 1
fi

REPO_DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
DEST=${HIVEMIND_BIN:-/usr/local/bin/hivemind}
UNIT=${HIVEMIND_UNIT:-hivemind-server}
PORT=${PORT:-7833}

cd "$REPO_DIR"
echo "==> $REPO_DIR"

git pull --ff-only
echo "==> at $(git rev-parse --short HEAD): $(git log -1 --format=%s)"

make release

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  arm64 | aarch64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac

SUDO=""
if [ ! -w "$DEST" ] && [ ! -w "$(dirname "$DEST")" ]; then
  SUDO=sudo
fi
$SUDO install -m 0755 "bin/hivemind-$os-$arch" "$DEST"
echo "==> installed $DEST"

# Publish the agent binaries to whatever BIN_DIR the unit actually serves from.
# It is often NOT this checkout's bin/ (e.g. /opt/hivemind/bin), and when it
# isn't, nothing else refreshes it: the server would keep upgrading while the
# install one-liner hands out stale agent binaries.
bin_dir=${HIVEMIND_BIN_DIR:-}
if [ -z "$bin_dir" ] && command -v systemctl >/dev/null 2>&1; then
  for src in \
    "$(systemctl show "$UNIT" -p Environment --value 2>/dev/null || true)" \
    "$(systemctl show "$UNIT" -p EnvironmentFiles --value 2>/dev/null | sed 's/ (ignore_errors=.*)//' | xargs -r cat 2>/dev/null || true)"
  do
    v=$(printf '%s\n' "$src" | tr ' ' '\n' | sed -n 's/^BIN_DIR=//p' | tail -1)
    [ -n "$v" ] && bin_dir=$v && break
  done
fi
bin_dir=${bin_dir:-$REPO_DIR/bin}
if [ "$bin_dir" != "$REPO_DIR/bin" ]; then
  BSUDO=""
  [ -w "$bin_dir" ] || BSUDO=sudo
  $BSUDO mkdir -p "$bin_dir"
  for f in bin/hivemind-*; do
    $BSUDO install -m 0755 "$f" "$bin_dir/$(basename "$f")"
  done
fi
echo "==> agent binaries published to $bin_dir"

if command -v systemctl >/dev/null 2>&1 && $SUDO systemctl cat "$UNIT" >/dev/null 2>&1; then
  $SUDO systemctl restart "$UNIT"
  echo "==> restarted $UNIT"
else
  echo "==> no systemd unit '$UNIT' found — restart the server yourself" >&2
fi

# Verify what actually came up: /api/health reports the running build.
i=0
while [ $i -lt 15 ]; do
  sleep 1
  if out=$(curl -fsS "http://127.0.0.1:$PORT/api/health" 2>/dev/null); then
    echo "==> serving: $out"
    echo "==> done — agents keep their Bearer sessions; browser tabs need a fresh login"
    exit 0
  fi
  i=$((i + 1))
done
echo "==> server did not come back on :$PORT — check: journalctl -u $UNIT -n 50" >&2
exit 1
