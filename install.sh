#!/usr/bin/env bash
# Installs or updates Termindos on a systemd Linux server.
set -euo pipefail

REPO=AticMatic/Termindos
BIN=/usr/local/bin/termindos
UNITS=/etc/systemd/system

usage() {
  cat <<'USAGE'
Usage: sudo bash install.sh [options]

  --domain NAME     serve HTTPS on port 443 for NAME (its DNS must point here)
  --behind-proxy    you run an HTTPS reverse proxy on this machine
  --user NAME       whose desktop this is (asked if left out)
  --port PORT       local port without --domain (default: 7820)
  --binary FILE     install this binary instead of downloading a release
  --uninstall       remove the program and service, keep the user's settings
USAGE
}

die() { echo "install: $*" >&2; exit 1; }

can_sudo() {
  [ "$(id -u "$1")" = 0 ] || [[ "$(LC_ALL=C sudo -n -l -U "$1" 2>/dev/null)" == *"may run"* ]]
}

domain="" proxy="" user="" port="" binary="" uninstall=""
while [ $# -gt 0 ]; do
  case "$1" in
    --domain | --user | --port | --binary)
      [ $# -ge 2 ] || die "$1 needs a value"
      printf -v "${1#--}" '%s' "$2"
      shift 2 ;;
    --behind-proxy) proxy=1; shift ;;
    --uninstall) uninstall=1; shift ;;
    -h | --help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done

user_given=$user
user=${user:-${SUDO_USER:-root}}

[ "$(id -u)" = 0 ] || die "run this with sudo"
command -v systemctl >/dev/null || die "systemd is required"

if [ -n "$uninstall" ]; then
  systemctl disable --now termindos.socket termindos.service 2>/dev/null || true
  rm -f "$UNITS/termindos.socket" "$UNITS/termindos.service" "$BIN" "$BIN.new" "$BIN.old"
  systemctl daemon-reload
  echo "Removed. Settings are still in ~/.config/termindos of the user who ran it."
  exit 0
fi

# Without a mode option, an existing install keeps its address and only updates, or changes its user.
old_user="" update=""
if [ -f "$UNITS/termindos.service" ]; then
  old_user=$(sed -n 's/^User=//p' "$UNITS/termindos.service")
  user=${user_given:-$old_user}
fi
if [ -n "$old_user" ] && [ -z "$domain$proxy$port" ]; then
  update=1
fi
port=${port:-7820}

# These values are written into unit files, so accept only what belongs there.
[[ -z "$domain" || "$domain" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]] || die "that is not a domain name: $domain"
[[ "$port" =~ ^[0-9]{1,5}$ ]] || die "that is not a port: $port"
[ -z "$domain" ] || [ -z "$proxy" ] || die "use either --domain or --behind-proxy"

if [ -z "$update$user_given" ] && { : </dev/tty; } 2>/dev/null; then
  echo "Whose desktop should this be? Files, terminals and Git get exactly this user's rights."
  while IFS=: read -r name _ id _ _ _ shell; do
    if [ "$id" != 0 ] && { [ "$id" -lt 1000 ] || [ "$id" -ge 65000 ]; }; then continue; fi
    case "$shell" in */nologin | */false) continue ;; esac
    if [ "$id" = 0 ]; then note="full control of the server, risky"
    elif can_sudo "$name"; then note="can use sudo"
    else note="no admin rights"; fi
    echo "  $name ($note)"
  done < <(getent passwd)
  while :; do
    read -r -p "User [$user]: " answer </dev/tty || die "no user chosen"
    if id -u -- "${answer:-$user}" >/dev/null 2>&1; then break; fi
    echo "There is no user called ${answer:-$user}."
  done
  user=${answer:-$user}
fi

[[ "$user" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || die "unsupported user name: $user"
uid=$(id -u "$user") || die "no such user: $user"
if [ "$uid" = 0 ]; then
  echo "Warning: this desktop runs as root. Whoever signs in controls the whole server, and a mistake in Files can break it." >&2
  echo "A normal user is safer: --user NAME" >&2
elif ! can_sudo "$user"; then
  group=sudo
  getent group sudo >/dev/null || group=wheel
  cat >&2 <<EOF
Warning: $user cannot use sudo, so this desktop cannot install software or change system files.
To allow it, run these as root:
  usermod -aG $group $user
  systemctl restart termindos
  passwd $user
EOF
fi

# Check before changing anything: a clash would also fight the other program for the port at boot.
if [ -z "$update" ]; then
  want=$port
  if [ -n "$domain" ]; then want=443; fi
  busy=$(ss -Hltnp "sport = :$want" | grep -vE '"(systemd|termindos)"' || true)
  if [ -n "$busy" ]; then
    echo "$busy" >&2
    [ -z "$domain" ] || die "port 443 is already used by the program above. If it is your web server, use --behind-proxy and point it at Termindos (see the README)"
    die "port $port is already used by the program above; choose another with --port"
  fi
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [ -z "$binary" ]; then
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "no release for $(uname -m); build from source and use --binary" ;;
  esac
  base="https://github.com/$REPO/releases/latest/download"
  echo "Downloading termindos-linux-$arch"
  curl -fsSL --proto '=https' -o "$tmp/termindos-linux-$arch" "$base/termindos-linux-$arch"
  curl -fsSL --proto '=https' -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"
  (cd "$tmp" && sha256sum --check --strict --ignore-missing SHA256SUMS) || die "checksum mismatch, nothing was installed"
  binary="$tmp/termindos-linux-$arch"
fi
if [ -z "$update" ]; then
  install -m 0755 "$binary" "$BIN.new"
  mv -f "$BIN.new" "$BIN" # atomic, and safe while an old version runs
fi

if ! sudo -u "$user" -H sh -c 'test -s "$HOME/.config/termindos/auth.json"'; then
  echo "Create the sign-in for $user:"
  # shellcheck disable=SC2024 # root opening the terminal here is fine
  sudo -u "$user" -H "$BIN" setup </dev/tty
fi

if [ -n "$update" ]; then
  if [ "$user" = "$old_user" ] && [[ "$binary" == "$tmp"/* ]] && cmp -s "$binary" "$BIN"; then
    echo "Termindos $("$BIN" version) is already the newest version."
    exit 0
  fi
  install -m 0755 "$binary" "$BIN.new"
  echo "Restarting Termindos. Its open terminals close now; reload the page in a few seconds."
  # A unit of its own, because the restart kills this script when it runs in a Termindos terminal.
  # It has no ${...}, which systemd would expand.
  status=0
  # shellcheck disable=SC2016 # for the inner shell
  systemd-run --quiet --wait --collect --unit=termindos-update /bin/sh -c '
    bin=$1 unit=$2 user=$3 old_user=$4
    start() {
      sed -i "s/^User=.*/User=$1/" "$unit"
      systemctl daemon-reload
      systemctl reset-failed termindos.socket termindos.service 2>/dev/null
      systemctl restart termindos.service
      sleep 3
      systemctl is-active --quiet termindos.service || return 1
      ! systemctl show -p NRestarts termindos.service | grep -q "=[1-9]" # crashed and tried again
    }
    cp -p "$bin" "$bin.old" && mv -f "$bin.new" "$bin" || exit 1
    if start "$user"; then rm -f "$bin.old"; exit 0; fi
    echo "The new version did not start. Going back to the old one."
    mv -f "$bin.old" "$bin"
    start "$old_user" && exit 3
    exit 4
  ' sh "$BIN" "$UNITS/termindos.service" "$user" "$old_user" || status=$?
  case "$status" in
    0) echo "Termindos is updated to $("$BIN" version) and runs as $user. Its address and options are unchanged." ;;
    3) die "the new version did not start, so the old one is back. See: journalctl -u termindos -u termindos-update" ;;
    *) die "the update failed. See: journalctl -u termindos -u termindos-update" ;;
  esac
  exit 0
fi

listen="127.0.0.1:$port" flags=""
if [ -n "$domain" ]; then listen=443 flags="-domain $domain"; fi
if [ -n "$proxy" ]; then flags="-behind-proxy"; fi

cat >"$UNITS/termindos.socket" <<EOF
[Unit]
Description=Termindos socket

[Socket]
ListenStream=$listen
NoDelay=true

[Install]
WantedBy=sockets.target
EOF

# No sandboxing options on purpose: this service hands its user a full shell,
# and settings such as NoNewPrivileges would break sudo in it.
cat >"$UNITS/termindos.service" <<EOF
[Unit]
Description=Termindos web desktop
Documentation=https://github.com/$REPO
Requires=termindos.socket
After=network-online.target
Wants=network-online.target

[Service]
User=$user
WorkingDirectory=~
ExecStart=$BIN serve $flags
Restart=on-failure
RestartSec=2
TimeoutStopSec=10
OOMPolicy=continue

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable --quiet termindos.socket termindos.service
systemctl stop termindos.service termindos.socket # free the old address before binding the new one
systemctl start termindos.socket termindos.service || true # checked below
sleep 1
systemctl is-active --quiet termindos.service || { journalctl -u termindos.socket -u termindos.service -n 20 --no-pager >&2; die "the service did not start"; }

echo
if [ -n "$domain" ]; then
  echo "Termindos is ready at https://$domain (allow port 443 in your firewall)."
elif [ -n "$proxy" ]; then
  echo "Termindos is ready for your proxy at http://127.0.0.1:$port."
else
  echo "Termindos is ready. From your own computer, open a tunnel:"
  echo "  ssh -N -L $port:127.0.0.1:$port $user@YOUR-SERVER"
  echo "then visit http://localhost:$port"
fi
