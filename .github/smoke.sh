#!/usr/bin/env bash
# Installs a real systemd service on this machine and signs in to it. For CI.
set -euo pipefail

try() { # user
  me=$1
  setup=$(echo "smoke test passphrase" | sudo -u "$me" -H ./termindos setup)
  sudo ./install.sh --binary ./termindos --user "$me" --port 7821
  sudo ./install.sh --binary ./termindos # a plain update must keep the port

  # A broken version must be undone, even though the restart kills an installer that runs in a Termindos terminal.
  printf '#!/bin/sh\nexit 1\n' >broken
  # shellcheck disable=SC2016 # for the inner shell
  if sudo sh -c 'echo $$ >/sys/fs/cgroup/system.slice/termindos.service/cgroup.procs && exec ./install.sh --binary ./broken'; then
    echo "installed a broken version" >&2; exit 1
  fi
  while [ "$(systemctl show -p ActiveState --value termindos-update)" != inactive ]; do sleep 1; done
  cmp ./termindos /usr/local/bin/termindos
  systemctl is-active termindos.service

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
  curl -fsS -b "$jar" "$url/api/me" >me.json
  grep -q "\"user\":\"$me\"" me.json
  curl -fsS -b "$jar" "$url/api/sys" | grep -q '"procs":\[{'
  curl -fsS -b "$jar" "$url/api/places" | grep -q '"path":"/","name":"/","total":'
  sudo -u "$me" -H sh -c 'git init -q "$HOME/smoke-repo"'
  curl -fsS -b "$jar" "$url/api/git/repos" | grep -q '"branch":'
  curl -fsS -b "$jar" "$url/api/store" >store.json
  curl -fsS -b "$jar" "$url/api/github?what=me" | grep -q '"installed":true,"login":""' # the real gh, signed out
  curl -fsS -b "$jar" -d '{}' "$url/api/term" | grep -q '"id"'

  # What already runs here: services, ports, scheduled tasks and other people's projects.
  curl -fsS -b "$jar" "$url/api/services" >services.json
  grep -q '"id":"smoke-web.service"' services.json
  grep -q '"port":7899' services.json
  curl -fsS -b "$jar" "$url/api/log?kind=systemd&id=smoke-web.service" | grep -q '"text":'
  curl -fsS -b "$jar" "$url/api/projects" >projects.json
  curl -fsS -b "$jar" -d "{\"source\":\"user:$me\",\"schedule\":\"0 3 * * *\",\"command\":\"true smoke\"}" "$url/api/cron"
  sudo crontab -u "$me" -l | grep -qx '0 3 \* \* \* true smoke'
  curl -fsS -b "$jar" "$url/api/cron" | grep -q '"command":"true smoke"'
  curl -fsS -b "$jar" -d "{\"source\":\"user:$me\",\"old\":\"0 3 * * * true smoke\",\"remove\":true}" "$url/api/cron"
  if sudo crontab -u "$me" -l 2>/dev/null | grep -q smoke; then echo "the task was not removed" >&2; exit 1; fi
  if [ "$me" = root ]; then as_root; fi

  [ "$(ps -o user= -C termindos)" = "$me" ]

  sudo ./termindos update # downloads the real newest release
  [ "$(termindos version)" != dev ]
  sudo ./termindos update | grep -q "already the newest"
  curl -fsS "$url/" | grep -q "<title>Termindos"

  sudo ./install.sh --uninstall
  if systemctl is-active --quiet termindos.socket; then echo "still running after uninstall" >&2; exit 1; fi
}

# A root desktop works in a site user's folder as that user.
as_root() {
  python3 - <<'PY'
import json
p = next(p for p in json.load(open("projects.json"))["projects"] if p["path"] == "/home/siteuser/htdocs/shop")
assert p["owner"] == "siteuser" and p["repo"], p
assert [s["id"] for s in p["services"]] == ["smoke-web.service"], p
assert [x["port"] for x in p["ports"]] == [7899], p
PY
  shop=/home/siteuser/htdocs/shop
  curl -fsS -b "$jar" -X PUT --data-binary hello "$url/api/fs/raw?path=$shop/new.txt" >/dev/null
  [ "$(sudo stat -c %U $shop/new.txt)" = siteuser ]
  curl -fsS -b "$jar" "$url/api/git/status?path=$shop" | grep -q '"path":"new.txt"' # refused as root: "dubious ownership"
  before=$(systemctl show -P MainPID smoke-web)
  curl -fsS -b "$jar" -d '{"kind":"systemd","id":"smoke-web.service","op":"restart"}' "$url/api/services"
  [ "$(systemctl show -P MainPID smoke-web)" != "$before" ]
  curl -fsS -b "$jar" -d '{"source":"user:siteuser","schedule":"@daily","command":"true site"}' "$url/api/cron"
  sudo crontab -u siteuser -l | grep -qx '@daily true site'
}

# A site as a control panel would set it up: its own user, a repository and a program.
command -v crontab >/dev/null || sudo apt-get install -y cron
sudo useradd -m -s /bin/bash siteuser
sudo -u siteuser -H sh -c 'mkdir -p ~/htdocs && git init -q ~/htdocs/shop'
sudo tee /etc/systemd/system/smoke-web.service >/dev/null <<'UNIT'
[Service]
User=siteuser
WorkingDirectory=/home/siteuser/htdocs/shop
ExecStart=/usr/bin/python3 -m http.server 7899 --bind 127.0.0.1
[Install]
WantedBy=multi-user.target
UNIT
sudo systemctl daemon-reload
sudo systemctl start smoke-web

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

grep -q '"admin":"root"' me.json

# Every package the store offers must exist on this Ubuntu, and git is installed here.
python3 - <<'PY'
import json
apps = json.load(open("store.json"))
missing = [a["name"] for a in apps if not a.get("available")]
assert not missing, f"not in Ubuntu: {missing}"
assert next(a for a in apps if a["name"] == "Git").get("installed")
PY

# Without --user the installer asks. This one has no sudo rights, which it must say.
sudo useradd -m -s /bin/bash plain
sudo install -m 0755 termindos /opt/termindos-smoke # plain cannot read this folder
echo "smoke test passphrase" | sudo -u plain -H /opt/termindos-smoke setup >/dev/null
printf 'nobody-here\nplain\n' | script -qec "sudo ./install.sh --binary ./termindos --port 7821" /dev/null | tee ask.log
grep -q "no user called nobody-here" ask.log
grep -q "plain (no admin rights)" ask.log
grep -q "$(id -un) (can use sudo)" ask.log
grep -q "plain cannot use sudo" ask.log
[ "$(ps -o user= -C termindos)" = plain ]
sudo ./install.sh --binary ./termindos --user "$(id -un)" # --user alone moves the desktop and keeps the port
[ "$(ps -o user= -C termindos)" = "$(id -un)" ]
curl -fsS http://127.0.0.1:7821/ | grep -q "<title>Termindos"
sudo ./install.sh --uninstall

echo "smoke test passed"
