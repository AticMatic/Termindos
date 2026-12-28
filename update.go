package main

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"
)

//go:embed install.sh
var installer string

// update runs the installer that came with this version, which fetches the newest release.
func update() error {
	if os.Getuid() != 0 {
		return errors.New("updating needs root: sudo termindos update")
	}
	if _, err := os.Stat("/etc/systemd/system/termindos.service"); err != nil {
		return errors.New("Termindos is not installed as a service here, so there is nothing to update")
	}
	cmd := exec.Command("bash", "-c", installer) // not on stdin: sudo inside it would read the rest of the script
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

var releaseTag = regexp.MustCompile(`/releases/tag/v([0-9A-Za-z.+-]+)$`)

// releases remembers the newest release for a day.
type releases struct {
	url     string
	mu      sync.Mutex
	latest  string
	checked time.Time
}

func (r *releases) newest() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.checked) < 24*time.Hour {
		return r.latest, nil
	}
	// The redirect names the release, without the rate limit of GitHub's API.
	c := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(r.url)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	m := releaseTag.FindStringSubmatch(res.Header.Get("Location"))
	if m == nil {
		return "", fmt.Errorf("unexpected answer: %s", res.Status)
	}
	r.latest, r.checked = m[1], time.Now()
	return r.latest, nil
}

// handler answers with the version an update would install, or "" when this is it.
func (r *releases) handler(w http.ResponseWriter, _ *http.Request) {
	latest := version
	if version != "dev" { // a build from source has no release to compare with
		var err error
		if latest, err = r.newest(); err != nil {
			httpError(w, http.StatusBadGateway, "Could not check GitHub for updates: "+err.Error())
			return
		}
	}
	if latest == version {
		latest = ""
	}
	writeJSON(w, map[string]string{"version": latest})
}
