package main

import (
	"bufio"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Websites are read from the web server's own configuration, so they are found
// whichever control panel wrote it, or none.

type proxy struct {
	Path   string `json:"path"`
	Port   int    `json:"port"`
	Socket bool   `json:"socket"` // lets WebSocket connections through
}

type site struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases"`
	Root    string   `json:"root"`
	TLS     bool     `json:"tls"`
	Expires int64    `json:"expires,omitempty"` // of the certificate, in milliseconds
	Logs    []string `json:"logs"`
	Proxies []proxy  `json:"proxies"`
}

// --- nginx ---

type directive struct {
	args  []string
	block []directive
}

// parseNginx reads one configuration file into a tree.
func parseNginx(s string) []directive {
	var word strings.Builder
	var args []string
	stack := [][]directive{nil}
	var heads [][]string
	quote, started := byte(0), false
	end := func() {
		if started {
			args = append(args, word.String())
		}
		word.Reset()
		started = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			word.WriteByte(c)
			word.WriteByte(s[i])
			started = true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		case (c == '"' || c == '\'') && !started:
			quote, started = c, true
		case c == '#' && !started:
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			end()
		case c == '{' && started && strings.HasSuffix(word.String(), "$"): // ${name}
			for i < len(s) && s[i] != '}' {
				word.WriteByte(s[i])
				i++
			}
			word.WriteByte('}')
		case c == ';':
			end()
			if len(args) > 0 {
				stack[len(stack)-1] = append(stack[len(stack)-1], directive{args: args})
			}
			args = nil
		case c == '{':
			end()
			heads, args = append(heads, args), nil
			stack = append(stack, nil)
		case c == '}':
			end()
			args = nil
			if len(heads) == 0 {
				continue
			}
			block, head := stack[len(stack)-1], heads[len(heads)-1]
			stack, heads = stack[:len(stack)-1], heads[:len(heads)-1]
			if len(head) > 0 {
				stack[len(stack)-1] = append(stack[len(stack)-1], directive{head, block})
			}
		default:
			word.WriteByte(c)
			started = true
		}
	}
	return stack[0]
}

// readNginx follows includes, relative to the folder of the main file.
func readNginx(file, base string, depth int) []directive {
	b, err := readSmall(file)
	if err != nil {
		return nil
	}
	return expandNginx(parseNginx(string(b)), base, depth)
}

func expandNginx(in []directive, base string, depth int) []directive {
	var out []directive
	for _, d := range in {
		if d.args[0] == "include" && len(d.args) == 2 {
			if depth == 0 {
				continue
			}
			pattern := d.args[1]
			if filepath.IsAbs(pattern) {
				pattern = fsRoot + pattern
			} else {
				pattern = filepath.Join(base, pattern)
			}
			files, _ := filepath.Glob(pattern)
			for _, f := range files {
				out = append(out, readNginx(f, base, depth-1)...)
			}
			continue
		}
		d.block = expandNginx(d.block, base, depth)
		out = append(out, d)
	}
	return out
}

var backendURL = regexp.MustCompile(`^(?:https?|wss?)://(\[[^\]]+\]|[^/:]+)(?::(\d+))?`)

// localPort is the port on this server that an address leads to, or 0.
func localPort(url string) int {
	m := backendURL.FindStringSubmatch(url)
	if m == nil || !slices.Contains([]string{"127.0.0.1", "localhost", "[::1]", "0.0.0.0"}, m[1]) {
		return 0
	}
	n, _ := strconv.Atoi(m[2])
	return n
}

func nginxSites(tree []directive) []site {
	var servers []directive
	upstreams, own := map[string]int{}, map[int]bool{}
	var find func([]directive)
	find = func(ds []directive) {
		for _, d := range ds {
			switch d.args[0] {
			case "http":
				find(d.block)
			case "server":
				if d.block == nil {
					continue
				}
				servers = append(servers, d)
				for _, x := range d.block {
					if x.args[0] == "listen" && len(x.args) > 1 {
						port, _ := strconv.Atoi(x.args[1][strings.LastIndexByte(x.args[1], ':')+1:])
						own[port] = true
					}
				}
			case "upstream":
				for _, x := range d.block {
					if x.args[0] == "server" && len(x.args) > 1 && len(d.args) > 1 {
						upstreams[d.args[1]] = localPort("http://" + x.args[1])
					}
				}
			}
		}
	}
	find(tree)

	var out []site
	for _, srv := range servers {
		s := site{}
		var walk func(ds []directive, path string, socket bool)
		walk = func(ds []directive, path string, socket bool) {
			// Headers are inherited only by a block that sets none itself.
			for i, first := 0, true; i < len(ds); i++ {
				if a := ds[i].args; a[0] == "proxy_set_header" {
					if first {
						socket, first = false, false
					}
					socket = socket || len(a) > 1 && strings.EqualFold(a[1], "upgrade")
				}
			}
			for _, d := range ds {
				if len(d.args) < 2 {
					continue
				}
				v := d.args[1]
				switch d.args[0] {
				case "server_name":
					if path == "" {
						for _, n := range d.args[1:] {
							if n != "_" && n != "" && !strings.HasPrefix(n, "~") {
								s.Aliases = append(s.Aliases, n)
							}
						}
					}
				case "root":
					if path == "" && !strings.Contains(v, "$") {
						s.Root = v
					}
				case "ssl_certificate":
					s.TLS, s.Expires = true, certExpiry(v)
				case "access_log", "error_log":
					if filepath.IsAbs(v) && !strings.Contains(v, "$") {
						s.Logs = append(s.Logs, v)
					}
				case "location":
					walk(d.block, d.args[len(d.args)-1], socket)
				case "if":
					walk(d.block, path, socket)
				case "proxy_pass":
					port := localPort(v)
					if m := backendURL.FindStringSubmatch(v); m != nil && upstreams[m[1]] != 0 {
						port = upstreams[m[1]]
					}
					if port != 0 && !own[port] { // panels pass requests from one nginx block to another
						s.Proxies = append(s.Proxies, proxy{path, port, socket})
					}
				}
			}
		}
		walk(srv.block, "", false)
		out = mergeSite(out, s)
	}
	return out
}

// mergeSite joins blocks for the same name, such as one for http and one for https.
func mergeSite(list []site, s site) []site {
	if s.Root == "" && len(s.Proxies) == 0 { // only a redirect
		return list
	}
	if len(s.Aliases) > 0 {
		s.Name = s.Aliases[0]
	}
	i := slices.IndexFunc(list, func(o site) bool { return o.Name == s.Name })
	if i < 0 {
		list = append(list, site{Name: s.Name})
		i = len(list) - 1
	}
	o := &list[i]
	if o.Root == "" {
		o.Root = s.Root
	}
	if s.TLS {
		o.TLS, o.Expires = true, s.Expires
	}
	o.Aliases = add(o.Aliases, s.Aliases...)
	o.Logs = add(o.Logs, s.Logs...)
	o.Proxies = add(o.Proxies, s.Proxies...)
	return list
}

func add[T comparable](to []T, items ...T) []T {
	if to == nil {
		to = []T{}
	}
	for _, x := range items {
		if !slices.Contains(to, x) {
			to = append(to, x)
		}
	}
	return to
}

func certExpiry(file string) int64 {
	b, err := os.ReadFile(fsRoot + file) // often only root may read it
	if err != nil {
		return 0
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return 0
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return 0
	}
	return c.NotAfter.UnixMilli()
}

// --- Apache ---

var wsRewrite = regexp.MustCompile(`wss?://[^\s"]+`)

func apacheSites(conf string) []site {
	var out []site
	var s *site
	for line := range strings.Lines(conf) {
		f := strings.Fields(strings.ReplaceAll(line, `"`, ""))
		if len(f) == 0 {
			continue
		}
		key := strings.ToLower(f[0])
		switch {
		case key == "<virtualhost":
			s = &site{}
			continue
		case key == "</virtualhost>" && s != nil:
			out = mergeSite(out, *s)
			s = nil
		}
		if s == nil || len(f) < 2 {
			continue
		}
		v := strings.ReplaceAll(f[1], "${APACHE_LOG_DIR}", "/var/log/apache2")
		switch key {
		case "servername":
			name, _, _ := strings.Cut(v, ":")
			s.Aliases = append([]string{name}, s.Aliases...)
		case "serveralias":
			s.Aliases = append(s.Aliases, f[1:]...)
		case "documentroot":
			s.Root = v
		case "sslcertificatefile":
			s.TLS, s.Expires = true, certExpiry(v)
		case "customlog", "errorlog":
			if filepath.IsAbs(v) {
				s.Logs = append(s.Logs, v)
			}
		case "proxypass":
			if len(f) > 2 {
				if port := localPort(f[2]); port != 0 {
					s.Proxies = append(s.Proxies, proxy{v, port, strings.HasPrefix(f[2], "ws") || strings.Contains(strings.ToLower(line), "upgrade=")})
				}
			}
		case "rewriterule":
			if port := localPort(wsRewrite.FindString(line)); port != 0 {
				s.Proxies = append(s.Proxies, proxy{"/", port, true})
			}
		}
	}
	return out
}

func findSites() []site {
	var out []site
	for _, main := range []string{"/etc/nginx/nginx.conf", "/www/server/nginx/conf/nginx.conf"} {
		file := fsRoot + main
		out = append(out, nginxSites(readNginx(file, filepath.Dir(file), 6))...)
	}
	for _, dir := range []string{"/etc/apache2/sites-enabled/*", "/etc/httpd/conf.d/*.conf"} {
		files, _ := filepath.Glob(fsRoot + dir)
		for _, f := range files {
			b, _ := readSmall(f)
			for _, s := range apacheSites(string(b)) {
				out = mergeSite(out, s)
			}
		}
	}
	return out
}

// --- WebSocket test ---

var hostName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

// testSocket asks a program on this server to open a WebSocket, as a browser would.
func testSocket(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Port       int
		Path, Host string
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Port < 1 || in.Port > 65535 || !strings.HasPrefix(in.Path, "/") || strings.ContainsFunc(in.Path, func(c rune) bool { return c <= ' ' || c > '~' }) || in.Host != "" && !hostName.MatchString(in.Host) {
		httpError(w, http.StatusBadRequest, "Start the path with / and use no spaces.")
		return
	}
	if in.Host == "" {
		in.Host = "localhost"
	}
	status, err := openSocket(in.Port, in.Path, in.Host)
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		gitFail(w, gitError{"Nothing answers on port " + strconv.Itoa(in.Port) + ". The program may be stopped."})
	case err != nil:
		gitFail(w, gitError{"The program on port " + strconv.Itoa(in.Port) + " gave no proper answer: " + err.Error()})
	default:
		writeJSON(w, map[string]any{"ok": status == http.StatusSwitchingProtocols, "status": status, "text": http.StatusText(status)})
	}
}

func openSocket(port int, path, host string) (int, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("localhost", strconv.Itoa(port)), 3*time.Second)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	req, err := http.NewRequest("GET", "http://"+host+path, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGVybWluZG9zLXRlc3QtMQ==", "Origin": "https://" + host} {
		req.Header.Set(k, v)
	}
	if err := req.Write(conn); err != nil {
		return 0, err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return 0, err
	}
	return res.StatusCode, nil
}
