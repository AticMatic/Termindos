package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Everything that keeps running on the server, whoever looks after it: systemd,
// PM2, Supervisor or Docker, and the ports and connections of each.

type service struct {
	Key      string   `json:"key"`
	Kind     string   `json:"kind"`
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	About    string   `json:"about"`
	User     string   `json:"user"`
	State    string   `json:"state"` // running, stopped, failed or starting
	Detail   string   `json:"detail"`
	Boot     string   `json:"boot"`   // systemd: enabled, disabled or something fixed
	Own      bool     `json:"own"`    // not part of the operating system
	Direct   bool     `json:"direct"` // this desktop may control it without sudo
	Restarts int      `json:"restarts"`
	Since    int64    `json:"since,omitempty"`
	Memory   uint64   `json:"memory"`
	Ports    []int    `json:"ports"`
	Logs     []string `json:"logs"` // files; without them the log comes from the service manager
	Dir      string   `json:"dir"`

	pid     int
	publish []int // Docker's ports belong to its own helper process
}

type listener struct {
	Port    int    `json:"port"`
	Local   bool   `json:"local"` // only reachable from this server
	Open    int    `json:"open"`  // connections right now
	Process string `json:"process"`
	PID     int    `json:"pid"`
	User    string `json:"user"`
	Service string `json:"service"` // its key
}

// --- reading the managers ---

var knownServer = regexp.MustCompile(`^(nginx|apache2|httpd|caddy|mysql|mariadb|postgresql|redis|memcached|mongod|php.*fpm|varnish|docker|supervisor|pm2|cron|ssh|sshd|fail2ban|rabbitmq|elasticsearch|clp|termindos|haproxy|postfix|dovecot|proftpd|vsftpd|certbot)`)

// parseUnits reads "systemctl show": blocks of Key=Value with an empty line between.
func parseUnits(s string, direct bool) []service {
	var out []service
	for block := range strings.SplitSeq(s, "\n\n") {
		v := map[string]string{}
		for line := range strings.Lines(block) {
			key, val, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
			v[key] = val
		}
		if v["Id"] == "" || v["LoadState"] == "not-found" || v["LoadState"] == "masked" {
			continue
		}
		u := unit(v["Id"], v["UnitFileState"], direct)
		u.About, u.Detail, u.User = v["Description"], v["SubState"], v["User"]
		u.Own = u.Own || strings.HasPrefix(v["FragmentPath"], "/etc/systemd/system/")
		if dir := strings.TrimPrefix(v["WorkingDirectory"], "!"); filepath.IsAbs(dir) && dir != "/" { // "!": may be missing
			u.Dir = dir
		}
		u.pid, _ = strconv.Atoi(v["MainPID"])
		u.Restarts, _ = strconv.Atoi(v["NRestarts"])
		switch v["ActiveState"] {
		case "active", "reloading":
			u.State = "running"
		case "failed":
			u.State = "failed"
		case "activating", "deactivating":
			u.State = "starting"
		}
		out = append(out, u)
	}
	return out
}

func unit(id, boot string, direct bool) service {
	name := strings.TrimSuffix(id, ".service")
	return service{Kind: "systemd", ID: id, Name: name, State: "stopped", Boot: boot, Direct: direct, Own: knownServer.MatchString(name)}
}

func systemdServices(ctx context.Context) []service {
	root := os.Getuid() == 0
	var shown, files *capped
	var wg sync.WaitGroup
	wg.Go(func() {
		shown, _ = systemctl(ctx, "show", "*.service", "--no-pager", "-p", "Id,Description,LoadState,ActiveState,SubState,MainPID,UnitFileState,FragmentPath,NRestarts,User,WorkingDirectory")
	})
	wg.Go(func() {
		files, _ = systemctl(ctx, "list-unit-files", "--type=service", "--no-legend", "--no-pager", "--plain")
	})
	wg.Wait()
	out := parseUnits(shown.String(), root)
	seen := map[string]bool{}
	for _, s := range out {
		seen[s.ID] = true
	}
	// systemd forgets a stopped service that doesn't start by itself; its file is still there.
	for line := range strings.Lines(files.String()) {
		if f := strings.Fields(line); len(f) > 1 && !seen[f[0]] && !strings.HasSuffix(f[0], "@.service") && (f[1] == "enabled" || f[1] == "disabled") {
			out = append(out, unit(f[0], f[1], root))
		}
	}
	return out
}

func systemctl(ctx context.Context, args ...string) (*capped, error) {
	return toolAs(ctx, os.Getuid(), "/", "", gitMaxList, io.Discard, nil, "systemctl", args...)
}

var pm2Title = regexp.MustCompile(`^PM2 v\S+: God Daemon \((/[^\x00]*?)\)`)

// pm2 runs a command of the PM2 that a daemon belongs to, as its user.
type pm2 struct {
	uid            int
	user, home     string
	node, launcher string
}

// runsAs is the user a process runs as. The owner of its /proc folder won't do: any
// user can make that say root. A process with mixed rights, such as sudo, is refused,
// and so is one inside a container, whose files are not the ones here.
func runsAs(pid int) (int, bool) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	status, _ := os.ReadFile(filepath.Join(dir, "status"))
	for line := range strings.Lines(string(status)) {
		f := strings.Fields(line)
		if len(f) != 5 || f[0] != "Uid:" {
			continue
		}
		uid, err := strconv.Atoi(f[1])
		theirs, _ := os.Readlink(filepath.Join(dir, "ns/pid"))
		ours, _ := os.Readlink(filepath.Join(procRoot, "self/ns/pid"))
		return uid, err == nil && f[2] == f[1] && f[3] == f[1] && f[4] == f[1] && theirs == ours
	}
	return 0, false
}

func findPM2(procs []process) []pm2 {
	var out []pm2
	for _, p := range procs {
		m := pm2Title.FindStringSubmatch(p.Cmd)
		if m == nil {
			continue
		}
		uid, ok := runsAs(p.PID)
		if !ok || uid != os.Getuid() && os.Getuid() != 0 {
			continue
		}
		// Anyone can give a program this title, so root's PM2 must also be in root's own place.
		// shortcut: a root PM2 with a custom PM2_HOME isn't shown, add a setting if someone needs it.
		if uid == 0 && m[1] != "/root/.pm2" {
			continue
		}
		d := pm2{uid: uid, user: p.User, home: m[1]}
		// The same Node that runs the daemon; each user may have their own version.
		if exe, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(p.PID), "exe")); err == nil {
			if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "pm2")); err == nil {
				d.node, d.launcher = exe, filepath.Join(filepath.Dir(exe), "pm2")
			}
		}
		if d.node == "" {
			path, err := exec.LookPath("pm2")
			if err != nil {
				continue
			}
			d.node = path
		}
		out = append(out, d)
	}
	return out
}

func (d pm2) run(ctx context.Context, args ...string) (*capped, error) {
	if d.launcher != "" {
		args = append([]string{d.launcher}, args...)
	}
	return toolAs(ctx, d.uid, "/", "", gitMaxList, io.Discard, []string{"PM2_HOME=" + d.home}, d.node, args...)
}

func parsePM2(b []byte, name string) []service {
	i := strings.Index(string(b), "[{") // notices may come first
	if i < 0 {
		return nil
	}
	var apps []struct {
		Name string `json:"name"`
		ID   int    `json:"pm_id"`
		PID  int    `json:"pid"`
		Env  struct {
			Status   string `json:"status"`
			Restarts int    `json:"restart_time"`
			Uptime   int64  `json:"pm_uptime"`
			Out      string `json:"pm_out_log_path"`
			Err      string `json:"pm_err_log_path"`
			Dir      string `json:"pm_cwd"`
			Script   string `json:"pm_exec_path"`
		} `json:"pm2_env"`
	}
	if json.NewDecoder(strings.NewReader(string(b[i:]))).Decode(&apps) != nil {
		return nil
	}
	var out []service
	for _, a := range apps {
		s := service{Kind: "pm2", ID: strconv.Itoa(a.ID), Name: a.Name, About: a.Env.Script, User: name, Detail: a.Env.Status, Own: true, Direct: true,
			Restarts: a.Env.Restarts, Dir: a.Env.Dir, pid: a.PID}
		for _, f := range []string{a.Env.Out, a.Env.Err} {
			if filepath.IsAbs(f) {
				s.Logs = add(s.Logs, f)
			}
		}
		switch a.Env.Status {
		case "online":
			s.State, s.Since = "running", a.Env.Uptime
		case "errored":
			s.State = "failed"
		case "launching", "stopping", "waiting restart":
			s.State = "starting"
		default:
			s.State = "stopped"
		}
		out = append(out, s)
	}
	return out
}

var supervisorLine = regexp.MustCompile(`(?m)^([\w:.-]+)\s+([A-Z]+)\b[ \t]*(.*)$`)
var supervisorPID = regexp.MustCompile(`^pid (\d+)`)

func parseSupervisor(s string) []service {
	var out []service
	for _, m := range supervisorLine.FindAllStringSubmatch(s, -1) {
		a := service{Kind: "supervisor", ID: m[1], Name: m[1], About: "Looked after by Supervisor", Detail: strings.TrimSpace(m[3]), Own: true, Direct: true}
		switch m[2] {
		case "RUNNING":
			a.State = "running"
		case "STARTING", "STOPPING":
			a.State = "starting"
		case "FATAL", "BACKOFF":
			a.State = "failed"
		case "STOPPED", "EXITED":
			a.State = "stopped"
		default:
			continue
		}
		if p := supervisorPID.FindStringSubmatch(m[3]); p != nil {
			a.pid, _ = strconv.Atoi(p[1])
		}
		out = append(out, a)
	}
	return out
}

var dockerPort = regexp.MustCompile(`:(\d+)->`)

func parseDocker(s string) []service {
	var out []service
	for line := range strings.Lines(s) {
		var c struct{ ID, Names, Image, State, Status, Ports string }
		if json.Unmarshal([]byte(line), &c) != nil || c.ID == "" {
			continue
		}
		a := service{Kind: "docker", ID: c.ID, Name: c.Names, About: c.Image, Detail: c.Status, Own: true, Direct: true, State: "stopped"}
		switch c.State {
		case "running":
			a.State = "running"
		case "restarting":
			a.State = "starting"
		case "dead":
			a.State = "failed"
		}
		for _, m := range dockerPort.FindAllStringSubmatch(c.Ports, -1) {
			port, _ := strconv.Atoi(m[1])
			a.publish = add(a.publish, port)
		}
		out = append(out, a)
	}
	return out
}

// --- ports ---

type socket struct {
	port         int
	local        bool
	uid, inode   string
	listen, live bool
}

func parseSockets(tables ...string) []socket {
	var out []socket
	for _, t := range tables {
		for line := range strings.Lines(t) {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" && f[3] != "01" { // listening, connected
				continue
			}
			addr, hex, _ := strings.Cut(f[1], ":")
			port, err := strconv.ParseUint(hex, 16, 16)
			if err != nil {
				continue
			}
			local := addr == "00000000000000000000000001000000" || len(addr) == 8 && strings.HasSuffix(addr, "7F") || strings.HasPrefix(addr, "0000000000000000FFFF0000") && strings.HasSuffix(addr, "7F")
			out = append(out, socket{port: int(port), local: local, uid: f[7], inode: f[9], listen: f[3] == "0A", live: f[3] == "01"})
		}
	}
	return out
}

// socketOwners finds the process behind each socket. Without root, only our own can be seen.
func socketOwners(want map[string]bool, procs []process) map[string]int {
	out := map[string]int{}
	for _, p := range procs {
		dir := filepath.Join(procRoot, strconv.Itoa(p.PID), "fd")
		fds, _ := os.ReadDir(dir)
		for _, fd := range fds {
			to, _ := os.Readlink(filepath.Join(dir, fd.Name()))
			if inode, ok := strings.CutPrefix(to, "socket:["); ok && want[strings.TrimSuffix(inode, "]")] {
				if inode = strings.TrimSuffix(inode, "]"); out[inode] == 0 {
					out[inode] = p.PID
				}
			}
		}
	}
	return out
}

// --- putting it together ---

type machine struct {
	Services []service  `json:"services"`
	Ports    []listener `json:"ports"`
	Sites    []site     `json:"sites"`

	procs []process
	owner func(pid int) string // key of the service a process belongs to
}

func readMachine(ctx context.Context) *machine {
	m := &machine{procs: readProcs()}
	lists := make([][]service, 3)
	var wg sync.WaitGroup
	wg.Go(func() { lists[0] = systemdServices(ctx) })
	if slices.ContainsFunc(m.procs, func(p process) bool { return strings.HasPrefix(p.Name, "supervisord") }) {
		wg.Go(func() { // exits with an error when any program is stopped
			out, _ := toolAs(ctx, os.Getuid(), "/", "", gitMaxDiff, io.Discard, nil, "supervisorctl", "status")
			lists[1] = parseSupervisor(out.String())
		})
	}
	if slices.ContainsFunc(m.procs, func(p process) bool { return p.Name == "dockerd" }) {
		wg.Go(func() {
			out, _ := toolAs(ctx, os.Getuid(), "/", "", gitMaxList, io.Discard, nil, "docker", "ps", "--all", "--no-trunc", "--format", "{{json .}}")
			lists[2] = parseDocker(out.String())
		})
	}
	wg.Go(func() { m.Sites = findSites() })
	daemons := findPM2(m.procs)
	pm := make([][]service, len(daemons))
	for i, d := range daemons {
		wg.Go(func() {
			if out, err := d.run(ctx, "jlist"); err == nil {
				pm[i] = parsePM2(out.Bytes(), d.user)
			}
		})
	}
	wg.Wait()
	m.Services = slices.Concat(append(lists, pm...)...)
	m.connect(parseSockets(readProc("net/tcp"), readProc("net/tcp6")))
	return m
}

var unitInGroup = regexp.MustCompile(`/system\.slice/(?:[^/]+\.slice/)*([^/\n]+\.service)`)
var containerInGroup = regexp.MustCompile(`docker[-/]([0-9a-f]{64})`)

// connect ties processes and ports to services.
func (m *machine) connect(socks []socket) {
	byPID, byKey, procs := map[int]string{}, map[string]*service{}, map[int]process{}
	for i := range m.Services {
		s := &m.Services[i]
		s.Key = s.Kind + "/" + s.User + "/" + s.ID // two users may both have a PM2 app 0
		s.Ports = add(s.Ports, s.publish...)
		if s.Logs == nil {
			s.Logs = []string{}
		}
		byKey[s.Key] = s
		if s.pid > 0 && s.Kind != "systemd" {
			byPID[s.pid] = s.Key
		}
	}
	units := map[string]string{}
	for k, s := range byKey {
		if s.Kind == "systemd" || s.Kind == "docker" {
			units[s.ID] = k
		}
	}
	for _, p := range m.procs {
		procs[p.PID] = p
	}
	m.owner = func(pid int) string {
		for at, hops := pid, 0; at > 1 && hops < 20; at, hops = procs[at].ppid, hops+1 {
			if k := byPID[at]; k != "" {
				return k
			}
		}
		group := readProc(strconv.Itoa(pid) + "/cgroup")
		for _, re := range []*regexp.Regexp{containerInGroup, unitInGroup} {
			if g := re.FindStringSubmatch(group); g != nil {
				return units[g[1]]
			}
		}
		return ""
	}
	for _, p := range m.procs {
		if s := byKey[m.owner(p.PID)]; s != nil {
			s.Memory += p.RSS
			if s.User == "" && s.pid == p.PID {
				s.User = p.User
			}
		}
	}
	want, open := map[string]bool{}, map[int]int{}
	for _, s := range socks {
		if s.listen {
			want[s.inode] = true
		} else {
			open[s.port]++
		}
	}
	owners := socketOwners(want, m.procs)
	m.Ports = []listener{}
	for _, s := range socks {
		if !s.listen {
			continue
		}
		pid := owners[s.inode]
		if i := slices.IndexFunc(m.Ports, func(l listener) bool { return l.Port == s.port }); i >= 0 {
			m.Ports[i].Local = m.Ports[i].Local && s.local // once for IPv4 and once for IPv6
			if m.Ports[i].PID != 0 || pid == 0 {
				continue
			}
			m.Ports = slices.Delete(m.Ports, i, i+1)
		}
		l := listener{Port: s.port, Local: s.local, Open: open[s.port], PID: pid, Process: procs[pid].Name, User: procs[pid].User}
		if l.User == "" {
			l.User = s.uid
			if u, err := user.LookupId(s.uid); err == nil {
				l.User = u.Username
			}
		}
		key := ""
		if pid != 0 {
			key = m.owner(pid)
		}
		for k, svc := range byKey {
			if slices.Contains(svc.publish, s.port) {
				key = k
			}
		}
		if svc := byKey[key]; svc != nil {
			svc.Ports = add(svc.Ports, s.port)
			l.Service = key
		}
		m.Ports = append(m.Ports, l)
	}
	slices.SortFunc(m.Ports, func(a, b listener) int { return a.Port - b.Port })
}

func servicesHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	m := readMachine(ctx)
	writeJSON(w, map[string]any{"services": m.Services, "ports": m.Ports, "sites": m.Sites})
}

// --- control ---

var (
	unitID       = regexp.MustCompile(`^[A-Za-z0-9_][\w@.:\\-]*\.service$`)
	supervisorID = regexp.MustCompile(`^\w[\w:.-]*$`)
	containerID  = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
	number       = regexp.MustCompile(`^\d+$`)
)

func validService(kind, id string) bool {
	re := map[string]*regexp.Regexp{"systemd": unitID, "supervisor": supervisorID, "docker": containerID, "pm2": number}[kind]
	return re != nil && re.MatchString(id)
}

func controlService(w http.ResponseWriter, r *http.Request) {
	var in struct{ Kind, ID, User, Op string }
	if !readJSON(w, r, &in) {
		return
	}
	ops := []string{"start", "stop", "restart"}
	if in.Kind == "systemd" {
		ops = append(ops, "enable", "disable")
	}
	if !validService(in.Kind, in.ID) || !slices.Contains(ops, in.Op) {
		httpError(w, http.StatusBadRequest, "Bad request")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	var err error
	switch in.Kind {
	case "pm2":
		err = gitError{"PM2 isn’t running for that user."}
		for _, d := range findPM2(readProcs()) {
			if d.user == in.User {
				_, err = d.run(ctx, in.Op, in.ID)
				break
			}
		}
	case "systemd":
		_, err = systemctl(ctx, "--no-ask-password", in.Op, in.ID)
	case "supervisor":
		_, err = toolAs(ctx, os.Getuid(), "/", "", gitMaxDiff, io.Discard, nil, "supervisorctl", in.Op, in.ID)
	case "docker":
		_, err = toolAs(ctx, os.Getuid(), "/", "", gitMaxDiff, io.Discard, nil, "docker", in.Op, in.ID)
	}
	if err != nil {
		gitFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- logs ---

const logBytes = 256 << 10

func logHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if path := q.Get("path"); path != "" {
		p, err := clean(path)
		if err != nil {
			fail(w, err)
			return
		}
		text, err := tailFile(p)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, map[string]string{"text": text})
		return
	}
	kind, id := q.Get("kind"), q.Get("id")
	if !validService(kind, id) {
		httpError(w, http.StatusBadRequest, "Bad request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var cmd []string
	switch kind {
	case "systemd":
		cmd = []string{"journalctl", "--unit", id, "--lines", "500", "--no-pager", "--output", "short-iso", "--quiet"}
	case "supervisor":
		cmd = []string{"supervisorctl", "tail", "-" + strconv.Itoa(logBytes), id}
	case "docker":
		cmd = []string{"docker", "logs", "--tail", "500", "--timestamps", id}
	default:
		httpError(w, http.StatusBadRequest, "Bad request")
		return
	}
	var errOut capped // Docker prints what a program wrote to stderr on stderr
	errOut.max = logBytes
	out, err := toolAs(ctx, os.Getuid(), "/", "", 4*logBytes, &errOut, nil, cmd[0], cmd[1:]...)
	if err != nil {
		gitFail(w, err)
		return
	}
	text := out.String()
	if kind == "docker" && errOut.Len() > 0 {
		lines := slices.Collect(strings.Lines(text + errOut.String()))
		slices.Sort(lines) // each starts with its time
		text = strings.Join(lines, "")
	}
	writeJSON(w, map[string]string{"text": text})
}

// tailFile reads the end of a file, from the start of a line.
func tailFile(p string) (string, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", gitError{"not a regular file"}
	}
	from := max(0, info.Size()-logBytes)
	b, err := io.ReadAll(io.NewSectionReader(f, from, logBytes))
	if err != nil {
		return "", err
	}
	text := string(b)
	if from > 0 {
		_, text, _ = strings.Cut(text, "\n")
	}
	return strings.ToValidUTF8(text, "\uFFFD"), nil
}
