#!/usr/bin/env bash
#
# godsend-deploy.sh - build and deploy GODsend 360 with the web console
#                     and local patches, natively on Linux (no Docker).
#
# Clones upstream GODsend 360 and the web console, applies the local patch
# set, builds the React UI, runs the integration, compiles a single static
# Go binary, and installs it as a systemd service. Verifies the result and
# rolls back automatically if the new binary does not come up.
#
# Requires: git, curl, node >= 20, npm, go >= 1.21. Deployment needs root.
#
set -euo pipefail

UPSTREAM_REPO=${UPSTREAM_REPO:-https://github.com/ghostyshell/GODSend-360.git}
CONSOLE_REPO=${CONSOLE_REPO:-https://github.com/alanmatiasdev/godsend-web-console.git}

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
WORK=""
PREFIX=/opt/godsend
HOME_DIR=""
PORT=8080
GOD_PATH=""
SVC_USER=godsend
SOLVER_URL=""
INSTALL_SOLVER=0
BUILD_ONLY=0
SKIP_TESTS=0
FORCE_RESTART=0
UPSTREAM_REF=""
UPSTREAM_PATCH="$HERE/godsend-upstream.patch"
CONSOLE_PATCH="$HERE/webui-console.patch"
TORRENT_TEMP=""

say()  { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
info() { printf '    %s\n' "$*"; }
die()  { printf '\n\033[1;31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }

usage() {
  cat <<USAGE
godsend-deploy.sh - build and deploy GODsend 360 + web console natively

Usage: sudo ./godsend-deploy.sh [options]

Build:
  --work DIR            Build workspace (default: a temp dir, removed after)
  --upstream-ref REF    Upstream git ref to build (default: default branch)
  --upstream-patch F    Patch for GODSend-360   (default: alongside this script)
  --console-patch F     Patch for the web console (default: alongside this script)
  --skip-tests          Do not run 'go test'
  --build-only          Build and report the binary path; install nothing
  --force-restart       Restart even if a download or FTP job is in flight
                        (that work is abandoned and does not resume)

Install:
  --prefix DIR          Install directory         (default: $PREFIX)
  --home DIR            GODSEND_HOME, the data dir (default: PREFIX/data)
  --torrent-temp DIR    GODSEND_TORRENT_TEMP. Set this to local disk when
                        GODSEND_HOME is a network share; BitTorrent writes
                        poorly over SMB/NFS.
  --port N              Listen port              (default: $PORT)
  --god-path PATH       GODSEND_CUSTOM_GOD_PATH. Use
                        'Content/0000000000000000' to install GOD titles into
                        the Xbox Content tree so the retail dashboard lists
                        them. Forward slashes; a backslash will not survive.
  --user NAME           Service account          (default: $SVC_USER)

Cloudflare solver (only the dlxbgame source needs it):
  --solver URL          Seed the solver URL, e.g. http://127.0.0.1:8191/v1
                        Stored in webui-settings.json and editable later under
                        Configuration in the web UI.
  --install-solver      Also install FlareSolverr natively as a systemd
                        service bound to 127.0.0.1:8191, and point at it.

  -h, --help            This text

Examples:
  # Build only, no install
  ./godsend-deploy.sh --build-only

  # Full install, data on a NAS mount, GOD titles into the Content tree
  sudo ./godsend-deploy.sh --home /mnt/storage \\
       --torrent-temp /opt/godsend/torrent-dl \\
       --god-path Content/0000000000000000

  # Same, plus a local Cloudflare solver
  sudo ./godsend-deploy.sh --home /mnt/storage --install-solver
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --work)            WORK=${2:?}; shift 2 ;;
    --prefix)          PREFIX=${2:?}; shift 2 ;;
    --home)            HOME_DIR=${2:?}; shift 2 ;;
    --torrent-temp)    TORRENT_TEMP=${2:?}; shift 2 ;;
    --port)            PORT=${2:?}; shift 2 ;;
    --god-path)        GOD_PATH=${2:?}; shift 2 ;;
    --user)            SVC_USER=${2:?}; shift 2 ;;
    --solver)          SOLVER_URL=${2:?}; shift 2 ;;
    --install-solver)  INSTALL_SOLVER=1; shift ;;
    --build-only)      BUILD_ONLY=1; shift ;;
    --force-restart)   FORCE_RESTART=1; shift ;;
    --skip-tests)      SKIP_TESTS=1; shift ;;
    --upstream-ref)    UPSTREAM_REF=${2:?}; shift 2 ;;
    --upstream-patch)  UPSTREAM_PATCH=${2:?}; shift 2 ;;
    --console-patch)   CONSOLE_PATCH=${2:?}; shift 2 ;;
    -h|--help)         usage; exit 0 ;;
    *)                 die "unknown option: $1 (try --help)" ;;
  esac
done

[ -n "$HOME_DIR" ] || HOME_DIR="$PREFIX/data"

# ---------------------------------------------------------------- prerequisites
say "Checking prerequisites"
for tool in git curl node npm go; do
  command -v "$tool" >/dev/null || die "$tool is required but not installed"
done

node_major=$(node -v | sed 's/^v\([0-9]*\).*/\1/')
[ "$node_major" -ge 20 ] || die "node 20 or newer is required (found $(node -v))"

go_ver=$(go env GOVERSION | sed 's/^go//')
go_major=${go_ver%%.*}; go_rest=${go_ver#*.}; go_minor=${go_rest%%.*}
if [ "$go_major" -lt 1 ] || { [ "$go_major" -eq 1 ] && [ "$go_minor" -lt 21 ]; }; then
  die "go 1.21 or newer is required (found $go_ver)"
fi
info "node $(node -v), go $go_ver, $(git --version)"

for p in "$UPSTREAM_PATCH" "$CONSOLE_PATCH"; do
  [ -f "$p" ] || die "patch not found: $p (pass --upstream-patch / --console-patch)"
done
info "upstream patch: $UPSTREAM_PATCH"
info "console patch : $CONSOLE_PATCH"

if [ "$BUILD_ONLY" -eq 0 ] && [ "$(id -u)" -ne 0 ]; then
  die "installing needs root; re-run with sudo, or use --build-only"
fi

CLEAN_WORK=0
if [ -z "$WORK" ]; then
  WORK=$(mktemp -d /tmp/godsend-build-XXXXXX); CLEAN_WORK=1
fi
mkdir -p "$WORK"
info "workspace: $WORK"

# -------------------------------------------------------------------- fetch src
say "Fetching sources"
if [ -d "$WORK/upstream/.git" ]; then
  git -C "$WORK/upstream" fetch --quiet --all
else
  git clone --quiet "$UPSTREAM_REPO" "$WORK/upstream"
fi
if [ -d "$WORK/console/.git" ]; then
  git -C "$WORK/console" fetch --quiet --all
else
  git clone --quiet "$CONSOLE_REPO" "$WORK/console"
fi

git -C "$WORK/upstream" reset --quiet --hard
git -C "$WORK/upstream" clean --quiet -fd
if [ -n "$UPSTREAM_REF" ]; then
  git -C "$WORK/upstream" -c advice.detachedHead=false checkout --quiet "$UPSTREAM_REF"
fi
git -C "$WORK/console" reset --quiet --hard
git -C "$WORK/console" clean --quiet -fd

info "upstream: $(git -C "$WORK/upstream" rev-parse --short HEAD) \
$(grep -m1 '"version"' "$WORK/upstream/package.json" | tr -d ' ",' | cut -d: -f2)"
info "console : $(git -C "$WORK/console" rev-parse --short HEAD)"

# ------------------------------------------------------------------ apply patch
say "Applying patches"
git -C "$WORK/upstream" apply --verbose "$UPSTREAM_PATCH" 2>&1 | sed 's/^/    /' \
  || die "upstream patch did not apply. Upstream may have moved; rebase the patch."
git -C "$WORK/console" apply --verbose "$CONSOLE_PATCH" 2>&1 | sed 's/^/    /' \
  || die "console patch did not apply. The web console may have moved; rebase the patch."

# ------------------------------------------------------------------- build ui
say "Building the web UI"
( cd "$WORK/console" && npm ci --silent && npm run build )
( cd "$WORK/console" && npm run integrate -- "$WORK/upstream" )

# ------------------------------------------------------------------ build go
if [ "$SKIP_TESTS" -eq 0 ]; then
  say "Running tests"
  # The whole tree, not just the packages this fork touches. A patch that
  # compiles can still break a package it never edited: a nil-guard bug here
  # once reached a running server because only the changed package was tested.
  ( cd "$WORK/upstream/src/server" && go vet ./... && go test ./... ) \
    || die "tests failed; refusing to build"
fi

say "Compiling the server"
( cd "$WORK/upstream/src/server" && CGO_ENABLED=0 go build -trimpath -o "$WORK/godsend" . )
BIN_SHA=$(sha256sum "$WORK/godsend" | cut -d' ' -f1)
info "binary: $WORK/godsend"
info "size  : $(stat -c %s "$WORK/godsend") bytes"
info "sha256: $BIN_SHA"

if [ "$BUILD_ONLY" -eq 1 ]; then
  say "Build complete (no install requested)"
  info "binary left at: $WORK/godsend"
  CLEAN_WORK=0
  exit 0
fi

# ------------------------------------------------------------- runtime deps
say "Installing runtime dependencies"
if command -v apt-get >/dev/null; then
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq aria2 p7zip-full ca-certificates curl
  info "aria2 (BitTorrent) and p7zip-full (.7z import) installed"
else
  info "non-apt system; ensure 'aria2c' and '7z' are on PATH yourself"
fi

# ------------------------------------------------------------- service account
say "Preparing the service account and directories"
if ! id "$SVC_USER" >/dev/null 2>&1; then
  useradd --system --create-home --home-dir "$PREFIX" --shell /usr/sbin/nologin "$SVC_USER"
  info "created user $SVC_USER"
else
  info "user $SVC_USER already exists"
fi
SVC_UID=$(id -u "$SVC_USER")
mkdir -p "$PREFIX" "$HOME_DIR"
[ -n "$TORRENT_TEMP" ] && mkdir -p "$TORRENT_TEMP"
chown "$SVC_USER:$SVC_USER" "$PREFIX"
# Do not chown -R a network mount: ownership there is set by mount options.
if [ "$(stat -f -c %T "$HOME_DIR" 2>/dev/null || echo unknown)" = "smb2" ]; then
  info "$HOME_DIR looks like an SMB mount; leaving ownership to the mount options"
  info "it must be writable by uid $SVC_UID (use uid=/gid= in the mount, allowing for"
  info "any userns offset if this runs in an unprivileged container)"
else
  chown "$SVC_USER:$SVC_USER" "$HOME_DIR"
fi
[ -n "$TORRENT_TEMP" ] && chown -R "$SVC_USER:$SVC_USER" "$TORRENT_TEMP"

# ------------------------------------------------------------ install flaresolverr
if [ "$INSTALL_SOLVER" -eq 1 ]; then
  say "Installing FlareSolverr (native, loopback only)"
  if command -v apt-get >/dev/null; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq xvfb chromium python3 tar
  fi
  id flaresolverr >/dev/null 2>&1 || \
    useradd --system --create-home --home-dir /opt/flaresolverr --shell /usr/sbin/nologin flaresolverr
  mkdir -p /opt/flaresolverr
  ( cd /opt/flaresolverr
    curl -fL -o fs.tar.gz \
      https://github.com/FlareSolverr/FlareSolverr/releases/latest/download/flaresolverr_linux_x64.tar.gz
    tar xzf fs.tar.gz && rm -f fs.tar.gz )
  chown -R flaresolverr:flaresolverr /opt/flaresolverr
  FS_BIN=$(find /opt/flaresolverr -maxdepth 2 -type f -name flaresolverr -perm -u+x | head -n1)
  [ -n "$FS_BIN" ] || die "flaresolverr binary not found after extraction"
  cat > /etc/systemd/system/flaresolverr.service <<UNIT
[Unit]
Description=FlareSolverr (Cloudflare challenge solver)
After=network-online.target
Wants=network-online.target

[Service]
User=flaresolverr
WorkingDirectory=$(dirname "$FS_BIN")
Environment=HOST=127.0.0.1
Environment=PORT=8191
Environment=LOG_LEVEL=info
ExecStart=$FS_BIN
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable --now flaresolverr
  info "bound to 127.0.0.1:8191 - it has no authentication, so keep it on loopback"
  [ -n "$SOLVER_URL" ] || SOLVER_URL="http://127.0.0.1:8191/v1"
fi

# ----------------------------------------------------------------- env + unit
say "Writing configuration"
ENV_FILE=/etc/godsend.env
{
  echo "GODSEND_HOME=$HOME_DIR"
  echo "GODSEND_PORT=$PORT"
  [ -n "$TORRENT_TEMP" ] && echo "GODSEND_TORRENT_TEMP=$TORRENT_TEMP"
  [ -n "$GOD_PATH" ]     && echo "GODSEND_CUSTOM_GOD_PATH=$GOD_PATH"
  echo "# Optional, add as needed:"
  echo "#   GODSEND_FTP_USER / GODSEND_FTP_PASS   Xbox FTP login (default xboxftp)"
  echo "#   GODSEND_IA_COOKIE                     Internet Archive session"
  echo "#   GODSEND_DEBRID_PROVIDER + key         realdebrid | torbox"
  echo "# The Cloudflare solver URL is NOT set here on purpose: setting it as an"
  echo "# environment variable overrides the web UI field under Configuration."
} > "$ENV_FILE"
chmod 600 "$ENV_FILE"
info "wrote $ENV_FILE"

cat > /etc/systemd/system/godsend.service <<UNIT
[Unit]
Description=GODsend 360 backend (web console)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$SVC_USER
WorkingDirectory=$PREFIX
EnvironmentFile=$ENV_FILE
ExecStart=$PREFIX/godsend
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
info "wrote /etc/systemd/system/godsend.service"

# ------------------------------------------------------------ in-flight check
# Restarting the service kills any running download: aria2c is a child process
# and the job queue is in memory, so a torrent at 98% is simply lost. Refuse to
# restart over live work unless the operator insists.
say "Checking for work in flight"
INFLIGHT=$(curl -s -m 8 "http://127.0.0.1:$PORT/queue" 2>/dev/null || true)
FTPJOBS=$(curl -s -m 8 "http://127.0.0.1:$PORT/ftp/jobs" 2>/dev/null || true)
BUSY=0
case "$INFLIGHT" in ''|null|'[]') ;; *) BUSY=1 ;; esac
case "$FTPJOBS" in *'"jobs":[]'*|'') ;; *) BUSY=1 ;; esac
if [ "$BUSY" -eq 1 ]; then
  info "queue:    $INFLIGHT"
  info "ftp jobs: $FTPJOBS"
  if [ "$FORCE_RESTART" -eq 1 ]; then
    info "--force-restart given; continuing and abandoning the above"
  else
    die "a job is in flight. Let it finish, or re-run with --force-restart to
    abandon it. A download interrupted this way restarts from zero: the
    partial data survives in GODSEND_TORRENT_TEMP but the queue entry does
    not, so GODsend will not resume it."
  fi
else
  info "nothing in flight"
fi

# --------------------------------------------------------------- install binary
say "Installing the binary"
STAMP=$(date +%Y%m%d-%H%M%S)
ROLLBACK=""
if [ -e "$PREFIX/godsend" ]; then
  ROLLBACK="$PREFIX/godsend.$STAMP.bak"
  cp -a "$PREFIX/godsend" "$ROLLBACK"
  info "previous binary saved as $ROLLBACK"
fi
systemctl stop godsend 2>/dev/null || true
install -o "$SVC_USER" -g "$SVC_USER" -m 755 "$WORK/godsend" "$PREFIX/godsend"
systemctl daemon-reload
systemctl enable --quiet godsend
systemctl start godsend

# ----------------------------------------------------------------- verify
say "Verifying"
info "this binary can take up to a minute to start listening"
UI=000
for _ in $(seq 1 45); do
  UI=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/ui/" || true)
  [ "$UI" = "200" ] && break
  sleep 2
done
ACTIVE=$(systemctl is-active godsend || true)
CFG=$(curl -s -m 10 "http://127.0.0.1:$PORT/config" || true)
info "service: $ACTIVE"
info "/ui/   : $UI"
info "/config: $CFG"

if [ "$ACTIVE" != "active" ] || [ "$UI" != "200" ]; then
  say "Verification FAILED"
  journalctl -u godsend -n 30 --no-pager || true
  if [ -n "$ROLLBACK" ]; then
    info "rolling back to the previous binary"
    systemctl stop godsend || true
    cp -a "$ROLLBACK" "$PREFIX/godsend"
    systemctl start godsend
    info "rolled back; service=$(systemctl is-active godsend || true)"
  else
    info "no previous binary to roll back to; the service is left stopped"
    systemctl stop godsend || true
  fi
  die "deployment failed and was reverted"
fi

if [ -n "$GOD_PATH" ]; then
  case "$CFG" in
    *"$GOD_PATH"*) info "custom GOD path is live" ;;
    *) info "WARNING: custom GOD path is not reflected in /config - check $ENV_FILE" ;;
  esac
fi

# -------------------------------------------------------------- seed settings
if [ -n "$SOLVER_URL" ]; then
  say "Seeding the Cloudflare solver URL"
  RESP=$(curl -s -m 10 -X POST "http://127.0.0.1:$PORT/webui/settings" \
    -H 'Content-Type: application/json' \
    --data "{\"cf_solver_url\":\"$SOLVER_URL\"}" || true)
  case "$RESP" in
    *"$SOLVER_URL"*) info "solver set to $SOLVER_URL" ;;
    *) info "WARNING: could not set the solver URL: $RESP" ;;
  esac
  REACH=$(curl -s -o /dev/null -w '%{http_code}' -m 10 "${SOLVER_URL%/v1}/" || true)
  info "solver reachable: HTTP $REACH"
fi

say "Done"
cat <<DONE
    Web UI    http://$(hostname -I 2>/dev/null | awk '{print $1}'):$PORT/ui/
    Data dir  $HOME_DIR
    Binary    $PREFIX/godsend
    sha256    $BIN_SHA
    Logs      journalctl -u godsend -f

    Next, in the web UI under Configuration:
      1. Enter the Xbox IP address and save.
      2. Set the Aurora root if it is not the default /Hdd1/Aurora. Everything
         else that needs it, including the script install destination, follows
         from that one value.

    On the Xbox, enable FTP: Aurora > Settings > Network > Enable FTP.
DONE

if [ "$CLEAN_WORK" -eq 1 ]; then rm -rf "$WORK"; fi
