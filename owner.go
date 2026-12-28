package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// A desktop that runs as root must not work in other people's folders as root:
// a repository can name programs to run, and files made there would lock their
// owner out. So work in a folder is done as whoever owns it, with their keys.

// fsRoot is empty; tests point it at a folder with its own /etc.
var fsRoot = ""

func ownerOf(path string) (uid, gid int) {
	if info, err := os.Stat(path); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			return int(st.Uid), int(st.Gid)
		}
	}
	return os.Getuid(), os.Getgid()
}

// worker is the user to act as in dir. Only root can become someone else.
func worker(dir string) int {
	if os.Getuid() != 0 {
		return os.Getuid()
	}
	uid, _ := ownerOf(dir)
	return uid
}

// actAs makes cmd run as uid, with that user's groups and a clean environment.
func actAs(cmd *exec.Cmd, uid int) error {
	if uid == os.Getuid() {
		return nil
	}
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return gitError{"The owner of this folder isn’t a user on this server (number " + strconv.Itoa(uid) + ")."}
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return err
	}
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	ids, _ := u.GroupIds()
	for _, id := range ids {
		if n, err := strconv.ParseUint(id, 10, 32); err == nil {
			cred.Groups = append(cred.Groups, uint32(n))
		}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = cred
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + u.HomeDir, "USER=" + u.Username, "LOGNAME=" + u.Username, "SHELL=/bin/sh"}
	return nil
}

// makeDirs is os.MkdirAll, but the new folders belong to the owner of the one they are in.
func makeDirs(ctx context.Context, dir string) error {
	base := dir
	for base != "/" {
		if _, err := os.Stat(base); err == nil {
			break
		}
		base = filepath.Dir(base)
	}
	if uid := worker(base); uid != os.Getuid() {
		_, err := toolAs(ctx, uid, base, "", 4096, io.Discard, nil, "mkdir", "-p", "--", dir)
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// adopt gives a file or folder that root just made to the owner of the folder it is in.
func adopt(f *os.File, dir string) error {
	if os.Getuid() != 0 {
		return nil
	}
	uid, gid := ownerOf(dir)
	return f.Chown(uid, gid)
}

func adoptDir(path string) error {
	if os.Getuid() != 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return adopt(f, filepath.Dir(path))
}

// readSmall reads a settings file someone else may have made: never a pipe, which
// would wait forever, nor more than 1 MB.
func readSmall(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a file")
	}
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

type account struct {
	Name, Home string
	UID        int
}

// people reads root and the normal users, also those who cannot log in: control
// panels often run each website as one.
func people() []account {
	passwd, _ := os.ReadFile(fsRoot + "/etc/passwd")
	var out []account
	for line := range strings.Lines(string(passwd)) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) != 7 || !plainName.MatchString(f[0]) {
			continue
		}
		if uid, err := strconv.Atoi(f[2]); err == nil && (uid == 0 || uid >= 1000 && uid < 65000) {
			out = append(out, account{f[0], filepath.Clean(f[5]), uid})
		}
	}
	return out
}

// homes returns the home folders that hold work, and the users whose folder we may not read.
func homes(own string) (dirs, locked []string) {
	dirs = []string{own}
	for _, p := range people() {
		if p.Home == "/" || p.Home == "." || slices.Contains(dirs, p.Home) {
			continue
		}
		_, err := os.ReadDir(p.Home)
		switch {
		case err == nil:
			dirs = append(dirs, p.Home)
		case p.UID != 0 && os.IsPermission(err):
			locked = append(locked, p.Name)
		}
	}
	return dirs, locked
}
