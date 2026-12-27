package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const (
	maxTerminals = 32
	scrollback   = 256 << 10

	closeExited websocket.StatusCode = 4000 // the shell ended
	closeTaken  websocket.StatusCode = 4001 // another window attached
)

// terminal is a shell that outlives the browser connection, so a dropped
// network or closed laptop never kills running work.
type terminal struct {
	id      string
	created time.Time
	cmd     *exec.Cmd
	pty     *os.File

	mu   sync.Mutex
	buf  []byte
	conn *websocket.Conn
	done bool

	exited atomic.Bool // the shell was reaped, so its pid may belong to someone else
}

type terminals struct {
	home string
	mu   sync.Mutex
	m    map[string]*terminal
}

func newTerminals(home string) *terminals { return &terminals{home: home, m: map[string]*terminal{}} }

func (ts *terminals) get(id string) *terminal {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.m[id]
}

func (ts *terminals) list(w http.ResponseWriter, r *http.Request) {
	type item struct {
		ID       string    `json:"id"`
		Created  time.Time `json:"created"`
		Attached bool      `json:"attached"`
		Busy     bool      `json:"busy"` // a program is running in the foreground
	}
	ts.mu.Lock()
	all := make([]*terminal, 0, len(ts.m))
	for _, t := range ts.m {
		all = append(all, t)
	}
	ts.mu.Unlock()
	out := []item{}
	for _, t := range all {
		if !t.mu.TryLock() { // mid-write to a browser; do not wait for a slow one
			out = append(out, item{t.id, t.created, true, true})
			continue
		}
		out = append(out, item{t.id, t.created, t.conn != nil, t.busy()})
		t.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	writeJSON(w, out)
}

// busy reports whether something other than the shell itself owns the terminal.
func (t *terminal) busy() bool {
	if t.done {
		return false
	}
	raw, err := t.pty.SyscallConn()
	if err != nil {
		return false
	}
	group := 0
	raw.Control(func(fd uintptr) { group, _ = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP) })
	return group > 0 && group != t.cmd.Process.Pid
}

func shellEnv() []string {
	env := []string{"TERM=xterm-256color", "COLORTERM=truecolor"}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "TERM", "COLORTERM", "LISTEN_FDS", "LISTEN_PID", "LISTEN_FDNAMES", "INVOCATION_ID", "JOURNAL_STREAM":
		default:
			env = append(env, kv)
		}
	}
	return env
}

func (ts *terminals) create(w http.ResponseWriter, r *http.Request) {
	var in struct{ Cwd string }
	if !readJSON(w, r, &in) {
		return
	}
	if !filepath.IsAbs(in.Cwd) {
		in.Cwd = ts.home
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
	}
	cmd := exec.Command(shell, "-l")
	cmd.Dir, cmd.Env = in.Cwd, shellEnv()

	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(ts.m) >= maxTerminals {
		httpError(w, http.StatusTooManyRequests, "Too many open terminals. Close one first.")
		return
	}
	f, err := startPTY(cmd)
	if err != nil {
		fail(w, err)
		return
	}
	t := &terminal{id: rand.Text(), created: time.Now(), cmd: cmd, pty: f}
	ts.m[t.id] = t
	go ts.pump(t)
	go func() {
		cmd.Wait()
		t.exited.Store(true)
		// Background jobs can hold the terminal open after the shell is gone.
		// Leave a moment for its last output, then end the terminal anyway.
		time.AfterFunc(500*time.Millisecond, func() { t.pty.Close() })
	}()
	writeJSON(w, map[string]string{"id": t.id})
}

// startPTY returns a non-blocking master, because the pty package leaves it in
// blocking mode, where Close cannot interrupt a pending Read or Write.
func startPTY(cmd *exec.Cmd) (*os.File, error) {
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err == nil {
		err = unix.SetNonblock(fd, true)
	}
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

func (t *terminal) resize(rows, cols uint16) {
	if raw, err := t.pty.SyscallConn(); err == nil { // Fd() would make it blocking again
		raw.Control(func(fd uintptr) {
			unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
		})
	}
}

// pump copies shell output to the scrollback and to whichever socket is attached.
func (ts *terminals) pump(t *terminal) {
	chunk := make([]byte, 32<<10)
	for {
		n, err := t.pty.Read(chunk)
		if n > 0 {
			t.mu.Lock()
			t.buf = appendScrollback(t.buf, chunk[:n])
			if t.conn != nil {
				// Blocking here is the flow control: a slow browser slows the program.
				if writeWS(t.conn, websocket.MessageBinary, chunk[:n]) != nil {
					t.conn.CloseNow()
					t.conn = nil
				}
			}
			t.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	ts.mu.Lock()
	delete(ts.m, t.id)
	ts.mu.Unlock()
	t.mu.Lock()
	t.done = true
	conn := t.conn
	t.conn = nil
	t.pty.Close()
	t.mu.Unlock()
	if conn != nil {
		conn.Close(closeExited, "exited")
	}
}

func appendScrollback(buf, b []byte) []byte {
	buf = append(buf, b...)
	if len(buf) <= 2*scrollback { // trim in big steps, not on every write
		return buf
	}
	tail := buf[len(buf)-scrollback:]
	if i := bytes.IndexByte(tail, '\n'); i >= 0 {
		tail = tail[i+1:] // start on a line so no escape sequence is cut in half
	}
	return append([]byte(nil), tail...)
}

func writeWS(c *websocket.Conn, kind websocket.MessageType, b []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.Write(ctx, kind, b)
}

func (ts *terminals) attach(w http.ResponseWriter, r *http.Request) {
	t := ts.get(r.PathValue("id"))
	if t == nil {
		httpError(w, http.StatusNotFound, "That terminal has ended")
		return
	}
	c, err := websocket.Accept(w, r, nil) // rejects other origins
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)

	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		c.Close(closeExited, "exited")
		return
	}
	if old := t.conn; old != nil {
		go old.Close(closeTaken, "taken")
	}
	t.conn = c
	for chunk := range slices.Chunk(t.buf, 32<<10) { // a deadline each, so slow links still finish
		if err = writeWS(c, websocket.MessageBinary, chunk); err != nil {
			break
		}
	}
	if err == nil {
		// Until this arrives the client ignores xterm's replies to replayed queries.
		err = writeWS(c, websocket.MessageText, []byte(`{"ready":true}`))
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		if t.conn == c {
			t.conn = nil
		}
		t.mu.Unlock()
	}()
	if err != nil {
		return
	}

	ctx, cancel := context.WithCancel(r.Context().Value(sessionKey{}).(*session).ctx)
	defer cancel()
	// Signing out must cut the socket even while the loop below is stuck writing.
	defer context.AfterFunc(ctx, func() { c.CloseNow() })()
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				p, done := context.WithTimeout(ctx, 15*time.Second)
				err := c.Ping(p)
				done()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	for {
		kind, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		if kind == websocket.MessageBinary {
			if _, err := t.pty.Write(b); err != nil {
				return
			}
			continue
		}
		var size struct{ Rows, Cols uint16 }
		if json.Unmarshal(b, &size) == nil && size.Rows > 0 && size.Cols > 0 {
			t.resize(size.Rows, size.Cols)
		}
	}
}

func (ts *terminals) remove(w http.ResponseWriter, r *http.Request) {
	if t := ts.get(r.PathValue("id")); t != nil {
		t.kill()
	}
	w.WriteHeader(http.StatusNoContent)
}

// kill hangs up the terminal the way closing a real terminal window does.
func (t *terminal) kill() {
	t.signal(syscall.SIGHUP)
	time.AfterFunc(3*time.Second, func() { t.signal(syscall.SIGKILL) })
}

func (t *terminal) signal(sig syscall.Signal) {
	if !t.exited.Load() {
		syscall.Kill(-t.cmd.Process.Pid, sig) // pty.Start made it a session leader, so -pid is its group
	}
}

func (ts *terminals) closeAll() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, t := range ts.m {
		t.signal(syscall.SIGHUP)
	}
}
