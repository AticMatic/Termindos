package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Scheduled tasks: each user's crontab, the system's cron files, which is where
// control panels put theirs, and systemd's timers.

type job struct {
	Source   string `json:"source"` // "user:NAME" or a file
	Line     string `json:"line"`   // exactly as it stands there
	Schedule string `json:"schedule"`
	User     string `json:"user"`
	Command  string `json:"command"`
	Enabled  bool   `json:"enabled"`
	Editable bool   `json:"editable"`
	Next     int64  `json:"next,omitempty"`
	Last     int64  `json:"last,omitempty"`
}

type timer struct {
	Name  string `json:"name"`
	About string `json:"about"`
	Unit  string `json:"unit"`
	Next  string `json:"next"`
	Last  string `json:"last"`
}

const (
	pausedMark = "#paused# "
	userSource = "user:"
)

var (
	cronField = regexp.MustCompile(`^[0-9A-Za-z*/,-]+$`)
	cronFile  = regexp.MustCompile(`^[\w-]+$`) // cron skips names with a dot
	cronWords = map[string]string{"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *"}
	cronSpace = regexp.MustCompile(`\s+`)
)

// parseJob reads one line. Files outside a user's crontab name the user before the command.
func parseJob(line string, system bool) (job, bool) {
	text, paused := strings.CutPrefix(line, pausedMark)
	text = strings.TrimSpace(text)
	times := 5
	if strings.HasPrefix(text, "@") {
		times = 1
	}
	n := times
	if system {
		n++
	}
	f := cronSpace.Split(text, n+1)
	if len(f) != n+1 || strings.HasPrefix(text, "#") {
		return job{}, false
	}
	j := job{Line: line, Schedule: strings.Join(f[:times], " "), Command: f[n], Enabled: !paused}
	if system {
		j.User = f[times]
	}
	return j, validSchedule(j.Schedule) // settings such as PATH= are not schedules
}

func validSchedule(s string) bool {
	_, ok := parseSchedule(s)
	return ok || s == "@reboot"
}

// schedule holds a bit for every minute, hour, day, month and weekday that matches.
type schedule struct {
	at     [5]uint64
	either bool // both day fields are set: cron runs when one of them matches
}

func parseSchedule(s string) (schedule, bool) {
	if w := cronWords[s]; w != "" {
		s = w
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return schedule{}, false
	}
	var out schedule
	limits := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	names := map[int]string{3: "jan feb mar apr may jun jul aug sep oct nov dec", 4: "sun mon tue wed thu fri sat"}
	for i, field := range f {
		if !cronField.MatchString(field) {
			return schedule{}, false
		}
		lo, hi := limits[i][0], limits[i][1]
		value := func(s string) (int, bool) {
			if k := slices.Index(strings.Fields(names[i]), strings.ToLower(s)); k >= 0 {
				return k + lo, true
			}
			n, err := strconv.Atoi(s)
			return n, err == nil && n >= lo && n <= hi
		}
		for part := range strings.SplitSeq(field, ",") {
			span, by, stepped := strings.Cut(part, "/")
			step := 1
			if stepped {
				n, err := strconv.Atoi(by)
				if err != nil || n < 1 {
					return schedule{}, false
				}
				step = n
			}
			from, to := lo, hi
			if span != "*" {
				a, b, ranged := strings.Cut(span, "-")
				var ok bool
				if from, ok = value(a); !ok {
					return schedule{}, false
				}
				if ranged {
					if to, ok = value(b); !ok || to < from {
						return schedule{}, false
					}
				} else if !stepped {
					to = from
				}
			}
			for n := from; n <= to; n += step {
				out.at[i] |= 1 << n
			}
		}
	}
	if out.at[4]&(1<<7) != 0 { // 7 is Sunday too
		out.at[4] |= 1
	}
	out.either = !strings.HasPrefix(f[2], "*") && !strings.HasPrefix(f[4], "*")
	return out, true
}

// next returns the first matching minute after t, or a zero time if there is none in five years.
func (s schedule) next(t time.Time) time.Time {
	has := func(i, n int) bool { return s.at[i]&(1<<n) != 0 }
	end := t.AddDate(5, 0, 0)
	t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute()+1, 0, 0, t.Location())
	for t.Before(end) {
		day, week := has(2, t.Day()), has(4, int(t.Weekday()))
		switch {
		case !has(3, int(t.Month())):
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
		case s.either && !day && !week, !s.either && !(day && week):
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
		case !has(1, t.Hour()):
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
		case !has(0, t.Minute()):
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

// --- reading ---

type cronApp struct {
	user string
	mu   *sync.Mutex // one change at a time: each is a read followed by a write
}

func (c cronApp) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/cron", c.list)
	mux.HandleFunc("POST /api/cron", c.change)
}

func (c cronApp) crontab(ctx context.Context, name, stdin string, args ...string) (string, error) {
	if name != c.user {
		args = append([]string{"-u", name}, args...)
	}
	out, err := toolAs(ctx, os.Getuid(), "/", stdin, gitMaxList, io.Discard, nil, "crontab", args...)
	if e := (gitError{}); errors.As(err, &e) && strings.HasPrefix(strings.ToLower(e.msg), "no crontab for") {
		return "", nil
	}
	if out.cut { // writing back a shortened copy would lose tasks
		return "", gitError{"This crontab is too large to handle here."}
	}
	return out.String(), err
}

// readTables returns the text of every cron table we may read.
func (c cronApp) readTables(ctx context.Context) (map[string]string, error) {
	text, err := c.crontab(ctx, c.user, "", "-l")
	if err != nil {
		return nil, err
	}
	out := map[string]string{userSource + c.user: text}
	if os.Getuid() == 0 {
		for _, dir := range []string{"/var/spool/cron/crontabs", "/var/spool/cron"} {
			des, _ := os.ReadDir(fsRoot + dir)
			for _, d := range des {
				if !d.Type().IsRegular() || !plainName.MatchString(d.Name()) || d.Name() == c.user {
					continue
				}
				if text, err := c.crontab(ctx, d.Name(), "", "-l"); err == nil {
					out[userSource+d.Name()] = text
				}
			}
		}
	}
	for _, f := range systemTables() {
		if b, err := os.ReadFile(fsRoot + f); err == nil {
			out[f] = string(b)
		}
	}
	return out, nil
}

// systemTables lists the files cron itself would read.
func systemTables() []string {
	out := []string{}
	if info, err := os.Lstat(fsRoot + "/etc/crontab"); err == nil && info.Mode().IsRegular() {
		out = append(out, "/etc/crontab")
	}
	des, _ := os.ReadDir(fsRoot + "/etc/cron.d")
	for _, d := range des {
		if d.Type().IsRegular() && cronFile.MatchString(d.Name()) {
			out = append(out, "/etc/cron.d/"+d.Name())
		}
	}
	return out
}

func parseTables(tables map[string]string, root bool, now time.Time, last map[string]int64) []job {
	out := []job{}
	for source, text := range tables {
		name, own := strings.CutPrefix(source, userSource)
		for line := range strings.Lines(text) {
			j, ok := parseJob(strings.TrimRight(line, "\r\n"), !own)
			if !ok {
				continue
			}
			j.Source, j.Editable = source, own || root
			if own {
				j.User = name
			}
			if s, ok := parseSchedule(j.Schedule); ok && j.Enabled {
				if t := s.next(now); !t.IsZero() {
					j.Next = t.UnixMilli()
				}
			}
			j.Last = last[j.User+"\x00"+j.Command]
			out = append(out, j)
		}
	}
	slices.SortStableFunc(out, func(a, b job) int { return strings.Compare(a.Source, b.Source) })
	return out
}

var cronRun = regexp.MustCompile(`(?m)^(\d+)\.\d+ \S+ [^:]+: \((\S+)\) CMD \((.*)\)$`)

// lastRuns reads cron's own log lines: when each command last started.
func lastRuns(log string) map[string]int64 {
	out := map[string]int64{}
	for _, m := range cronRun.FindAllStringSubmatch(log, -1) {
		sec, _ := strconv.ParseInt(m[1], 10, 64)
		out[m[2]+"\x00"+strings.TrimSpace(m[3])] = sec * 1000
	}
	return out
}

func parseTimers(s string) []timer {
	out := []timer{}
	for block := range strings.SplitSeq(s, "\n\n") {
		v := map[string]string{}
		for line := range strings.Lines(block) {
			key, val, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
			v[key] = strings.TrimSuffix(val, "n/a")
		}
		if v["ActiveState"] == "active" {
			out = append(out, timer{strings.TrimSuffix(v["Id"], ".timer"), v["Description"], v["Unit"], v["NextElapseUSecRealtime"], v["LastTriggerUSec"]})
		}
	}
	return out
}

func (c cronApp) list(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var log, timers *capped
	var wg sync.WaitGroup
	wg.Go(func() {
		log, _ = toolAs(ctx, os.Getuid(), "/", "", gitMaxList, io.Discard, nil, "journalctl", "-t", "CRON", "-t", "cron", "-t", "crond", "--since", "-7d", "--lines", "5000", "--no-pager", "--quiet", "--output", "short-unix")
	})
	wg.Go(func() {
		timers, _ = systemctl(ctx, "show", "*.timer", "--no-pager", "-p", "Id,Description,Unit,ActiveState,NextElapseUSecRealtime,LastTriggerUSec")
	})
	_, missing := exec.LookPath("crontab")
	tables, err := c.readTables(ctx)
	wg.Wait()
	if err != nil && missing == nil {
		gitFail(w, err)
		return
	}
	users := []string{c.user}
	root := os.Getuid() == 0
	if root {
		for _, p := range people() {
			users = add(users, p.Name)
		}
	}
	now := time.Now()
	zone, _ := now.Zone()
	writeJSON(w, map[string]any{"installed": missing == nil, "jobs": parseTables(tables, root, now, lastRuns(log.String())),
		"timers": parseTimers(timers.String()), "users": users, "clock": now.Format("15:04"), "zone": zone})
}

// --- changing ---

// editTable replaces one line, removes it if there is no new one, or adds one if there is no old one.
func editTable(text, old, line string) (string, error) {
	lines := slices.Collect(strings.Lines(text))
	if n := len(lines); n > 0 && !strings.HasSuffix(lines[n-1], "\n") {
		lines[n-1] += "\n"
	}
	if line != "" {
		line += "\n"
	}
	if old == "" {
		return strings.Join(lines, "") + line, nil
	}
	i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimRight(l, "\r\n") == old })
	if i < 0 {
		return "", gitError{"This task was changed somewhere else. Refresh and try again."}
	}
	lines[i] = line
	return strings.Join(lines, ""), nil
}

func (c cronApp) change(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source, Old, Schedule, User, Command string
		Paused, Remove                       bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, own := strings.CutPrefix(in.Source, userSource)
	allowed := own && plainName.MatchString(name) && (name == c.user || os.Getuid() == 0) || !own && slices.Contains(systemTables(), in.Source)
	if !allowed || in.Remove && in.Old == "" || !in.Remove && !own && !plainName.MatchString(in.User) {
		httpError(w, http.StatusBadRequest, "Bad request")
		return
	}
	line := ""
	if !in.Remove {
		in.Command = strings.TrimSpace(in.Command)
		if !validSchedule(in.Schedule) {
			gitFail(w, gitError{"That isn’t a schedule cron understands."})
			return
		}
		if in.Command == "" || strings.ContainsAny(in.Command, "\n\r\x00") {
			gitFail(w, gitError{"Write the command on one line."})
			return
		}
		line = in.Schedule + " "
		if !own {
			line += in.User + " "
		}
		line += in.Command
		if in.Paused {
			line = pausedMark + line
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	if err := c.rewrite(ctx, in.Source, func(text string) (string, error) { return editTable(text, in.Old, line) }); err != nil {
		gitFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c cronApp) rewrite(ctx context.Context, source string, edit func(string) (string, error)) error {
	if name, own := strings.CutPrefix(source, userSource); own {
		text, err := c.crontab(ctx, name, "", "-l")
		if err != nil {
			return err
		}
		if text, err = edit(text); err != nil {
			return err
		}
		_, err = c.crontab(ctx, name, text, "-") // crontab checks it before it replaces anything
		return err
	}
	b, err := os.ReadFile(fsRoot + source)
	if err != nil {
		return err
	}
	text, err := edit(string(b))
	if err != nil {
		return err
	}
	return replaceFile(fsRoot+source, text)
}

// replaceFile puts a complete new file in place of the old one, so cron never reads half of it.
func replaceFile(path, text string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := createTemp(filepath.Dir(path), info.Mode().Perm()) // its name has a dot, so cron skips it
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(text)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
