package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCloneAddress(t *testing.T) {
	for in, want := range map[string]string{
		"cli/cli":                          "https://github.com/cli/cli.git cli",
		" https://github.com/cli/cli/ ":    "https://github.com/cli/cli cli",
		"git@gitlab.com:team/sub/site.git": "git@gitlab.com:team/sub/site.git site",
		"git@host:site.git":                "git@host:site.git site",
		"ssh://git@host:2222/a/b.git":      "ssh://git@host:2222/a/b.git b",
		"--upload-pack=touch /tmp/x":       "",
		"-x/y":                             "",
		"ext::sh -c id":                    "",
		"ssh://-oProxyCommand=id/x":        "",
		"git@-oProxyCommand=id:x":          "",
		"/etc":                             "",
		"":                                 "",
	} {
		url, name, ok := cloneAddress(in)
		if got := url + " " + name; ok != (want != "") || ok && got != want {
			t.Errorf("%q: got %q %v", in, got, ok)
		}
	}
}

func TestGithubOf(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/a/b.git": "a/b", "https://tok@github.com/a/b.c": "a/b.c", "git@github.com:a/b.git": "a/b", "ssh://git@github.com/a/b": "a/b",
		"https://gitlab.com/a/b.git": "", "https://evilgithub.com/a/b": "", "https://example.com/github.com/a/b": "",
	} {
		repo := t.TempDir()
		put(t, repo+"/.git/config", "[remote \"origin\"]\n\turl = "+url+"\n")
		if got := githubOf(repo); got != want {
			t.Errorf("%s: got %q", url, got)
		}
	}
}

func (c *client) cloneDone(url, folder string) (job struct {
	Path, Error string
	Done        bool
}) {
	c.Helper()
	var start struct{ ID string }
	json.Unmarshal([]byte(c.want(200, "POST", "/api/git/clone", map[string]any{"url": url, "folder": folder})), &start)
	for range 100 {
		json.Unmarshal([]byte(c.want(200, "GET", "/api/git/clone?id="+start.ID, nil)), &job)
		if job.Done {
			return job
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.Fatal("the clone never finished")
	return job
}

func TestGitCloneAndCreate(t *testing.T) {
	c, repo := startGit(t)
	folder := filepath.Join(filepath.Dir(repo), "Projects")
	job := c.cloneDone("file://"+repo, folder)
	if job.Error != "" || job.Path != folder+"/project" {
		t.Fatalf("clone: %+v", job)
	}
	if b, _ := os.ReadFile(job.Path + "/a.txt"); string(b) != "one\n" {
		t.Fatalf("cloned file: %q", b)
	}
	if job = c.cloneDone("file://"+repo, folder); !strings.Contains(job.Error, "already exists") {
		t.Fatalf("second clone: %+v", job)
	}
	c.want(422, "POST", "/api/git/clone", map[string]any{"url": "ext::sh -c id", "folder": folder})
	c.want(404, "GET", "/api/git/clone?id=nope", nil)

	c.want(200, "POST", "/api/git/new", map[string]any{"folder": folder, "name": "fresh"})
	if s := c.gitStatus(folder + "/fresh"); s.Branch != "main" || len(s.Stashes) != 0 {
		t.Fatalf("new repository: %+v", s)
	}
	for _, name := range []string{"", "..", "a/b", ".git"} {
		c.want(422, "POST", "/api/git/new", map[string]any{"folder": folder, "name": name})
	}
	if code, _ := c.req("POST", "/api/git/new", map[string]any{"folder": folder, "name": "fresh"}); code < 400 {
		t.Fatal("took over an existing folder")
	}
}

func TestGitStashAndBranches(t *testing.T) {
	c, repo := startGit(t)
	put(t, repo+"/a.txt", "changed\n")
	put(t, repo+"/new.txt", "new\n")
	c.gitDo(204, repo, "stash", map[string]any{"message": "first idea"})
	s := c.gitStatus(repo)
	if len(s.Files) != 0 || len(s.Stashes) != 1 || !strings.Contains(s.Stashes[0].Label, "first idea") {
		t.Fatalf("after stash: %+v", s)
	}
	first := s.Stashes[0].ID
	put(t, repo+"/b.txt", "second\n")
	c.gitDo(204, repo, "stash", map[string]any{"message": "second idea"})
	c.gitDo(204, repo, "stash-pop", map[string]any{"name": first}) // no longer stash@{0}
	if s = c.gitStatus(repo); len(s.Files) != 2 || len(s.Stashes) != 1 || !strings.Contains(s.Stashes[0].Label, "second idea") {
		t.Fatalf("after restore: %+v", s)
	}
	c.gitDo(422, repo, "stash-drop", map[string]any{"name": first})
	c.gitDo(204, repo, "stash-drop", map[string]any{"name": s.Stashes[0].ID})

	c.gitDo(204, repo, "branch", map[string]any{"name": "idea"})
	c.gitDo(204, repo, "stage", nil)
	c.gitDo(204, repo, "commit", map[string]any{"message": "idea"})
	c.gitDo(204, repo, "switch", map[string]any{"name": "main"})
	c.gitDo(422, repo, "branch-delete", map[string]any{"name": "idea"})
	c.gitDo(400, repo, "branch-delete-force", nil)
	c.gitDo(204, repo, "branch-delete-force", map[string]any{"name": "idea"})
	if s = c.gitStatus(repo); len(s.Branches) != 1 {
		t.Fatalf("branches: %+v", s.Branches)
	}
}

func TestSSHKeyIsNeverReplaced(t *testing.T) {
	c := start(t).login()
	if out := c.want(200, "GET", "/api/git/key", nil); !strings.Contains(out, `"key":""`) {
		t.Fatal(out)
	}
	made := c.want(200, "POST", "/api/git/key", nil)
	if !strings.Contains(made, "ssh-ed25519 ") || c.want(200, "POST", "/api/git/key", nil) != made {
		t.Fatalf("key: %s", made)
	}
	file := c.home + "/.ssh/id_ed25519"
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("private key: %v %v", st, err)
	}
	os.Remove(file + ".pub")
	c.want(422, "POST", "/api/git/key", nil)
}

// A stand-in for gh prints what it was asked to do.
func TestGitHub(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	c := start(t).login()
	fake := func(script string) {
		put(t, bin+"/gh", "#!/bin/sh\n"+script)
		if err := os.Chmod(bin+"/gh", 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const me = "/api/github?what=me"
	fake("echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4")
	if out := c.want(200, "GET", me, nil); !strings.Contains(out, `"installed":true,"login":""`) {
		t.Fatal(out)
	}
	fake("echo 'error connecting to api.github.com' >&2; exit 1")
	c.want(422, "GET", me, nil)
	fake("echo octocat")
	if out := c.want(200, "GET", me, nil); !strings.Contains(out, `"login":"octocat"`) {
		t.Fatal(out)
	}

	fake(`printf '%s\n' "$@" >"` + bin + `/args"; echo '{"url":"https://github.com/x"}'`)
	asked := func() string { b, _ := os.ReadFile(bin + "/args"); return string(b) }
	c.want(200, "GET", "/api/github?what=pulls&repo=a/b&page=2", nil)
	if !strings.HasPrefix(asked(), "api\nrepos/a/b/pulls?per_page=50&page=2\n") {
		t.Fatal(asked())
	}
	c.want(200, "GET", "/api/github?what=repos&page=3", nil)
	if !strings.HasPrefix(asked(), "api\nuser/repos?sort=pushed&per_page=100&page=3\n") {
		t.Fatal(asked())
	}
	c.want(200, "POST", "/api/github", map[string]any{"op": "pull", "repo": "a/b", "title": "@/etc/passwd", "head": "x", "base": "main"})
	if !strings.Contains(asked(), "\n-f\ntitle=@/etc/passwd\n") || strings.Contains(asked(), "-F") {
		t.Fatal(asked())
	}
	for _, repo := range []string{"", "a", "a/..", "../user", "a/b/c", "a/b?x", "-a/b"} {
		c.want(400, "GET", "/api/github?what=pulls&repo="+q(repo), nil)
		c.want(400, "POST", "/api/github", map[string]any{"op": "issue", "repo": repo, "title": "x"})
	}
	c.want(400, "GET", "/api/github?what=secrets&repo=a/b", nil)
	c.want(422, "POST", "/api/github", map[string]any{"op": "publish", "path": c.home, "name": "--public"})
}
