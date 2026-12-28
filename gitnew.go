package main

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Getting repositories onto the server: create, clone, and the SSH key for private ones.

func (g gitApp) create(w http.ResponseWriter, r *http.Request) {
	var in struct{ Folder, Name string }
	if !readJSON(w, r, &in) {
		return
	}
	dir, err := newFolder(in.Folder, in.Name)
	if err != nil {
		gitFail(w, err)
		return
	}
	if err := vacant(dir); err != nil { // never takes over an existing folder
		fail(w, err)
		return
	}
	if err := makeDirs(r.Context(), dir); err != nil {
		gitFail(w, err)
		return
	}
	if _, err := git(r.Context(), dir, "", gitMaxDiff, "init"); err != nil {
		gitFail(w, err)
		return
	}
	writeJSON(w, map[string]string{"path": dir})
}

// newFolder checks the name and returns the full path.
func newFolder(folder, name string) (string, error) {
	parent, err := clean(folder)
	if err != nil {
		return "", err
	}
	if name == "" || name == "." || name == ".." || name == ".git" || strings.ContainsAny(name, "/\x00") {
		return "", gitError{"That name can’t be used for a folder."}
	}
	return filepath.Join(parent, name), nil
}

var (
	cloneURL   = regexp.MustCompile(`^(?:(?:https?|ssh|git|file)://[^\s-][^\s]*|[\w.-]+@[\w][\w.-]*:[^\s]+)$`)
	githubRepo = regexp.MustCompile(`^\w[\w.-]*/[\w.-]+$`)
	progressRE = regexp.MustCompile(`\d+% |^Cloning into|^remote: (Enumerating|Total)`)
)

// cloneAddress accepts what people paste: an address, or owner/name for GitHub.
func cloneAddress(s string) (url, name string, ok bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "/")
	if githubRepo.MatchString(s) {
		s = "https://github.com/" + strings.TrimSuffix(s, ".git") + ".git"
	}
	name = strings.TrimSuffix(s[strings.LastIndexAny(s, "/:")+1:], ".git")
	return s, name, cloneURL.MatchString(s) && !strings.HasPrefix(s, "-")
}

// cloneJob is polled: a proxy in front of us may cut requests that take minutes.
type cloneJob struct {
	sync.Mutex
	Path     string `json:"path"`
	Progress string `json:"progress"`
	Done     bool   `json:"done"`
	Error    string `json:"error,omitempty"`
}

// Write keeps git's latest progress line. It redraws one line with "\r".
func (j *cloneJob) Write(b []byte) (int, error) {
	j.Lock()
	defer j.Unlock()
	for line := range strings.FieldsFuncSeq(string(b), func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.Contains(line, "% ") {
			j.Progress = strings.TrimSpace(strings.TrimPrefix(line, "remote: "))
		}
	}
	return len(b), nil
}

func (g gitApp) clone(w http.ResponseWriter, r *http.Request) {
	var in struct{ URL, Folder string }
	if !readJSON(w, r, &in) {
		return
	}
	url, name, ok := cloneAddress(in.URL)
	if !ok {
		gitFail(w, gitError{"That isn’t a repository address. Paste one that starts with https:// or git@, or type owner/name for GitHub."})
		return
	}
	dir, err := newFolder(in.Folder, name)
	if err != nil {
		gitFail(w, err)
		return
	}
	if err := makeDirs(r.Context(), filepath.Dir(dir)); err != nil {
		gitFail(w, err)
		return
	}
	id, job := rand.Text(), &cloneJob{Path: dir}
	g.clones.Store(id, job)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		_, err := tool(ctx, filepath.Dir(dir), "", gitMaxDiff, job, "git", "clone", "--progress", "--", url, dir)
		job.Lock()
		job.Done = true
		if err != nil {
			job.Error = withoutProgress(err.Error())
		}
		job.Unlock()
		time.AfterFunc(10*time.Minute, func() { g.clones.Delete(id) })
	}()
	writeJSON(w, map[string]string{"id": id})
}

func withoutProgress(msg string) string {
	var keep []string
	for line := range strings.FieldsFuncSeq(msg, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if !progressRE.MatchString(line) {
			keep = append(keep, line)
		}
	}
	if len(keep) == 0 {
		return msg
	}
	return strings.Join(keep, "\n")
}

func (g gitApp) cloneState(w http.ResponseWriter, r *http.Request) {
	v, ok := g.clones.Load(r.URL.Query().Get("id"))
	if !ok {
		httpError(w, http.StatusNotFound, "The clone was interrupted because Termindos restarted.")
		return
	}
	job := v.(*cloneJob)
	job.Lock()
	defer job.Unlock()
	writeJSON(w, job)
}

// readKey returns the first public key ssh would offer by default.
func (g gitApp) readKey() string {
	for _, kind := range []string{"ed25519", "ecdsa", "rsa"} {
		if b, err := os.ReadFile(filepath.Join(g.home, ".ssh", "id_"+kind+".pub")); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

func (g gitApp) key(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]string{"key": g.readKey()})
}

func (g gitApp) makeKey(w http.ResponseWriter, r *http.Request) {
	dir := filepath.Join(g.home, ".ssh")
	file := filepath.Join(dir, "id_ed25519")
	if g.readKey() == "" {
		if _, err := os.Lstat(file); err == nil { // ssh-keygen must never be asked to overwrite a key
			gitFail(w, gitError{"There is already a private key at " + file + ", but its .pub file is missing."})
			return
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fail(w, err)
			return
		}
		name, host := "termindos", "server"
		if u, err := user.Current(); err == nil {
			name = u.Username
		}
		if h, err := os.Hostname(); err == nil {
			host = h
		}
		// Without a passphrase: the Git app has nowhere to ask for one.
		if _, err := tool(r.Context(), dir, "", 4096, io.Discard, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", name+"@"+host, "-f", file); err != nil {
			gitFail(w, err)
			return
		}
	}
	g.key(w, r)
}
