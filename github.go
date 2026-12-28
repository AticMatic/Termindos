package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The GitHub app talks to GitHub through the server's own "gh", which keeps the
// sign-in. It uses "gh api" because the flags of other commands changed between
// the versions that Ubuntu ships. Only the calls below are possible.

var githubReads = map[string]struct{ path, jq string }{
	"repos": {"user/repos?sort=pushed&per_page=100&page=%[2]d",
		`[.[]|{name:.full_name,about:.description,private,archived,language,branch:.default_branch,time:.pushed_at,url:.html_url}]`},
	"pulls": {"repos/%s/pulls?per_page=50&page=%d",
		`[.[]|{number,title,author:.user.login,branch:.head.ref,draft,time:.updated_at,url:.html_url}]`},
	"issues": {"repos/%s/issues?per_page=50&page=%d",
		`[.[]|select(.pull_request==null)|{number,title,author:.user.login,labels:[.labels[].name],comments,time:.updated_at,url:.html_url}]`},
	"runs": {"repos/%s/actions/runs?per_page=30&page=%d",
		`[.workflow_runs[]|{id,title:(.display_title // .head_commit.message // .name),name,branch:.head_branch,status,conclusion,time:.created_at,url:.html_url}]`},
	"branches": {"repos/%s/branches?per_page=100&page=%d", `[.[].name]`},
}

func gh(ctx context.Context, dir string, args ...string) (*capped, error) {
	return tool(ctx, dir, "", gitMaxList, io.Discard, "gh", args...)
}

func ghAPI(ctx context.Context, args ...string) (json.RawMessage, error) {
	out, err := gh(ctx, "/", append([]string{"api"}, args...)...)
	if err != nil {
		return nil, err
	}
	if out.cut || !json.Valid(out.Bytes()) {
		return nil, gitError{"GitHub’s answer could not be read."}
	}
	return out.Bytes(), nil
}

func validRepo(name string) bool {
	return githubRepo.MatchString(name) && !strings.HasSuffix(name, "/.") && !strings.HasSuffix(name, "/..")
}

func githubRead(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	q := r.URL.Query()
	what := q.Get("what")
	if what == "me" {
		state := map[string]any{"installed": false, "login": ""}
		if _, err := exec.LookPath("gh"); err == nil {
			state["installed"] = true
			out, err := gh(ctx, "/", "api", "user", "--jq", ".login")
			switch {
			case err == nil:
				state["login"] = strings.TrimSpace(out.String())
			case !strings.Contains(err.Error(), "gh auth") && !strings.Contains(err.Error(), "HTTP 401"): // not just signed out
				gitFail(w, err)
				return
			}
		}
		writeJSON(w, state)
		return
	}
	read, ok := githubReads[what]
	if !ok || (what != "repos" && !validRepo(q.Get("repo"))) {
		httpError(w, http.StatusBadRequest, "Bad request")
		return
	}
	page := max(1, min(num(q.Get("page")), 1000))
	out, err := ghAPI(ctx, fmt.Sprintf(read.path, q.Get("repo"), page), "--jq", read.jq)
	if err != nil {
		gitFail(w, err)
		return
	}
	writeJSON(w, out)
}

var repoName = regexp.MustCompile(`^[\w.-]{1,100}$`)

func githubRun(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Op, Repo, Path, Name    string
		Title, Body, Head, Base string
		Private                 bool
		ID                      int64
	}
	if !readJSON(w, r, &in) {
		return
	}
	bad := func() { httpError(w, http.StatusBadRequest, "Bad request") }
	// Once sent to GitHub, wait for the answer even if the browser goes away.
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()

	var dir string
	if in.Op == "checkout" || in.Op == "publish" {
		var err error
		if dir, err = clean(in.Path); err != nil {
			fail(w, err)
			return
		}
	} else if !validRepo(in.Repo) {
		bad()
		return
	}

	// "-f" sends text as it is; "-F" would read files for values that start with "@".
	var out json.RawMessage = []byte("{}")
	var err error
	switch in.Op {
	case "pull":
		out, err = ghAPI(ctx, "--method", "POST", "repos/"+in.Repo+"/pulls", "-f", "title="+in.Title, "-f", "body="+in.Body, "-f", "head="+in.Head, "-f", "base="+in.Base, "--jq", "{url:.html_url}")
	case "issue":
		out, err = ghAPI(ctx, "--method", "POST", "repos/"+in.Repo+"/issues", "-f", "title="+in.Title, "-f", "body="+in.Body, "--jq", "{url:.html_url}")
	case "rerun":
		_, err = gh(ctx, "/", "api", "--method", "POST", "repos/"+in.Repo+"/actions/runs/"+strconv.FormatInt(in.ID, 10)+"/rerun")
	case "checkout":
		n := strconv.FormatInt(max(in.ID, 1), 10)
		if worker(dir) == os.Getuid() {
			_, err = gh(ctx, dir, "pr", "checkout", n)
			break
		}
		// The owner of this folder has their own key but not this desktop's GitHub sign-in.
		if _, err = git(ctx, dir, "", gitMaxDiff, "fetch", "origin", "pull/"+n+"/head:pull-"+n); err == nil {
			_, err = git(ctx, dir, "", gitMaxDiff, "switch", "pull-"+n)
		}
	case "publish":
		if !repoName.MatchString(in.Name) || strings.HasPrefix(in.Name, "-") {
			gitFail(w, gitError{"Use only letters, numbers, dots, dashes and underscores in the name."})
			return
		}
		if worker(dir) != os.Getuid() {
			gitFail(w, gitError{"This folder belongs to another user, who isn’t signed in to GitHub. Sign in as that user in a terminal and publish it there."})
			return
		}
		visibility := "--public"
		if in.Private {
			visibility = "--private"
		}
		_, err = gh(ctx, dir, "repo", "create", in.Name, visibility, "--source", dir, "--remote", "origin", "--push")
	default:
		bad()
		return
	}
	if err != nil {
		gitFail(w, err)
		return
	}
	writeJSON(w, out)
}
