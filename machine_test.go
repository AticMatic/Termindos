package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func setTo[T any](t *testing.T, v *T, to T) {
	old := *v
	*v = to
	t.Cleanup(func() { *v = old })
}

const panelNginx = `
user root; # comment with ; and {
http {
  log_format main '$remote_addr "{" ;';
  map $http_upgrade $connection_upgrade { default upgrade; '' close; }
  upstream chat { server 127.0.0.1:6001; keepalive 8; }
  include sites-enabled/*.conf;
  server { listen 80 default_server; server_name _; return 444; }
}`

const phpSite = `
server { listen 80; listen 443 ssl; server_name www.shop.test; return 301 https://shop.test$request_uri; }
server {
  listen 443 ssl http2; server_name shop.test www1.shop.test;
  ssl_certificate /etc/nginx/ssl-certificates/shop.test.crt;
  root ROOT/htdocs/shop.test/public;
  access_log ROOT/logs/nginx/access.log main; error_log ROOT/logs/nginx/error.log;
  location / { proxy_pass http://127.0.0.1:8080; proxy_set_header Host $host; }
  location ~ "\.(js|css){1,2}$" { expires max; }
  location /ws { proxy_pass http://chat; proxy_set_header Upgrade $http_upgrade; }
}
server { listen 8080; server_name shop.test; root ROOT/htdocs/shop.test/public; }`

const nodeSite = `
server {
  listen 80; server_name "live.test"; root ROOT/htdocs/live.test;
  proxy_set_header Upgrade $http_upgrade;
  location / { proxy_pass http://localhost:3000/; }
  location /api { proxy_set_header Host $host; proxy_pass http://localhost:3001; }
  location /out { proxy_pass https://example.com:3002; }
}`

func TestNginxSites(t *testing.T) {
	root := t.TempDir()
	setTo(t, &fsRoot, root)
	put(t, root+"/etc/nginx/nginx.conf", panelNginx)
	put(t, root+"/etc/nginx/sites-enabled/a.conf", strings.ReplaceAll(phpSite, "ROOT", "/home/shop"))
	put(t, root+"/etc/nginx/sites-enabled/b.conf", strings.ReplaceAll(nodeSite, "ROOT", "/home/live"))
	put(t, root+"/etc/nginx/sites-enabled/c.conf", "include sites-enabled/c.conf;") // includes itself
	got := findSites()
	want := []site{
		{Name: "shop.test", Aliases: []string{"shop.test", "www1.shop.test"}, Root: "/home/shop/htdocs/shop.test/public", TLS: true,
			Logs: []string{"/home/shop/logs/nginx/access.log", "/home/shop/logs/nginx/error.log"}, Proxies: []proxy{{"/ws", 6001, true}}},
		{Name: "live.test", Aliases: []string{"live.test"}, Root: "/home/live/htdocs/live.test", Logs: []string{}, Proxies: []proxy{{"/", 3000, true}, {"/api", 3001, false}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	for _, broken := range []string{"}", "a {", `a "b`, "a\\", "{};", "${"} { // must not crash
		parseNginx(broken)
	}
}

func TestApacheSites(t *testing.T) {
	got := apacheSites(`
<VirtualHost *:443>
  ServerName app.test:443
  ServerAlias www.app.test
  DocumentRoot "/var/www/app/public"
  ErrorLog ${APACHE_LOG_DIR}/app.log
  SSLCertificateFile /none
  RewriteRule /(.*) "ws://127.0.0.1:4000/$1" [P,L]
  ProxyPass /api http://127.0.0.1:4001/
</VirtualHost>`)
	want := []site{{Name: "app.test", Aliases: []string{"app.test", "www.app.test"}, Root: "/var/www/app/public", TLS: true, Logs: []string{"/var/log/apache2/app.log"}, Proxies: []proxy{{"/", 4000, true}, {"/api", 4001, false}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestParseServices(t *testing.T) {
	units := parseUnits("Id=nginx.service\nDescription=Web\nLoadState=loaded\nActiveState=active\nSubState=running\nMainPID=61\nUnitFileState=enabled\nFragmentPath=/usr/lib/systemd/system/nginx.service\nNRestarts=0\nUser=\n\n"+
		"Id=mine.service\nDescription=a=b\nLoadState=loaded\nActiveState=failed\nSubState=failed\nMainPID=0\nFragmentPath=/etc/systemd/system/mine.service\nWorkingDirectory=!/srv/mine\nNRestarts=5\n\nId=gone.service\nLoadState=not-found\n\nId=getty.service\nLoadState=loaded\nActiveState=inactive\n", false)
	if len(units) != 3 || units[0].State != "running" || !units[0].Own || units[0].pid != 61 || units[1].State != "failed" || !units[1].Own || units[1].About != "a=b" || units[1].Restarts != 5 || units[1].Dir != "/srv/mine" || units[2].Own || units[2].State != "stopped" {
		t.Fatalf("units: %+v", units)
	}
	pm := parsePM2([]byte("[PM2] Spawning\n"+`[{"name":"chat","pm_id":0,"pid":90,"pm2_env":{"status":"online","restart_time":2,"pm_uptime":5,"pm_out_log_path":"/o","pm_err_log_path":"/e","pm_cwd":"/w","SECRET":"x"}},{"name":"bad","pm_id":1,"pid":0,"pm2_env":{"status":"errored"}}]`), "live")
	if len(pm) != 2 || pm[0].State != "running" || pm[0].User != "live" || !slices.Equal(pm[0].Logs, []string{"/o", "/e"}) || pm[1].State != "failed" {
		t.Fatalf("pm2: %+v", pm)
	}
	if parsePM2([]byte("[]"), "x") != nil {
		t.Fatal("no apps expected")
	}
	sup := parseSupervisor("work:work_00                     RUNNING   pid 77, uptime 1 day, 2:03:04\nold                              FATAL     Exited too quickly\nerror: <class 'x'>, [Errno 13]\n")
	if len(sup) != 2 || sup[0].pid != 77 || sup[0].State != "running" || sup[1].State != "failed" {
		t.Fatalf("supervisor: %+v", sup)
	}
	dock := parseDocker(`{"ID":"abc","Names":"db","Image":"postgres:17","State":"running","Status":"Up 2 hours","Ports":"0.0.0.0:5433->5432/tcp, [::]:5433->5432/tcp"}` + "\nnonsense\n")
	if len(dock) != 1 || !slices.Equal(dock[0].publish, []int{5433}) {
		t.Fatalf("docker: %+v", dock)
	}
	for id, ok := range map[string]bool{"nginx.service": true, "php8.3-fpm.service": true, "a@b.service": true, "--now.service": false, "nginx": false, "a b.service": false, "x;id.service": false} {
		if validService("systemd", id) != ok {
			t.Errorf("validService(%q) should be %v", id, ok)
		}
	}
}

// A small server: nginx, and a Node program under PM2 with a worker that listens.
func TestProjects(t *testing.T) {
	proc, home := t.TempDir(), t.TempDir()
	home, _ = filepath.EvalSymlinks(home)
	setTo(t, &procRoot, proc)
	live := home + "/htdocs/live.test"
	put(t, live+"/package.json", "{}")
	put(t, live+"/.git/HEAD", "ref: refs/heads/main\n")
	put(t, live+"/.github/workflows/ship.yml", "run: rsync -a . server:")
	put(t, home+"/htdocs/shop.test/composer.json", "{}")
	put(t, home+"/htdocs/shop.test/public/index.php", "")
	stat := func(pid, ppid int, name, group string) {
		p := proc + "/" + strconv.Itoa(pid)
		put(t, p+"/stat", strconv.Itoa(pid)+" ("+name+") S "+strconv.Itoa(ppid)+strings.Repeat(" 1", 30))
		put(t, p+"/cgroup", "0::"+group+"\n")
		put(t, p+"/fd/x", "")
	}
	stat(61, 1, "nginx", "/system.slice/nginx.service")
	stat(90, 80, "node", "/system.slice/pm2-live.service")
	stat(91, 90, "node", "/system.slice/pm2-live.service")
	for path, to := range map[string]string{"61/fd/3": "socket:[100]", "91/fd/4": "socket:[200]", "91/cwd": live, "90/cwd": live, "61/cwd": "/"} {
		if err := os.Symlink(to, proc+"/"+path); err != nil {
			t.Fatal(err)
		}
	}
	m := &machine{procs: readProcs(), Services: []service{{Kind: "systemd", ID: "nginx.service", Name: "nginx", Own: true, pid: 61}, {Kind: "pm2", ID: "0", Name: "chat", User: "live", Own: true, pid: 90}},
		Sites: []site{{Name: "live.test", Root: live, Proxies: []proxy{{"/", 3000, true}}}, {Name: "shop.test", Root: home + "/htdocs/shop.test/public"}, {Name: "dead.test", Root: "/nowhere/public"}}}
	tcp := "  sl  local_address rem_address   st\n" +
		"   0: 00000000:0050 00000000:0000 0A 0:0 00:0 0 0 0 100 1\n" +
		"   1: 0100007F:0BB8 00000000:0000 0A 0:0 00:0 0 1 0 200 1\n" +
		"   2: 0100007F:0BB8 0100007F:C001 01 0:0 00:0 0 1 0 201 1\n" +
		"   3: 0100007F:C001 0100007F:0BB8 01 0:0 00:0 0 1 0 202 1\n"
	m.connect(parseSockets(tcp, "   0: 00000000000000000000000000000000:0050 0:0 0A 0:0 00:0 0 0 0 101 1\n"))
	if len(m.Ports) != 2 || m.Ports[0].Service != "systemd//nginx.service" || m.Ports[0].Local || m.Ports[1] != (listener{Port: 3000, Local: true, Open: 1, Process: "node", PID: 91, User: m.Ports[1].User, Service: "pm2/live/0"}) {
		t.Fatalf("ports: %+v", m.Ports)
	}
	jobs := []job{{Command: "php " + home + "/htdocs/shop.test/cron.php", User: "nobody"}, {Command: "true", User: "nobody"}}
	got := gatherProjects(findRepos([]string{home}, time.Second), m, jobs, []string{home})
	if len(got) != 3 {
		t.Fatalf("got %d projects", len(got))
	}
	dead, liveP, shop := got[0], got[1], got[2]
	if dead.Path != "/nowhere/public" || shop.Path != home+"/htdocs/shop.test" || !slices.Equal(shop.Kinds, []string{"PHP"}) || len(shop.Services) != 0 {
		t.Fatalf("folders: %+v %+v", dead, shop)
	}
	if !liveP.Repo || liveP.Branch != "main" || len(liveP.Services) != 1 || liveP.Services[0].Name != "chat" || len(liveP.Ports) != 1 || len(liveP.Deploys) != 1 {
		t.Fatalf("live: %+v", liveP)
	}
	if u, _ := user.Current(); u.Uid != "0" && len(shop.Jobs) > 0 && shop.Jobs[0].Command != jobs[0].Command {
		t.Fatalf("jobs: %+v", shop.Jobs)
	}
}

func TestFindPM2(t *testing.T) {
	setTo(t, &procRoot, t.TempDir())
	const title = "PM2 v5.4.2: God Daemon (/home/live/.pm2)"
	me := strconv.Itoa(os.Getuid())
	bin := t.TempDir()
	put(t, bin+"/pm2", "")
	for pid, status := range map[int]string{
		1: "Name:\tPM2\nUid:\t" + strings.Repeat(me+"\t", 4) + "\n",
		2: "Uid:\t" + me + "\t0\t0\t0\n", // mixed rights
		3: "Uid:\t0\t0\t0\t0\n",          // says root, but not in root's place
		4: "",
	} {
		put(t, procRoot+"/"+strconv.Itoa(pid)+"/status", status)
		if err := os.Symlink(bin+"/node", procRoot+"/"+strconv.Itoa(pid)+"/exe"); err != nil {
			t.Fatal(err)
		}
	}
	got := findPM2([]process{{PID: 1, Cmd: title}, {PID: 2, Cmd: title}, {PID: 3, Cmd: title}, {PID: 4, Cmd: title}})
	if os.Getuid() == 0 {
		if len(got) != 0 {
			t.Fatalf("a program that only looks like root's PM2 was trusted: %+v", got)
		}
		return
	}
	if len(got) != 1 || got[0].uid != os.Getuid() || got[0].launcher != bin+"/pm2" || got[0].home != "/home/live/.pm2" {
		t.Fatalf("%+v", got)
	}
}

func TestReadSmall(t *testing.T) {
	pipe := t.TempDir() + "/pipe"
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSmall(pipe); err == nil {
		t.Fatal("a pipe is not a settings file")
	}
}

func TestSocketTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" && r.Header.Get("Upgrade") == "websocket" && r.Host == "live.test" {
			w.Header().Set("Connection", "Upgrade")
			w.WriteHeader(http.StatusSwitchingProtocols)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	c := start(t).login()
	if out := c.want(200, "POST", "/api/services/socket", map[string]any{"port": port, "path": "/ws", "host": "live.test"}); !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	if out := c.want(200, "POST", "/api/services/socket", map[string]any{"port": port, "path": "/no"}); !strings.Contains(out, `"status":404`) {
		t.Fatal(out)
	}
	c.want(400, "POST", "/api/services/socket", map[string]any{"port": port, "path": "/a\r\nX: y"})
	c.want(400, "POST", "/api/services/socket", map[string]any{"port": port, "path": "/", "host": "a b"})
	srv.Close()
	c.want(422, "POST", "/api/services/socket", map[string]any{"port": port, "path": "/"})
	c.want(400, "POST", "/api/services", map[string]any{"kind": "systemd", "id": "--help.service", "op": "stop"})
	c.want(400, "POST", "/api/services", map[string]any{"kind": "systemd", "id": "a.service", "op": "mask"})
}

func TestCronSchedule(t *testing.T) {
	from := time.Date(2026, 12, 28, 13, 54, 30, 0, time.UTC) // a Monday
	for s, want := range map[string]string{
		"* * * * *": "2026-12-28 13:55", "*/15 * * * *": "2026-12-28 14:00", "0 3 * * *": "2026-12-29 03:00", "30 13 * * 1": "2027-01-04 13:30",
		"0 0 1 * *": "2027-01-01 00:00", "@weekly": "2027-01-03 00:00", "0 9 * * 7": "2027-01-03 09:00", "5 4 * jan mon-fri": "2027-01-01 04:05",
		"0 0 29 2 *": "2028-02-29 00:00", "0 0 13 * 5": "2027-01-01 00:00", "10-20/5,50 14 * * *": "2026-12-28 14:10", "0 0 31 2 *": "0001-01-01 00:00",
	} {
		p, ok := parseSchedule(s)
		if got := p.next(from).Format("2006-01-02 15:04"); !ok || got != want {
			t.Errorf("%q: got %s, want %s", s, got, want)
		}
	}
	for _, s := range []string{"", "* * * *", "60 * * * *", "* * 0 * *", "*/0 * * * *", "5-1 * * * *", "a b c d e", "* * * * * *", "@never", "PATH=/bin x y z q"} {
		if validSchedule(s) {
			t.Errorf("%q should not be valid", s)
		}
	}
}

func TestCronTables(t *testing.T) {
	j, ok := parseJob("*/5 *  * * *\tshop  php artisan  schedule:run >/dev/null 2>&1", true)
	if !ok || j.Schedule != "*/5 * * * *" || j.User != "shop" || j.Command != "php artisan  schedule:run >/dev/null 2>&1" {
		t.Fatalf("%+v", j)
	}
	if j, ok := parseJob(pausedMark+"@daily backup", false); !ok || j.Enabled || j.Schedule != "@daily" || j.Command != "backup" {
		t.Fatalf("%+v", j)
	}
	for _, line := range []string{"# 1 2 3 4 5 comment", "PATH=/usr/bin:/bin", "", "SHELL = /bin/sh", "MAILTO=a b c d e f"} {
		if _, ok := parseJob(line, false); ok {
			t.Errorf("%q is not a task", line)
		}
	}
	const text = "# keep\nPATH=/bin\n0 1 * * * a\n0 2 * * * b"
	for _, x := range []struct{ old, line, want string }{
		{"", "0 3 * * * c", text + "\n0 3 * * * c\n"},
		{"0 1 * * * a", "", "# keep\nPATH=/bin\n0 2 * * * b\n"},
		{"0 2 * * * b", "0 4 * * * d", "# keep\nPATH=/bin\n0 1 * * * a\n0 4 * * * d\n"},
	} {
		if got, err := editTable(text, x.old, x.line); err != nil || got != x.want {
			t.Errorf("got %q (%v), want %q", got, err, x.want)
		}
	}
	if _, err := editTable(text, "0 9 * * * gone", "x"); err == nil {
		t.Error("changing a task that is gone must fail")
	}
	last := lastRuns("1766900101.123456 host CRON[12]: (shop) CMD (php a.php)\n1766900401.5 host CRON[13]: (shop) CMD (php a.php)\n1766900401.6 host CRON[13]: pam_unix(cron:session)\n")
	if len(last) != 1 || last["shop\x00php a.php"] != 1766900401000 {
		t.Fatalf("%v", last)
	}
}

func TestCronChange(t *testing.T) {
	bin, store := t.TempDir(), t.TempDir()+"/table"
	put(t, bin+"/crontab", "#!/bin/sh\ncase \"$*\" in -l) cat "+store+" 2>/dev/null || { echo 'no crontab for me' >&2; exit 1; };; -) cat >"+store+";; *) exit 9;; esac\n")
	os.Chmod(bin+"/crontab", 0o755)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	etc := t.TempDir()
	setTo(t, &fsRoot, etc)
	put(t, etc+"/etc/cron.d/shop", "* * * * * shop true\n")
	put(t, etc+"/etc/cron.d/x.bak", "* * * * * root no\n")
	c := start(t).login()
	const mine = "user:tester"
	c.want(204, "POST", "/api/cron", map[string]any{"source": mine, "schedule": "0 3 * * *", "command": "backup"})
	c.want(204, "POST", "/api/cron", map[string]any{"source": mine, "schedule": "@daily", "command": "second"})
	c.want(204, "POST", "/api/cron", map[string]any{"source": mine, "old": "0 3 * * * backup", "schedule": "0 3 * * *", "command": "backup", "paused": true})
	c.want(204, "POST", "/api/cron", map[string]any{"source": mine, "old": "@daily second", "remove": true})
	if b, _ := os.ReadFile(store); string(b) != pausedMark+"0 3 * * * backup\n" {
		t.Fatalf("table: %q", b)
	}
	var got struct{ Jobs []job }
	json.Unmarshal([]byte(c.want(200, "GET", "/api/cron", nil)), &got)
	if len(got.Jobs) != 2 || got.Jobs[0].User != "shop" || got.Jobs[1].Enabled {
		t.Fatalf("%+v", got.Jobs)
	}
	c.want(422, "POST", "/api/cron", map[string]any{"source": mine, "schedule": "0 3 * * *", "command": "a\n* * * * * b"})
	c.want(422, "POST", "/api/cron", map[string]any{"source": mine, "schedule": "every day", "command": "a"})
	c.want(422, "POST", "/api/cron", map[string]any{"source": mine, "old": "gone", "remove": true})
	c.want(400, "POST", "/api/cron", map[string]any{"source": mine, "remove": true})
	c.want(400, "POST", "/api/cron", map[string]any{"source": "/etc/passwd", "schedule": "@daily", "user": "root", "command": "a"})
	c.want(400, "POST", "/api/cron", map[string]any{"source": "/etc/cron.d/../passwd", "schedule": "@daily", "user": "root", "command": "a"})
	if os.Getuid() != 0 {
		c.want(400, "POST", "/api/cron", map[string]any{"source": "user:someone-else", "schedule": "@daily", "command": "a"})
	}
	c.want(204, "POST", "/api/cron", map[string]any{"source": "/etc/cron.d/shop", "old": "* * * * * shop true", "schedule": "@hourly", "user": "shop", "command": "true"})
	if b, _ := os.ReadFile(etc + "/etc/cron.d/shop"); string(b) != "@hourly shop true\n" {
		t.Fatalf("system table: %q", b)
	}
}

func TestLogTail(t *testing.T) {
	c, dir := start(t).login(), t.TempDir()
	put(t, dir+"/a.log", strings.Repeat("0123456789 line\n", 40000)+"last \xff\n")
	out := c.want(200, "GET", "/api/log?path="+dir+"/a.log", nil)
	if !strings.Contains(out, `"text":"0123456789 line`) || !strings.Contains(out, "last \uFFFD") || len(out) > 2*logBytes {
		t.Fatalf("%d bytes: %.80q", len(out), out)
	}
	if code, _ := c.req("GET", "/api/log?path="+dir, nil); code < 400 {
		t.Fatal("a folder is not a log")
	}
	c.want(400, "GET", "/api/log?kind=systemd&id=-x.service", nil)
}
