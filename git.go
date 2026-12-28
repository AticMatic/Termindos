package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// gitApp drives the server's own git, so the user's config, keys and hooks apply.
type gitApp struct {
	home   string
	clones *sync.Map // id -> *cloneJob
}

func (g gitApp) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/git/repos", g.repos)
	mux.HandleFunc("GET /api/git/status", g.status)
	mux.HandleFunc("GET /api/git/diff", g.diff)
	mux.HandleFunc("GET /api/git/log", g.log)
	mux.HandleFunc("POST /api/git", g.run)
	mux.HandleFunc("POST /api/git/new", g.create)
	mux.HandleFunc("POST /api/git/clone", g.clone)
	mux.HandleFunc("GET /api/git/clone", g.cloneState)
	mux.HandleFunc("GET /api/git/key", g.key)
	mux.HandleFunc("POST /api/git/key", g.makeKey)
}

const (
	gitMaxDiff  = 512 << 10
	gitMaxList  = 4 << 20
	gitMaxFiles = 2000
	gitLogPage  = 100
)

// capped keeps the first max bytes and drops the rest, so git never blocks on us.
type capped struct {
	bytes.Buffer
	max int
	cut bool
}

func (c *capped) Write(b []byte) (int, error) {
	n := len(b)
	if room := c.max - c.Len(); n > room {
		b, c.cut = b[:room], true
	}
	c.Buffer.Write(b)
	return n, nil
}

type gitError struct{ msg string }

func (e gitError) Error() string { return e.msg }

func git(ctx context.Context, dir, stdin string, max int, args ...string) (*capped, error) {
	return tool(ctx, dir, stdin, max, io.Discard, "git", args...)
}

// tool runs git, gh or ssh-keygen in dir and copies its messages to progress.
// Nothing can prompt: there is no terminal, so a missing password or
// passphrase is an error instead of a hang.
func tool(ctx context.Context, dir, stdin string, max int, progress io.Writer, name string, args ...string) (*capped, error) {
	uid := os.Getuid()
	if name == "git" { // gh and ssh-keygen use this desktop's own sign-in and home
		uid = worker(dir)
	}
	return toolAs(ctx, uid, dir, stdin, max, progress, nil, name, args...)
}

func toolAs(ctx context.Context, uid int, dir, stdin string, max int, progress io.Writer, env []string, name string, args ...string) (*capped, error) {
	literal := "1"
	if name == "git" {
		if args[0] == "stash" { // it cleans up with ":/", which must keep its meaning; no file names are passed to it
			literal = "0"
		}
		args = append([]string{"-c", "core.fsmonitor=false", "-c", "color.ui=false", "-c", "core.quotePath=false"}, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := actAs(cmd, uid); err != nil {
		return &capped{}, err
	}
	cmd.Env = append(append(cmd.Env, env...), "LC_ALL=C.UTF-8", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS="+literal, "GIT_EDITOR=true", "GIT_PAGER=cat",
		"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1")
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) } // ssh and hooks too
	cmd.WaitDelay = 2 * time.Second
	out, errOut := &capped{max: max}, &capped{max: 16 << 10}
	cmd.Stdout, cmd.Stderr = out, io.MultiWriter(errOut, progress)
	err := cmd.Run()
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, exec.ErrNotFound):
		return out, gitError{name + " isn’t installed on this server."}
	case ctx.Err() != nil:
		return out, gitError{name + " took too long and was stopped."}
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return out, err
	}
	msg := strings.TrimSpace(errOut.String())
	if msg == "" { // "nothing to commit" and hook output go to stdout
		msg = strings.TrimSpace(out.String())
	}
	if msg == "" {
		msg = err.Error()
	}
	return out, gitError{msg}
}

func gitFail(w http.ResponseWriter, err error) {
	if e := (gitError{}); errors.As(err, &e) {
		httpError(w, http.StatusUnprocessableEntity, e.msg)
		return
	}
	fail(w, err)
}

// open reads ?path= and gives the request a time limit.
func (g gitApp) open(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, string, bool) {
	dir, err := clean(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return nil, nil, "", false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	return ctx, cancel, dir, true
}

type gitRepo struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	GitHub string `json:"github,omitempty"` // owner/name
}

// gitDir is where a repository keeps its data; a worktree or submodule points elsewhere.
func gitDir(repo string) string {
	dir := filepath.Join(repo, ".git")
	if b, err := readSmall(dir); err == nil {
		dir = strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:"))
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(repo, dir)
		}
	}
	return dir
}

var githubURL = regexp.MustCompile(`(?m)^\s*url\s*=\s*(?:https://(?:[^@/\s]+@)?|ssh://git@|git@)github\.com[:/]([\w.-]+/[\w.-]+?)(?:\.git)?/?\s*$`)

// githubOf names the first GitHub remote, read from disk like headOf.
func githubOf(repo string) string {
	b, _ := readSmall(filepath.Join(gitDir(repo), "config"))
	if m := githubURL.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// headOf reads the branch from disk: running git in every folder found would
// be slow and would act on the config of repositories nobody opened.
func headOf(repo string) string {
	b, _ := readSmall(filepath.Join(gitDir(repo), "HEAD"))
	head := strings.TrimSpace(string(b))
	if name, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		return name
	}
	return head[:min(len(head), 8)]
}

func findRepos(roots []string, budget time.Duration) []gitRepo {
	out, seen, stop := []gitRepo{}, map[string]bool{}, time.Now().Add(budget)
	// Level by level, so one huge folder can't use up the time before the other sites are seen.
	for depth := 0; depth <= 4; depth++ {
		var next []string
		for _, dir := range roots {
			if time.Now().After(stop) {
				return out
			}
			if seen[dir] {
				continue
			}
			seen[dir] = true
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
				out = append(out, gitRepo{dir, headOf(dir), githubOf(dir)})
				if depth > 0 { // a home folder kept in git still has projects inside
					continue
				}
			}
			if depth == 4 {
				continue
			}
			des, _ := os.ReadDir(dir)
			for _, d := range des {
				if d.IsDir() && !strings.HasPrefix(d.Name(), ".") && d.Name() != "node_modules" && d.Name() != "vendor" {
					next = append(next, filepath.Join(dir, d.Name()))
				}
			}
		}
		roots = next
	}
	return out
}

var webFolders = []string{"/var/www", "/www/wwwroot", "/srv", "/opt"}

func (g gitApp) repos(w http.ResponseWriter, r *http.Request) {
	dirs, _ := homes(g.home)
	writeJSON(w, findRepos(append(dirs, webFolders...), 3*time.Second))
}

type gitFile struct {
	Path     string `json:"path"`
	From     string `json:"from,omitempty"`
	Staged   string `json:"staged,omitempty"`  // status letter in the index
	Changed  string `json:"changed,omitempty"` // status letter in the working tree
	Conflict bool   `json:"conflict,omitempty"`
}

type gitStatus struct {
	Root     string    `json:"root"`
	Branch   string    `json:"branch"`
	Detached bool      `json:"detached"`
	Upstream string    `json:"upstream"`
	Ahead    int       `json:"ahead"`
	Behind   int       `json:"behind"`
	Files    []gitFile `json:"files"`
	More     bool      `json:"more"`
	Branches []string  `json:"branches"`
	Remote   []string  `json:"remoteBranches"`
	Remotes  []string  `json:"remotes"`
	GitHub   string    `json:"github"`
	Stashes  []stash   `json:"stashes"`
}

type stash struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

func listStashes(ctx context.Context, root string) ([]stash, error) {
	list := []stash{}
	out, err := git(ctx, root, "", gitMaxDiff, "stash", "list", "--format=%H%x00%gs")
	for line := range strings.Lines(out.String()) {
		id, label, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		list = append(list, stash{id, label})
	}
	return list, err
}

// parseStatus reads "git status --porcelain=v2 --branch -z".
func parseStatus(out string, cut bool) gitStatus {
	s := gitStatus{Files: []gitFile{}, More: cut}
	recs := strings.Split(out, "\x00")
	recs = recs[:len(recs)-1] // after the last NUL: nothing, or half a record if cut
	letter := func(b byte) string { return strings.Trim(string(b), ".") }
	for i := 0; i < len(recs); i++ {
		kind, rest, _ := strings.Cut(recs[i], " ")
		var f gitFile
		switch kind {
		case "#":
			key, v, _ := strings.Cut(rest, " ")
			switch key {
			case "branch.head":
				s.Branch, s.Detached = v, v == "(detached)"
			case "branch.upstream":
				s.Upstream = v
			case "branch.ab":
				a, b, _ := strings.Cut(v, " ")
				s.Ahead, _ = strconv.Atoi(strings.TrimPrefix(a, "+"))
				s.Behind, _ = strconv.Atoi(strings.TrimPrefix(b, "-"))
			}
			continue
		case "?":
			f = gitFile{Path: rest, Changed: "?"}
		case "1", "2", "u":
			// Fields before the path, which may itself contain spaces.
			n := map[string]int{"1": 8, "2": 9, "u": 10}[kind]
			p := strings.SplitN(rest, " ", n)
			if len(p) < n || len(p[0]) != 2 {
				continue
			}
			f = gitFile{Path: p[n-1], Staged: letter(p[0][0]), Changed: letter(p[0][1])}
			if kind == "u" {
				f = gitFile{Path: p[n-1], Conflict: true}
			}
			if kind == "2" && i+1 < len(recs) {
				i++
				f.From = recs[i]
			}
		default:
			continue
		}
		if len(s.Files) == gitMaxFiles {
			s.More = true
			break
		}
		s.Files = append(s.Files, f)
	}
	return s
}

func readStatus(ctx context.Context, dir string) (gitStatus, error) {
	top, err := git(ctx, dir, "", gitMaxDiff, "rev-parse", "--show-toplevel")
	if err != nil {
		return gitStatus{}, err
	}
	root := strings.TrimSuffix(top.String(), "\n")
	out, err := git(ctx, root, "", gitMaxList, "status", "--porcelain=v2", "--branch", "-z")
	if err != nil {
		return gitStatus{}, err
	}
	s := parseStatus(out.String(), out.cut)
	s.Root, s.Branches, s.Remote = root, []string{}, []string{}
	refs, err := git(ctx, root, "", gitMaxList, "for-each-ref", "--sort=-committerdate", "--format=%(refname)%00%(symref)", "refs/heads", "refs/remotes")
	if err != nil {
		return s, err
	}
	for line := range strings.Lines(refs.String()) {
		ref, sym, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			s.Branches = append(s.Branches, name)
		} else if sym == "" { // origin/HEAD is only an alias
			s.Remote = append(s.Remote, strings.TrimPrefix(ref, "refs/remotes/"))
		}
	}
	remotes, err := git(ctx, root, "", gitMaxDiff, "remote")
	if err != nil {
		return s, err
	}
	s.Remotes, s.GitHub = strings.Fields(remotes.String()), githubOf(root)
	s.Stashes, err = listStashes(ctx, root)
	return s, err
}

func (g gitApp) status(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, dir, ok := g.open(w, r)
	if !ok {
		return
	}
	defer cancel()
	s, err := readStatus(ctx, dir)
	if err != nil {
		gitFail(w, err)
		return
	}
	writeJSON(w, s)
}

var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// diff shows a commit (?commit=), or changes to ?file=: staged with ?staged=1,
// all of it as new with ?new=1.
func (g gitApp) diff(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, dir, ok := g.open(w, r)
	if !ok {
		return
	}
	defer cancel()
	q := r.URL.Query()
	// Repository config may name programs to run for diffs; never run them here.
	safe := []string{"--no-ext-diff", "--no-textconv"}
	var args []string
	switch commit := q.Get("commit"); {
	case commit != "":
		if !commitID.MatchString(commit) {
			httpError(w, http.StatusBadRequest, "Bad commit id")
			return
		}
		args = append([]string{"show", "--no-show-signature", "--stat", "--patch", "-m", "--first-parent", "--format=commit %H%nAuthor: %an <%ae>%nDate:   %ad%n%n%B"}, append(safe, commit, "--")...)
	case q.Get("new") != "":
		args = append([]string{"diff", "--no-index"}, append(safe, "--", os.DevNull, q.Get("file"))...)
	default:
		args = append([]string{"diff"}, safe...)
		if q.Get("staged") != "" {
			args = append(args, "--cached")
		}
		args = append(append(args, "--"), q["file"]...)
	}
	out, err := git(ctx, dir, "", gitMaxDiff, args...)
	if err != nil && !(q.Get("new") != "" && out.Len() > 0) { // --no-index exits 1 when there is a difference
		gitFail(w, err)
		return
	}
	writeJSON(w, map[string]any{"text": out.String(), "cut": out.cut})
}

type gitCommit struct {
	ID      string `json:"id"`
	Author  string `json:"author"`
	Time    uint64 `json:"time"` // milliseconds
	Refs    string `json:"refs"`
	Subject string `json:"subject"`
}

func (g gitApp) log(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, dir, ok := g.open(w, r)
	if !ok {
		return
	}
	defer cancel()
	commits := []gitCommit{}
	if _, err := git(ctx, dir, "", 1024, "rev-parse", "--quiet", "--verify", "HEAD"); err != nil {
		writeJSON(w, commits) // a new repository has no history yet
		return
	}
	skip := strconv.FormatUint(num(r.URL.Query().Get("skip")), 10)
	out, err := git(ctx, dir, "", gitMaxList, "log", "-z", "--no-show-signature", "-n", strconv.Itoa(gitLogPage), "--skip="+skip, "--format=%H%x1f%an%x1f%at%x1f%D%x1f%s")
	if err != nil {
		gitFail(w, err)
		return
	}
	for rec := range strings.SplitSeq(out.String(), "\x00") {
		if f := strings.SplitN(rec, "\x1f", 5); len(f) == 5 {
			commits = append(commits, gitCommit{f[0], f[1], num(f[2]) * 1000, f[3], f[4]})
		}
	}
	writeJSON(w, commits)
}

func (g gitApp) run(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path, Op, Message, Name string
		Files                   []string
	}
	if !readJSON(w, r, &in) {
		return
	}
	dir, err := clean(in.Path)
	if err != nil {
		fail(w, err)
		return
	}
	if strings.HasPrefix(in.Name, "-") || (in.Name == "" && (in.Op == "switch" || strings.HasPrefix(in.Op, "branch"))) {
		httpError(w, http.StatusBadRequest, "That is not a branch name")
		return
	}
	// Once started, finish even if the browser goes away: half a pull helps nobody.
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()

	var args []string
	switch in.Op {
	case "stage": // no files means everything
		args = append([]string{"add", "-A", "--"}, in.Files...)
	case "unstage":
		args = append([]string{"reset", "-q", "--"}, in.Files...)
	case "discard":
		if len(in.Files) == 0 {
			httpError(w, http.StatusBadRequest, "Choose the files to discard")
			return
		}
		args = append([]string{"restore", "--worktree", "--"}, in.Files...)
	case "commit":
		args = []string{"commit", "-F", "-"}
	case "switch":
		args = []string{"switch", in.Name}
	case "branch":
		args = []string{"switch", "-c", in.Name}
	case "branch-delete": // git refuses if commits would be lost
		args = []string{"branch", "-d", in.Name}
	case "branch-delete-force":
		args = []string{"branch", "-D", in.Name}
	case "stash": // new files too: people expect a clean folder
		args = []string{"stash", "push", "--include-untracked", "-m", in.Message}
	case "stash-pop", "stash-drop":
		// stash@{0} means another entry as soon as someone stashes in a terminal, so find it by its commit.
		list, err := listStashes(ctx, dir)
		if err != nil {
			gitFail(w, err)
			return
		}
		i := slices.IndexFunc(list, func(s stash) bool { return s.ID == in.Name })
		if i < 0 {
			gitFail(w, gitError{"Those stashed changes are gone."})
			return
		}
		args = []string{"stash", strings.TrimPrefix(in.Op, "stash-"), "stash@{" + strconv.Itoa(i) + "}"}
	case "fetch":
		args = []string{"fetch"}
	case "pull": // never creates a surprise merge
		args = []string{"pull", "--ff-only"}
	case "push":
		s, err := readStatus(ctx, dir)
		if err != nil {
			gitFail(w, err)
			return
		}
		args = []string{"push"}
		if s.Upstream == "" {
			if s.Detached || len(s.Remotes) == 0 {
				gitFail(w, gitError{"There is no branch or no remote to push to."})
				return
			}
			remote := s.Remotes[0]
			for _, name := range s.Remotes {
				if name == "origin" {
					remote = name
				}
			}
			args = []string{"push", "-u", remote, "HEAD"}
		}
	default:
		httpError(w, http.StatusBadRequest, "Unknown action")
		return
	}
	if _, err := git(ctx, dir, in.Message, gitMaxDiff, args...); err != nil {
		gitFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
