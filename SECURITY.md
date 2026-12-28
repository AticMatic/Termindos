# Security

## Reporting a problem

Please report privately with **Security → Report a vulnerability** on GitHub, not in a public issue.

## Model

One Termindos process serves one Unix user. Whoever signs in can do what that user can do in a shell, including `sudo` if the user has it. If that user is root, whoever signs in controls the whole server. There is no path jail and no read-only mode, because a shell would bypass both.

| Threat | Defence |
|---|---|
| Password guessing | Argon2id; a TOTP code that works once; 5 attempts per 15 minutes per IPv4 address or IPv6 /64 |
| A stranger claiming a new install | Credentials can only be created on the server, with `termindos setup` |
| Eavesdropping | Built-in HTTPS, or loopback only. Plain HTTP on a network address is refused |
| Stolen session | Random 130-bit token, stored hashed, in an `HttpOnly`, `SameSite=Strict` cookie; 24-hour limit; signing out also cuts terminal connections |
| Hostile web pages (CSRF, WebSocket hijacking, clickjacking) | Cross-origin requests and sockets are rejected; framing is forbidden |
| Hostile files or file names (XSS) | Strict Content-Security-Policy with no inline scripts; the UI never builds HTML from data; files are served sandboxed, as downloads |
| Supply chain | Six direct Go modules; vendored xterm.js; releases carry checksums and build provenance |

Verify a release binary with `gh attestation verify termindos-linux-amd64 --repo AticMatic/Termindos`.

## Know the limits

- Terminals keep running after you sign out. If you suspect an intruder, run `termindos setup` and then `sudo systemctl restart termindos`, which ends every shell.
- The two-factor secret is stored readable only by your user, in `~/.config/termindos/auth.json`. Anything running as that user can read it.
- With `--behind-proxy`, Termindos trusts the last `X-Forwarded-For` entry, so other local users could dodge the per-address guess limit.
- The service is deliberately not sandboxed by systemd: that would break `sudo` in its terminals.
- The code is checked before the slower password hash, so response time reveals whether a code was right, though never the password. The guess limit is per address; there is no global one, because that would let strangers lock you out.
- The memory of used codes is lost on restart, so a code could work again for up to 90 seconds after one.
- Opening a repository in the Git app runs `git` in it, like doing so in a shell. Its hooks run when you commit, switch, pull or push. External diff programs and file-system monitors set in a repository are never run, and folders are listed without running `git`.
- On a root desktop, Git runs in a folder as the user who owns it, so a site's hooks can't become root. New files made there belong to that user too.
- Services runs a fixed set of `systemctl`, `pm2`, `supervisorctl` and `docker` actions. Without root it types the `sudo` command into a terminal instead. PM2 is run as the user it belongs to.
- Scheduled Tasks changes only the exact line you edited, and refuses if that line has changed since. As with `crontab -e`, whoever signs in can schedule any command as the desktop's user, or as anyone if that is root.
- The WebSocket test connects only to ports on the server itself.
- The GitHub app can only make a fixed set of `gh` calls, and the browser never receives the GitHub token. `gh` stores it on the server, readable by the desktop's user.
- SSH keys created by the Git app have no passphrase, because the app cannot ask for one. An existing key is never replaced.
- The Store never installs anything itself and never sees your `sudo` password. It types a fixed `apt` command into a terminal, and packages come from the sources your system already trusts.
- While someone is signed in, the server asks GitHub about once a day which release is newest. It sends nothing about you or the server. Updates are never installed by themselves, and need `sudo` unless the desktop runs as root.
- Sessions live in memory, so restarting the service signs everyone out.
