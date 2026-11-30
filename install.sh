#!/usr/bin/env bash
# Installs ownpanel (ownpaneld and Caddy as systemd services) on Debian 12+ or
# Ubuntu 22.04+ (amd64, arm64), and the isolated build environment and app service for sites
# (rootless Podman, Debian 12+ and Ubuntu 24.04+; see setup_builds and setup_apps). Run it again
# to upgrade in place.
#
#   curl -fsSL https://raw.githubusercontent.com/danielgtmn/ownpanel/main/install.sh | sudo bash
#   curl -fsSL https://raw.githubusercontent.com/danielgtmn/ownpanel/main/install.sh \
#     | sudo bash -s -- --panel-domain panel.example.com --server-ip 203.0.113.5
#
# The script is self-contained, so it can be served from any address; releases
# always come from GitHub and are checked against the release's checksums.txt.
# See --help for all options. Everything runs from main() on the last line, so
# a download that breaks off never runs half a script.
#
# update.sh (next to this file, and installed to /usr/local/lib/ownpanel)
# loads this file with OWNPANEL_SOURCE_ONLY=1 to reuse the release lookup,
# download and checks, and runs the installer of the new release to install
# it: the file layout is only known here.
set -euo pipefail

REPO=${OWNPANEL_REPO:-danielgtmn/ownpanel}
# Releases are looked up and downloaded through GitHub's API (tests point
# this at a local fake).
API=${OWNPANEL_API_URL:-https://api.github.com}
# Every request to GitHub gives up on a connection that does not open, or
# that stalls (less than 1 KB/s for 30 seconds), instead of hanging until the
# total limit. A download that cannot finish must fail long before the
# updater's 30 minutes (ownpanel-update.service) are up.
CURL_LIMITS=(--connect-timeout 15 --speed-limit 1024 --speed-time 30)
# How often and how long to wait for a nightly that is being replaced.
NIGHTLY_LOOKUPS=6
NIGHTLY_WAIT=20

BIN=/usr/local/bin
LIB=/usr/local/lib/ownpanel
UNITS=/etc/systemd/system
ETC=/etc/ownpanel
DATA=/var/lib/ownpanel
ENV_FILE=$ETC/ownpaneld.env
RELEASE_FILE=$ETC/release
SETUP_CODE=$DATA/setup-code
# $DATA belongs to the panel's user, so root never creates, changes or reads
# anything by path in it during an install or update: a name there may be a
# link the panel put in place. What root manages lives in directories whose
# parents root owns.
# The updater's directory (root, 0755): its private state, the backups made
# before each update, and the requests from the panel (see ownpanel-update).
UPDATE_ROOT=/var/lib/ownpanel-update
UPDATE_DIR=$UPDATE_ROOT/requests
BACKUP_DIR=$UPDATE_ROOT/backups
# Caddy's own directory (caddy, 0700): certificates in storage, its home with
# the last config in home.
CADDY_DATA=/var/lib/ownpanel-caddy
# Left over from versions with e-mail (it moved to OwnMail): the mail
# service's unit, its stored mail, and the user ownpanel-mail and group
# ownpanel-mail-web it ran with. An upgrade stops and removes the unit
# (retire_mail) but keeps the mail and the user and group; only
# --uninstall --purge deletes them.
MAIL_UNIT=ownpanel-mail.service
MAIL_DATA=/var/lib/ownpanel-mail
MAIL_WEB_GROUP=ownpanel-mail-web
OWNMAIL_URL=https://github.com/danielgtmn/ownmail
# Backups to a target (ownpaneld backup-target): root reads the parts as
# their owners and pipes them into a child running as this user, which
# encrypts and uploads them, so root never talks to the network. A restore
# (ownpaneld restore) downloads and decrypts as this user too. Its home
# belongs to root (0755), so root never works in a directory this user
# controls; in it, only cache (0700) is the user's (backup-target -cache):
# which files were unchanged, and the id that lets it take over its own
# stale lock.
BACKUP_USER=ownpanel-backup
BACKUP_HOME=/var/lib/ownpanel-backup
BUILD_WORKER_ARG="-build-worker unix:///run/ownpanel-build/worker.sock"
APP_SERVICE_ARG="-app-service unix:///run/ownpanel-apps/apps.sock"
DEFAULT_ARGS="-tls acme -caddy-admin unix:///run/ownpanel/caddy-admin.sock $BUILD_WORKER_ARG $APP_SERVICE_ARG"
# Builds (see setup_builds). The build user's directory (root, 0755) holds
# its home and the build disk; the settings and install.sh's record of what
# it set up are in $ETC.
BUILD_USER=ownpanel-build
BUILD_BASE=/var/lib/ownpanel-build
BUILD_HOME=$BUILD_BASE/home
BUILD_ENV=$ETC/build.env
BUILD_STATE=$ETC/builds
BUILD_UNITS=(ownpanel-build-setup.service ownpanel-build.service ownpanel-build-resolvers.service ownpanel-build-resolvers.path)
# Those of them that are enabled (the other is started by the path unit).
BUILD_ENABLE=(ownpanel-build-setup.service ownpanel-build.service ownpanel-build-resolvers.path)
NFT_DROPIN_DIR=$UNITS/nftables.service.d
NFT_DROPIN=$NFT_DROPIN_DIR/ownpanel-build.conf
BUILD_PACKAGES=(podman uidmap slirp4netns nftables quota e2fsprogs util-linux)
# Apps (see setup_apps), laid out like builds; they need the same packages.
APPS_USER=ownpanel-apps
APPS_BASE=/var/lib/ownpanel-apps
APPS_HOME=$APPS_BASE/home
APPS_ENV=$ETC/apps.env
APPS_STATE=$ETC/apps
APPS_UNITS=(ownpanel-apps-setup.service ownpanel-apps-runtime.service ownpanel-apps.service ownpanel-apps-resolvers.service ownpanel-apps-resolvers.path
  ownpanel-apps-data.service ownpanel-apps-data.path ownpanel-apps-public.service ownpanel-apps-public.path)
APPS_ENABLE=(ownpanel-apps-setup.service ownpanel-apps-runtime.service ownpanel-apps.service ownpanel-apps-resolvers.path ownpanel-apps-data.path ownpanel-apps-public.path)
# The public ports databases may be exposed on, unless --db-public-ports or
# --no-db-public says otherwise (the same as apps.DefaultPublicPorts).
DB_PUBLIC_PORTS_DEFAULT=15432-15531
NFT_APPS_DROPIN=$NFT_DROPIN_DIR/ownpanel-apps.conf
# Every app gets 65536 ids of its own; the most apps the service allows.
APPS_MAX_LIMIT=200
SERVICES=(ownpanel-caddy ownpaneld)
UPDATE_UNITS=(ownpanel-update.service ownpanel-update.path ownpanel-update.timer)
# Scheduled backups set in the panel (see ownpaneld backup-worker): like
# updates, the panel leaves its settings and "back up now" in requests
# (root:ownpanel 1770); the root worker keeps its own state next to it.
BACKUP_WORKER=/var/lib/ownpanel-backup-worker
BACKUP_REQUESTS=$BACKUP_WORKER/requests
BACKUP_UNITS=(ownpanel-backup.service ownpanel-backup.path ownpanel-backup.timer)
# Files of a release, relative to its directory.
# deploy/ownpanel-mail.service is only a placeholder now (see that file):
# the updaters of versions with e-mail refuse a release without it.
RELEASE_FILES=(ownpaneld caddy VERSION install.sh update.sh
  deploy/ownpaneld.service deploy/ownpanel-caddy.service deploy/ownpanel-mail.service deploy/caddy-bootstrap.json
  deploy/ownpanel-update deploy/ownpanel-update.service deploy/ownpanel-update.path deploy/ownpanel-update.timer
  deploy/ownpanel-backup.service deploy/ownpanel-backup.path deploy/ownpanel-backup.timer
  deploy/ownpanel-build-setup deploy/ownpanel-build-setup.service deploy/ownpanel-build.service
  deploy/ownpanel-build-resolvers.service deploy/ownpanel-build-resolvers.path deploy/nftables-ownpanel-build.conf
  deploy/ownpanel-apps-setup deploy/ownpanel-apps-setup.service deploy/ownpanel-apps-runtime.service deploy/ownpanel-apps.service
  deploy/ownpanel-apps-resolvers.service deploy/ownpanel-apps-resolvers.path deploy/nftables-ownpanel-apps.conf
  deploy/ownpanel-apps-data.service deploy/ownpanel-apps-data.path
  deploy/ownpanel-apps-public.service deploy/ownpanel-apps-public.path)

usage() {
  cat <<'EOF'
Install, upgrade or remove ownpanel.

  install.sh [options]

Options:
  --channel stable|nightly  release channel: stable (default) follows tagged releases,
                            nightly the automatic build of main. Upgrades keep the channel.
  --version vX.Y.Z          install exactly this release (wins over --channel)
  --panel-domain HOST       serve the panel on https://HOST (point HOST at this server)
  --server-ip ADDR          public IPv4/IPv6 address domains should point at; repeatable
  --acme-email ADDR         contact address for the certificate authority
                            These three are optional: without them, set them in the
                            panel's first-run setup in the browser.
  --from-dir DIR            install from an unpacked release directory instead of downloading
  --no-builds               do not set up building sites on this server (kept on upgrades)
  --builds                  set it up again after --no-builds
  --build-disk SIZE         space reserved for builds, e.g. 20G (default: 15% of the disk,
                            8G to 32G)
  --no-apps                 do not set up running apps on this server (kept on upgrades)
  --apps                    set it up again after --no-apps
  --apps-disk SIZE          space reserved for apps, e.g. 20G (default: 10% of the disk,
                            6G to 64G); it can grow later, not shrink
  --db-public-ports A-B     ports databases may be exposed on, on every address of this
                            server (default 15432-15531; kept on upgrades). Open them in
                            a firewall in front of the server too.
  --no-db-public            databases cannot be exposed on this server (kept on upgrades)
  -y, --yes                 do not ask for confirmation (only --purge asks)
  --uninstall               stop and remove services and binaries; keeps data and settings
  --purge                   with --uninstall: also delete /var/lib/ownpanel, /etc/ownpanel,
                            the users ownpanel, ownpanel-build, ownpanel-backup,
                            ownpanel-apps and caddy, and what older versions with e-mail
                            left behind: /var/lib/ownpanel-mail (the stored mail), the
                            user ownpanel-mail and the group ownpanel-mail-web
  -h, --help                show this help

Options given on an upgrade replace the stored ones; everything else in
/etc/ownpanel/ownpaneld.env is kept.
EOF
}

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
warn() { printf 'Warning: %s\n' "$*" >&2; }
die() { printf 'Error: %s\n' "$*" >&2; exit 1; }

# Options.
opt_channel=""
opt_version=""
opt_panel_domain=""
opt_server_ips=()
opt_acme_email=""
opt_from_dir=""
opt_yes=0
opt_uninstall=0
opt_purge=0
opt_builds=""
opt_build_disk=""
opt_apps=""
opt_apps_disk=""
opt_db_public=""

parse_args() {
  while [ $# -gt 0 ]; do
    case $1 in
      --channel) need_value "$@"; opt_channel=$2; shift ;;
      --version) need_value "$@"; opt_version=$2; shift ;;
      --panel-domain) need_value "$@"; opt_panel_domain=$2; shift ;;
      --server-ip) need_value "$@"; opt_server_ips+=("$2"); shift ;;
      --acme-email) need_value "$@"; opt_acme_email=$2; shift ;;
      --from-dir) need_value "$@"; opt_from_dir=$2; shift ;;
      --build-disk) need_value "$@"; opt_build_disk=$2; shift ;;
      --no-builds) opt_builds=off ;;
      --builds) opt_builds=on ;;
      --apps-disk) need_value "$@"; opt_apps_disk=$2; shift ;;
      --no-apps) opt_apps=off ;;
      --apps) opt_apps=on ;;
      --db-public-ports) need_value "$@"; opt_db_public=$2; shift ;;
      --no-db-public) opt_db_public=off ;;
      --channel=* | --version=* | --panel-domain=* | --server-ip=* | --acme-email=* | --from-dir=* | --build-disk=* | --apps-disk=* | --db-public-ports=*)
        set -- "${1%%=*}" "${1#*=}" "${@:2}"
        continue ;;
      -y | --yes) opt_yes=1 ;;
      --uninstall) opt_uninstall=1 ;;
      --purge) opt_purge=1 ;;
      -h | --help) usage; exit 0 ;;
      *) die "unknown option '$1' (see --help)" ;;
    esac
    shift
  done

  case $opt_channel in
    "" | stable | nightly) ;;
    *) die "--channel must be stable or nightly" ;;
  esac
  if [ -n "$opt_version" ]; then
    [[ $opt_version =~ ^[0-9] ]] && opt_version=v$opt_version
    [[ $opt_version =~ ^[A-Za-z0-9._-]+$ ]] || die "--version '$opt_version' is not a release name"
  fi
  if [ -n "$opt_panel_domain" ]; then
    opt_panel_domain=$(printf '%s' "$opt_panel_domain" | tr '[:upper:]' '[:lower:]')
    opt_panel_domain=${opt_panel_domain%.}
    valid_domain "$opt_panel_domain" || die "--panel-domain '$opt_panel_domain' is not a domain name"
  fi
  if [ -n "$opt_acme_email" ] && ! [[ $opt_acme_email =~ ^[^[:space:]@]+@[^[:space:]@]+\.[^[:space:]@]+$ ]]; then
    die "--acme-email '$opt_acme_email' is not an e-mail address"
  fi
  [ "$opt_purge" = 0 ] || [ "$opt_uninstall" = 1 ] || die "--purge only works together with --uninstall"
  if [ -n "$opt_build_disk" ]; then
    [[ $opt_build_disk =~ ^[0-9]{1,5}[GT]$ ]] || die "--build-disk '$opt_build_disk' is not a size like 20G"
  fi
  if [ -n "$opt_apps_disk" ]; then
    [[ $opt_apps_disk =~ ^[0-9]{1,5}[GT]$ ]] || die "--apps-disk '$opt_apps_disk' is not a size like 20G"
  fi
  if [ -n "$opt_db_public" ] && [ "$opt_db_public" != off ]; then
    valid_public_ports "$opt_db_public" || die "--db-public-ports '$opt_db_public' must be a range like 15432-15531 within 1024-65535 that does not overlap 20000-20999 (the ports of apps)"
  fi
  return 0
}

need_value() { [ $# -ge 2 ] && [ -n "$2" ] || die "$1 needs a value"; }

# valid_public_ports <a-b>: a range of ports within 1024-65535, not
# overlapping the apps' own ports (20000-20999).
valid_public_ports() {
  [[ $1 =~ ^([0-9]{4,5})-([0-9]{4,5})$ ]] || return 1
  local a=${BASH_REMATCH[1]} b=${BASH_REMATCH[2]}
  [ "$a" -ge 1024 ] && [ "$b" -le 65535 ] && [ "$a" -le "$b" ] && { [ "$b" -lt 20000 ] || [ "$a" -gt 20999 ]; }
}

valid_domain() {
  [[ $1 =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] && [ ${#1} -le 253 ]
}

# Questions go to the terminal, not to stdin: with "curl | bash" stdin is the
# script itself. Only --purge asks.
# Questions are only asked when the script reads from a terminal. When it is
# piped in (curl … | sudo bash) its input is the script itself, and reading
# /dev/tty instead hangs under sudo implementations that put the command on
# a new pseudo-terminal without passing keystrokes on (sudo-rs, use_pty).
interactive() { [ -t 0 ] && [ -t 1 ]; }

ask() { # ask <prompt> -> answer on stdout
  local answer=""
  printf '%s' "$1" >&2
  read -r answer || true
  printf '%s' "$answer"
}

confirm() { # confirm <question> <default y|n>
  local answer
  answer=$(ask "$1 [$([ "$2" = y ] && echo Y/n || echo y/N)] ")
  answer=${answer:-$2}
  [[ $answer =~ ^[Yy] ]]
}

# ---------------------------------------------------------------------------
# Flags in OWNPANELD_ARGS. Values never contain spaces (systemd splits the
# variable on whitespace), so the flags are handled as a list of words.

flag_values() { # flag_values <args> <name>: every value of -name, one per line
  local -a words
  local i
  read -ra words <<<"$1"
  for ((i = 0; i < ${#words[@]}; i++)); do
    case ${words[i]} in
      "-$2" | "--$2") [ $((i + 1)) -lt ${#words[@]} ] && printf '%s\n' "${words[i + 1]}"; i=$((i + 1)) ;;
      "-$2="* | "--$2="*) printf '%s\n' "${words[i]#*=}" ;;
    esac
  done
}

without_flag() { # without_flag <args> <name>: args without any -name
  local -a words out=()
  local i
  read -ra words <<<"$1"
  for ((i = 0; i < ${#words[@]}; i++)); do
    case ${words[i]} in
      "-$2" | "--$2") i=$((i + 1)) ;;
      "-$2="* | "--$2="*) ;;
      *) out+=("${words[i]}") ;;
    esac
  done
  printf '%s' "${out[*]}"
}

# ---------------------------------------------------------------------------

check_system() {
  [ -d /run/systemd/system ] || die "ownpanel needs systemd, and this system was not started with it"
  [ -r /etc/os-release ] || die "cannot tell which Linux this is (/etc/os-release is missing)"
  local id version major
  # shellcheck disable=SC1091
  id=$(. /etc/os-release && echo "${ID:-}")
  # shellcheck disable=SC1091
  version=$(. /etc/os-release && echo "${VERSION_ID:-}")
  major=${version%%.*}
  case $id in
    debian) [[ $major =~ ^[0-9]+$ ]] && [ "$major" -ge 12 ] || die "Debian $version is not supported; ownpanel needs Debian 12 or newer" ;;
    ubuntu) [[ $major =~ ^[0-9]+$ ]] && [ "$major" -ge 22 ] || die "Ubuntu $version is not supported; ownpanel needs Ubuntu 22.04 or newer" ;;
    *) die "$id $version is not supported; ownpanel installs on Debian 12+ and Ubuntu 22.04+" ;;
  esac
  os_name="$id $version"

  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "processor type $(uname -m) is not supported; ownpanel runs on amd64 and arm64" ;;
  esac

  local cmd
  for cmd in tar sha256sum install useradd usermod groupadd getent systemctl setpriv; do
    command -v "$cmd" >/dev/null || die "the command '$cmd' is missing"
  done
  if [ -z "$opt_from_dir" ]; then
    command -v curl >/dev/null || die "curl is needed to download ownpanel: apt-get install -y curl"
  fi
}

# Reads what is installed now.
read_installed() {
  installed=0
  [ -f "$UNITS/ownpaneld.service" ] && installed=1
  old_channel=""
  old_version=""
  if [ -f "$RELEASE_FILE" ]; then
    old_channel=$(sed -n 's/^channel=//p' "$RELEASE_FILE" | tail -n 1)
    old_version=$(sed -n 's/^version=//p' "$RELEASE_FILE" | tail -n 1)
  fi
  if [ -z "$old_version" ] && [ -x "$BIN/ownpaneld" ]; then
    old_version=$("$BIN/ownpaneld" version 2>/dev/null) || old_version="unknown"
  fi
  old_args=""
  [ -f "$ENV_FILE" ] && old_args=$(sed -n 's/^OWNPANELD_ARGS=//p' "$ENV_FILE" | tail -n 1)
  return 0
}

# Fetches the release into a temporary directory, or uses --from-dir. Sets src
# and new_version.
get_release() {
  if [ -n "$opt_from_dir" ]; then
    [ -d "$opt_from_dir" ] || die "--from-dir: $opt_from_dir is not a directory"
    src=$(cd "$opt_from_dir" && pwd)
    step "Installing from $src"
  else
    lookup_release "$(release_tag)"
    fetch_release
  fi
  check_release "${rel_version:-}"
  if [ -n "$opt_from_dir" ]; then
    case $new_version in nightly-*) channel=nightly ;; *) channel=stable ;; esac
  fi
}

# release_tag: which release to look up: the --version, "nightly", or
# "latest" (the newest stable release).
release_tag() {
  if [ -n "$opt_version" ]; then
    case $opt_version in nightly*) echo nightly ;; *) echo "$opt_version" ;; esac
  elif [ "$channel" = nightly ]; then
    echo nightly
  else
    echo latest
  fi
}

# json_flat prints every value of a JSON document on its own line as
# "<path><TAB><value>", e.g. "assets[1].name<TAB>ownpanel_v1.2.3_linux_amd64.tar.gz".
# Strings stay escaped. Enough for GitHub's answers, without needing jq.
json_flat() {
  awk '
    { s = s $0 "\n" }
    END {
      n = length(s); i = 1; d = 0; ek = 0
      while (i <= n) {
        c = substr(s, i, 1)
        if (c == "{" || c == "[") {
          d++; t[d] = c; k[d] = ""; x[d] = 0; ek = (c == "{"); i++
        } else if (c == "}" || c == "]") {
          d--; i++
        } else if (c == ",") {
          if (t[d] == "[") x[d]++; else ek = 1
          i++
        } else if (c == ":") {
          ek = 0; i++
        } else if (c == "\"") {
          j = i + 1; v = ""
          while (j <= n) {
            c = substr(s, j, 1)
            if (c == "\\") { v = v substr(s, j, 2); j += 2; continue }
            if (c == "\"") break
            v = v c; j++
          }
          i = j + 1
          if (t[d] == "{" && ek) k[d] = v; else emit(v)
        } else if (c ~ /[ \t\r\n]/) {
          i++
        } else {
          j = i
          while (j <= n && substr(s, j, 1) !~ /[,}\] \t\r\n]/) j++
          emit(substr(s, i, j - i)); i = j
        }
      }
    }
    function emit(v,   p, e) {
      p = ""
      for (e = 1; e <= d; e++) p = p (t[e] == "{" ? (e > 1 ? "." : "") k[e] : "[" x[e] "]")
      print p "\t" v
    }'
}

# json_get <flat> <path>: the value at path in json_flat output.
json_get() { printf '%s\n' "$1" | awk -F '\t' -v p="$2" '$1 == p { print $2; exit }'; }

# asset_id <flat> <name>: the id of the release asset called name.
asset_id() {
  printf '%s\n' "$1" | awk -F '\t' -v want="$2" '
    { f = "" }
    match($1, /^assets\[[0-9]+\]\./) { i = substr($1, 8, RLENGTH - 9); f = substr($1, RLENGTH + 1) }
    f == "name" && $2 == want { hit[i] = 1 }
    f == "id" { id[i] = $2 }
    END { for (i in hit) if (id[i] ~ /^[0-9]+$/) print id[i] }' | head -n 1
}

# lookup_release <tag|latest>: asks GitHub's API about one release and sets
# rel_tag, rel_version (the build in it), rel_archive (the archive for this
# machine) and the ids of the archive and checksums.txt. Downloads then go
# by asset id, so a moving tag (nightly) can never mix two builds.
lookup_release() { try_lookup_release "$1" || die "$rel_error"; }

# try_lookup_release <tag|latest>: lookup_release that returns 1 with the
# reason in rel_error instead of stopping.
try_lookup_release() {
  local what=$1 path flat name
  rel_error=""
  if [ "$what" = latest ]; then path=releases/latest; else path=releases/tags/$what; fi
  if ! curl -fsSL --retry 3 --max-time 60 "${CURL_LIMITS[@]}" -H "Accept: application/vnd.github+json" \
    -o "$tmp/release.json" "$API/repos/$REPO/$path"; then
    if [ "$what" = latest ]; then
      rel_error="could not look up the latest release of $REPO (none published yet? try --channel nightly)"
    else
      rel_error="could not look up the release $what of $REPO (does it exist?)"
    fi
    return 1
  fi
  flat=$(json_flat <"$tmp/release.json")
  rel_tag=$(json_get "$flat" tag_name)
  if ! [[ $rel_tag =~ ^[A-Za-z0-9._-]+$ ]]; then
    rel_error="could not read the release $what of $REPO"
    return 1
  fi
  if [ "$rel_tag" = nightly ]; then
    # The nightly is one release whose title names the current build.
    name=$(json_get "$flat" name)
    rel_version=$(printf '%s\n' "$name" | grep -oE 'nightly-[0-9]{8}-[0-9a-f]+' | head -n 1 || true)
    if [ -z "$rel_version" ]; then
      rel_error="could not tell which build the nightly release holds (title: '$name')"
      return 1
    fi
    if [ -n "${opt_version:-}" ] && [ "$opt_version" != "$rel_version" ]; then
      die "$opt_version is no longer available; the nightly release now holds $rel_version"
    fi
  else
    rel_version=$rel_tag
  fi
  rel_archive=ownpanel_${rel_version}_linux_${arch}.tar.gz
  rel_archive_id=$(asset_id "$flat" "$rel_archive")
  rel_sums_id=$(asset_id "$flat" checksums.txt)
  if [ -z "$rel_archive_id" ] || [ -z "$rel_sums_id" ]; then
    rel_error="the release $rel_tag ($rel_version) has no $rel_archive and checksums.txt yet; it may be being published right now, try again in a few minutes"
    return 1
  fi
}

# download_asset <id> <file>: fails with curl's exit code (22 when GitHub
# answers with an error such as 404, 28 when the download stalls). curl runs
# in the background so that a signal to this script is handled right away
# instead of after the download (update.sh's trap stops curl too).
download_asset() {
  curl -fsSL --retry 2 --max-time 600 "${CURL_LIMITS[@]}" -H "Accept: application/octet-stream" \
    -o "$2" "$API/repos/$REPO/releases/assets/$1" &
  wait "$!"
}

# fetch_release: downloads and checks the release found by lookup_release
# and unpacks it. Sets src.
#
# Every build of main replaces the nightly in place: the title changes, the
# new archives and checksums.txt are uploaded and the old archives deleted.
# A download that started just before may find its files gone. Then, unless a
# --version was asked for, the nightly is looked up again and the build it
# holds now is downloaded instead (update.sh hears of it through
# release_moved, which it defines).
fetch_release() {
  local lookups=0
  until try_fetch_release; do
    [ "$rel_moved" = 1 ] && [ "$rel_tag" = nightly ] || die "$rel_error"
    # Asked for exactly this build: say that it is gone (the lookup stops
    # with that when the nightly holds another one by now).
    if [ -n "${opt_version:-}" ]; then
      lookup_release nightly
      die "$rel_error"
    fi
    warn "$rel_error; the nightly release is being replaced, looking it up again"
    while :; do
      lookups=$((lookups + 1))
      [ "$lookups" -le "$NIGHTLY_LOOKUPS" ] ||
        die "the nightly release is being replaced right now ($rel_error); try again in a few minutes"
      [ "$lookups" = 1 ] || sleep "$NIGHTLY_WAIT"
      try_lookup_release nightly && break
      warn "$rel_error"
    done
    say "The nightly release now holds $rel_version."
    if declare -F release_moved >/dev/null; then release_moved; fi
  done
  mkdir "$tmp/release"
  tar -xzf "$tmp/$rel_archive" -C "$tmp/release" --no-same-owner
  src=$tmp/release/${rel_archive%.tar.gz}
}

# try_fetch_release: downloads and verifies the archive of the release found
# by lookup_release. Returns 1 with the reason in rel_error; rel_moved is 1
# when the release may have changed meanwhile (a file is gone, or the files
# do not belong together).
try_fetch_release() {
  local rc=0
  rel_moved=0
  step "Downloading ownpanel $rel_version ($channel) for linux/$arch"
  download_asset "$rel_sums_id" "$tmp/checksums.txt" || rc=$?
  if [ "$rc" != 0 ]; then
    rel_error="could not download checksums.txt of $rel_tag"
    [ "$rc" != 22 ] || rel_moved=1
    return 1
  fi
  if ! grep -qE "^[0-9a-f]{64}  $rel_archive\$" "$tmp/checksums.txt"; then
    rel_error="checksums.txt of $rel_tag does not list $rel_archive; the release may be being published right now, try again in a few minutes"
    rel_moved=1
    return 1
  fi
  download_asset "$rel_archive_id" "$tmp/$rel_archive" || rc=$?
  if [ "$rc" != 0 ]; then
    rel_error="could not download $rel_archive"
    [ "$rc" != 22 ] || rel_moved=1
    return 1
  fi
  if ! (cd "$tmp" && grep -E "^[0-9a-f]{64}  $rel_archive\$" checksums.txt | sha256sum -c --quiet -); then
    rel_error="the checksum of $rel_archive does not match checksums.txt; nothing was installed"
    rel_moved=1
    return 1
  fi
  say "Checksum verified: $rel_archive"
}

# check_release [version]: src is a complete release for this machine (and
# holds that version). Sets new_version.
check_release() {
  local f want
  for f in "${RELEASE_FILES[@]}"; do
    [ -f "$src/$f" ] || die "$src is not an ownpanel release: $f is missing"
  done
  new_version=$(tr -d '[:space:]' <"$src/VERSION")
  if [ -n "${1:-}" ] && [ "$new_version" != "$1" ]; then
    die "the downloaded archive holds $new_version, not $1; nothing was installed"
  fi
  # The ELF machine field (byte 18): 3e is x86-64, b7 is AArch64. Checked
  # because a system with emulation would run the wrong build, slowly.
  want=$([ "$arch" = amd64 ] && echo 3e || echo b7)
  for f in ownpaneld caddy; do
    [ "$(od -An -tx1 -j18 -N1 "$src/$f" | tr -d ' ')" = "$want" ] ||
      die "$src/$f is not built for linux/$arch"
  done
  "$src/ownpaneld" version >/dev/null 2>&1 || die "$src/ownpaneld does not run on this machine"
}

# ipv4_public <a.b.c.d>: the address is written as ownpaneld reads it and
# is public (internal/panel/serverips.go, isPublicUnicast).
ipv4_public() {
  local o1 o2 o3 o4 o
  [[ $1 =~ ^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$ ]] || return 2
  for o in "${BASH_REMATCH[@]:1}"; do [ "$o" -le 255 ] || return 2; done
  IFS=. read -r o1 o2 o3 o4 <<<"$1"
  [ "$1" = 0.0.0.0 ] && return 2                     # unspecified
  [ "$o1" -ge 224 ] && [ "$o1" -le 239 ] && return 2 # multicast
  case $o1 in
    0 | 10 | 127) return 1 ;;
    100) [ "$o2" -ge 64 ] && [ "$o2" -le 127 ] && return 1 ;;
    169) [ "$o2" = 254 ] && return 1 ;;
    172) [ "$o2" -ge 16 ] && [ "$o2" -le 31 ] && return 1 ;;
    192) [ "$o2" = 168 ] && return 1; [ "$o2" = 0 ] && { [ "$o3" = 0 ] || [ "$o3" = 2 ]; } && return 1 ;;
    198) { [ "$o2" = 18 ] || [ "$o2" = 19 ]; } && return 1; [ "$o2" = 51 ] && [ "$o3" = 100 ] && return 1 ;;
    203) [ "$o2" = 0 ] && [ "$o3" = 113 ] && return 1 ;;
  esac
  [ "$o1" -lt 224 ] || return 1 # reserved, broadcast
  : "$o4"
}

# is_public_ip <addr>: the rule ownpaneld applies to -server-ip unless TLS
# is internal or off (panel.ParseServerIPs): returns 0 for a public
# address, 1 for one that is not public, 2 for one ownpaneld refuses in
# any case (no address in the form it reads, unspecified or multicast).
is_public_ip() {
  local a=$1 head tail g n i
  local -a hp tp groups=()
  case $a in
    *:*) ;;
    *) ipv4_public "$a"; return ;;
  esac
  [[ $a =~ ^[0-9a-fA-F:.]+$ ]] || return 2 # no zone either
  # An IPv4 address at the end counts as two groups.
  if [[ $a =~ ^(.*:)([0-9]+\.[0-9.]*)$ ]]; then
    head=${BASH_REMATCH[1]} tail=${BASH_REMATCH[2]} i=0
    ipv4_public "$tail" || i=$?
    [ "$i" = 2 ] && return 2
    IFS=. read -r i n g tail <<<"$tail"
    a="$head$(printf '%x:%x' $((i * 256 + n)) $((g * 256 + tail)))"
  fi
  case $a in
    *::*::* | :[!:]* | *[!:]: | *:::*) return 2 ;;
  esac
  if [[ $a == *::* ]]; then
    head=${a%%::*} tail=${a#*::}
    IFS=: read -ra hp <<<"$head"
    IFS=: read -ra tp <<<"$tail"
    n=$((8 - ${#hp[@]} - ${#tp[@]}))
    [ "$n" -ge 1 ] || return 2
    groups=(${hp[@]+"${hp[@]}"})
    for ((i = 0; i < n; i++)); do groups+=(0); done
    groups+=(${tp[@]+"${tp[@]}"})
  else
    IFS=: read -ra groups <<<"$a"
  fi
  [ ${#groups[@]} = 8 ] || return 2
  for i in "${!groups[@]}"; do
    [[ ${groups[i]} =~ ^[0-9a-fA-F]{1,4}$ ]] || return 2
    groups[i]=$((16#${groups[i]}))
  done
  # An IPv4 address mapped into IPv6 is judged as itself.
  if [ "${groups[*]:0:6}" = "0 0 0 0 0 65535" ]; then
    ipv4_public "$((groups[6] >> 8)).$((groups[6] & 255)).$((groups[7] >> 8)).$((groups[7] & 255))"
    return
  fi
  g=${groups[0]}
  [ "${groups[*]}" = "0 0 0 0 0 0 0 0" ] && return 2                                # unspecified
  [ $((g & 0xff00)) = $((0xff00)) ] && return 2                                     # multicast
  [ "${groups[*]}" = "0 0 0 0 0 0 0 1" ] && return 1                                # loopback
  [ $((g & 0xffc0)) = $((0xfe80)) ] && return 1                                     # link-local
  [ $((g & 0xffc0)) = $((0xfec0)) ] && return 1                                     # former site-local
  [ $((g & 0xfe00)) = $((0xfc00)) ] && return 1                                     # unique local
  [ "$g" = $((0x2001)) ] && [ "${groups[1]}" = $((0xdb8)) ] && return 1             # documentation
  [ "${groups[*]:0:4}" = "256 0 0 0" ] && return 1                                  # discard
  return 0
}

# Public addresses this server uses to reach the Internet, according to the
# routing table: IPv4 first, then IPv6.
detect_public_ips() {
  command -v ip >/dev/null || return 0
  local addr
  for addr in \
    "$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1)" \
    "$(ip -6 route get 2606:4700:4700::1111 2>/dev/null | sed -n 's/.* src \([0-9a-fA-F:]*\).*/\1/p' | head -n 1)"; do
    if [ -n "$addr" ] && is_public_ip "$addr"; then printf '%s\n' "$addr"; fi
  done
}

# Works out the new OWNPANELD_ARGS from the stored ones and the options.
# Domain, addresses and e-mail are optional: without them the person sets
# them in the panel's first-run setup. Sets new_args.
choose_settings() {
  local base
  if [ -z "$old_args" ] || [ "$old_args" = "-tls acme" ]; then
    # Fresh, or the default of the first installer (Caddy admin API on TCP).
    base=$DEFAULT_ARGS
  else
    base=$old_args
  fi

  local ips=() v parts
  for v in "${opt_server_ips[@]}"; do
    IFS=, read -ra parts <<<"$v"
    ips+=("${parts[@]}")
  done
  # Checked as ownpaneld will (internal/panel/serverips.go), before
  # anything is written: an address it refuses would keep it from starting.
  local tls rc
  tls=$(flag_values "$base" tls | tail -n 1)
  for v in "${ips[@]}"; do
    v=${v// /}
    [ -n "$v" ] || continue
    rc=0
    is_public_ip "$v" || rc=$?
    case $rc,$tls in
      2,*) die "--server-ip '$v' is not an IPv4 or IPv6 address a server can have; nothing was changed" ;;
      1,internal | 1,off) ;;
      1,*) die "--server-ip $v is not a public address: domains must point at an address that is reachable from the Internet (the server's public address, not one of its private network); nothing was changed" ;;
    esac
  done

  new_args=$base
  # Installs from the time ownpanel had e-mail pass the mail service's
  # sockets and host; ownpaneld still accepts and ignores them, but they
  # are dropped here.
  local f
  for f in mail-admin mail-web mail-host; do
    new_args=$(without_flag "$new_args" "$f")
  done
  # Installs from before builds do not pass the build service's socket; the panel asks it
  # whether this server can build (and says why not when it does not answer).
  if [ -z "$(flag_values "$new_args" build-worker)" ]; then
    new_args="$new_args $BUILD_WORKER_ARG"
  fi
  # Nor those from before apps the app service's.
  if [ -z "$(flag_values "$new_args" app-service)" ]; then
    new_args="$new_args $APP_SERVICE_ARG"
  fi
  if [ ${#ips[@]} -gt 0 ]; then
    new_args="$(without_flag "$new_args" server-ip) -server-ip $(IFS=,; echo "${ips[*]}")"
  fi
  if [ -n "$opt_panel_domain" ]; then
    new_args="$(without_flag "$new_args" panel-domain) -panel-domain $opt_panel_domain"
  fi
  if [ -n "$opt_acme_email" ]; then
    new_args="$(without_flag "$new_args" acme-email) -acme-email $opt_acme_email"
  fi
  return 0
}

env_content() {
  cat <<EOF
# Flags for ownpaneld; see the Configuration page of the ownpanel wiki.
# install.sh keeps this file on upgrades and only replaces the flags you give
# it as options (--panel-domain, --server-ip, --acme-email).
# Apply a change by hand with: systemctl restart ownpaneld
OWNPANELD_ARGS=$new_args
EOF
}

release_content() {
  cat <<EOF
# Written by install.sh: the installed release and the channel upgrades follow.
channel=$channel
version=$new_version
EOF
}

# Something other than our Caddy on port 80 or 443 stops sites from working.
# Only a warning: updates must never stop because of it.
check_ports() {
  command -v ss >/dev/null || return 0
  local busy
  busy=$(ss -Hltnp '( sport = :80 or sport = :443 )' 2>/dev/null | grep -v '"caddy"' || true)
  if [ -n "$busy" ]; then
    warn "another program listens on port 80 or 443; Caddy cannot serve your sites until it is stopped:"
    printf '%s\n' "$busy" >&2
  fi
  if [ "$installed" = 0 ] && [ -e "$BIN/caddy" ]; then
    warn "$BIN/caddy exists and will be replaced by the Caddy that comes with ownpanel"
  fi
}

# Lists what an install would change, in "changes".
plan_changes() {
  changes=()
  local f
  if [ "$installed" = 0 ]; then
    changes+=("new install of ownpanel $new_version ($channel)")
  else
    [ "$old_version" != "$new_version" ] && changes+=("ownpanel ${old_version:-unknown} -> $new_version")
    [ -n "$old_channel" ] && [ "$old_channel" != "$channel" ] && changes+=("channel $old_channel -> $channel")
    cmp -s "$src/ownpaneld" "$BIN/ownpaneld" || [ "$old_version" != "$new_version" ] || changes+=("ownpaneld binary replaced")
    cmp -s "$src/caddy" "$BIN/caddy" || changes+=("Caddy $(caddy_version "$BIN/caddy") -> $(caddy_version "$src/caddy")")
    [ -f "$UNITS/$MAIL_UNIT" ] && changes+=("e-mail service stopped and removed (e-mail moved to OwnMail; the stored mail is kept)")
    for f in ownpaneld.service ownpanel-caddy.service "${UPDATE_UNITS[@]}" "${BACKUP_UNITS[@]}"; do
      if [ ! -f "$UNITS/$f" ]; then
        changes+=("unit file $f added")
      else
        cmp -s "$src/deploy/$f" "$UNITS/$f" || changes+=("unit file $f updated")
      fi
    done
    for f in install.sh update.sh deploy/ownpanel-update; do
      cmp -s "$src/$f" "$LIB/${f#deploy/}" || changes+=("$LIB/${f#deploy/} updated")
    done
    cmp -s "$src/deploy/caddy-bootstrap.json" "$ETC/caddy-bootstrap.json" || changes+=("Caddy bootstrap file updated")
    [ "$old_args" != "$new_args" ] && changes+=("settings: OWNPANELD_ARGS=$old_args" "       -> OWNPANELD_ARGS=$new_args")
    for f in "${BUILD_UNITS[@]}" "${APPS_UNITS[@]}"; do
      [ -f "$UNITS/$f" ] && ! cmp -s "$src/deploy/$f" "$UNITS/$f" && changes+=("unit file $f updated")
    done
  fi
  if [ "$builds_ok" = 1 ]; then
    if [ ! -f "$UNITS/ownpanel-build.service" ]; then
      changes+=("set up building sites on this server (installs podman and reserves disk space)")
    elif ! grep -q '^state=ready$' "$BUILD_STATE" 2>/dev/null; then
      changes+=("building sites on this server: set up again")
    elif [ -n "$opt_build_disk" ]; then
      changes+=("disk space for builds: $opt_build_disk")
    fi
  elif [ "$builds_reason" = off ]; then
    [ -f "$UNITS/ownpanel-build.service" ] && changes+=("building sites on this server: turned off")
  else
    changes+=("building sites on this server: not possible here ($builds_detail)")
  fi
  if [ "$apps_ok" = 1 ]; then
    if [ ! -f "$UNITS/ownpanel-apps.service" ]; then
      changes+=("set up running apps on this server (installs podman and reserves disk space)")
    elif ! grep -q '^state=ready$' "$APPS_STATE" 2>/dev/null; then
      changes+=("running apps on this server: set up again")
    elif [ -n "$opt_apps_disk" ]; then
      changes+=("disk space for apps: $opt_apps_disk")
    fi
    local want_public=$opt_db_public
    [ "$want_public" != off ] || want_public=""
    if [ -n "$opt_db_public" ] && [ -f "$APPS_ENV" ] && [ "$(sed -n 's/^OWNPANEL_APPS_PUBLIC_PORTS=//p' "$APPS_ENV")" != "$want_public" ]; then
      changes+=("public ports of databases: ${want_public:-none}")
    fi
  elif [ "$apps_reason" = off ]; then
    [ -f "$UNITS/ownpanel-apps.service" ] && changes+=("running apps on this server: turned off")
  else
    changes+=("running apps on this server: not possible here ($apps_detail)")
  fi
  return 0
}

caddy_version() { "$1" version 2>/dev/null | awk '{print $1}' || echo unknown; }

# backup_home makes the backup user's home: root's (0755), with only cache
# in it the user's. Root never chowns or chmods through a path that user
# controls: the home's parent is root's, a link in place of the home is
# refused (by install_files, before it stops the services) and one in place
# of cache replaced, and once the home is root's the user can no longer
# swap cache for a link.
backup_home() {
  install -d -m 0755 -o root -g root "$BACKUP_HOME"
  local cache=$BACKUP_HOME/cache
  if [ -L "$cache" ] || { [ -e "$cache" ] && [ ! -d "$cache" ]; }; then
    rm -f -- "$cache"
  fi
  install -d -m 0700 -o "$BACKUP_USER" -g "$BACKUP_USER" "$cache"
}

# retire_mail stops and removes the unit of the mail service that versions
# with e-mail installed (e-mail moved to OwnMail). The unit is ownpanel's own
# file; the stored mail in $MAIL_DATA, the user ownpanel-mail and the group
# ownpanel-mail-web stay. Sets mail_retired.
#
# During an update the updater has kept the unit as .previous and puts it
# back if the new version fails. The updater of a version with e-mail then
# only starts it again, so here the unit stays enabled (its link in
# multi-user.target.wants is kept, pointing at nothing, which systemd
# ignores) and comes back enabled with the file. The next install or update
# removes that link; outside an update the unit is disabled right away.
mail_retired=0
retire_mail() {
  local wants=$UNITS/multi-user.target.wants/$MAIL_UNIT
  if [ ! -f "$UNITS/$MAIL_UNIT" ]; then
    if [ -L "$wants" ] && [ ! -e "$wants" ]; then rm -f -- "$wants"; fi
    return 0
  fi
  if [ -f "$UNITS/$MAIL_UNIT.previous" ]; then
    systemctl stop "$MAIL_UNIT" 2>/dev/null || true
  else
    systemctl disable --now "$MAIL_UNIT" 2>&1 | grep -v '^Removed' || true
  fi
  rm -f -- "${UNITS:?}/$MAIL_UNIT"
  systemctl daemon-reload 2>/dev/null || true
  mail_retired=1
}

# mail_notice tells what happened to e-mail, once retire_mail removed the
# mail service.
mail_notice() {
  [ "$mail_retired" = 1 ] || return 0
  step "E-mail moved to OwnMail"
  say "E-mail is no longer part of ownpanel; it is now its own project, OwnMail:"
  say "  $OWNMAIL_URL"
  say "The mail service (ownpanel-mail) was stopped and disabled. The stored mail is"
  say "still in $MAIL_DATA and the mailbox settings stay in the panel's database;"
  say "nothing was deleted."
  say "Unless OwnMail runs on this server, you can close ports 25, 465, 587, 993 and"
  say "4190 in the firewall."
}

install_files() {
  step "Installing"
  # Users. ownpaneld reaches Caddy's admin socket through the group caddy
  # (see ownpanel-caddy.service); Caddy's own directories stay 0700.
  id -u caddy >/dev/null 2>&1 || useradd --system --home "$CADDY_DATA/home" --shell /usr/sbin/nologin caddy
  id -u ownpanel >/dev/null 2>&1 || useradd --system --home "$DATA" --shell /usr/sbin/nologin ownpanel
  usermod -a -G caddy ownpanel
  # Builds run as their own user; ownpaneld reaches the build service's
  # socket through the group ownpanel-build (see ownpanel-build.service).
  # Made here, before ownpaneld starts, so the membership applies to it.
  if [ "$builds_ok" = 1 ]; then
    id -u "$BUILD_USER" >/dev/null 2>&1 ||
      useradd --system --user-group --home-dir "$BUILD_HOME" --no-create-home --shell /usr/sbin/nologin "$BUILD_USER"
    usermod -a -G "$BUILD_USER" ownpanel
  fi
  id -u "$BACKUP_USER" >/dev/null 2>&1 ||
    useradd --system --user-group --home-dir "$BACKUP_HOME" --no-create-home --shell /usr/sbin/nologin "$BACKUP_USER"
  [ -L "$BACKUP_HOME" ] && die "$BACKUP_HOME is a symbolic link; remove it and run this again"
  # Apps run as their own user too; ownpaneld reaches the app service's
  # socket through the group ownpanel-apps (see ownpanel-apps.service).
  if [ "$apps_ok" = 1 ]; then
    id -u "$APPS_USER" >/dev/null 2>&1 ||
      useradd --system --user-group --home-dir "$APPS_HOME" --no-create-home --shell /usr/sbin/nologin "$APPS_USER"
    usermod -a -G "$APPS_USER" ownpanel
  fi

  [ "$installed" = 1 ] && systemctl stop ownpaneld ownpanel-caddy 2>/dev/null || true
  retire_mail

  install -m 0755 "$src/ownpaneld" "$src/caddy" "$BIN/"
  install -m 0644 "$src/deploy/ownpaneld.service" "$src/deploy/ownpanel-caddy.service" "$UNITS/"
  # The updater: update.sh, the installer it loads, and the root-side worker
  # that carries out update requests from the panel. install replaces files
  # by unlinking them first, so an update.sh running this installer is not
  # affected.
  install -d -m 0755 "$LIB"
  install -m 0755 "$src/install.sh" "$src/update.sh" "$src/deploy/ownpanel-update" "$LIB/"
  local u
  for u in "${UPDATE_UNITS[@]}" "${BACKUP_UNITS[@]}"; do
    install -m 0644 "$src/deploy/$u" "$UNITS/"
  done

  install -d -m 0755 -o ownpanel -g ownpanel "$DATA"
  # Caddy's directory: Caddy creates storage and home in it itself.
  install -d -m 0700 -o caddy -g caddy "$CADDY_DATA"
  # The panel (group ownpanel) may create files in requests: an update
  # request and the automatic update setting. The sticky bit keeps it from
  # replacing or deleting the status file root writes there.
  install -d -m 0755 -o root -g root "$UPDATE_ROOT"
  install -d -m 1770 -o root -g ownpanel "$UPDATE_DIR"
  install -d -m 0700 -o root -g root "$BACKUP_DIR"
  backup_home
  # The panel leaves the settings of scheduled backups and "back up now" in
  # requests; the sticky bit keeps it from touching the status root writes.
  install -d -m 0755 -o root -g root "$BACKUP_WORKER"
  install -d -m 1770 -o root -g ownpanel "$BACKUP_REQUESTS"
  migrate_layout
  install -d -m 0755 "$ETC"
  install -m 0644 "$src/deploy/caddy-bootstrap.json" "$ETC/caddy-bootstrap.json"
  # The files hold flags and the version, no secrets.
  env_content >"$ENV_FILE.new" && chmod 0644 "$ENV_FILE.new" && mv "$ENV_FILE.new" "$ENV_FILE"
  release_content >"$RELEASE_FILE.new" && chmod 0644 "$RELEASE_FILE.new" && mv "$RELEASE_FILE.new" "$RELEASE_FILE"

  # A config saved by an early version enabled the admin API on TCP and would
  # bring it back on --resume; drop it, ownpaneld pushes the full config again.
  # Done as caddy: the directory is Caddy's.
  # shellcheck disable=SC2016 # expanded by that sh
  setpriv --reuid caddy --regid caddy --clear-groups --reset-env sh -c \
    'f=$1; if [ -f "$f" ] && ! grep -q "unix//" "$f"; then rm -f "$f"; fi' sh "$CADDY_DATA/home/caddy/autosave.json" || true

  systemctl daemon-reload
  systemctl enable --now "${SERVICES[@]}" 2>&1 | grep -v '^Created symlink' || true
  systemctl enable --now ownpanel-update.path ownpanel-update.timer 2>&1 | grep -v '^Created symlink' || true
  systemctl enable --now ownpanel-backup.path ownpanel-backup.timer 2>&1 | grep -v '^Created symlink' || true
}

# migrate_layout moves what older versions kept inside $DATA (Caddy's
# directories, the update requests and the backups) to the directories above.
# The services are stopped, so no process of the panel's user can change
# $DATA meanwhile. Each directory is first renamed into a root-only staging
# directory (a rename never follows a link) and checked there: only a real
# directory with the owner ownpanel gave it is used. The old names become
# links to the new places, so the previous version still finds everything if
# an update is rolled back; nothing run as root uses those links.
migrate_layout() {
  local stage=$UPDATE_ROOT/.migrating
  rm -rf -- "$stage"
  install -d -m 0700 -o root -g root "$stage"
  migrate_dir "$DATA/caddy" "$CADDY_DATA/storage" caddy
  migrate_dir "$DATA/caddy-home" "$CADDY_DATA/home" caddy
  migrate_dir "$DATA/update" "$UPDATE_DIR" root
  migrate_dir "$DATA/backups" "$BACKUP_DIR" root
  rm -rf -- "$stage"
  # The caddy user created for ownpanel had its home in $DATA.
  if [ "$(getent passwd caddy | cut -d: -f6)" = "$DATA/caddy-home" ]; then
    usermod -d "$CADDY_DATA/home" caddy
  fi
}

# migrate_dir <old> <new> <owner>: moves the directory old to new and leaves
# a link to new at old. Caddy's directories are moved as a whole (new must
# not exist yet); for the updater's, which exist already, the files in them
# are moved.
migrate_dir() {
  local old=$1 new=$2 owner=$3 staged
  # Missing, or a link: nothing to move (a link is never followed).
  [ -d "$old" ] && [ ! -L "$old" ] || return 0
  if [ "$owner" = caddy ] && { [ -e "$new" ] || [ -L "$new" ]; }; then
    warn "$old was not moved: $new exists already"
    return 0
  fi
  staged=$UPDATE_ROOT/.migrating/$(basename "$new")
  if ! mv -T -- "$old" "$staged"; then
    warn "$old could not be moved to $new"
    return 0
  fi
  if [ -L "$staged" ] || [ ! -d "$staged" ] || [ "$(stat -c %U "$staged")" != "$owner" ]; then
    warn "$old was not the directory ownpanel created (owned by $(stat -c %U "$staged")); it was removed"
    rm -rf -- "$staged"
    return 0
  fi
  if [ "$owner" = caddy ]; then
    mv -T -- "$staged" "$new"
  else
    find "$staged" -mindepth 1 -maxdepth 1 -type f -exec mv -n -t "$new" -- {} +
    rm -rf -- "$staged"
  fi
  ln -sT "$new" "$old" 2>/dev/null || true
  say "Moved $old to $new"
}

open_firewall() {
  if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
    local p
    for p in 80 443; do ufw allow "$p/tcp" >/dev/null; done
    say "Firewall (ufw): allowed 80 and 443 over TCP."
  else
    say "Firewall: make sure 80 and 443 are open over TCP to the Internet (no ufw active here)."
  fi
  say "Do not open port 8600; the panel only listens on this machine."
}

# listen_addr: where ownpaneld answers, from -listen (default 127.0.0.1:8600).
listen_addr() {
  local l
  l=$(flag_values "$new_args" listen | tail -n 1)
  l=${l:-127.0.0.1:8600}
  case $l in
    :*) l=127.0.0.1$l ;;
    0.0.0.0:*) l=127.0.0.1:${l##*:} ;;
    "[::]:"*) l="[::1]:${l##*:}" ;;
  esac
  printf '%s' "$l"
}

# panel_ready <seconds>: whether the panel answers within that time.
panel_ready() {
  local addr i
  addr=$(listen_addr)
  for ((i = 0; i < $1; i++)); do
    if curl -fsS -o /dev/null --max-time 2 "http://$addr/api/session" 2>/dev/null; then
      return 0
    fi
    sleep 1
  done
  return 1
}

wait_ready() {
  local addr
  addr=$(listen_addr)
  panel_ready 60 && return 0
  systemctl --no-pager --lines=0 status "${SERVICES[@]}" >&2 || true
  journalctl --no-pager -u ownpaneld -n 20 >&2 || true
  die "the panel did not answer on http://$addr within 60 seconds (see the log above: journalctl -u ownpaneld)"
}

print_result() {
  local addr port domain ips=() v ip url_ip=""
  addr=$(listen_addr)
  port=${addr##*:}
  domain=$(flag_values "$new_args" panel-domain | tail -n 1)
  while IFS= read -r v; do
    IFS=, read -ra parts <<<"$v"
    ips+=("${parts[@]}")
  done < <(flag_values "$new_args" server-ip)
  [ ${#ips[@]} -gt 0 ] || mapfile -t ips < <(detect_public_ips)
  for ip in "${ips[@]}"; do
    if is_public_ip "$ip"; then
      url_ip=$ip
      break
    fi
  done
  case $url_ip in *:*) url_ip="[$url_ip]" ;; esac

  step "ownpanel $new_version ($channel channel) is running"
  if [ -n "$domain" ]; then
    say "Open the panel:  https://$domain"
    say
    say "DNS: the panel domain must point at this server:"
    for ip in "${ips[@]}"; do
      case $ip in *:*) say "  $domain.  AAAA  $ip" ;; *) say "  $domain.  A     $ip" ;; esac
    done
    [ ${#ips[@]} -gt 0 ] || say "  $domain.  A/AAAA  <public address of this server>"
    say "The certificate is requested automatically as soon as the domain points here."
  elif [ ! -f "$SETUP_CODE" ]; then
    # Set up already: the panel's domain is most likely set in the panel, which
    # this script cannot see. Do not claim it has none (issue #67).
    say "Open the panel at its usual address."
    if [ -n "$url_ip" ]; then
      say "https://$url_ip/ works too: it leads to the panel's domain once one is set in"
      say "the panel."
    fi
  elif [ -n "$url_ip" ]; then
    say "Open the panel:  https://$url_ip/"
    say "The panel has no domain yet, so it uses a self-signed certificate: accept the"
    say "browser's warning once."
    [ -f "$SETUP_CODE" ] && say "Then follow the setup steps; they ask for the panel's domain, the server" &&
      say "addresses and the certificate e-mail."
  else
    say "No public address was found (the server may be behind NAT), so the panel is"
    say "reachable through an SSH tunnel. On your computer run and keep open:"
    say "  ssh -L $port:$addr root@<server address>"
    say "then open http://127.0.0.1:$port"
    say "If the server has a public address, https://<that address>/ works too."
  fi
  say
  if [ -f "$SETUP_CODE" ]; then
    say "Setup code: $(tr -d '[:space:]' <"$SETUP_CODE")"
    say "Enter it in the panel to create the first administrator. It is only valid until"
    say "that administrator exists. Show it again with: sudo cat $SETUP_CODE"
  else
    say "An administrator already exists; sign in as usual."
  fi
}

# ---------------------------------------------------------------------------
# Builds. Sites are built on the server by code nobody reviewed, so builds
# run in a container per build (rootless Podman) as the user ownpanel-build,
# never as the panel's user or root. Root's part is done here and by
# ownpanel-build-setup.service (the build disk with its quotas and the
# packet filter; see deploy/ownpanel-build-setup). A server that cannot run
# builds still gets the panel: builds are then reported as unavailable, with
# the reason in $BUILD_STATE, which the panel reads.

# plan_builds decides whether builds are set up. Sets builds_ok (1 or 0) and,
# when not, builds_reason (a code the panel knows) and builds_detail.
plan_builds() {
  builds_ok=0
  builds_reason=""
  builds_detail=""
  local want=on id version major n
  if [ -n "$opt_builds" ]; then
    want=$opt_builds
  elif [ -f "$BUILD_ENV" ] && grep -q '^OWNPANEL_BUILDS=off$' "$BUILD_ENV"; then
    want=off
  fi
  if [ "$want" = off ]; then
    builds_reason=off
    builds_detail="turned off with install.sh --no-builds (install.sh --builds turns it on)"
    return 0
  fi
  # shellcheck disable=SC1091
  id=$(. /etc/os-release && echo "${ID:-}")
  # shellcheck disable=SC1091
  version=$(. /etc/os-release && echo "${VERSION_ID:-}")
  major=${version%%.*}
  # The Podman each release ships: Debian 12 4.3, Debian 13 5.4, Ubuntu
  # 22.04 3.4 (too old), Ubuntu 24.04 4.9.
  if [ "$id" = ubuntu ] && [ "$major" -lt 24 ]; then
    builds_reason=system
    builds_detail="Ubuntu $version ships Podman 3.4; builds need Podman 4.3 or newer (Ubuntu 24.04 or newer, or Debian 12 or newer)"
    return 0
  fi
  if [ "$(stat -fc %T /sys/fs/cgroup 2>/dev/null)" != cgroup2fs ]; then
    builds_reason=system
    builds_detail="the system does not use control groups version 2, which build limits need"
    return 0
  fi
  n=$(cat /proc/sys/user/max_user_namespaces 2>/dev/null || echo 0)
  if ! [[ $n =~ ^[0-9]+$ ]] || [ "$n" -lt 1000 ] ||
    [ "$(cat /proc/sys/kernel/unprivileged_userns_clone 2>/dev/null || echo 1)" != 1 ]; then
    builds_reason=system
    builds_detail="user namespaces are turned off in this kernel (user.max_user_namespaces / kernel.unprivileged_userns_clone)"
    return 0
  fi
  if [ ! -e /dev/loop-control ] && ! modprobe loop 2>/dev/null; then
    builds_reason=disk
    builds_detail="loop devices are not available (is this server itself a container?)"
    return 0
  fi
  builds_ok=1
}

# write_build_state <ready|unavailable> [reason] [detail]
write_build_state() {
  install -d -m 0755 "$ETC"
  {
    echo "# Written by install.sh: whether building sites was set up on this server."
    echo "state=$1"
    echo "reason=${2:-}"
    echo "detail=$(printf '%s' "${3:-}" | tr -d '\n\r' | cut -c1-300)"
  } >"$BUILD_STATE.new"
  chmod 0644 "$BUILD_STATE.new"
  mv -f "$BUILD_STATE.new" "$BUILD_STATE"
}

# builds_unavailable <reason> <detail>: the build service is stopped and the
# reason recorded. Never stops the install.
builds_unavailable() {
  warn "building sites is not available on this server: $2"
  if [ -f "$UNITS/ownpanel-build.service" ]; then
    systemctl disable --now ownpanel-build.service 2>&1 | grep -v '^Removed' || true
  fi
  write_build_state unavailable "$1" "$2"
}

# run_apt <args>: apt-get outside of this process's sandbox. An update from
# the panel runs this script inside ownpanel-update.service, whose hardening
# (RestrictSUIDSGID, PrivateDevices, ...) would break installing packages
# with set-user-ID programs (newuidmap); systemd-run starts apt-get as a unit
# of its own. Questions are never asked.
run_apt() {
  local opts=(-o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold)
  if command -v systemd-run >/dev/null && [ -d /run/systemd/system ]; then
    systemd-run --quiet --wait --pipe --collect --service-type=exec -p TimeoutStartSec=1200 \
      --setenv=DEBIAN_FRONTEND=noninteractive -- apt-get "${opts[@]}" "$@" </dev/null
  else
    DEBIAN_FRONTEND=noninteractive apt-get "${opts[@]}" "$@" </dev/null
  fi
}

# install_build_packages: the distribution's packages builds need.
install_build_packages() {
  local missing=() p
  for p in "${BUILD_PACKAGES[@]}"; do
    dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q 'install ok installed' || missing+=("$p")
  done
  [ ${#missing[@]} -gt 0 ] || return 0
  say "Installing ${missing[*]} from the distribution's packages"
  if ! run_apt install -y -q --no-install-recommends "${missing[@]}" >/dev/null; then
    run_apt update -q >/dev/null || return 1
    run_apt install -y -q --no-install-recommends "${missing[@]}" >/dev/null || return 1
  fi
}

# podman_version_ok: the installed Podman is 4.3 or newer.
podman_version_ok() {
  local v major minor
  v=$(podman --version 2>/dev/null | awk '{print $NF}')
  IFS=. read -r major minor _ <<<"$v"
  podman_version=$v
  [[ $major =~ ^[0-9]+$ && $minor =~ ^[0-9]+$ ]] || return 1
  [ "$major" -gt 4 ] || { [ "$major" = 4 ] && [ "$minor" -ge 3 ]; }
}

# ensure_subids: a range of 65536 subordinate user and group ids for the
# build user (the users inside its containers), after every range in use.
ensure_subids() { add_subids "$BUILD_USER" 65536; }

# add_subids <user> <count>: a range of count subordinate user and group
# ids for user, after every range in use, so no two users share an id.
add_subids() {
  local user=$1 count=$2 start
  if grep -q "^$user:" /etc/subuid 2>/dev/null && grep -q "^$user:" /etc/subgid 2>/dev/null; then
    return 0
  fi
  touch /etc/subuid /etc/subgid
  start=$(awk -F: '$2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ { e = $2 + $3; if (e > m) m = e } END { print m + 0 }' /etc/subuid /etc/subgid)
  [ "$start" -ge 524288 ] || start=524288
  start=$(((start + 65535) / 65536 * 65536))
  grep -q "^$user:" /etc/subuid || usermod --add-subuids "$start-$((start + count - 1))" "$user"
  grep -q "^$user:" /etc/subgid || usermod --add-subgids "$start-$((start + count - 1))" "$user"
}

# build_defaults: the settings of a new build environment, from the disk and
# memory of this server. Sets bd_* or returns 1 with builds_detail set.
build_defaults() {
  local total_kb avail_kb mem_kb disk_g max_g ws_g res_g
  total_kb=$(df -Pk "$BUILD_BASE" | awk 'NR == 2 { print $2 }')
  avail_kb=$(df -Pk "$BUILD_BASE" | awk 'NR == 2 { print $4 }')
  mem_kb=$(awk '/^MemTotal:/ { print $2 }' /proc/meminfo)
  if [ -n "$opt_build_disk" ]; then
    case $opt_build_disk in
      *T) disk_g=$((${opt_build_disk%T} * 1024)) ;;
      *) disk_g=${opt_build_disk%G} ;;
    esac
  else
    disk_g=$((total_kb * 15 / 100 / 1024 / 1024))
    [ "$disk_g" -ge 8 ] || disk_g=8
    [ "$disk_g" -le 32 ] || disk_g=32
  fi
  # The rest of the disk stays for everything else, with 4 GB to spare.
  max_g=$((avail_kb / 1024 / 1024 - 4))
  if [ -z "$opt_build_disk" ] && [ "$disk_g" -gt "$max_g" ]; then disk_g=$max_g; fi
  if [ "$disk_g" -lt 8 ] || [ "$disk_g" -gt "$max_g" ]; then
    builds_detail="not enough free disk space: builds need ${disk_g} GB (at least 8 GB) and 4 GB more must stay free; $((avail_kb / 1024 / 1024)) GB are free"
    return 1
  fi
  bd_slots=1
  if [ "$mem_kb" -ge $((6 * 1024 * 1024)) ]; then bd_slots=2; fi
  # A slot holds an app's image unpacked and Podman's compressed archive of
  # it (6 GB: an image of the largest size, 4 GB); the results area holds
  # the image uncompressed until it is handed over. Besides: images 3 GB,
  # waiting sources 1 GB, a cache 1 GB. The first of these that fits
  # (slots, workspace GB, results GB); the last one always does.
  local layout slots_n
  for layout in "$bd_slots 6 4" "$bd_slots 4 4" "$bd_slots 4 2" "1 6 4" "1 4 4" "1 4 2" "1 4 1" "1 2 1"; do
    read -r slots_n ws_g res_g <<<"$layout"
    [ $((slots_n * ws_g + res_g + 5)) -le "$disk_g" ] && break
  done
  bd_slots=$slots_n
  bd_disk=${disk_g}G
  bd_workspace=${ws_g}G
  bd_results=${res_g}G
}

# size_g <size> [down]: a size of build.env (…T, …G or …M) in whole GB,
# rounded up (down with "down").
size_g() {
  [[ $1 =~ ^[0-9]+[TGM]$ ]] || return 1
  case $1 in
    *T) echo $((${1%T} * 1024)) ;;
    *G) echo "${1%G}" ;;
    *M) if [ "${2:-}" = down ]; then echo $((${1%M} / 1024)); else echo $(((${1%M} + 1023) / 1024)); fi ;;
  esac
}

# build_env_value <key>: its value in $BUILD_ENV.
build_env_value() {
  sed -n "s/^$1=//p" "$BUILD_ENV" | tail -n 1
}

# grow_build_results: settings from before app images could take 4 GB keep
# a results area of 1 GB, which holds no larger image. It grows to 4 GB, or
# 2 GB, when the build disk has the room (the slots, images, sources, one
# cache and the results must fit on it together, see ownpanel-build-setup).
grow_build_results() {
  local disk slots ws images sources cache res
  [ "$(build_env_value OWNPANEL_BUILD_RESULTS_SIZE)" = 1G ] || return 0
  disk=$(size_g "$(build_env_value OWNPANEL_BUILD_DISK_SIZE)" down) || return 0
  ws=$(size_g "$(build_env_value OWNPANEL_BUILD_WORKSPACE_SIZE)") || return 0
  images=$(size_g "$(build_env_value OWNPANEL_BUILD_IMAGES_SIZE)") || return 0
  sources=$(size_g "$(build_env_value OWNPANEL_BUILD_SOURCES_SIZE)") || return 0
  cache=$(size_g "$(build_env_value OWNPANEL_BUILD_CACHE_SIZE)") || return 0
  slots=$(build_env_value OWNPANEL_BUILD_SLOTS)
  [[ $slots =~ ^[0-9]{1,2}$ ]] || return 0
  for res in 4 2; do
    if [ $((slots * ws + images + sources + cache + res)) -le "$disk" ]; then
      set_build_env_value OWNPANEL_BUILD_RESULTS_SIZE "${res}G"
      say "Builds: the area for finished images grows to ${res} GB (app images may take up to 4 GB)."
      return 0
    fi
  done
}

build_env_content() {
  cat <<EOF
# Settings of the build environment; see the Configuration page of the
# ownpanel wiki. install.sh keeps this file on upgrades. Apply a change with:
#   systemctl restart ownpanel-build-setup ownpanel-build
# Changing OWNPANEL_BUILD_DISK_SIZE makes a new build disk (the caches go).
OWNPANEL_BUILDS=on
OWNPANEL_BUILD_DISK_SIZE=$bd_disk
OWNPANEL_BUILD_SLOTS=$bd_slots
OWNPANEL_BUILD_WORKSPACE_SIZE=$bd_workspace
OWNPANEL_BUILD_CACHE_SIZE=1G
OWNPANEL_BUILD_CACHES=100
OWNPANEL_BUILD_IMAGES_SIZE=3G
OWNPANEL_BUILD_SOURCES_SIZE=1G
OWNPANEL_BUILD_RESULTS_SIZE=$bd_results
EOF
}

# set_build_env_value <key> <value>: in $BUILD_ENV, replaced or added.
set_build_env_value() {
  if grep -q "^$1=" "$BUILD_ENV"; then
    sed -i "s|^$1=.*|$1=$2|" "$BUILD_ENV"
  else
    printf '%s=%s\n' "$1" "$2" >>"$BUILD_ENV"
  fi
}

# setup_builds: packages, user, settings, units; then the build disk and
# the service start. Every failure ends in builds_unavailable, never in die.
setup_builds() {
  if [ "$builds_ok" != 1 ]; then
    if [ "$builds_reason" = off ] && [ -f "$BUILD_ENV" ]; then
      set_build_env_value OWNPANEL_BUILDS off
    elif [ "$builds_reason" = off ]; then
      install -d -m 0755 "$ETC"
      printf '%s\n' "# Building sites is turned off (install.sh --builds turns it on)." "OWNPANEL_BUILDS=off" >"$BUILD_ENV"
    fi
    builds_unavailable "$builds_reason" "$builds_detail"
    local s
    for s in ownpanel-build-resolvers.path ownpanel-build-setup.service; do
      if [ -f "$UNITS/$s" ]; then
        systemctl disable --now "$s" 2>&1 | grep -v '^Removed' || true
      fi
    done
    return 0
  fi
  step "Setting up builds"
  if ! install_build_packages; then
    builds_unavailable install "the packages for builds (${BUILD_PACKAGES[*]}) could not be installed; see the output above"
    return 0
  fi
  if ! podman_version_ok; then
    builds_unavailable runtime "Podman ${podman_version:-is missing}; builds need 4.3 or newer"
    return 0
  fi
  ensure_subids
  install -d -m 0755 -o root -g root "$BUILD_BASE"
  install -d -m 0700 -o "$BUILD_USER" -g "$BUILD_USER" "$BUILD_HOME"
  if [ "$(getent passwd "$BUILD_USER" | cut -d: -f6)" != "$BUILD_HOME" ]; then
    usermod -d "$BUILD_HOME" "$BUILD_USER"
  fi
  if [ ! -f "$BUILD_ENV" ] || ! grep -q '^OWNPANEL_BUILD_DISK_SIZE=' "$BUILD_ENV"; then
    if ! build_defaults; then
      builds_unavailable disk "$builds_detail"
      return 0
    fi
    build_env_content >"$BUILD_ENV.new" && chmod 0644 "$BUILD_ENV.new" && mv -f "$BUILD_ENV.new" "$BUILD_ENV"
  else
    set_build_env_value OWNPANEL_BUILDS on
    if [ -n "$opt_build_disk" ]; then set_build_env_value OWNPANEL_BUILD_DISK_SIZE "$opt_build_disk"; fi
    grow_build_results
  fi

  install -m 0755 "$src/deploy/ownpanel-build-setup" "$LIB/"
  local u why
  for u in "${BUILD_UNITS[@]}"; do
    install -m 0644 "$src/deploy/$u" "$UNITS/"
  done
  install -d -m 0755 "$NFT_DROPIN_DIR"
  install -m 0644 "$src/deploy/nftables-ownpanel-build.conf" "$NFT_DROPIN"
  systemctl daemon-reload
  systemctl enable "${BUILD_ENABLE[@]}" 2>&1 | grep -v '^Created symlink' || true
  # Restarting the setup stops the build service (it is bound to it); both
  # start again with the new binary and settings.
  if ! systemctl restart ownpanel-build-setup.service; then
    why=$(journalctl --no-pager -o cat -u ownpanel-build-setup.service -n 20 2>/dev/null | grep 'ownpanel-build-setup:' | tail -n 1 | sed 's/^ownpanel-build-setup: //')
    case $why in
      *"free space"* | *"loop"* | *"build disk"* | *"fallocate"* | *DISK_SIZE*) builds_unavailable disk "${why:-the build disk could not be set up}" ;;
      *"packet filter"* | *nft*) builds_unavailable network "${why:-the packet filter for builds could not be set up}" ;;
      *) builds_unavailable install "${why:-ownpanel-build-setup failed (journalctl -u ownpanel-build-setup)}" ;;
    esac
    return 0
  fi
  if ! systemctl restart ownpanel-build.service; then
    builds_unavailable install "the build service did not start (journalctl -u ownpanel-build)"
    return 0
  fi
  systemctl restart ownpanel-build-resolvers.path || warn "ownpanel-build-resolvers.path did not start: changed name servers of this server reach builds only after a restart of ownpanel-build-setup"
  write_build_state ready
  say "Builds: up to $(sed -n 's/^OWNPANEL_BUILD_SLOTS=//p' "$BUILD_ENV") at a time, $(sed -n 's/^OWNPANEL_BUILD_DISK_SIZE=//p' "$BUILD_ENV") of disk reserved (Podman $podman_version)."
  say "The build images are fetched in the background; the panel shows when builds are ready."
}

# remove_builds: the build services, their units and the build disk (it only
# holds caches and images). The user and the settings go with --purge.
remove_builds() {
  local s
  for s in ownpanel-build-resolvers.path ownpanel-build-resolvers.service ownpanel-build.service ownpanel-build-setup.service; do
    if [ -f "$UNITS/$s" ]; then
      systemctl disable --now "$s" 2>&1 | grep -v '^Removed' || true
      rm -f -- "${UNITS:?}/${s:?}"
      say "Removed $s"
    fi
  done
  if [ -f "$NFT_DROPIN" ]; then
    rm -f -- "${NFT_DROPIN:?}"
    rmdir "$NFT_DROPIN_DIR" 2>/dev/null || true
  fi
  if command -v nft >/dev/null; then nft delete table inet ownpanel_build 2>/dev/null || true; fi
  if mountpoint -q "$BUILD_BASE/work" 2>/dev/null; then umount "$BUILD_BASE/work" || umount -l "$BUILD_BASE/work" || true; fi
  # The setup's folder in /run outlives the unit (RuntimeDirectoryPreserve).
  rm -rf -- /run/ownpanel-build-setup
  if [ -e "$BUILD_BASE/disk.img" ]; then
    rm -f -- "${BUILD_BASE:?}/disk.img"
    say "Removed the build disk $BUILD_BASE/disk.img (it only held build caches and images)"
  fi
}

# ---------------------------------------------------------------------------
# Apps. Sites may run a program of their own (#32) that keeps running and
# answers requests: code nobody reviewed, so every app runs in a container
# (rootless Podman) as the user ownpanel-apps, never as the panel's user,
# the build user or root, with a range of user ids of its own. Root's part
# is done here and by ownpanel-apps-setup.service (the app disk with its
# quotas, and the packet filter that keeps apps away from the server and
# lets only Caddy reach them; see deploy/ownpanel-apps-setup). A server that
# cannot run apps still gets the panel: apps are then reported as
# unavailable, with the reason in $APPS_STATE, which the panel reads.

# plan_apps decides whether the app service is set up. Sets apps_ok (1 or
# 0) and, when not, apps_reason (a code the panel knows) and apps_detail.
plan_apps() {
  apps_ok=0
  apps_reason=""
  apps_detail=""
  local want=on id version major n
  if [ -n "$opt_apps" ]; then
    want=$opt_apps
  elif [ -f "$APPS_ENV" ] && grep -q '^OWNPANEL_APPS=off$' "$APPS_ENV"; then
    want=off
  fi
  if [ "$want" = off ]; then
    apps_reason=off
    apps_detail="turned off with install.sh --no-apps (install.sh --apps turns it on)"
    return 0
  fi
  # shellcheck disable=SC1091
  id=$(. /etc/os-release && echo "${ID:-}")
  # shellcheck disable=SC1091
  version=$(. /etc/os-release && echo "${VERSION_ID:-}")
  major=${version%%.*}
  if [ "$id" = ubuntu ] && [ "$major" -lt 24 ]; then
    apps_reason=system
    apps_detail="Ubuntu $version ships Podman 3.4; apps need Podman 4.3 or newer (Ubuntu 24.04 or newer, or Debian 12 or newer)"
    return 0
  fi
  if [ "$(stat -fc %T /sys/fs/cgroup 2>/dev/null)" != cgroup2fs ]; then
    apps_reason=system
    apps_detail="the system does not use control groups version 2, which the limits of apps need"
    return 0
  fi
  n=$(cat /proc/sys/user/max_user_namespaces 2>/dev/null || echo 0)
  if ! [[ $n =~ ^[0-9]+$ ]] || [ "$n" -lt 1000 ] ||
    [ "$(cat /proc/sys/kernel/unprivileged_userns_clone 2>/dev/null || echo 1)" != 1 ]; then
    apps_reason=system
    apps_detail="user namespaces are turned off in this kernel (user.max_user_namespaces / kernel.unprivileged_userns_clone)"
    return 0
  fi
  if [ ! -e /dev/loop-control ] && ! modprobe loop 2>/dev/null; then
    apps_reason=disk
    apps_detail="loop devices are not available (is this server itself a container?)"
    return 0
  fi
  apps_ok=1
}

# write_apps_state <ready|unavailable> [reason] [detail]
write_apps_state() {
  install -d -m 0755 "$ETC"
  {
    echo "# Written by install.sh: whether running apps was set up on this server."
    echo "state=$1"
    echo "reason=${2:-}"
    echo "detail=$(printf '%s' "${3:-}" | tr -d '\n\r' | cut -c1-300)"
  } >"$APPS_STATE.new"
  chmod 0644 "$APPS_STATE.new"
  mv -f "$APPS_STATE.new" "$APPS_STATE"
}

# apps_unavailable <reason> <detail>: the app service is stopped and the
# reason recorded. Never stops the install, and never the apps that run:
# only --no-apps, a system that cannot run them and --uninstall do that
# (ownpanel-apps-setup teardown); the runtime keeps checking the filter.
apps_unavailable() {
  warn "running apps is not available on this server: $2"
  if [ -f "$UNITS/ownpanel-apps.service" ]; then
    systemctl disable --now ownpanel-apps.service 2>&1 | grep -v '^Removed' || true
  fi
  write_apps_state unavailable "$1" "$2"
}

# apps_sizes <disk in GB>: the quotas of an app disk of that size: 20 apps
# of 128 MB (their logs), 64 MB for the state, a quarter of the disk for
# the apps' data, the rest (less 3 % for the file system) for images. Sets
# ad_max, ad_app, ad_data and ad_images (MB).
apps_sizes() {
  local disk_mb=$(($1 * 1024))
  ad_max=20
  ad_app=128
  ad_data=$((disk_mb / 4))
  ad_images=$((disk_mb * 97 / 100 - ad_max * ad_app - 64 - ad_data))
}

# apps_defaults: the settings of a new app disk, from the disk of this
# server. Sets ad_disk and ad_* or returns 1 with apps_detail set.
apps_defaults() {
  local total_kb avail_kb disk_g max_g
  total_kb=$(df -Pk "$APPS_BASE" | awk 'NR == 2 { print $2 }')
  avail_kb=$(df -Pk "$APPS_BASE" | awk 'NR == 2 { print $4 }')
  if [ -n "$opt_apps_disk" ]; then
    case $opt_apps_disk in
      *T) disk_g=$((${opt_apps_disk%T} * 1024)) ;;
      *) disk_g=${opt_apps_disk%G} ;;
    esac
  else
    disk_g=$((total_kb * 10 / 100 / 1024 / 1024))
    [ "$disk_g" -ge 6 ] || disk_g=6
    [ "$disk_g" -le 64 ] || disk_g=64
  fi
  max_g=$((avail_kb / 1024 / 1024 - 4))
  if [ -z "$opt_apps_disk" ] && [ "$disk_g" -gt "$max_g" ]; then disk_g=$max_g; fi
  if [ "$disk_g" -lt 4 ] || [ "$disk_g" -gt "$max_g" ]; then
    apps_detail="not enough free disk space: apps need ${disk_g} GB (at least 4 GB) and 4 GB more must stay free; $((avail_kb / 1024 / 1024)) GB are free"
    return 1
  fi
  ad_disk=${disk_g}G
  apps_sizes "$disk_g"
}

apps_env_content() {
  cat <<END
# Settings of the app service; see the Configuration page of the ownpanel
# wiki. install.sh keeps this file on upgrades. Apply a change with:
#   systemctl restart ownpanel-apps-setup ownpanel-apps
# OWNPANEL_APPS_DISK_SIZE can grow (the disk keeps its content), not shrink.
# The images, the state (64M), OWNPANEL_APPS_MAX apps of OWNPANEL_APP_SIZE
# (their logs) and the room for the apps' data (OWNPANEL_APPS_DATA_SIZE, the
# limits of every app's data together) must fit on the disk together.
OWNPANEL_APPS=on
OWNPANEL_APPS_DISK_SIZE=$ad_disk
OWNPANEL_APPS_MAX=$ad_max
OWNPANEL_APP_SIZE=${ad_app}M
OWNPANEL_APPS_IMAGES_SIZE=${ad_images}M
OWNPANEL_APPS_DATA_SIZE=${ad_data}M
OWNPANEL_APPS_PORTS=20000-20999
# Ports databases may be exposed on, on every address of this server
# (TLS only, the networks each database allows); empty: none. A firewall
# in front of the server must open them too.
OWNPANEL_APPS_PUBLIC_PORTS=$DB_PUBLIC_PORTS_DEFAULT
END
}

# set_db_public: --db-public-ports and --no-db-public replace the stored
# range; settings from before #240 get the default.
set_db_public() {
  case $opt_db_public in
    off) set_apps_env_value OWNPANEL_APPS_PUBLIC_PORTS "" ;;
    "") grep -q '^OWNPANEL_APPS_PUBLIC_PORTS=' "$APPS_ENV" || set_apps_env_value OWNPANEL_APPS_PUBLIC_PORTS "$DB_PUBLIC_PORTS_DEFAULT" ;;
    *) set_apps_env_value OWNPANEL_APPS_PUBLIC_PORTS "$opt_db_public" ;;
  esac
}

# set_apps_env_value <key> <value>: in $APPS_ENV, replaced or added.
set_apps_env_value() {
  if grep -q "^$1=" "$APPS_ENV"; then
    sed -i "s|^$1=.*|$1=$2|" "$APPS_ENV"
  else
    printf '%s=%s\n' "$1" "$2" >>"$APPS_ENV"
  fi
}

# grow_apps_disk: --apps-disk on an upgrade grows the disk (with the default
# quotas the images get the new space); a smaller size is refused, the disk
# holds what should run.
grow_apps_disk() {
  local cur new_g cur_g
  cur=$(sed -n 's/^OWNPANEL_APPS_DISK_SIZE=//p' "$APPS_ENV")
  case $opt_apps_disk in *T) new_g=$((${opt_apps_disk%T} * 1024)) ;; *) new_g=${opt_apps_disk%G} ;; esac
  case $cur in *T) cur_g=$((${cur%T} * 1024)) ;; *G) cur_g=${cur%G} ;; *) cur_g=0 ;; esac
  if [ "$new_g" -lt "$cur_g" ]; then
    warn "--apps-disk $opt_apps_disk is smaller than the app disk ($cur); it cannot shrink and stays as it is"
    return 0
  fi
  [ "$new_g" -gt "$cur_g" ] || return 0
  if apps_default_sizes; then
    apps_sizes "$new_g"
    set_apps_env_value OWNPANEL_APPS_IMAGES_SIZE "${ad_images}M"
    set_apps_env_value OWNPANEL_APPS_DATA_SIZE "${ad_data}M"
  fi
  set_apps_env_value OWNPANEL_APPS_DISK_SIZE "${new_g}G"
}

# apps_default_sizes: the number and size of apps in $APPS_ENV are the
# defaults (the images and the data then follow the size of the disk).
apps_default_sizes() {
  [ "$(sed -n 's/^OWNPANEL_APPS_MAX=//p' "$APPS_ENV")" = 20 ] && [ "$(sed -n 's/^OWNPANEL_APP_SIZE=//p' "$APPS_ENV")" = 128M ]
}

# add_apps_data_size: settings from before the apps' data had room of their
# own (#147) get it. With the default sizes the disk is split again (a
# quarter for data, the images get less); otherwise the data gets 1 GB,
# taken from the images while they keep at least 256 MB. Returns 1 with
# apps_detail set when there is no room.
add_apps_data_size() {
  local disk cur_g images
  grep -q '^OWNPANEL_APPS_DATA_SIZE=' "$APPS_ENV" && return 0
  disk=$(sed -n 's/^OWNPANEL_APPS_DISK_SIZE=//p' "$APPS_ENV")
  case $disk in *T) cur_g=$((${disk%T} * 1024)) ;; *G) cur_g=${disk%G} ;; *) cur_g=0 ;; esac
  if apps_default_sizes && [ "$cur_g" -ge 4 ]; then
    apps_sizes "$cur_g"
    set_apps_env_value OWNPANEL_APPS_IMAGES_SIZE "${ad_images}M"
    set_apps_env_value OWNPANEL_APPS_DATA_SIZE "${ad_data}M"
    say "Apps' data: ${ad_data} MB of the app disk (the images keep ${ad_images} MB)."
    return 0
  fi
  images=$(sed -n 's/^OWNPANEL_APPS_IMAGES_SIZE=\([0-9]*\)M$/\1/p' "$APPS_ENV")
  if [ -z "$images" ] || [ "$images" -lt $((1024 + 256)) ]; then
    apps_detail="the app disk has no room for the apps' data: set OWNPANEL_APPS_DATA_SIZE in $APPS_ENV (and lower OWNPANEL_APPS_IMAGES_SIZE or raise OWNPANEL_APPS_DISK_SIZE), then run install.sh again"
    return 1
  fi
  set_apps_env_value OWNPANEL_APPS_IMAGES_SIZE "$((images - 1024))M"
  set_apps_env_value OWNPANEL_APPS_DATA_SIZE 1024M
  say "Apps' data: 1024 MB, taken from the images (now $((images - 1024)) MB)."
}

# setup_apps: packages, user, settings, units; then the app disk and the
# service start. Every failure ends in apps_unavailable, never in die.
setup_apps() {
  if [ "$apps_ok" != 1 ]; then
    if [ "$apps_reason" = off ] && [ -f "$APPS_ENV" ]; then
      set_apps_env_value OWNPANEL_APPS off
    elif [ "$apps_reason" = off ]; then
      install -d -m 0755 "$ETC"
      printf '%s\n' "# Running apps is turned off (install.sh --apps turns it on)." "OWNPANEL_APPS=off" >"$APPS_ENV"
    fi
    apps_unavailable "$apps_reason" "$apps_detail"
    if [ -x "$LIB/ownpanel-apps-setup" ] && [ -f "$UNITS/ownpanel-apps-setup.service" ]; then
      "$LIB/ownpanel-apps-setup" teardown || true
    fi
    local s
    for s in ownpanel-apps-data.path ownpanel-apps-public.path ownpanel-apps-resolvers.path ownpanel-apps-setup.service; do
      if [ -f "$UNITS/$s" ]; then
        systemctl disable --now "$s" 2>&1 | grep -v '^Removed' || true
      fi
    done
    return 0
  fi
  step "Setting up apps"
  if ! install_build_packages; then
    apps_unavailable install "the packages for apps (${BUILD_PACKAGES[*]}) could not be installed; see the output above"
    return 0
  fi
  if ! podman_version_ok; then
    apps_unavailable runtime "Podman ${podman_version:-is missing}; apps need 4.3 or newer"
    return 0
  fi
  add_subids "$APPS_USER" $((APPS_MAX_LIMIT * 65536))
  # 0711: the apps' id ranges must pass through it (their data and the
  # sockets of databases are mounted into containers from below it), but
  # nobody needs to list it. The panel, Caddy and the backup do not even
  # see it (InaccessiblePaths= in their units).
  install -d -m 0711 -o root -g root "$APPS_BASE"
  install -d -m 0700 -o "$APPS_USER" -g "$APPS_USER" "$APPS_HOME"
  if [ "$(getent passwd "$APPS_USER" | cut -d: -f6)" != "$APPS_HOME" ]; then
    usermod -d "$APPS_HOME" "$APPS_USER"
  fi
  if [ ! -f "$APPS_ENV" ] || ! grep -q '^OWNPANEL_APPS_DISK_SIZE=' "$APPS_ENV"; then
    if ! apps_defaults; then
      apps_unavailable disk "$apps_detail"
      return 0
    fi
    apps_env_content >"$APPS_ENV.new" && chmod 0644 "$APPS_ENV.new" && mv -f "$APPS_ENV.new" "$APPS_ENV"
    set_db_public
  else
    set_db_public
    set_apps_env_value OWNPANEL_APPS on
    if ! add_apps_data_size; then
      apps_unavailable disk "$apps_detail"
      return 0
    fi
    if [ -n "$opt_apps_disk" ]; then grow_apps_disk; fi
  fi

  install -m 0755 "$src/deploy/ownpanel-apps-setup" "$LIB/"
  local u why runtime_restart=0 runtime_was_active=0
  # The runtime unit holds every app: it is restarted (and with it every
  # app) only when its unit file changed. Its new code it gets in place
  # (runtime_reload); everything else is replaced while the apps run.
  if systemctl is-active --quiet ownpanel-apps-runtime.service; then
    runtime_was_active=1
    cmp -s "$src/deploy/ownpanel-apps-runtime.service" "$UNITS/ownpanel-apps-runtime.service" || runtime_restart=1
  fi
  for u in "${APPS_UNITS[@]}"; do
    install -m 0644 "$src/deploy/$u" "$UNITS/"
  done
  install -d -m 0755 "$NFT_DROPIN_DIR"
  install -m 0644 "$src/deploy/nftables-ownpanel-apps.conf" "$NFT_APPS_DROPIN"
  systemctl daemon-reload
  systemctl enable "${APPS_ENABLE[@]}" 2>&1 | grep -v '^Created symlink' || true
  # A start limit hit earlier (many restarts) must not keep the units down.
  systemctl reset-failed ownpanel-apps.service ownpanel-apps-runtime.service ownpanel-apps-setup.service 2>/dev/null || true
  # Starting the setup again re-applies the filter (in one transaction) and
  # the quotas while the apps keep running.
  if ! systemctl restart ownpanel-apps-setup.service; then
    why=$(journalctl --no-pager -o cat -u ownpanel-apps-setup.service -n 20 2>/dev/null | grep 'ownpanel-apps-setup:' | tail -n 1 | sed 's/^ownpanel-apps-setup: //')
    case $why in
      *"free space"* | *"loop"* | *"app disk"* | *"fallocate"* | *DISK_SIZE*) apps_unavailable disk "${why:-the app disk could not be set up}" ;;
      *"packet filter"* | *nft*) apps_unavailable network "${why:-the packet filter for apps could not be set up}" ;;
      *) apps_unavailable install "${why:-ownpanel-apps-setup failed (journalctl -u ownpanel-apps-setup)}" ;;
    esac
    return 0
  fi
  if [ "$runtime_restart" = 1 ]; then
    say "The app runtime changed: every app restarts once."
    systemctl stop ownpanel-apps.service 2>/dev/null || true
    systemctl restart ownpanel-apps-runtime.service || true
  elif [ "$runtime_was_active" = 1 ] && ! runtime_current; then
    systemctl stop ownpanel-apps.service 2>/dev/null || true
    runtime_reload
  fi
  if ! systemctl start ownpanel-apps-runtime.service; then
    apps_unavailable install "the app runtime did not start (journalctl -u ownpanel-apps-runtime)"
    return 0
  fi
  # The app service is replaced; it adopts the running apps.
  if ! systemctl restart ownpanel-apps.service; then
    apps_unavailable install "the app service did not start (journalctl -u ownpanel-apps)"
    return 0
  fi
  systemctl restart ownpanel-apps-resolvers.path || warn "ownpanel-apps-resolvers.path did not start: changed name servers of this server reach apps only after a restart of ownpanel-apps-setup"
  systemctl restart ownpanel-apps-data.path || warn "ownpanel-apps-data.path did not start: new limits of the apps' data are set only at the next start of ownpanel-apps-setup"
  systemctl start ownpanel-apps-data.service || warn "the limits of the apps' data could not be set (journalctl -u ownpanel-apps-data)"
  systemctl restart ownpanel-apps-public.path || warn "ownpanel-apps-public.path did not start: the networks allowed on the public ports of databases change only at the next start of ownpanel-apps-setup"
  write_apps_state ready
  say "Apps: up to $(sed -n 's/^OWNPANEL_APPS_MAX=//p' "$APPS_ENV"), $(sed -n 's/^OWNPANEL_APPS_DISK_SIZE=//p' "$APPS_ENV") of disk reserved (Podman $podman_version)."
  local public
  public=$(sed -n 's/^OWNPANEL_APPS_PUBLIC_PORTS=//p' "$APPS_ENV")
  if [ -n "$public" ]; then
    say "Databases can be exposed on ports $public (TLS only). If a firewall sits in front of this server (ufw, your provider's), open those ports there too."
  fi
}

# runtime_current: the running app runtime runs the installed binary. The
# kernel says which file the process runs (/proc/PID/exe, the same file or
# one that was replaced); nothing the app user can write is read.
runtime_current() {
  local pid
  pid=$(systemctl show -p MainPID --value ownpanel-apps-runtime.service 2>/dev/null)
  [[ $pid =~ ^[1-9][0-9]*$ ]] || return 1
  [ "$(stat -L -c %d:%i "/proc/$pid/exe" 2>/dev/null)" = "$(stat -L -c %d:%i "$BIN/ownpaneld")" ]
}

# runtime_reload: the app runtime re-executes the installed binary (the
# same process, in the same control group): its code is current and every
# app keeps running. If it does not within 90 seconds, it is restarted,
# and every app with it.
runtime_reload() {
  local n
  systemctl reload ownpanel-apps-runtime.service 2>/dev/null || true
  for ((n = 0; n < 90; n++)); do
    runtime_current && return 0
    sleep 1
  done
  warn "the app runtime did not take its new version in place; restarting it (every app restarts once)"
  systemctl restart ownpanel-apps-runtime.service || true
}

# remove_apps: every app stops, the packet filter goes and the app disk is
# unmounted (ownpanel-apps-setup teardown, in that order), then the units.
# The disk (what should run, and the apps' images) is kept for a later
# install; --purge deletes it with the user.
remove_apps() {
  local s
  if [ -x "$LIB/ownpanel-apps-setup" ]; then
    "$LIB/ownpanel-apps-setup" teardown || warn "stopping every app did not finish; see above"
  fi
  for s in ownpanel-apps-data.path ownpanel-apps-data.service ownpanel-apps-public.path ownpanel-apps-public.service ownpanel-apps-resolvers.path ownpanel-apps-resolvers.service ownpanel-apps.service ownpanel-apps-runtime.service ownpanel-apps-setup.service; do
    if [ -f "$UNITS/$s" ]; then
      systemctl disable --now "$s" 2>&1 | grep -v '^Removed' || true
      rm -f -- "${UNITS:?}/${s:?}"
      say "Removed $s"
    fi
  done
  if [ -f "$NFT_APPS_DROPIN" ]; then
    rm -f -- "${NFT_APPS_DROPIN:?}"
    rmdir "$NFT_DROPIN_DIR" 2>/dev/null || true
  fi
  if command -v nft >/dev/null; then nft delete table inet ownpanel_apps 2>/dev/null || true; fi
  if mountpoint -q "$APPS_BASE/data" 2>/dev/null; then umount "$APPS_BASE/data" || umount -l "$APPS_BASE/data" || true; fi
  if mountpoint -q "$APPS_BASE/work" 2>/dev/null; then umount "$APPS_BASE/work" || umount -l "$APPS_BASE/work" || true; fi
  # The setup's folder in /run outlives the unit (RuntimeDirectoryPreserve).
  rm -rf -- /run/ownpanel-apps-setup
}

do_install() {
  check_system
  read_installed
  channel=${opt_channel:-${old_channel:-stable}}
  if [ -n "$opt_version" ]; then
    case $opt_version in nightly*) channel=nightly ;; *) channel=stable ;; esac
  fi

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  get_release
  choose_settings
  plan_builds
  plan_apps
  plan_changes

  if [ "$installed" = 1 ] && [ "${#changes[@]}" -eq 0 ]; then
    step "ownpanel $new_version is already installed with these settings; nothing to change"
    retire_mail
    systemctl enable --now "${SERVICES[@]}" 2>&1 | grep -v '^Created symlink' || true
    if [ "$builds_ok" = 1 ] && [ -f "$UNITS/ownpanel-build.service" ]; then
      systemctl start ownpanel-build-setup.service ownpanel-build.service ownpanel-build-resolvers.path 2>/dev/null || true
    fi
    if [ "$apps_ok" = 1 ] && [ -f "$UNITS/ownpanel-apps.service" ]; then
      systemctl start ownpanel-apps-setup.service ownpanel-apps-runtime.service ownpanel-apps.service ownpanel-apps-resolvers.path ownpanel-apps-data.path ownpanel-apps-public.path 2>/dev/null || true
    fi
    wait_ready
    print_result
    return 0
  fi

  step "Plan ($os_name, linux/$arch)"
  printf '  %s\n' "${changes[@]}"
  [ "$installed" = 0 ] && say "  settings: OWNPANELD_ARGS=$new_args"
  [ "$installed" = 1 ] && say "  Your data in $DATA is kept. The services restart; sites are offline for a few seconds."
  check_ports

  install_files
  setup_builds
  setup_apps
  open_firewall
  wait_ready
  print_result
  mail_notice
}

do_uninstall() {
  if [ "$opt_purge" = 1 ]; then
    say "This removes ownpanel and DELETES all its data: every site, the database,"
    say "certificates and the secret key in $DATA, and the settings in $ETC."
    [ -d "$MAIL_DATA" ] && say "It also deletes $MAIL_DATA, the stored mail an older version with e-mail left here."
    if [ "$opt_yes" = 0 ]; then
      interactive || die "--purge deletes all data; add --yes to confirm (questions are not asked when the script is piped in)"
      confirm "Delete everything?" n || die "cancelled; nothing was changed"
    fi
  fi

  step "Removing ownpanel"
  local s
  for s in ownpanel-update.path ownpanel-update.timer ownpanel-update.service \
    ownpanel-backup.path ownpanel-backup.timer ownpanel-backup.service; do
    if [ -f "$UNITS/$s" ]; then
      systemctl disable --now "$s" 2>&1 | grep -v '^Removed' || true
      rm -f "$UNITS/$s"
      say "Removed $s"
    fi
  done
  remove_builds
  remove_apps
  # ownpanel-mail: the mail service an older version with e-mail installed.
  for s in ownpaneld ownpanel-mail ownpanel-caddy; do
    if [ -f "$UNITS/$s.service" ]; then
      systemctl disable --now "$s" 2>&1 | grep -v '^Removed' || true
      rm -f "$UNITS/$s.service"
      say "Removed service $s"
    fi
  done
  # The link an update kept while the mail unit was already gone (see
  # retire_mail); it points at nothing.
  if [ -L "$UNITS/multi-user.target.wants/$MAIL_UNIT" ] && [ ! -e "$UNITS/multi-user.target.wants/$MAIL_UNIT" ]; then
    rm -f -- "$UNITS/multi-user.target.wants/$MAIL_UNIT"
  fi
  systemctl daemon-reload 2>/dev/null || true
  for s in ownpaneld caddy; do
    if [ -f "$BIN/$s" ]; then
      rm -f "$BIN/$s"
      say "Removed $BIN/$s"
    fi
  done
  if [ -d "$LIB" ]; then
    rm -rf "$LIB"
    say "Removed $LIB"
  fi
  # The scheduled backups' settings there are a sealed copy of what the
  # database holds; the panel writes them again when it starts.
  if [ -d "$BACKUP_WORKER" ]; then
    rm -rf -- "${BACKUP_WORKER:?}"
    say "Removed $BACKUP_WORKER"
  fi

  if [ "$opt_purge" = 1 ]; then
    # A backup started by hand (ownpaneld backup-target) may still write
    # its cache there: stop it first and wait (at most 5 s) until it is gone.
    if id -u "$BACKUP_USER" >/dev/null 2>&1; then
      pkill -KILL -u "$BACKUP_USER" 2>/dev/null || true
      local i
      for i in 1 2 3 4 5 6 7 8 9 10; do
        pgrep -u "$BACKUP_USER" >/dev/null 2>&1 || break
        sleep 0.5
      done
    fi
    rm -rf "$DATA" "$ETC" "$UPDATE_ROOT" "$CADDY_DATA" "$BACKUP_HOME"
    say "Deleted $DATA, $CADDY_DATA, $BACKUP_HOME, $UPDATE_ROOT and $ETC"
    # Left over from older versions with e-mail.
    if [ -d "$MAIL_DATA" ]; then
      rm -rf -- "${MAIL_DATA:?}" && say "Deleted $MAIL_DATA (stored mail left by an older version)"
    fi
    if mountpoint -q "$BUILD_BASE/work" 2>/dev/null; then
      warn "$BUILD_BASE/work is still mounted; $BUILD_BASE was kept"
    elif [ -d "$BUILD_BASE" ]; then
      rm -rf -- "${BUILD_BASE:?}" && say "Deleted $BUILD_BASE"
    fi
    if id -u ownpanel >/dev/null 2>&1; then userdel ownpanel && say "Removed user ownpanel"; fi
    # Left over from older versions with e-mail.
    if id -u ownpanel-mail >/dev/null 2>&1; then userdel ownpanel-mail && say "Removed user ownpanel-mail (left by an older version)"; fi
    if getent group "$MAIL_WEB_GROUP" >/dev/null; then groupdel "$MAIL_WEB_GROUP" && say "Removed group $MAIL_WEB_GROUP (left by an older version)"; fi
    if id -u "$BUILD_USER" >/dev/null 2>&1; then
      pkill -KILL -u "$BUILD_USER" 2>/dev/null || true
      userdel "$BUILD_USER" && say "Removed user $BUILD_USER"
    fi
    if id -u "$BACKUP_USER" >/dev/null 2>&1; then
      pkill -KILL -u "$BACKUP_USER" 2>/dev/null || true
      userdel "$BACKUP_USER" && say "Removed user $BACKUP_USER"
    fi
    if getent group "$BACKUP_USER" >/dev/null; then groupdel "$BACKUP_USER" 2>/dev/null || true; fi
    if mountpoint -q "$APPS_BASE/work" 2>/dev/null || mountpoint -q "$APPS_BASE/data" 2>/dev/null; then
      warn "the app disk is still mounted ($APPS_BASE/work or $APPS_BASE/data); $APPS_BASE was kept"
    elif [ -d "$APPS_BASE" ]; then
      rm -rf -- "${APPS_BASE:?}" && say "Deleted $APPS_BASE (the app disk)"
    fi
    if id -u "$APPS_USER" >/dev/null 2>&1; then
      pkill -KILL -u "$APPS_USER" 2>/dev/null || true
      userdel "$APPS_USER" && say "Removed user $APPS_USER"
    fi
    # userdel of older shadow versions leaves the subordinate ids.
    sed -i -e "/^$BUILD_USER:/d" -e "/^$APPS_USER:/d" /etc/subuid /etc/subgid 2>/dev/null || true
    # The caddy user may belong to a Caddy package; only remove ours.
    case $(getent passwd caddy | cut -d: -f6) in
      "$DATA/caddy-home" | "$CADDY_DATA/home") userdel caddy && say "Removed user caddy" ;;
    esac
  else
    say "Kept your data in $DATA, the app disk in $APPS_BASE and the settings in $ETC."
    [ -d "$MAIL_DATA" ] && say "The stored mail an older version with e-mail left in $MAIL_DATA stays too."
    say "The user $BACKUP_USER and $BACKUP_HOME (the local cache of backups) stay too."
    say "Installing again picks them up; --uninstall --purge deletes them."
  fi
  if command -v podman >/dev/null; then
    say "Podman and the other packages installed for builds and apps were kept; remove them with"
    say "apt-get remove if nothing else uses them."
  fi
  say "Firewall rules and DNS records were not changed."
}

main() {
  parse_args "$@"
  [ "$(id -u)" = 0 ] || die "run as root, e.g. with sudo"
  if [ "$opt_uninstall" = 1 ]; then
    do_uninstall
  else
    do_install
  fi
}

# update.sh loads this file for its functions only.
if [ "${OWNPANEL_SOURCE_ONLY:-0}" != 1 ]; then
  main "$@"
  exit $?
fi
