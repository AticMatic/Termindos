package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

type drive struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Total uint64 `json:"total,omitempty"`
	Free  uint64 `json:"free,omitempty"`
}

type panel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Scheme string `json:"scheme"`
	Port   int    `json:"port"`
	paths  []string
	proc   string
}

// Folders worth a shortcut when they exist, are readable and are not empty.
var commonFolders = []string{"/var/www", "/www/wwwroot", "/srv", "/opt", "/etc/nginx", "/etc/apache2", "/etc/caddy", "/etc/systemd/system", "/etc", "/var/log"}

// Default ports; the user can correct the address in Settings.
var knownPanels = []panel{
	{ID: "aapanel", Name: "aaPanel", Scheme: "https", Port: 8888, paths: []string{"/www/server/panel"}},
	{ID: "cloudpanel", Name: "CloudPanel", Scheme: "https", Port: 8443, paths: []string{"/home/clp"}},
	{ID: "cockpit", Name: "Cockpit", Scheme: "https", Port: 9090, paths: []string{"/usr/share/cockpit/shell"}},
	{ID: "coolify", Name: "Coolify", Scheme: "http", Port: 8000, paths: []string{"/data/coolify"}},
	{ID: "cpanel", Name: "cPanel", Scheme: "https", Port: 2083, paths: []string{"/usr/local/cpanel"}},
	{ID: "cyberpanel", Name: "CyberPanel", Scheme: "https", Port: 8090, paths: []string{"/usr/local/CyberCP"}},
	{ID: "directadmin", Name: "DirectAdmin", Scheme: "https", Port: 2222, paths: []string{"/usr/local/directadmin"}},
	{ID: "hestia", Name: "HestiaCP", Scheme: "https", Port: 8083, paths: []string{"/usr/local/hestia"}},
	{ID: "ispconfig", Name: "ISPConfig", Scheme: "https", Port: 8080, paths: []string{"/usr/local/ispconfig"}},
	{ID: "plesk", Name: "Plesk", Scheme: "https", Port: 8443, paths: []string{"/usr/local/psa"}},
	{ID: "portainer", Name: "Portainer", Scheme: "https", Port: 9443, proc: "portainer"},
	{ID: "webmin", Name: "Webmin", Scheme: "https", Port: 10000, paths: []string{"/etc/webmin", "/usr/share/webmin"}},
}

func findFolders(root string) []string {
	out := []string{}
	for _, p := range commonFolders {
		if f, err := os.Open(filepath.Join(root, p)); err == nil {
			if names, _ := f.Readdirnames(1); len(names) > 0 {
				out = append(out, p)
			}
			f.Close()
		}
	}
	return out
}

func findPanels(root string, procs []process) []panel {
	out := []panel{}
	for _, p := range knownPanels {
		found := p.proc != "" && slices.ContainsFunc(procs, func(x process) bool { return x.Name == p.proc })
		for _, path := range p.paths {
			_, err := os.Stat(filepath.Join(root, path))
			found = found || err == nil
		}
		if !found {
			continue
		}
		if p.ID == "aapanel" { // it picks a random port at install; often only root can read it
			b, _ := os.ReadFile(filepath.Join(root, "/www/server/panel/data/port.pl"))
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 && n < 65536 {
				p.Port = n
			}
		}
		out = append(out, p)
	}
	return out
}

var networkFS = []string{"nfs", "nfs4", "cifs", "smb3", "fuse.sshfs", "fuse.rclone", "fuse.s3fs", "ceph", "glusterfs"}
var mountEscape = regexp.MustCompile(`\\[0-7]{3}`)

// parseMounts picks real drives out of /proc/self/mounts. local is false for
// network drives, where asking for the free space can hang.
func parseMounts(s string, each func(path, device string, local bool)) {
	seen := map[string]bool{}
	for line := range strings.Lines(s) {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		device, fstype := f[0], f[2]
		path := mountEscape.ReplaceAllStringFunc(f[1], func(e string) string {
			n, _ := strconv.ParseUint(e[1:], 8, 8)
			return string([]byte{byte(n)})
		})
		network := slices.Contains(networkFS, fstype)
		disk := fstype == "zfs" || strings.HasPrefix(device, "/dev/") && !strings.HasPrefix(device, "/dev/loop") // loops are snaps
		// A device mounted twice is a bind mount, for example into a container.
		if !network && !disk || seen[device] || path == "/boot" || strings.HasPrefix(path, "/boot/") {
			continue
		}
		seen[device] = true
		each(path, device, !network)
	}
}

func findDrives() []drive {
	out := []drive{}
	parseMounts(readProc("self/mounts"), func(path, device string, local bool) {
		d := drive{Path: path, Name: filepath.Base(path)}
		var fs syscall.Statfs_t
		if local && syscall.Statfs(path, &fs) == nil {
			d.Total, d.Free = fs.Blocks*uint64(fs.Bsize), fs.Bavail*uint64(fs.Bsize)
		}
		out = append(out, d)
	})
	return out
}

func placesHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"folders": findFolders("/"), "drives": findDrives(), "panels": findPanels("/", readProcs())})
}
