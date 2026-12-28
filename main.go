// Termindos serves a desktop-like PWA for the Linux machine and user it runs as.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/term"
	"rsc.io/qr"
)

var version = "dev" // set by -ldflags at release

const usage = `Termindos turns this server into a desktop you open in the browser.

  termindos setup      create or reset the password and two-factor secret
  termindos serve      start the server (see: termindos serve -h)
  termindos update     install the newest release (needs root)
  termindos version    print the version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "setup":
		err = setup(os.Stdin, os.Stdout)
	case "serve":
		err = serve(os.Args[2:])
	case "update":
		err = update()
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "termindos:", err)
		os.Exit(1)
	}
}

// configDir ignores XDG_CONFIG_HOME: a shell may set it but the systemd service
// does not see it, and then a password reset would go to a file nobody reads.
func configDir() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".config", "termindos"), err
}

func setup(in *os.File, out io.Writer) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	tty := term.IsTerminal(int(in.Fd()))
	lines := bufio.NewReader(in)
	read := func(prompt string, hidden bool) (string, error) {
		fmt.Fprint(out, prompt)
		if tty && hidden {
			b, err := term.ReadPassword(int(in.Fd()))
			fmt.Fprintln(out)
			return string(b), err
		}
		s, err := lines.ReadString('\n')
		if errors.Is(err, io.EOF) && s != "" {
			err = nil
		}
		return strings.TrimRight(s, "\r\n"), err
	}

	password, err := read("New password (12 characters or more): ", true)
	if err != nil {
		return err
	}
	if tty {
		again, err := read("Repeat password: ", true)
		if err != nil {
			return err
		}
		if again != password {
			return errors.New("passwords do not match")
		}
	}
	creds, err := newCredentials(password)
	if err != nil {
		return err
	}

	host, _ := os.Hostname()
	uri := creds.otpauthURI(host)
	if tty {
		code, err := qr.Encode(uri, qr.L)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "\nScan this with your authenticator app:")
		printQR(out, code)
	}
	fmt.Fprintf(out, "\nTwo-factor secret: %s\n%s\n\n", creds.TOTP, uri)
	if tty {
		// Confirm before saving so a failed scan cannot lock the owner out.
		for {
			code, err := read("Enter the 6-digit code it shows: ", false)
			if err != nil {
				return err
			}
			if _, ok := creds.checkTOTP(code, time.Now()); ok {
				break
			}
			fmt.Fprintln(out, "That code is not right. Check the clock on both devices and try again.")
		}
	}
	if err := creds.save(dir); err != nil {
		return err
	}
	fmt.Fprintln(out, "Saved. Anyone already signed in has been signed out.")
	return nil
}

func printQR(out io.Writer, c *qr.Code) {
	const quiet = 2
	for y := -quiet; y < c.Size+quiet; y += 2 {
		var b strings.Builder
		b.WriteString("\x1b[30;107m") // black on white whatever the terminal theme
		for x := -quiet; x < c.Size+quiet; x++ {
			switch top, bottom := c.Black(x, y), c.Black(x, y+1); {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		fmt.Fprintln(out, b.String()+"\x1b[0m")
	}
}

// listen uses the socket systemd passed in, so port 443 needs no privileges here.
func listen(addr string) (net.Listener, error) {
	if os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) && os.Getenv("LISTEN_FDS") == "1" {
		f := os.NewFile(3, "systemd-socket")
		defer f.Close()
		return net.FileListener(f)
	}
	return net.Listen("tcp", addr)
}

// readTimeout limits how long anyone, signed in or not, can hold a connection
// open by sending a request slowly. Uploads lift it once authorized.
var readTimeout = 30 * time.Second

func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       readTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("listen", "127.0.0.1:7820", "address to listen on (ignored under systemd socket activation)")
	domain := fs.String("domain", "", "serve HTTPS for this domain with an automatic Let's Encrypt certificate")
	proxied := fs.Bool("behind-proxy", false, "an HTTPS reverse proxy on this machine sets X-Forwarded-For")
	fs.Parse(args)

	if *domain != "" && *proxied {
		return errors.New("use either -domain or -behind-proxy, not both")
	}
	dir, err := configDir()
	if err != nil {
		return err
	}
	if _, err := loadCredentials(dir); err != nil {
		return fmt.Errorf("no usable credentials (run \"termindos setup\"): %w", err)
	}
	me, err := user.Current()
	if err != nil {
		return err
	}
	// Follow $HOME like configDir and the shells do, not the account database.
	if me.HomeDir, err = os.UserHomeDir(); err != nil {
		return err
	}
	l, err := listen(*addr)
	if err != nil {
		return err
	}
	if tcp, ok := l.Addr().(*net.TCPAddr); *domain == "" && (!ok || !tcp.IP.IsLoopback()) {
		return fmt.Errorf("refusing plain HTTP on %s: use -domain, or listen on 127.0.0.1 behind an HTTPS proxy or SSH tunnel", l.Addr())
	}

	app := newApp(dir, me, *domain != "" || *proxied, *proxied)
	srv := newServer(app.handler())
	if *domain != "" {
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(*domain),
			Cache:      autocert.DirCache(filepath.Join(dir, "certs")),
		}
		srv.TLSConfig = m.TLSConfig()
		srv.TLSConfig.MinVersion = tls.VersionTLS12
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		app.terms.closeAll()
		c, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()

	slog.Info("termindos started", "version", version, "address", l.Addr().String(), "user", me.Username, "https", *domain != "")
	if *domain != "" {
		err = srv.ServeTLS(l, "", "")
	} else {
		err = srv.Serve(l)
	}
	if errors.Is(err, http.ErrServerClosed) {
		<-stopped // let running requests, such as a save, finish
		return nil
	}
	return err
}
