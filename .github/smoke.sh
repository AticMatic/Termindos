#!/usr/bin/env bash
# Installs a real systemd service on this machine and signs in to it. For CI.
set -euo pipefail

try() { # user
  me=$1
  setup=$(echo "smoke test passphrase" | sudo -u "$me" -H ./termindos setup)
  sudo ./install.sh --binary ./termindos --user "$me" --port 7821
  sudo ./install.sh --binary ./termindos # a plain update must keep the port

  code=$(SECRET=$(sed -n 's/^Two-factor secret: //p' <<<"$setup") python3 - <<'PY'
import base64, hmac, os, struct, time
d = hmac.new(base64.b32decode(os.environ["SECRET"]), struct.pack(">Q", int(time.time()) // 30), "sha1").digest()
o = d[-1] & 15
print("%06d" % ((struct.unpack(">I", d[o:o + 4])[0] & 0x7FFFFFFF) % 1000000))
PY
  )
  url=http://127.0.0.1:7821
  jar=$(mktemp)
  curl -fsS "$url/" | grep -q "<title>Termindos"
  [ "$(curl -s -o /dev/null -w '%{http_code}' "$url/api/me")" = 401 ]
  curl -fsS -c "$jar" -d "{\"password\":\"smoke test passphrase\",\"code\":\"$code\"}" "$url/api/login"
  curl -fsS -b "$jar" "$url/api/me" | grep -q "\"user\":\"$me\""
  curl -fsS -b "$jar" "$url/api/sys" | grep -q '"procs":\[{'
  curl -fsS -b "$jar" "$url/api/places" | grep -q '"path":"/","name":"/","total":'
  sudo -u "$me" -H git init -q "$(mktemp -d -p "$(getent passwd "$me" | cut -d: -f6)")"
  curl -fsS -b "$jar" "$url/api/git/repos" | grep -q '"branch":'
  curl -fsS -b "$jar" -d '{}' "$url/api/term" | grep -q '"id"'

  [ "$(ps -o user= -C termindos)" = "$me" ]

  sudo ./install.sh --uninstall
  if systemctl is-active --quiet termindos.socket; then echo "still running after uninstall" >&2; exit 1; fi
}

# A busy port must be reported before anything is installed.
python3 -m http.server 7821 --bind 127.0.0.1 >/dev/null 2>&1 &
sleep 1
if out=$(sudo ./install.sh --binary ./termindos --port 7821 2>&1); then echo "installed on a busy port" >&2; exit 1; fi
grep -q "already used" <<<"$out"
[ ! -e /etc/systemd/system/termindos.socket ]
kill $!
wait $! || true

try "$(id -un)"
try root
echo "smoke test passed"
