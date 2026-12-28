package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	errBadPath = errors.New("path must be absolute")
	errChanged = errors.New("the file changed on disk since it was opened")
)

// files exposes the filesystem with exactly the permissions of the Unix user we
// run as. There is no path jail: the same session can open a shell.
type files struct{ home string }

func (f files) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/fs/list", f.list)
	mux.HandleFunc("GET /api/fs/raw", f.read)
	mux.HandleFunc("PUT /api/fs/raw", f.write)
	mux.HandleFunc("POST /api/fs/mkdir", f.mkdir)
	mux.HandleFunc("POST /api/fs/move", f.move)
	mux.HandleFunc("POST /api/fs/copy", f.copy)
	mux.HandleFunc("POST /api/fs/trash", f.trash)
	mux.HandleFunc("GET /api/fs/trash", f.listTrash)
	mux.HandleFunc("POST /api/fs/restore", f.restore)
	mux.HandleFunc("POST /api/fs/empty", f.empty)
}

func clean(p string) (string, error) {
	if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", errBadPath
	}
	return filepath.Clean(p), nil
}

type entry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Link  bool   `json:"link,omitempty"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // milliseconds
	Mode  string `json:"mode"`
	From  string `json:"from,omitempty"` // original path, for trashed items
}

func toEntry(dir string, info fs.FileInfo) entry {
	e := entry{Name: info.Name(), Dir: info.IsDir(), Size: info.Size(), Mtime: info.ModTime().UnixMilli(), Mode: info.Mode().String()}
	if info.Mode()&fs.ModeSymlink != 0 {
		e.Link = true
		if target, err := os.Stat(filepath.Join(dir, info.Name())); err == nil {
			e.Dir, e.Size = target.IsDir(), target.Size()
		}
	}
	return e
}

func (f files) list(w http.ResponseWriter, r *http.Request) {
	dir, err := clean(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]entry, 0, len(des))
	for _, de := range des {
		if info, err := de.Info(); err == nil { // skip files deleted while listing
			out = append(out, toEntry(dir, info))
		}
	}
	writeJSON(w, out)
}

func (f files) read(w http.ResponseWriter, r *http.Request) {
	p, err := clean(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	// O_NONBLOCK keeps a named pipe from hanging the request before we can reject it.
	file, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		fail(w, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		fail(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		httpError(w, http.StatusBadRequest, "Not a regular file")
		return
	}
	ctype := mime.TypeByExtension(filepath.Ext(p))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	// Files are untrusted: never let one run as a page on our origin.
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(filepath.Base(p)))
	h.Set("X-Mtime", strconv.FormatInt(info.ModTime().UnixMilli(), 10))
	http.ServeContent(w, r, "", info.ModTime(), file)
}

// write saves the body to path. ?new=1 refuses to overwrite; ?mtime= refuses
// if the file changed since the editor loaded it.
func (f files) write(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, err := clean(q.Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real // save through a symlink instead of replacing it
	}
	old, statErr := os.Stat(p)
	check := func() error {
		now, err := os.Stat(p)
		if err != nil {
			return nil
		}
		if q.Get("new") == "1" {
			return fmt.Errorf("%s: %w", filepath.Base(p), fs.ErrExist)
		}
		if !now.Mode().IsRegular() {
			return errors.New("not a regular file")
		}
		if m := q.Get("mtime"); m != "" && m != strconv.FormatInt(now.ModTime().UnixMilli(), 10) {
			return errChanged
		}
		return nil
	}
	if err := check(); err != nil {
		fail(w, err)
		return
	}

	// Rename is atomic, but it would change the owner of someone else's file and
	// break hard links, so those are rewritten in place from a complete spool.
	inPlace := false
	mode := fs.FileMode(0o666)
	if statErr == nil {
		mode = old.Mode().Perm()
		if st, ok := old.Sys().(*syscall.Stat_t); ok {
			inPlace = int(st.Uid) != os.Getuid() || int(st.Gid) != os.Getgid() || st.Nlink > 1
		}
	}
	tmp, err := createTemp(filepath.Dir(p), mode)
	if err == nil && statErr != nil {
		if err = adopt(tmp, filepath.Dir(p)); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}
	if err != nil && statErr == nil {
		inPlace = true
		tmp, err = os.CreateTemp("", "termindos-*")
	}
	if err != nil {
		fail(w, err)
		return
	}
	keep := false
	defer func() {
		tmp.Close()
		if !keep {
			os.Remove(tmp.Name())
		}
	}()
	http.NewResponseController(w).SetReadDeadline(time.Time{}) // big uploads take as long as they take
	if _, err := io.Copy(tmp, r.Body); err != nil {
		fail(w, fmt.Errorf("upload interrupted: %w", err))
		return
	}
	if err := check(); err != nil { // a long upload leaves time for changes
		fail(w, err)
		return
	}
	if inPlace {
		keep, err = overwrite(p, tmp)
	} else {
		if statErr == nil {
			err = tmp.Chmod(mode)
		}
		if err = errors.Join(err, tmp.Sync()); err == nil {
			err = os.Rename(tmp.Name(), p)
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	info, err := os.Stat(p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]int64{"mtime": info.ModTime().UnixMilli()})
}

// createTemp is os.CreateTemp, but new files get umask permissions instead of 0600.
func createTemp(dir string, mode fs.FileMode) (*os.File, error) {
	name := filepath.Join(dir, fmt.Sprintf(".termindos-%d-%d", os.Getpid(), time.Now().UnixNano()))
	return os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
}

// overwrite rewrites p in place. If that fails halfway, src is the only complete
// copy, so keep is true and the error says where it is.
func overwrite(p string, src *os.File) (keep bool, err error) {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	dst, err := os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return false, err
	}
	_, err = io.Copy(dst, src)
	if err = errors.Join(err, dst.Sync(), dst.Close()); err != nil {
		return true, fmt.Errorf("saving failed partway; your complete version is in %s: %w", src.Name(), err)
	}
	return false, nil
}

func (f files) mkdir(w http.ResponseWriter, r *http.Request) {
	var in struct{ Path string }
	if !readJSON(w, r, &in) {
		return
	}
	p, err := clean(in.Path)
	if err == nil {
		if err = os.Mkdir(p, 0o777); err == nil {
			err = adoptDir(p)
		}
	}
	done(w, err)
}

func done(w http.ResponseWriter, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func fromTo(w http.ResponseWriter, r *http.Request) (from, to string, ok bool) {
	var in struct{ From, To string }
	if !readJSON(w, r, &in) {
		return "", "", false
	}
	from, err := clean(in.From)
	if err == nil {
		to, err = clean(in.To)
	}
	if err == nil {
		err = vacant(to)
	}
	if err != nil {
		fail(w, err)
		return "", "", false
	}
	return from, to, true
}

// shortcut: check-then-act, so another process creating the name in between is
// overwritten; use renameat2(RENAME_NOREPLACE) if that ever matters.
func vacant(p string) error {
	if _, err := os.Lstat(p); err == nil {
		return fmt.Errorf("%s: %w", filepath.Base(p), fs.ErrExist)
	}
	return nil
}

func (f files) move(w http.ResponseWriter, r *http.Request) {
	if from, to, ok := fromTo(w, r); ok {
		done(w, movePath(from, to))
	}
}

func movePath(from, to string) error {
	err := os.Rename(from, to)
	if errors.Is(err, syscall.EXDEV) {
		return run("mv", "--", from, to) // different disk: copy, then delete
	}
	return err
}

func (f files) copy(w http.ResponseWriter, r *http.Request) {
	from, to, ok := fromTo(w, r)
	if !ok {
		return
	}
	if strings.HasPrefix(to+"/", from+"/") {
		httpError(w, http.StatusBadRequest, "Cannot copy a folder into itself")
		return
	}
	done(w, run("cp", "-pPR", "--", from, to))
}

func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return err
		}
		return errors.New(msg)
	}
	return nil
}

// Trash follows the freedesktop.org layout, so other tools see the same bin.
func (f files) trashDir() string {
	if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "Trash")
	}
	return filepath.Join(f.home, ".local/share/Trash")
}

func (f files) trash(w http.ResponseWriter, r *http.Request) {
	var in struct{ Path string }
	if !readJSON(w, r, &in) {
		return
	}
	p, err := clean(in.Path)
	if err != nil {
		fail(w, err)
		return
	}
	if _, err := os.Lstat(p); err != nil {
		fail(w, err)
		return
	}
	dir := f.trashDir()
	if strings.HasPrefix(dir+"/", strings.TrimSuffix(p, "/")+"/") {
		httpError(w, http.StatusBadRequest, "That folder contains the Trash")
		return
	}
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "files"), 0o700), os.MkdirAll(filepath.Join(dir, "info"), 0o700)); err != nil {
		fail(w, err)
		return
	}
	info := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: p}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
	for i := 1; ; i++ {
		name := filepath.Base(p)
		if i > 1 {
			name = fmt.Sprintf("%s.%d", name, i)
		}
		infoPath := filepath.Join(dir, "info", name+".trashinfo")
		file, err := os.OpenFile(infoPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // reserves the name
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			fail(w, err)
			return
		}
		_, err = file.WriteString(info)
		err = errors.Join(err, file.Close())
		target := filepath.Join(dir, "files", name)
		if err == nil && vacant(target) != nil {
			os.Remove(infoPath) // orphan from another tool; leave it alone
			continue
		}
		if err == nil {
			err = movePath(p, target)
		}
		if err != nil {
			os.Remove(infoPath)
		}
		done(w, err)
		return
	}
}

func (f files) origin(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.trashDir(), "info", name+".trashinfo"))
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Path="); ok {
			if p, err := url.PathUnescape(v); err == nil && filepath.IsAbs(p) {
				return p
			}
		}
	}
	return ""
}

func (f files) listTrash(w http.ResponseWriter, r *http.Request) {
	dir := filepath.Join(f.trashDir(), "files")
	des, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fail(w, err)
		return
	}
	out := []entry{}
	for _, de := range des {
		if info, err := de.Info(); err == nil {
			e := toEntry(dir, info)
			e.From = f.origin(de.Name())
			out = append(out, e)
		}
	}
	writeJSON(w, out)
}

// trashName accepts only a bare file name, since it is joined to the trash path.
func trashName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct{ Name string }
	if !readJSON(w, r, &in) {
		return "", false
	}
	if in.Name == "" || in.Name == "." || in.Name == ".." || strings.ContainsAny(in.Name, "/\x00") {
		httpError(w, http.StatusBadRequest, "Bad name")
		return "", false
	}
	return in.Name, true
}

func (f files) restore(w http.ResponseWriter, r *http.Request) {
	name, ok := trashName(w, r)
	if !ok {
		return
	}
	to := f.origin(name)
	if to == "" {
		httpError(w, http.StatusConflict, "The original location is unknown")
		return
	}
	err := vacant(to)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(to), 0o777)
	}
	if err == nil {
		err = movePath(filepath.Join(f.trashDir(), "files", name), to)
	}
	if err == nil {
		os.Remove(filepath.Join(f.trashDir(), "info", name+".trashinfo"))
	}
	done(w, err)
}

// empty permanently deletes one trashed item. Nothing outside the trash can be
// deleted through the API.
func (f files) empty(w http.ResponseWriter, r *http.Request) {
	name, ok := trashName(w, r)
	if !ok {
		return
	}
	err := os.RemoveAll(filepath.Join(f.trashDir(), "files", name))
	if err == nil {
		os.Remove(filepath.Join(f.trashDir(), "info", name+".trashinfo"))
	}
	done(w, err)
}
