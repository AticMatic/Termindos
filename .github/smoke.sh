#!/usr/bin/env bash
# Installs a real systemd service on this machine and signs in to it. For CI.
set -euo pipefail
me=$(id -un)

setup=$(echo "smoke test passphrase" | ./termindos setup)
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
curl -fsS -b "$jar" -d '{}' "$url/api/term" | grep -q '"id"'

sudo ./install.sh --uninstall
if systemctl is-active --quiet termindos.socket; then echo "still running after uninstall" >&2; exit 1; fi
echo "smoke test passed"
