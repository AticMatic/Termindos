package main

import (
	"context"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A project is a folder of work: a repository, a website's folder, or both.
// Everything that belongs to it is gathered here.

type project struct {
	Path     string     `json:"path"`
	Name     string     `json:"name"`
	Owner    string     `json:"owner"`
	Kinds    []string   `json:"kinds"`
	Repo     bool       `json:"repo"`
	Branch   string     `json:"branch"`
	GitHub   string     `json:"github"`
	Deploys  []string   `json:"deploys"`
	Sites    []site     `json:"sites"`
	Services []service  `json:"services"`
	Ports    []listener `json:"ports"`
	Jobs     []job      `json:"jobs"`
}

var publicFolder = []string{"public", "public_html", "web", "dist", "build", "htdocs", "www", "html"}

var kindFiles = []struct{ file, kind string }{
	{"artisan", "Laravel"}, {"wp-config.php", "WordPress"}, {"composer.json", "PHP"}, {"index.php", "PHP"},
	{"next.config.js", "Next.js"}, {"next.config.mjs", "Next.js"}, {"next.config.ts", "Next.js"}, {"package.json", "Node.js"},
	{"manage.py", "Django"}, {"requirements.txt", "Python"}, {"pyproject.toml", "Python"}, {"Gemfile", "Ruby"}, {"go.mod", "Go"}, {"Cargo.toml", "Rust"},
	{"compose.yaml", "Docker Compose"}, {"docker-compose.yml", "Docker Compose"},
}

func kindsOf(dir string) []string {
	out := []string{}
	for _, k := range kindFiles {
		if _, err := os.Stat(filepath.Join(dir, k.file)); err == nil {
			out = add(out, k.kind)
		}
	}
	return out
}

var deployWords = regexp.MustCompile(`(?i)deploy|\bssh\b|rsync`)

// deploysOf looks for signs that pushes reach this server by themselves.
func deploysOf(dir, home string) []string {
	out := []string{}
	files, _ := filepath.Glob(filepath.Join(dir, ".github/workflows/*.y*ml"))
	for _, f := range files {
		if b, err := readSmall(f); err == nil && deployWords.Match(b) {
			out = append(out, "GitHub Actions ("+filepath.Base(f)+")")
		}
	}
	if b, err := readSmall(filepath.Join(dir, ".gitlab-ci.yml")); err == nil && deployWords.Match(b) {
		out = append(out, "GitLab CI")
	}
	if _, err := os.Stat(filepath.Join(home, ".dploy/config.yml")); home != "" && err == nil {
		out = append(out, "dploy, from CloudPanel")
	}
	return out
}

func within(path, dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }

func gatherProjects(repos []gitRepo, m *machine, jobs []job, homeDirs []string) []*project {
	out := []*project{}
	start := func(path string) *project {
		p := &project{Path: path, Sites: []site{}, Services: []service{}, Ports: []listener{}, Jobs: []job{}}
		out = append(out, p)
		return p
	}
	for _, r := range repos {
		p := start(r.Path)
		p.Repo, p.Branch, p.GitHub = true, r.Branch, r.GitHub
	}
	// deepest finds the project a path is in; a home folder kept in git doesn't own everything below it.
	deepest := func(path string) *project {
		var best *project
		for _, p := range out {
			if within(path, p.Path) && (path == p.Path || !slices.Contains(homeDirs, p.Path)) && (best == nil || len(p.Path) > len(best.Path)) {
				best = p
			}
		}
		return best
	}
	for _, s := range m.Sites {
		if s.Root == "" {
			continue
		}
		root := filepath.Clean(s.Root)
		if real, err := filepath.EvalSymlinks(root); err == nil {
			root = real
		}
		p := deepest(root)
		if p == nil {
			if parent := filepath.Dir(root); slices.Contains(publicFolder, filepath.Base(root)) && len(kindsOf(parent)) > 0 && !slices.Contains(homeDirs, parent) {
				root = parent
			}
			if p = deepest(root); p == nil {
				p = start(root)
			}
		}
		p.Sites = append(p.Sites, s)
	}

	// Running programs belong to the project they were started in.
	used, byPID, services := map[string]*project{}, map[int]*project{}, map[string]service{}
	for _, pr := range m.procs {
		dir, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pr.PID), "cwd"))
		if err != nil {
			continue
		}
		if p := deepest(dir); p != nil {
			byPID[pr.PID] = p
			if k := m.owner(pr.PID); k != "" && used[k] == nil {
				used[k] = p
			}
		}
	}
	has := func(p *project, key string) bool {
		return slices.ContainsFunc(p.Services, func(s service) bool { return s.Key == key })
	}
	for _, s := range m.Services {
		services[s.Key] = s
		p := used[s.Key]
		if s.Dir != "" {
			if q := deepest(s.Dir); q != nil {
				p = q
			}
		}
		if p != nil && s.Own && s.Name != "termindos" && !strings.HasPrefix(s.Name, "ssh") {
			p.Services = append(p.Services, s)
		}
	}
	for _, p := range out {
		var ports []int
		for _, s := range p.Sites {
			for _, x := range s.Proxies {
				ports = add(ports, x.Port)
			}
		}
		for _, s := range p.Services {
			ports = add(ports, s.Ports...)
		}
		for _, l := range m.Ports {
			if slices.Contains(ports, l.Port) || l.PID != 0 && byPID[l.PID] == p {
				p.Ports = append(p.Ports, l)
				// A website may pass visitors to a program that was started somewhere else.
				if s, ok := services[l.Service]; ok && !has(p, s.Key) {
					p.Services = append(p.Services, s)
				}
			}
		}
		uid, _ := ownerOf(p.Path)
		home := ""
		p.Owner = strconv.Itoa(uid)
		if u, err := user.LookupId(p.Owner); err == nil {
			p.Owner, home = u.Username, u.HomeDir
		}
		p.Name, p.Kinds, p.Deploys = filepath.Base(p.Path), kindsOf(p.Path), deploysOf(p.Path, home)
		if len(p.Sites) > 0 && p.Sites[0].Name != "" {
			p.Name = p.Sites[0].Name
		}
		for _, j := range jobs {
			// Panels give each website its own user, so that user's tasks are the website's.
			if c := j.Command + " "; strings.Contains(c, p.Path+"/") || strings.Contains(c, p.Path+" ") || uid >= 1000 && j.User == p.Owner && len(p.Sites) > 0 {
				p.Jobs = append(p.Jobs, j)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *project) int { // live websites first
		if x, y := len(a.Sites) > 0, len(b.Sites) > 0; x != y {
			if x {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func (a *app) projects(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	dirs, locked := homes(a.user.HomeDir)
	machines := make(chan *machine, 1)
	go func() { machines <- readMachine(ctx) }()
	tables, _ := a.cron.readTables(ctx) // projects are still useful without cron
	jobs := parseTables(tables, os.Getuid() == 0, time.Now(), nil)
	repos := findRepos(slices.Concat(dirs, webFolders), 3*time.Second)
	writeJSON(w, map[string]any{"projects": gatherProjects(repos, <-machines, jobs, dirs), "locked": append([]string{}, locked...)})
}
