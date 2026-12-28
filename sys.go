package main

import (
	"errors"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// procRoot is a variable so tests can point it at a fixture.
var procRoot = "/proc"

type process struct {
	PID   int    `json:"pid"`
	Name  string `json:"name"`
	Cmd   string `json:"cmd"`
	User  string `json:"user"`
	State string `json:"state"`
	Ticks uint64 `json:"ticks"` // CPU time used so far; the client turns deltas into percent
	RSS   uint64 `json:"rss"`
	ppid  int
	Start uint64 `json:"start"` // with the pid, identifies a process even if the pid is reused
}

type sysInfo struct {
	OS       string    `json:"os"`
	Kernel   string    `json:"kernel"`
	Cores    int       `json:"cores"`
	Uptime   float64   `json:"uptime"`
	Load     string    `json:"load"`
	CPUTotal uint64    `json:"cpuTotal"`
	CPUIdle  uint64    `json:"cpuIdle"`
	MemTotal uint64    `json:"memTotal"`
	MemAvail uint64    `json:"memAvail"`
	SwapTot  uint64    `json:"swapTotal"`
	SwapFree uint64    `json:"swapFree"`
	DiskTot  uint64    `json:"diskTotal"`
	DiskFree uint64    `json:"diskFree"`
	NetRx    uint64    `json:"netRx"`
	NetTx    uint64    `json:"netTx"`
	Procs    []process `json:"procs"`
}

func readProc(name string) string {
	b, _ := os.ReadFile(filepath.Join(procRoot, name))
	return strings.TrimSpace(string(b))
}

func num(s string) uint64 {
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

func osName() string {
	b, _ := os.ReadFile("/etc/os-release")
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return runtime.GOOS
}

func readSys() (*sysInfo, error) {
	stat := strings.Fields(strings.SplitN(readProc("stat"), "\n", 2)[0])
	if len(stat) < 9 {
		return nil, errors.New("system information needs Linux")
	}
	s := &sysInfo{OS: osName(), Kernel: readProc("sys/kernel/osrelease"), Cores: runtime.NumCPU()}
	for i, v := range stat[1:9] { // guest time after this is already counted in user time
		s.CPUTotal += num(v)
		if i == 3 || i == 4 { // idle, iowait
			s.CPUIdle += num(v)
		}
	}
	if up := strings.Fields(readProc("uptime")); len(up) > 0 {
		s.Uptime, _ = strconv.ParseFloat(up[0], 64)
	}
	if load := strings.Fields(readProc("loadavg")); len(load) >= 3 {
		s.Load = strings.Join(load[:3], " ")
	}
	for line := range strings.Lines(readProc("meminfo")) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		kb := num(f[1]) * 1024
		switch f[0] {
		case "MemTotal:":
			s.MemTotal = kb
		case "MemAvailable:":
			s.MemAvail = kb
		case "SwapTotal:":
			s.SwapTot = kb
		case "SwapFree:":
			s.SwapFree = kb
		}
	}
	for line := range strings.Lines(readProc("net/dev")) {
		name, rest, ok := strings.Cut(strings.TrimSpace(line), ":")
		f := strings.Fields(rest)
		// Bridges and container links would count the same traffic twice.
		if !ok || len(f) < 9 || name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") {
			continue
		}
		s.NetRx += num(f[0])
		s.NetTx += num(f[8])
	}
	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) == nil {
		s.DiskTot = fs.Blocks * uint64(fs.Bsize)
		s.DiskFree = fs.Bavail * uint64(fs.Bsize)
	}
	s.Procs = readProcs()
	return s, nil
}

func readProcs() []process {
	users := map[uint32]string{}
	out := []process{}
	dirs, _ := os.ReadDir(procRoot)
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		p, ok := parseStat(readProc(d.Name() + "/stat"))
		if !ok { // exited while we were looking
			continue
		}
		p.PID = pid
		p.Cmd = strings.ReplaceAll(strings.TrimRight(readProc(d.Name()+"/cmdline"), "\x00"), "\x00", " ")
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				name, seen := users[st.Uid]
				if !seen {
					name = strconv.Itoa(int(st.Uid))
					if u, err := user.LookupId(name); err == nil {
						name = u.Username
					}
					users[st.Uid] = name
				}
				p.User = name
			}
		}
		out = append(out, p)
	}
	return out
}

// parseStat reads /proc/PID/stat. The name may itself contain spaces and
// parentheses, so fields are counted from the last ")".
func parseStat(s string) (process, bool) {
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return process{}, false
	}
	f := strings.Fields(s[end+1:])
	if len(f) < 22 {
		return process{}, false
	}
	ppid, _ := strconv.Atoi(f[1])
	return process{ppid: ppid, Name: s[open+1 : end], State: f[0], Ticks: num(f[11]) + num(f[12]),
		Start: num(f[19]), RSS: num(f[21]) * uint64(os.Getpagesize())}, true
}

func sysHandler(w http.ResponseWriter, r *http.Request) {
	s, err := readSys()
	if err != nil {
		httpError(w, http.StatusNotImplemented, err.Error())
		return
	}
	writeJSON(w, s)
}

func killHandler(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PID   int
		Start uint64
		Force bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.PID <= 1 { // 0 and negatives address whole process groups
		httpError(w, http.StatusBadRequest, "Bad process id")
		return
	}
	p, ok := parseStat(readProc(strconv.Itoa(in.PID) + "/stat"))
	if !ok || p.Start != in.Start {
		httpError(w, http.StatusNotFound, "That process has already ended")
		return
	}
	sig := syscall.SIGTERM
	if in.Force {
		sig = syscall.SIGKILL
	}
	done(w, syscall.Kill(in.PID, sig))
}
