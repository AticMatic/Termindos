package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"os/user"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

type app struct {
	auth     *auth
	terms    *terminals
	user     *user.User
	cron     cronApp
	releases releases
}

func newApp(dir string, me *user.User, secure, proxied bool) *app {
	a := &app{auth: newAuth(dir, secure, proxied), terms: newTerminals(me.HomeDir), user: me, cron: cronApp{me.Username, &sync.Mutex{}},
		releases: releases{url: "https://github.com/AticMatic/Termindos/releases/latest"}}
	go a.auth.watchCredentials(2 * time.Second)
	return a
}

func (a *app) handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/me", a.me)
	api.HandleFunc("GET /api/update", a.releases.handler)
	api.HandleFunc("GET /api/sys", sysHandler)
	api.HandleFunc("POST /api/sys/kill", killHandler)
	api.HandleFunc("GET /api/places", placesHandler)
	api.HandleFunc("GET /api/store", storeHandler)
	api.HandleFunc("GET /api/term", a.terms.list)
	api.HandleFunc("POST /api/term", a.terms.create)
	api.HandleFunc("DELETE /api/term/{id}", a.terms.remove)
	api.HandleFunc("GET /api/term/{id}/ws", a.terms.attach)
	files{home: a.user.HomeDir}.routes(api)
	gitApp{home: a.user.HomeDir, clones: &sync.Map{}}.routes(api)
	api.HandleFunc("GET /api/github", githubRead)
	api.HandleFunc("POST /api/github", githubRun)

	api.HandleFunc("GET /api/projects", a.projects)
	api.HandleFunc("GET /api/services", servicesHandler)
	api.HandleFunc("POST /api/services", controlService)
	api.HandleFunc("POST /api/services/socket", testSocket)
	api.HandleFunc("GET /api/log", logHandler)
	a.cron.routes(api)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", a.auth.login)
	mux.HandleFunc("POST /api/logout", a.auth.logout)
	mux.Handle("/api/", a.auth.require(api))
	mux.Handle("/", staticHandler())

	return a.headers(http.NewCrossOriginProtection().Handler(mux))
}

// adminRights says how this desktop reaches root: "root", "sudo" or "" for not at all.
// It looks at the groups this process runs with, because its terminals inherit those:
// someone just added to a group gets the rights only after a restart.
//
// shortcut: a sudoers rule for one user is not seen, so the desktop only warns and never blocks.
func adminRights(uid int, groups []string) string {
	if uid == 0 {
		return "root"
	}
	if slices.ContainsFunc(groups, func(g string) bool { return g == "sudo" || g == "wheel" || g == "admin" }) {
		return "sudo"
	}
	return ""
}

func groupNames() []string {
	ids, _ := os.Getgroups()
	var names []string
	for _, id := range ids {
		if g, err := user.LookupGroupId(strconv.Itoa(id)); err == nil {
			names = append(names, g.Name)
		}
	}
	return names
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// loginUsers picks the people from /etc/passwd: root and normal users with a shell.
// The desktop types these names into a terminal, so anything unusual is left out.
func loginUsers(passwd string) []string {
	users := []string{}
	for line := range strings.Lines(passwd) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) != 7 || !plainName.MatchString(f[0]) || strings.HasSuffix(f[6], "/nologin") || strings.HasSuffix(f[6], "/false") {
			continue
		}
		if uid, err := strconv.Atoi(f[2]); err == nil && (uid == 0 || uid >= 1000 && uid < 65000) {
			users = append(users, f[0])
		}
	}
	return users
}

func (a *app) me(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	passwd, _ := os.ReadFile("/etc/passwd") // without it the desktop only offers root
	writeJSON(w, map[string]any{"users": loginUsers(string(passwd)), "user": a.user.Username, "home": a.user.HomeDir, "host": host, "version": version, "admin": adminRights(os.Getuid(), groupNames())})
}

func (a *app) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// xterm.js writes <style> elements, hence 'unsafe-inline' for styles only.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data: blob:; media-src 'self'; connect-src 'self'; manifest-src 'self'; worker-src 'self'; "+
			"form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if a.auth.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

type asset struct {
	raw, gz []byte
	ctype   string
}

// staticHandler serves the embedded UI from memory, compressed once at startup.
func staticHandler() http.Handler {
	assets := map[string]asset{}
	sum := sha256.New()
	var names []string
	mime.AddExtensionType(".mjs", "text/javascript; charset=utf-8")
	mime.AddExtensionType(".webmanifest", "application/manifest+json")
	err := fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := webFS.ReadFile(p)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(p, "web")
		sum.Write([]byte(name))
		sum.Write(b)
		ctype := mime.TypeByExtension(path.Ext(p))
		if ctype == "" {
			ctype = "text/plain; charset=utf-8"
		} else {
			names = append(names, name)
		}
		assets[name] = asset{raw: b, ctype: ctype}
		return nil
	})
	if err != nil {
		panic(err) // embedded files are fixed at build time
	}
	build := hex.EncodeToString(sum.Sum(nil))[:16]

	// A new build changes sw.js, which is what makes browsers update the installed app.
	list, _ := json.Marshal(names)
	sw := assets["/sw.js"]
	sw.raw = append([]byte("const BUILD = \""+build+"\", ASSETS = "+string(list)+";\n"), sw.raw...)
	assets["/sw.js"] = sw
	assets["/"] = assets["/index.html"]

	for name, a := range assets {
		var buf bytes.Buffer
		z, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		z.Write(a.raw)
		z.Close()
		if buf.Len() < len(a.raw)*9/10 {
			a.gz = buf.Bytes()
			assets[name] = a
		}
	}

	etag := `"` + build + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := assets[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", a.ctype)
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", etag)
		h.Set("Vary", "Accept-Encoding")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		body := a.raw
		if a.gz != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Set("Content-Encoding", "gzip")
			body = a.gz
		}
		w.Write(body)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("write response", "error", err)
	}
}

func httpError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		httpError(w, http.StatusBadRequest, "Bad request")
		return false
	}
	return true
}

// fail maps a filesystem or process error to a status the UI can act on.
func fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, errBadPath):
		code = http.StatusBadRequest
	case errors.Is(err, fs.ErrNotExist):
		code = http.StatusNotFound
	case errors.Is(err, fs.ErrPermission):
		code = http.StatusForbidden
	case errors.Is(err, fs.ErrExist), errors.Is(err, errChanged):
		code = http.StatusConflict
	}
	httpError(w, code, err.Error())
}
