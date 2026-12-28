package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const testPassword = "correct horse battery"

type client struct {
	*testing.T
	*http.Client
	app   *app
	srv   *httptest.Server
	home  string
	creds *credentials
}

func start(t *testing.T) *client {
	t.Helper()
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("SHELL", "/bin/sh")
	c, err := newCredentials(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.save(dir); err != nil {
		t.Fatal(err)
	}
	a := newApp(dir, &user.User{Username: "tester", HomeDir: home}, false, false)
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = newServer(a.handler())
	srv.Start()
	t.Cleanup(func() { a.terms.closeAll(); srv.Close() })
	jar, _ := cookiejar.New(nil)
	return &client{t, &http.Client{Jar: jar}, a, srv, home, c}
}

func (c *client) code() string {
	secret, _ := b32.DecodeString(c.creds.TOTP)
	return totpAt(secret, uint64(time.Now().Unix()/totpStep))
}

func (c *client) req(method, path string, body any, headers ...string) (int, string) {
	c.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		r = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, c.srv.URL+path, r)
	if err != nil {
		c.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		c.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (c *client) want(code int, method, path string, body any, headers ...string) string {
	c.Helper()
	got, out := c.req(method, path, body, headers...)
	if got != code {
		c.Fatalf("%s %s = %d %s, want %d", method, path, got, out, code)
	}
	return out
}

func (c *client) login() *client {
	c.Helper()
	c.want(204, "POST", "/api/login", map[string]string{"password": testPassword, "code": c.code()})
	return c
}

func q(p string) string { return url.QueryEscape(p) }

func TestTOTPMatchesRFC6238(t *testing.T) {
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 20000000000: "353130"} {
		if got := totpAt([]byte("12345678901234567890"), uint64(at/30)); got != want {
			t.Errorf("t=%d: %s, want %s", at, got, want)
		}
	}
}

func TestLoginNeedsBothFactorsAndCodeWorksOnce(t *testing.T) {
	c := start(t)
	c.want(401, "POST", "/api/login", map[string]string{"password": "wrong password", "code": c.code()})
	c.want(401, "POST", "/api/login", map[string]string{"password": testPassword, "code": "000"})
	c.login()
	c.want(200, "GET", "/api/me", nil)
	c.want(401, "POST", "/api/login", map[string]string{"password": testPassword, "code": c.code()})
}

func TestLoginRateLimit(t *testing.T) {
	c := start(t)
	for range loginAttempts {
		c.want(401, "POST", "/api/login", map[string]string{"password": "x", "code": "1"})
	}
	c.want(429, "POST", "/api/login", map[string]string{"password": testPassword, "code": c.code()})
	if !c.app.auth.allow("127.0.0.1", time.Now().Add(loginWindow+time.Second)) {
		t.Error("still blocked after the window")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9")
	if ip := (&auth{}).clientIP(r); ip != "127.0.0.1" {
		t.Errorf("trusted a forged header: %s", ip)
	}
	if ip := (&auth{proxied: true}).clientIP(r); ip != "203.0.113.9" {
		t.Errorf("behind proxy: %s", ip)
	}
	r.RemoteAddr = "[2001:db8:1:2:3::4]:5"
	if ip := (&auth{}).clientIP(r); ip != "2001:db8:1:2::/64" {
		t.Errorf("ipv6: %s", ip)
	}
}

func TestAPIRequiresSession(t *testing.T) {
	c := start(t)
	for _, route := range []string{"GET /api/me", "GET /api/update", "GET /api/sys", "POST /api/sys/kill", "GET /api/term", "POST /api/term",
		"DELETE /api/term/x", "GET /api/term/x/ws", "GET /api/fs/list?path=/", "GET /api/fs/raw?path=/etc/passwd",
		"PUT /api/fs/raw?path=/tmp/x", "POST /api/fs/mkdir", "POST /api/fs/move", "POST /api/fs/copy",
		"POST /api/fs/trash", "GET /api/fs/trash", "POST /api/fs/restore", "POST /api/fs/empty", "GET /api/unknown"} {
		m, p, _ := strings.Cut(route, " ")
		c.want(401, m, p, nil)
		c.want(401, m, p, nil, "Cookie", "termindos=guess")
	}
}

func TestCrossOriginRequestsAreRejected(t *testing.T) {
	c := start(t).login()
	c.want(403, "POST", "/api/fs/mkdir", map[string]string{"path": c.home + "/x"}, "Origin", "https://evil.example")
	c.want(403, "POST", "/api/fs/mkdir", map[string]string{"path": c.home + "/x"}, "Sec-Fetch-Site", "same-site")
	id := c.newTerm()
	_, res, err := c.dial(id, "https://evil.example")
	if err == nil || res.StatusCode != 403 {
		t.Fatalf("foreign websocket was accepted: %v", err)
	}
}

func TestLogoutAndCredentialResetEndSessions(t *testing.T) {
	c := start(t).login()
	ws, _, err := c.dial(c.newTerm(), "")
	if err != nil {
		t.Fatal(err)
	}
	stranger := &client{T: t, Client: &http.Client{}, srv: c.srv}
	stranger.want(204, "POST", "/api/logout?all=1", nil)
	c.want(200, "GET", "/api/me", nil)
	c.want(204, "POST", "/api/logout?all=1", nil)
	c.want(401, "GET", "/api/me", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for err == nil {
		_, _, err = ws.Read(ctx)
	}
	if ctx.Err() != nil {
		t.Error("terminal socket survived sign-out")
	}

	d := start(t).login()
	time.Sleep(10 * time.Millisecond)
	next, _ := newCredentials("another long password")
	next.save(d.app.auth.dir)
	deadline := time.Now().Add(6 * time.Second)
	for {
		if code, _ := d.req("GET", "/api/me", nil); code == 401 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session survived a credential reset")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (c *client) newTerm() string {
	c.Helper()
	var out struct{ ID string }
	json.Unmarshal([]byte(c.want(200, "POST", "/api/term", map[string]string{"cwd": c.home})), &out)
	return out.ID
}

func (c *client) dial(id, origin string) (*websocket.Conn, *http.Response, error) {
	o := &websocket.DialOptions{HTTPClient: c.Client}
	if origin != "" {
		o.HTTPHeader = http.Header{"Origin": {origin}}
	}
	ws, res, err := websocket.Dial(context.Background(), c.srv.URL+"/api/term/"+id+"/ws", o)
	if err == nil {
		c.Cleanup(func() { ws.CloseNow() })
	}
	return ws, res, err
}

func readUntil(t *testing.T, ws *websocket.Conn, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		_, b, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v, got %q", want, err, got.String())
		}
		got.Write(b)
	}
}

func TestTerminalSurvivesDisconnectAndReportsExit(t *testing.T) {
	c := start(t).login()
	id := c.newTerm()
	ws, _, err := c.dial(id, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ws.Write(ctx, websocket.MessageText, []byte(`{"rows":33,"cols":101}`))
	ws.Write(ctx, websocket.MessageBinary, []byte("stty size; echo mark-$((40+2))\n"))
	readUntil(t, ws, "mark-42")
	ws.CloseNow()

	ws2, _, err := c.dial(id, "")
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, ws2, "33 101") // replayed from scrollback

	ws3, _, err := c.dial(id, "")
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for err == nil {
		_, _, err = ws2.Read(short)
	}
	if websocket.CloseStatus(err) != closeTaken {
		t.Errorf("replaced window got %v", err)
	}
	ws3.Write(ctx, websocket.MessageBinary, []byte("exit\n"))
	for err = nil; err == nil; {
		_, _, err = ws3.Read(short)
	}
	if websocket.CloseStatus(err) != closeExited {
		t.Errorf("exit reported as %v", err)
	}
	c.want(404, "GET", "/api/term/"+id+"/ws", nil)
}

func TestClosingTerminalKillsShell(t *testing.T) {
	c := start(t).login()
	id := c.newTerm()
	c.want(204, "DELETE", "/api/term/"+id, nil)
	for deadline := time.Now().Add(8 * time.Second); c.app.terms.get(id) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("shell still running")
		}
	}
}

func TestBusyTerminalIsReported(t *testing.T) {
	c := start(t).login()
	ws, _, err := c.dial(c.newTerm(), "")
	if err != nil {
		t.Fatal(err)
	}
	wait := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(8 * time.Second); !strings.Contains(c.want(200, "GET", "/api/term", nil), want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("never saw %s", want)
			}
		}
	}
	ws.Write(context.Background(), websocket.MessageBinary, []byte("echo up-$((1+1))\n"))
	readUntil(t, ws, "up-2")
	wait(`"busy":false`)
	ws.Write(context.Background(), websocket.MessageBinary, []byte("sleep 30\n"))
	wait(`"busy":true`)
}

func TestScrollbackIsBounded(t *testing.T) {
	var buf []byte
	line := []byte(strings.Repeat("x", 99) + "\n")
	for range 20000 {
		buf = appendScrollback(buf, line)
	}
	if len(buf) > 2*scrollback || len(buf)%100 != 0 {
		t.Errorf("length %d", len(buf))
	}
}

func TestSaveFile(t *testing.T) {
	c := start(t).login()
	p := filepath.Join(c.home, "a b.txt")
	raw := "/api/fs/raw?path=" + q(p)
	var saved struct{ Mtime int64 }
	json.Unmarshal([]byte(c.want(200, "PUT", raw+"&new=1", "one")), &saved)
	c.want(409, "PUT", raw+"&new=1", "two")
	os.Chmod(p, 0o640)
	c.want(200, "PUT", raw+fmt.Sprintf("&mtime=%d", saved.Mtime), "two")
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("mode became %v", st.Mode())
	}
	c.want(409, "PUT", raw+"&mtime=12345", "three")
	if got := c.want(200, "GET", raw, nil); got != "two" {
		t.Errorf("content %q", got)
	}

	link, hard := filepath.Join(c.home, "link"), filepath.Join(c.home, "hard")
	os.Symlink(p, link)
	os.Link(p, hard)
	c.want(200, "PUT", "/api/fs/raw?path="+q(link), "via link")
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Error("symlink was replaced by a file")
	}
	if b, _ := os.ReadFile(hard); string(b) != "via link" {
		t.Errorf("hard link broken: %q", b)
	}
	left, _ := filepath.Glob(filepath.Join(c.home, ".termindos-*"))
	if len(left) > 0 {
		t.Errorf("temp files left: %v", left)
	}
	c.want(400, "GET", "/api/fs/raw?path=relative", nil)
	c.want(400, "GET", "/api/fs/raw?path="+q(c.home), nil)
	c.want(404, "GET", "/api/fs/raw?path="+q(c.home+"/none"), nil)
}

func TestInterruptedUploadKeepsOldFile(t *testing.T) {
	c := start(t).login()
	p := filepath.Join(c.home, "keep")
	os.WriteFile(p, []byte("old"), 0o600)
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("PUT", c.srv.URL+"/api/fs/raw?path="+q(p), pr)
	go func() { pw.Write([]byte("half")); pw.CloseWithError(io.ErrUnexpectedEOF) }()
	if res, err := c.Do(req); err == nil {
		res.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Errorf("content %q", b)
	}
}

func TestServedFilesCannotRunAsPages(t *testing.T) {
	c := start(t).login()
	p := filepath.Join(c.home, "x.html")
	os.WriteFile(p, []byte("<script>alert(1)</script>"), 0o600)
	res, err := c.Get(c.srv.URL + "/api/fs/raw?path=" + q(p))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !strings.HasPrefix(res.Header.Get("Content-Security-Policy"), "sandbox") ||
		!strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers %v", res.Header)
	}
}

func TestMoveAndCopyNeverOverwrite(t *testing.T) {
	c := start(t).login()
	a, b, d := c.home+"/a", c.home+"/b", c.home+"/d"
	os.WriteFile(a, []byte("a"), 0o600)
	os.WriteFile(b, []byte("b"), 0o600)
	c.want(204, "POST", "/api/fs/mkdir", map[string]string{"path": d})
	c.want(409, "POST", "/api/fs/mkdir", map[string]string{"path": d})
	for _, op := range []string{"move", "copy"} {
		c.want(409, "POST", "/api/fs/"+op, map[string]string{"from": a, "to": b})
	}
	c.want(204, "POST", "/api/fs/copy", map[string]string{"from": a, "to": d + "/a"})
	c.want(204, "POST", "/api/fs/copy", map[string]string{"from": d, "to": c.home + "/d2"})
	c.want(400, "POST", "/api/fs/copy", map[string]string{"from": d, "to": d + "/inner"})
	c.want(204, "POST", "/api/fs/move", map[string]string{"from": a, "to": c.home + "/moved"})
	if x, _ := os.ReadFile(c.home + "/d2/a"); string(x) != "a" {
		t.Error("folder copy lost its contents")
	}
}

func TestTrashRoundTrip(t *testing.T) {
	c := start(t).login()
	p := filepath.Join(c.home, "100% déjà.txt")
	for _, v := range []string{"1", "2"} {
		os.WriteFile(p, []byte(v), 0o600)
		c.want(204, "POST", "/api/fs/trash", map[string]string{"path": p})
	}
	var items []entry
	json.Unmarshal([]byte(c.want(200, "GET", "/api/fs/trash", nil)), &items)
	if len(items) != 2 || items[0].From != p || items[1].From != p {
		t.Fatalf("trash %+v", items)
	}
	first := filepath.Base(p)
	c.want(204, "POST", "/api/fs/restore", map[string]string{"name": first})
	if b, _ := os.ReadFile(p); string(b) != "1" {
		t.Errorf("restored %q", b)
	}
	c.want(409, "POST", "/api/fs/restore", map[string]string{"name": first + ".2"})
	c.want(204, "POST", "/api/fs/empty", map[string]string{"name": first + ".2"})

	for _, bad := range []string{"", ".", "..", "../../../../etc", "a/b"} {
		c.want(400, "POST", "/api/fs/empty", map[string]string{"name": bad})
		c.want(400, "POST", "/api/fs/restore", map[string]string{"name": bad})
	}
	for _, bad := range []string{"/", c.home, c.home + "/.local"} {
		c.want(400, "POST", "/api/fs/trash", map[string]string{"path": bad})
	}
}

func TestStaticAssets(t *testing.T) {
	c := start(t)
	res, err := c.Get(c.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	csp := res.Header.Get("Content-Security-Policy")
	if res.StatusCode != 200 || !strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("%d %s", res.StatusCode, csp)
	}
	c.want(304, "GET", "/", nil, "If-None-Match", res.Header.Get("ETag"))
	if sw := c.want(200, "GET", "/sw.js", nil); !strings.HasPrefix(sw, "const BUILD = ") || !strings.Contains(sw, "/index.html") {
		t.Errorf("sw.js %.80s", sw)
	}
	c.want(404, "GET", "/main.go", nil)
}

func TestParseStatWithHostileName(t *testing.T) {
	p, ok := parseStat("7 (a) R (b) S 1 1 1 0 -1 0 0 0 0 0 30 12 0 0 20 0 1 0 555 1000 3 0 0 0")
	if !ok || p.Name != "a) R (b" || p.State != "S" || p.Ticks != 42 || p.Start != 555 || p.RSS != 3*uint64(os.Getpagesize()) {
		t.Errorf("%+v %v", p, ok)
	}
	if _, ok := parseStat("garbage"); ok {
		t.Error("accepted garbage")
	}
}

func TestSystemInfo(t *testing.T) {
	c := start(t).login()
	if _, err := os.Stat("/proc/stat"); err != nil {
		c.want(501, "GET", "/api/sys", nil)
	} else {
		var s sysInfo
		json.Unmarshal([]byte(c.want(200, "GET", "/api/sys", nil)), &s)
		if s.CPUTotal == 0 || s.MemTotal == 0 || s.DiskTot == 0 || len(s.Procs) == 0 || s.Kernel == "" {
			t.Errorf("%+v", s)
		}
	}
	for _, pid := range []int{-1, 0, 1} {
		c.want(400, "POST", "/api/sys/kill", map[string]int{"pid": pid})
	}
	c.want(404, "POST", "/api/sys/kill", map[string]int{"pid": os.Getpid(), "start": 1})
}

func TestServeRefusesUnsafeSetups(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if err := serve([]string{"-listen", "127.0.0.1:0"}); err == nil || !strings.Contains(err.Error(), "setup") {
		t.Errorf("started without credentials: %v", err)
	}
	in, w, _ := os.Pipe()
	w.WriteString("short\n")
	if err := setup(in, io.Discard); err == nil {
		t.Error("accepted a short password")
	}
	w.WriteString(testPassword + "\n")
	if err := setup(in, io.Discard); err != nil {
		t.Fatal(err)
	}
	dir, _ := configDir()
	if st, err := os.Stat(authFile(dir)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("auth.json: %v %v", st, err)
	}
	if err := serve([]string{"-listen", "0.0.0.0:0"}); err == nil || !strings.Contains(err.Error(), "plain HTTP") {
		t.Errorf("served plain HTTP publicly: %v", err)
	}
}

func TestSlowRequestsAreCutButTransfersAreNot(t *testing.T) {
	old := readTimeout
	readTimeout = 300 * time.Millisecond
	defer func() { readTimeout = old }()
	c := start(t).login()

	for _, target := range []string{"/", "/api/login", "/api/me"} {
		conn, err := net.Dial("tcp", c.srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n", target)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Errorf("%s: stalled request was not cut: %v", target, err)
		}
	}

	p := filepath.Join(c.home, "slow")
	pr, pw := io.Pipe()
	go func() {
		for range 4 {
			pw.Write([]byte("part"))
			time.Sleep(200 * time.Millisecond)
		}
		pw.Close()
	}()
	req, _ := http.NewRequest("PUT", c.srv.URL+"/api/fs/raw?path="+q(p), pr)
	res, err := c.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("slow upload failed: %v %v", res, err)
	}
	res.Body.Close()

	const size = 64 << 20
	os.Truncate(p, size)
	res, err = c.Get(c.srv.URL + "/api/fs/raw?path=" + q(p))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	time.Sleep(600 * time.Millisecond)
	if n, err := io.Copy(io.Discard, res.Body); n != size || err != nil {
		t.Errorf("slow download got %d bytes: %v", n, err)
	}
}

func (c *client) waitGone(id string) {
	c.Helper()
	for deadline := time.Now().Add(8 * time.Second); c.app.terms.get(id) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			c.Fatal("terminal never ended")
		}
	}
}

func TestBackgroundJobDoesNotHoldTerminalOpen(t *testing.T) {
	c := start(t).login()
	id := c.newTerm()
	ws, _, err := c.dial(id, "")
	if err != nil {
		t.Fatal(err)
	}
	ws.Write(context.Background(), websocket.MessageBinary, []byte("(trap '' HUP; exec sleep 20) &\nexit\n"))
	c.waitGone(id)
}

func TestLogoutCutsSocketStuckOnInput(t *testing.T) {
	c := start(t).login()
	id := c.newTerm()
	ws, _, err := c.dial(id, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws.Write(ctx, websocket.MessageBinary, []byte("stty raw -echo; echo raw-$((1+1)); sleep 20\n"))
	readUntil(t, ws, "raw-2")
	ws.Write(ctx, websocket.MessageBinary, bytes.Repeat([]byte("x"), 900<<10)) // nobody reads this
	time.Sleep(200 * time.Millisecond)
	c.want(204, "POST", "/api/logout", nil)
	for err == nil {
		_, _, err = ws.Read(ctx)
	}
	if ctx.Err() != nil {
		t.Error("socket outlived the session")
	}
	c.app.terms.get(id).kill()
	c.waitGone(id)
}

func TestListDoesNotWaitForSlowBrowser(t *testing.T) {
	c := start(t).login()
	term := c.app.terms.get(c.newTerm())
	term.mu.Lock()
	defer term.mu.Unlock()
	c.Client.Timeout = 3 * time.Second
	c.want(200, "GET", "/api/term", nil)
}

func TestFailedOverwriteKeepsTheNewVersion(t *testing.T) {
	dir := t.TempDir()
	p, spool := filepath.Join(dir, "file"), filepath.Join(dir, "spool")
	os.WriteFile(p, []byte("old"), 0o600)
	os.WriteFile(spool, []byte("new"), 0o600)
	src, _ := os.OpenFile(spool, os.O_WRONLY, 0) // unreadable, so the copy fails after truncating
	defer src.Close()
	if keep, err := overwrite(p, src); !keep || err == nil || !strings.Contains(err.Error(), spool) {
		t.Errorf("keep=%v err=%v", keep, err)
	}
	if keep, err := overwrite(filepath.Join(dir, "none"), src); keep || err == nil {
		t.Errorf("untouched target: keep=%v err=%v", keep, err)
	}
}
