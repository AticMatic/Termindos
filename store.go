package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// storeApp is something the distribution's own package manager can install.
// The store only reads: installing happens in a terminal, where the user sees
// the command and types their own sudo password.
type storeApp struct {
	Name     string   `json:"name"`
	Category string   `json:"category"`
	About    string   `json:"about"`
	Packages []string `json:"packages"` // the first decides whether it is installed
	Tip      string   `json:"tip,omitempty"`
	Warning  string   `json:"warning,omitempty"` // shown before removing
	bin      string   // on PATH without the package: installed some other way
	ports    []int

	Installed string `json:"installed,omitempty"` // version
	Available string `json:"available,omitempty"` // version
	Other     bool   `json:"other,omitempty"`
	Busy      []int  `json:"busy,omitempty"` // ports it needs that something else already uses
}

const webWarning = "If it serves this desktop, you will be locked out of it until you fix that over SSH."

var catalog = []storeApp{
	{Name: "Git", Category: "Development", About: "Version control, used by the Git app", Packages: []string{"git"}, bin: "git", Warning: "The Git app will stop working."},
	{Name: "GitHub CLI", Category: "Development", About: "Pull requests, issues and sign-in for GitHub", Packages: []string{"gh"}, bin: "gh", Tip: "gh auth login"},
	{Name: "Docker", Category: "Development", About: "Run applications in containers, with Compose", Packages: []string{"docker.io", "docker-compose-v2", "docker-buildx"}, bin: "docker", Tip: "sudo docker run hello-world", Warning: "Running containers will stop."},
	{Name: "Node.js", Category: "Development", About: "JavaScript runtime, with npm", Packages: []string{"nodejs", "npm"}, bin: "node", Tip: "node --version"},
	{Name: "Python tools", Category: "Development", About: "pip and virtual environments for Python 3", Packages: []string{"python3-pip", "python3-venv"}, bin: "pip3", Tip: "python3 -m venv .venv"},
	{Name: "Go", Category: "Development", About: "Go compiler and tools", Packages: []string{"golang-go"}, bin: "go", Tip: "go version"},
	{Name: "PHP", Category: "Development", About: "PHP for the command line, with Composer", Packages: []string{"php-cli", "composer"}, bin: "php", Tip: "php --version"},
	{Name: "Ruby", Category: "Development", About: "Ruby with its development files", Packages: []string{"ruby-full"}, bin: "ruby", Tip: "ruby --version"},
	{Name: "Java", Category: "Development", About: "OpenJDK compiler and runtime", Packages: []string{"default-jdk"}, bin: "javac", Tip: "java --version"},
	{Name: "Build tools", Category: "Development", About: "C and C++ compilers, and make", Packages: []string{"build-essential"}, bin: "gcc"},

	{Name: "PostgreSQL", Category: "Databases", About: "Advanced SQL database server", Packages: []string{"postgresql"}, bin: "psql", ports: []int{5432}, Tip: "sudo -u postgres psql", Warning: "Sites and apps that use this database will stop working."},
	{Name: "MariaDB", Category: "Databases", About: "SQL database server, compatible with MySQL", Packages: []string{"mariadb-server"}, bin: "mysqld", ports: []int{3306}, Tip: "sudo mariadb-secure-installation", Warning: "Sites and apps that use this database will stop working."},
	{Name: "Redis", Category: "Databases", About: "Fast in-memory store for caches and queues", Packages: []string{"redis-server"}, bin: "redis-server", ports: []int{6379}, Tip: "redis-cli ping", Warning: "Sites and apps that use it will stop working."},
	{Name: "SQLite", Category: "Databases", About: "Command line for single-file databases", Packages: []string{"sqlite3"}, bin: "sqlite3"},

	{Name: "Nginx", Category: "Web", About: "Web server and reverse proxy", Packages: []string{"nginx"}, bin: "nginx", ports: []int{80}, Tip: "sudo nginx -t", Warning: webWarning},
	{Name: "Apache", Category: "Web", About: "Web server with .htaccess support", Packages: []string{"apache2"}, bin: "apache2", ports: []int{80}, Tip: "sudo apachectl configtest", Warning: webWarning},
	{Name: "Caddy", Category: "Web", About: "Web server with automatic HTTPS", Packages: []string{"caddy"}, bin: "caddy", ports: []int{80}, Tip: "sudoedit /etc/caddy/Caddyfile", Warning: webWarning},
	{Name: "Certbot", Category: "Web", About: "Free HTTPS certificates from Let’s Encrypt", Packages: []string{"certbot"}, bin: "certbot", Tip: "sudo certbot certificates", Warning: "Certificates it manages will stop renewing and later expire."},

	{Name: "htop", Category: "Terminal", About: "Interactive process viewer", Packages: []string{"htop"}, bin: "htop", Tip: "htop"},
	{Name: "btop", Category: "Terminal", About: "Colourful monitor for CPU, memory, disk and network", Packages: []string{"btop"}, bin: "btop", Tip: "btop"},
	{Name: "tmux", Category: "Terminal", About: "Several terminals in one, which keep running", Packages: []string{"tmux"}, bin: "tmux", Tip: "tmux"},
	{Name: "Neovim", Category: "Terminal", About: "Modern Vim text editor", Packages: []string{"neovim"}, bin: "nvim", Tip: "nvim"},
	{Name: "ripgrep", Category: "Terminal", About: "Search text in files, very fast", Packages: []string{"ripgrep"}, bin: "rg", Tip: "rg TODO"},
	{Name: "fzf", Category: "Terminal", About: "Fuzzy finder for files and history", Packages: []string{"fzf"}, bin: "fzf", Tip: "fzf"},
	{Name: "jq", Category: "Terminal", About: "Read and transform JSON", Packages: []string{"jq"}, bin: "jq"},
	{Name: "ncdu", Category: "Terminal", About: "Find out what fills the disk", Packages: []string{"ncdu"}, bin: "ncdu", Tip: "ncdu /"},

	{Name: "Fail2ban", Category: "Maintenance", About: "Blocks addresses that keep guessing SSH passwords", Packages: []string{"fail2ban"}, bin: "fail2ban-client", Tip: "sudo fail2ban-client status"},
	{Name: "UFW firewall", Category: "Maintenance", About: "Simple firewall. Allow SSH before you turn it on", Packages: []string{"ufw"}, bin: "ufw", Tip: "sudo ufw allow OpenSSH", Warning: "Ports it blocks will become reachable."},
	{Name: "Automatic updates", Category: "Maintenance", About: "Installs security updates by itself", Packages: []string{"unattended-upgrades"}, Tip: "sudo dpkg-reconfigure unattended-upgrades", Warning: "Security updates will no longer install by themselves."},
	{Name: "Restic", Category: "Maintenance", About: "Encrypted backups to disk, SFTP or S3", Packages: []string{"restic"}, bin: "restic", Tip: "restic version", Warning: "Scheduled backups that use it will stop."},
	{Name: "rsync", Category: "Maintenance", About: "Copy and synchronise folders, also over SSH", Packages: []string{"rsync"}, bin: "rsync"},
	{Name: "Cockpit", Category: "Maintenance", About: "Web control panel for the whole server", Packages: []string{"cockpit"}, ports: []int{9090}, Tip: "sudo systemctl enable --now cockpit.socket"},
	{Name: "WireGuard", Category: "Maintenance", About: "Fast, modern VPN", Packages: []string{"wireguard"}, bin: "wg", Tip: "sudo wg show", Warning: "If you reach this server through the VPN, you will lose access."},
}

// parsePolicy reads "apt-cache policy" into package -> installed and candidate version.
func parsePolicy(s string) map[string][2]string {
	out := map[string][2]string{}
	name := ""
	for line := range strings.Lines(s) {
		line = strings.TrimRight(line, "\n")
		if !strings.HasPrefix(line, " ") {
			name = strings.TrimSuffix(line, ":")
			continue
		}
		key, v, _ := strings.Cut(strings.TrimSpace(line), ": ")
		if v == "(none)" {
			v = ""
		}
		p := out[name]
		switch key {
		case "Installed":
			p[0] = v
		case "Candidate":
			p[1] = v
		default:
			continue
		}
		out[name] = p
	}
	return out
}

// listening returns the TCP ports in use, from /proc/net/tcp and tcp6.
func listening(tables ...string) map[int]bool {
	out := map[int]bool{}
	for _, t := range tables {
		for line := range strings.Lines(t) {
			f := strings.Fields(line)
			if len(f) < 4 || f[3] != "0A" { // LISTEN
				continue
			}
			if port, err := strconv.ParseUint(f[1][strings.LastIndexByte(f[1], ':')+1:], 16, 16); err == nil {
				out[int(port)] = true
			}
		}
	}
	return out
}

func resolveStore(policy map[string][2]string, busy map[int]bool, onPath func(string) bool) []storeApp {
	out := make([]storeApp, 0, len(catalog))
	for _, a := range catalog {
		main := policy[a.Packages[0]]
		a.Installed, a.Available = main[0], main[1]
		// Extras differ between releases; asking for a missing one would fail the whole install.
		a.Packages = slices.DeleteFunc(slices.Clone(a.Packages), func(p string) bool { return p != a.Packages[0] && policy[p][1] == "" })
		if a.Installed == "" {
			a.Other = a.bin != "" && onPath(a.bin)
			for _, p := range a.ports {
				if busy[p] {
					a.Busy = append(a.Busy, p)
				}
			}
		}
		out = append(out, a)
	}
	return out
}

func storeHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	args := []string{"policy"}
	for _, a := range catalog {
		args = append(args, a.Packages...)
	}
	cmd := exec.CommandContext(ctx, "apt-cache", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	b, err := cmd.Output()
	if err != nil {
		if _, missing := exec.LookPath("apt-cache"); missing != nil {
			httpError(w, http.StatusNotImplemented, "The store needs Ubuntu, Debian or another system that uses apt.")
			return
		}
		httpError(w, http.StatusInternalServerError, "Could not read the package list: "+err.Error())
		return
	}
	busy := listening(readProc("net/tcp"), readProc("net/tcp6"))
	writeJSON(w, resolveStore(parsePolicy(string(b)), busy, func(bin string) bool { _, err := exec.LookPath(bin); return err == nil }))
}
