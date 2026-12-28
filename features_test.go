package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// startGit signs in and makes ~/project with one commit, pushed to a bare remote.
func startGit(t *testing.T) (c *client, repo string) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	put(t, cfg, "[user]\nname = Test\nemail = test@example.com\n[init]\ndefaultBranch = main\n")
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	c = start(t).login()
	home, err := filepath.EvalSymlinks(c.home)
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(home, "project")
	put(t, repo+"/a.txt", "one\n")
	remote := filepath.Join(t.TempDir(), "remote.git")
	sh(t, home, "git", "init", "-q", "--bare", remote)
	sh(t, repo, "git", "init", "-q")
	sh(t, repo, "git", "add", ".")
	sh(t, repo, "git", "commit", "-qm", "first")
	sh(t, repo, "git", "remote", "add", "origin", remote)
	return c, repo
}

func (c *client) gitDo(code int, repo, op string, extra map[string]any) string {
	c.Helper()
	body := map[string]any{"path": repo, "op": op}
	for k, v := range extra {
		body[k] = v
	}
	return c.want(code, "POST", "/api/git", body)
}

func (c *client) gitStatus(repo string) (s gitStatus) {
	c.Helper()
	if err := json.Unmarshal([]byte(c.want(200, "GET", "/api/git/status?path="+q(repo), nil)), &s); err != nil {
		c.Fatal(err)
	}
	return s
}

func TestGitWorkflow(t *testing.T) {
	c, repo := startGit(t)
	if out := c.want(200, "GET", "/api/git/repos", nil); !strings.Contains(out, `project","branch":"main"`) {
		t.Fatalf("repository not found: %s", out)
	}
	const odd = "-new *file\n\"é\".txt"
	put(t, repo+"/a.txt", "two\n")
	put(t, repo+"/"+odd, "hello\n")
	if s := c.gitStatus(repo); len(s.Files) != 2 || s.Root != repo {
		t.Fatalf("status: %+v", s)
	}
	if out := c.want(200, "GET", "/api/git/diff?path="+q(repo)+"&file=a.txt", nil); !strings.Contains(out, `-one\n+two`) {
		t.Fatalf("diff: %s", out)
	}
	if out := c.want(200, "GET", "/api/git/diff?new=1&path="+q(repo)+"&file="+q(odd), nil); !strings.Contains(out, "+hello") {
		t.Fatalf("diff of a new file: %s", out)
	}
	c.gitDo(204, repo, "stage", map[string]any{"files": []string{odd}})
	if s := c.gitStatus(repo); !reflect.DeepEqual(s.Files, []gitFile{{Path: odd, Staged: "A"}, {Path: "a.txt", Changed: "M"}}) &&
		!reflect.DeepEqual(s.Files, []gitFile{{Path: "a.txt", Changed: "M"}, {Path: odd, Staged: "A"}}) {
		t.Fatalf("only the odd name should be staged: %+v", s.Files)
	}
	c.gitDo(204, repo, "unstage", map[string]any{"files": []string{odd}})
	c.gitDo(400, repo, "discard", nil) // never everything by accident
	c.gitDo(204, repo, "discard", map[string]any{"files": []string{"a.txt"}})
	if b, _ := os.ReadFile(repo + "/a.txt"); string(b) != "one\n" {
		t.Fatalf("discard left %q", b)
	}

	c.gitDo(204, repo, "branch", map[string]any{"name": "topic"})
	c.gitDo(204, repo, "stage", nil)
	c.gitDo(204, repo, "commit", map[string]any{"message": "second\n\n# kept"})
	if got := sh(t, repo, "git", "log", "-1", "--format=%B"); got != "second\n\n# kept" {
		t.Fatalf("message: %q", got)
	}
	c.gitDo(422, repo, "commit", map[string]any{"message": "nothing staged"})
	c.gitDo(204, repo, "push", nil) // first push sets the upstream
	if s := c.gitStatus(repo); s.Branch != "topic" || s.Upstream != "origin/topic" || s.Ahead != 0 || len(s.Branches) != 2 {
		t.Fatalf("after push: %+v", s)
	}

	var log []gitCommit
	json.Unmarshal([]byte(c.want(200, "GET", "/api/git/log?path="+q(repo), nil)), &log)
	if len(log) != 2 || log[0].Subject != "second" {
		t.Fatalf("log: %+v", log)
	}
	if out := c.want(200, "GET", "/api/git/diff?path="+q(repo)+"&commit="+log[0].ID, nil); !strings.Contains(out, "+hello") {
		t.Fatalf("commit: %s", out)
	}

	// Someone else pushes; pull fast-forwards, but never merges on its own.
	other := filepath.Join(t.TempDir(), "other")
	sh(t, repo, "git", "clone", "-qb", "topic", sh(t, repo, "git", "remote", "get-url", "origin"), other)
	put(t, other+"/b.txt", "b\n")
	sh(t, other, "git", "add", ".")
	sh(t, other, "git", "commit", "-qm", "third")
	sh(t, other, "git", "push", "-q")
	c.gitDo(204, repo, "fetch", nil)
	if s := c.gitStatus(repo); s.Behind != 1 {
		t.Fatalf("behind: %+v", s)
	}
	c.gitDo(204, repo, "pull", nil)
	c.gitDo(204, repo, "switch", map[string]any{"name": "main"})
	if s := c.gitStatus(repo); s.Branch != "main" {
		t.Fatalf("switch: %+v", s)
	}
}

func TestGitRejectsOptionsAndForeignPrograms(t *testing.T) {
	c, repo := startGit(t)
	mark := filepath.Join(t.TempDir(), "ran")
	put(t, repo+"/evil.sh", "#!/bin/sh\ntouch '"+mark+"'\n")
	os.Chmod(repo+"/evil.sh", 0o755)
	put(t, repo+"/.gitattributes", "*.txt diff=evil\n")
	for _, k := range []string{"core.fsmonitor", "diff.external", "diff.evil.textconv", "diff.evil.command"} {
		sh(t, repo, "git", "config", k, repo+"/evil.sh")
	}
	put(t, repo+"/a.txt", "two\n")
	id := sh(t, repo, "git", "-c", "core.fsmonitor=false", "rev-parse", "HEAD")
	os.Remove(mark)
	c.want(200, "GET", "/api/git/repos", nil)
	c.gitStatus(repo)
	c.want(200, "GET", "/api/git/diff?file=a.txt&path="+q(repo), nil)
	c.want(200, "GET", "/api/git/diff?commit="+id+"&path="+q(repo), nil)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("looking at a repository ran a program it named")
	}
	c.want(400, "GET", "/api/git/diff?commit=--output=x&path="+q(repo), nil)
	c.gitDo(400, repo, "branch", map[string]any{"name": "--orphan"})
	c.gitDo(400, repo, "gc", nil)
	c.want(400, "GET", "/api/git/status?path=relative", nil)
	c.want(422, "GET", "/api/git/status?path="+q(t.TempDir()), nil)
	c.want(404, "GET", "/api/git/status?path=/no/such/folder", nil)
}

func TestGitNewRepositoryAndHook(t *testing.T) {
	c, repo := startGit(t)
	fresh := filepath.Join(filepath.Dir(repo), "fresh")
	put(t, fresh+"/x", "x")
	sh(t, fresh, "git", "init", "-q")
	if out := c.want(200, "GET", "/api/git/log?path="+q(fresh), nil); strings.TrimSpace(out) != "[]" {
		t.Fatalf("log of a new repository: %s", out)
	}
	c.gitDo(204, fresh, "stage", nil)
	c.gitDo(204, fresh, "unstage", nil)
	c.gitDo(204, fresh, "stage", nil)
	put(t, fresh+"/.git/hooks/pre-commit", "#!/bin/sh\necho no thanks >&2\nexit 1\n")
	os.Chmod(fresh+"/.git/hooks/pre-commit", 0o755)
	if out := c.gitDo(422, fresh, "commit", map[string]any{"message": "m"}); !strings.Contains(out, "no thanks") {
		t.Fatalf("hook output is lost: %s", out)
	}
}

func TestParseStatusRenamesConflictsAndCutOutput(t *testing.T) {
	out := "# branch.head main\x00# branch.ab +2 -3\x002 R. N... 100644 100644 100644 aa bb R100 new name\x00old name\x00" +
		"u UU N... 100644 100644 100644 100644 aa bb cc both sides\x00? half"
	s := parseStatus(out, true)
	want := []gitFile{{Path: "new name", From: "old name", Staged: "R"}, {Path: "both sides", Conflict: true}}
	if !reflect.DeepEqual(s.Files, want) || !s.More || s.Ahead != 2 || s.Behind != 3 {
		t.Fatalf("%+v", s)
	}
	parseStatus("", false)
}

func TestFindReposSkipsClutter(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"a", "node_modules/x", ".cache/y", "a/inner", "b/c/d"} {
		put(t, filepath.Join(root, p, ".git/HEAD"), "ref: refs/heads/feature/one\n")
	}
	for _, r := range findRepos([]string{root}, time.Second) {
		if r.Path == root+"/a/inner" {
			t.Fatal("a repository inside another one is clutter")
		}
	}
	got := findRepos([]string{root, root + "/a", "/no/such"}, time.Second)
	// "a" is also a folder to search in, so what is inside it counts too.
	want := []gitRepo{{root + "/a", "feature/one", ""}, {root + "/a/inner", "feature/one", ""}, {root + "/b/c/d", "feature/one", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestParseMounts(t *testing.T) {
	in := `/dev/sda1 / ext4 rw 0 0
tmpfs /run tmpfs rw 0 0
/dev/loop3 /snap/core/1 squashfs ro 0 0
/dev/sda15 /boot/efi vfat rw 0 0
/dev/sdb1 /mnt/my\040disk ext4 rw 0 0
/dev/sda1 /var/lib/docker/x ext4 rw 0 0
nas:/files /mnt/nas nfs4 rw 0 0
short
`
	var got []string
	parseMounts(in, func(path, device string, local bool) {
		if !local {
			path += " (network)"
		}
		got = append(got, path)
	})
	if want := []string{"/", "/mnt/my disk", "/mnt/nas (network)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestFindPanelsAndFolders(t *testing.T) {
	root := t.TempDir()
	put(t, root+"/etc/webmin/config", "")
	put(t, root+"/www/server/panel/data/port.pl", "34567\n")
	if err := os.MkdirAll(root+"/srv", 0o755); err != nil { // empty, so not worth showing
		t.Fatal(err)
	}
	got := findPanels(root, []process{{Name: "portainer"}})
	var ids []string
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	if !reflect.DeepEqual(ids, []string{"aapanel", "portainer", "webmin"}) || got[0].Port != 34567 {
		t.Fatalf("%+v", got)
	}
	if f := findFolders(root); !reflect.DeepEqual(f, []string{"/etc"}) {
		t.Fatalf("%q", f)
	}
	c := start(t)
	c.want(401, "GET", "/api/places", nil)
	c.want(401, "GET", "/api/git/repos", nil)
	c.login().want(200, "GET", "/api/places", nil)
}

func TestSetupAndServiceAgreeOnTheConfigFolder(t *testing.T) {
	t.Setenv("HOME", "/home/x")
	t.Setenv("XDG_CONFIG_HOME", "/elsewhere")
	if dir, err := configDir(); err != nil || dir != "/home/x/.config/termindos" { // install.sh looks here too
		t.Fatal(dir, err)
	}
}

func TestStoreReadsPackages(t *testing.T) {
	policy := parsePolicy(`nginx:
  Installed: 1.24.0-2
  Candidate: 1.24.0-3
  Version table:
     1.24.0-3 500
        500 http://archive.ubuntu.com/ubuntu noble/main amd64 Packages
 *** 1.24.0-2 100
docker.io:
  Installed: (none)
  Candidate: 27.5
postgresql:
  Installed: (none)
  Candidate: 16+257
apache2:
  Installed: (none)
  Candidate: 2.4
`)
	busy := listening("  sl  local_address rem_address   st\n   0: 0100007F:1538 00000000:0000 0A 0:0\n   1: 0100007F:0050 0100007F:9999 01 0:0\n",
		"   0: 00000000000000000000000000000000:0050 00000000000000000000000000000000:0000 0A 0:0\nshort\n")
	if !busy[80] || !busy[5432] || len(busy) != 2 {
		t.Fatalf("ports: %v", busy)
	}
	got := map[string]storeApp{}
	for _, a := range resolveStore(policy, busy, func(bin string) bool { return bin == "nginx" || bin == "caddy" }) {
		got[a.Name] = a
	}
	if a := got["Nginx"]; a.Installed != "1.24.0-2" || a.Available != "1.24.0-3" || a.Other || a.Busy != nil {
		t.Errorf("installed: %+v", a) // its own port is not a clash
	}
	if a := got["Docker"]; !reflect.DeepEqual(a.Packages, []string{"docker.io"}) || a.Installed != "" {
		t.Errorf("missing extras must be left out: %+v", a)
	}
	if a := got["PostgreSQL"]; !reflect.DeepEqual(a.Busy, []int{5432}) {
		t.Errorf("busy port: %+v", a)
	}
	if a := got["Caddy"]; !a.Other || a.Available != "" {
		t.Errorf("installed another way: %+v", a)
	}
	if len(catalog[2].Packages) != 3 {
		t.Error("the catalog itself was changed")
	}
}

func TestStoreCatalogIsSafeToType(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range catalog {
		if seen[a.Name] || a.About == "" || len(a.Packages) == 0 {
			t.Errorf("bad entry %q", a.Name)
		}
		seen[a.Name] = true
		for _, p := range a.Packages {
			if strings.Trim(p, "abcdefghijklmnopqrstuvwxyz0123456789.+-") != "" || strings.HasPrefix(p, "-") {
				t.Errorf("not a package name: %q", p)
			}
		}
	}
}

func TestStoreHandler(t *testing.T) {
	c := start(t)
	c.want(401, "GET", "/api/store", nil)
	c.login()
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	c.want(501, "GET", "/api/store", nil)
	put(t, bin+"/apt-cache", "#!/bin/sh\nprintf 'git:\\n  Installed: 2.43\\n  Candidate: 2.43\\n'\n")
	os.Chmod(bin+"/apt-cache", 0o755)
	if out := c.want(200, "GET", "/api/store", nil); !strings.Contains(out, `"installed":"2.43"`) {
		t.Fatal(out)
	}
}

func TestAdminRights(t *testing.T) {
	for _, c := range []struct {
		uid    int
		groups []string
		want   string
	}{{0, nil, "root"}, {1000, []string{"desk", "sudo"}, "sudo"}, {1000, []string{"wheel"}, "sudo"}, {1000, []string{"desk", "sudoers"}, ""}, {1000, nil, ""}} {
		if got := adminRights(c.uid, c.groups); got != c.want {
			t.Errorf("%d %v: got %q, want %q", c.uid, c.groups, got, c.want)
		}
	}
}

func TestLoginUsers(t *testing.T) {
	got := loginUsers("root:x:0:0::/root:/bin/bash\nwww-data:x:33:33::/:/usr/sbin/nologin\ndesk:x:1000:1000::/home/desk:/bin/bash\n" +
		"bot:x:1001:1001::/:/usr/sbin/nologin\na;reboot:x:1002:1002::/:/bin/sh\n-x:x:1003:1003::/:/bin/sh\nnobody:x:65534:65534::/:/bin/sh\nbroken\nann:x:1004:1004::/home/ann:/bin/zsh")
	if !slices.Equal(got, []string{"root", "desk", "ann"}) {
		t.Errorf("got %q", got)
	}
}
