package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	sessionLife   = 24 * time.Hour
	loginAttempts = 5
	loginWindow   = 15 * time.Minute
	totpStep      = 30
)

type credentials struct {
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
	TOTP string `json:"totp"`
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func hashPassword(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32) // OWASP minimum, affordable on a 512 MB VPS
}

func newCredentials(password string) (*credentials, error) {
	if utf8.RuneCountInString(password) < 12 {
		return nil, errors.New("password must be 12 characters or more")
	}
	if len(password) > 1024 {
		return nil, errors.New("password is too long")
	}
	salt, secret := make([]byte, 16), make([]byte, 20)
	rand.Read(salt)
	rand.Read(secret)
	return &credentials{Salt: salt, Hash: hashPassword(password, salt), TOTP: b32.EncodeToString(secret)}, nil
}

func authFile(dir string) string { return filepath.Join(dir, "auth.json") }

func loadCredentials(dir string) (*credentials, error) {
	b, err := os.ReadFile(authFile(dir))
	if err != nil {
		return nil, err
	}
	var c credentials
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if len(c.Salt) < 16 || len(c.Hash) != 32 || len(c.TOTP) < 32 {
		return nil, errors.New("auth.json is damaged")
	}
	return &c, nil
}

func (c *credentials) save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "auth-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), authFile(dir))
}

func (c *credentials) otpauthURI(host string) string {
	return "otpauth://totp/" + url.PathEscape("Termindos:"+host) + "?secret=" + c.TOTP + "&issuer=Termindos"
}

func totpAt(secret []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:])&0x7fffffff)%1_000_000)
}

// checkTOTP accepts one step of clock drift either way and returns the step that matched.
func (c *credentials) checkTOTP(code string, now time.Time) (step uint64, ok bool) {
	secret, err := b32.DecodeString(c.TOTP)
	if err != nil {
		return 0, false
	}
	code = strings.ReplaceAll(code, " ", "")
	base := uint64(now.Unix() / totpStep)
	for s := base - 1; s <= base+1; s++ {
		if subtle.ConstantTimeCompare([]byte(totpAt(secret, s)), []byte(code)) == 1 {
			step, ok = s, true
		}
	}
	return step, ok
}

type session struct {
	created time.Time
	ctx     context.Context // ends when the session does, which also drops its terminals' sockets
	cancel  context.CancelFunc
}

type attempts struct {
	n     int
	until time.Time
}

type auth struct {
	dir     string
	secure  bool
	proxied bool

	mu       sync.Mutex
	sessions map[[32]byte]*session
	tries    map[string]*attempts
	lastStep uint64 // newest TOTP step used, so a code works once

	hashing sync.Mutex // one argon2 at a time bounds memory
}

func newAuth(dir string, secure, proxied bool) *auth {
	return &auth{dir: dir, secure: secure, proxied: proxied, sessions: map[[32]byte]*session{}, tries: map[string]*attempts{}}
}

func (a *auth) cookieName() string {
	if a.secure {
		return "__Host-termindos"
	}
	return "termindos"
}

func (a *auth) clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if a.proxied {
		// Only the last entry was written by our own proxy; the rest is client input.
		xff := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
		host = strings.TrimSpace(xff[strings.LastIndex(xff, ",")+1:])
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	ip = ip.Unmap()
	if ip.Is6() {
		p, _ := ip.WithZone("").Prefix(64) // one customer usually holds a whole /64
		return p.String()
	}
	return ip.String()
}

// allow counts the attempt up front so parallel guesses cannot slip past the limit.
func (a *auth) allow(ip string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.tries[ip]
	if t == nil || now.After(t.until) {
		for k, v := range a.tries {
			if now.After(v.until) {
				delete(a.tries, k)
			}
		}
		t = &attempts{until: now.Add(loginWindow)}
		a.tries[ip] = t
	}
	t.n++
	return t.n <= loginAttempts
}

func (a *auth) verify(password, code string, now time.Time) (bool, error) {
	c, err := loadCredentials(a.dir)
	if err != nil {
		return false, err
	}
	// The cheap check goes first so guesses cannot burn CPU on argon2.
	step, ok := c.checkTOTP(code, now)
	if !ok || len(password) > 1024 {
		return false, nil
	}
	a.hashing.Lock()
	defer a.hashing.Unlock()
	if subtle.ConstantTimeCompare(hashPassword(password, c.Salt), c.Hash) != 1 {
		return false, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if step <= a.lastStep {
		return false, nil
	}
	a.lastStep = step
	return true, nil
}

func (a *auth) login(w http.ResponseWriter, r *http.Request) {
	ip, now := a.clientIP(r), time.Now()
	if !a.allow(ip, now) {
		slog.Warn("login blocked", "ip", ip)
		w.Header().Set("Retry-After", fmt.Sprint(int(loginWindow.Seconds())))
		httpError(w, http.StatusTooManyRequests, "Too many attempts. Wait 15 minutes and try again.")
		return
	}
	var in struct{ Password, Code string }
	if !readJSON(w, r, &in) {
		return
	}
	ok, err := a.verify(in.Password, in.Code, now)
	if err != nil {
		slog.Error("login unavailable", "error", err)
		httpError(w, http.StatusInternalServerError, "Sign-in is unavailable. Check the server log.")
		return
	}
	if !ok {
		slog.Warn("login failed", "ip", ip)
		httpError(w, http.StatusUnauthorized, "Wrong password or code. Each code works once.")
		return
	}
	token := rand.Text()
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(sessionLife))
	key := sha256.Sum256([]byte(token))
	a.mu.Lock()
	delete(a.tries, ip)
	a.sessions[key] = &session{created: now, ctx: ctx, cancel: cancel}
	a.mu.Unlock()
	context.AfterFunc(ctx, func() {
		a.mu.Lock()
		delete(a.sessions, key)
		a.mu.Unlock()
	})
	http.SetCookie(w, a.cookie(token, int(sessionLife.Seconds())))
	slog.Info("login", "ip", ip)
	w.WriteHeader(http.StatusNoContent)
}

func (a *auth) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: a.cookieName(), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode}
}

func (a *auth) current(r *http.Request) *session {
	c, err := r.Cookie(a.cookieName())
	if err != nil {
		return nil
	}
	a.mu.Lock()
	s := a.sessions[sha256.Sum256([]byte(c.Value))]
	a.mu.Unlock()
	if s == nil || s.ctx.Err() != nil {
		return nil
	}
	return s
}

// logout ends this session, or every session with ?all=1. Terminals keep running.
func (a *auth) logout(w http.ResponseWriter, r *http.Request) {
	if s := a.current(r); s != nil { // this route is reachable signed out, so check first
		s.cancel()
		if r.URL.Query().Get("all") == "1" {
			a.revokeBefore(time.Now().Add(time.Hour))
		}
	}
	http.SetCookie(w, a.cookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

func (a *auth) revokeBefore(t time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.sessions {
		if s.created.Before(t) {
			s.cancel()
		}
	}
}

// watchCredentials signs everyone out when "termindos setup" replaces the credentials.
func (a *auth) watchCredentials(every time.Duration) {
	var last time.Time
	if st, err := os.Stat(authFile(a.dir)); err == nil {
		last = st.ModTime()
	}
	for range time.Tick(every) {
		st, err := os.Stat(authFile(a.dir))
		if err == nil && st.ModTime().Equal(last) {
			continue
		}
		if err == nil {
			last = st.ModTime()
		}
		a.revokeBefore(time.Now())
	}
}

type sessionKey struct{}

func (a *auth) require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := a.current(r)
		if s == nil {
			httpError(w, http.StatusUnauthorized, "Signed out")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, s)))
	})
}
