# Termindos

**Your Linux server as a desktop, in a browser tab.**

Termindos gives an Ubuntu VPS (or any systemd Linux machine) windows, a dock, a file manager, an editor, a system monitor and real terminals. It is one small Go binary with no database, no container and no runtime dependencies, and it installs as an app (PWA) on computers and phones.

![Termindos with Files, System Monitor and Terminal open](docs/screenshot.jpg)

<sub>Demo data.</sub>

## What you get

- **Terminals that survive.** Close the laptop, lose Wi-Fi or lock the screen: your shell keeps running and reattaches with its history.
- **A real window manager.** Drag, resize, snap, minimize; your layout returns after a reload. Choose a dock or a taskbar, light or dark.
- **Files.** Browse, upload by dropping, download, rename, copy, move. Deleting goes to the standard Linux Trash.
- **Editor.** Saves atomically, keeps permissions and line endings, and warns when a file changed underneath you.
- **Projects.** Finds what is already on the server, with or without a control panel: every site and repository with its websites, certificates, running programs, WebSockets, scheduled tasks, logs and deployment, on one page.
- **Services.** Start, stop and restart what runs under systemd, PM2, Supervisor and Docker, read logs live, see every open port, and test WebSockets.
- **Scheduled Tasks.** Add, edit, pause and run cron jobs in plain words, and see when each runs next.
- **Git.** Clone or create repositories, or find the ones you have; review changes, stage, commit, stash, switch and delete branches, pull, push and read history. It runs the server's own `git` with your existing keys, and can create an SSH key for you.
- **GitHub.** Browse and clone your repositories, see pull requests, issues and Actions runs, check out or create a pull request, and publish a local project. It uses GitHub's own `gh`, which keeps your sign-in on your server.
- **Places and panels.** Drives, web and config folders and your pinned folders in one sidebar. Installed control panels such as Cockpit, Webmin, aaPanel or Portainer get a desktop icon.
- **Store.** About 30 trusted tools, such as Docker, Node.js, PostgreSQL and Fail2ban, from your distribution's own packages. Each install runs in a terminal where you see the command and enter your `sudo` password.
- **System Monitor.** CPU, memory, network, disk and processes, live.

Termindos draws its own desktop. It does not stream graphical Linux programs such as Firefox or LibreOffice.

## Install

You need a systemd Linux server (amd64 or arm64), a user to log in as (a normal user with sudo rights is safest, root works too), and an authenticator app.

```bash
curl -fsSLO https://raw.githubusercontent.com/AticMatic/Termindos/main/install.sh
```

Then pick one way to reach it:

| You have | Run | Open |
|---|---|---|
| A domain pointing at the server | `sudo bash install.sh --domain desk.example.com` | `https://desk.example.com` |
| Only SSH | `sudo bash install.sh` | `http://localhost:7820` through the SSH tunnel it prints |
| Your own HTTPS proxy on the server | `sudo bash install.sh --behind-proxy` | your proxy's address |

The installer asks whose desktop it should be (or give `--user NAME`), then for a password, and shows a QR code for the two-factor secret. Certificates come from Let's Encrypt automatically; using `--domain` accepts its terms of service.

To update, click **Update** when the desktop says a new version is available, or in Settings. Over SSH, run `sudo termindos update`. Your address and options are kept. Updating restarts the service, which ends open terminals and signs you out; open desktops then show a **Reload** button. If the new version doesn't start, the old one comes back. From version 0.5.0 or older, download `install.sh` again and run `sudo bash install.sh` once. To remove it, run `sudo bash install.sh --uninstall`.

A proxy must pass the original `Host`, append the client to `X-Forwarded-For`, and allow WebSockets. Caddy does all three:

```
desk.example.com {
    reverse_proxy 127.0.0.1:7820
}
```

## Everyday use

| Shortcut (Ctrl+Alt+…) | Does |
|---|---|
| T | New terminal |
| Space | All apps |
| ← → ↑ ↓ | Snap left, snap right, maximize, restore |
| ` | Next window |
| M, W, L | Minimize, close, lock |

- **Change the password or lost your phone?** Run `termindos setup` on the server. Every device is signed out.
- **Editing root's files?** Use `sudo` in a terminal. Termindos has exactly the permissions of the user it runs as. A root desktop works, but a mistake in Files can then break the server.
- **Need root or another user?** Click your name in the top bar. It shows your admin rights and opens a terminal as root or another user. Files, Git and the Editor keep acting as the desktop's user.
- **Projects of other users missing?** Control panels often give each site its own closed user. Only a root desktop can see and manage them all: `sudo bash install.sh --user root`. Git then still works in each folder as its owner, with that user's keys.
- **No sudo rights?** As root, run `usermod -aG sudo NAME`, `systemctl restart termindos` and `passwd NAME`.
- **Change whose desktop it is?** Run `sudo bash install.sh --user NAME`; the address is kept. Each user has their own password and two-factor code.
- **Git asks for a password?** The Git app can't prompt. Sign in with the GitHub app, add the SSH key from Git's first page to your host, or run that command in a terminal.
- **A panel doesn't open?** It opens at its usual port in a new tab. If yours differs, correct it in Settings, and check that your firewall allows it.
- **Something wrong?** `journalctl -u termindos`, and `journalctl -u termindos-update` for an update that failed.

## Security

Signing in gives a shell, so treat this like SSH. Termindos needs a password *and* a one-time code, limits guessing, and refuses to serve plain HTTP to a network. For the smallest attack surface, use the SSH tunnel. Details, limits and how to report a problem: [SECURITY.md](SECURITY.md).

## Develop

Go 1.26.12 or newer (older 1.21+ installs fetch it automatically); no Node and no build step for the frontend.

```bash
go build -o termindos . && ./termindos setup && ./termindos serve
```

See [CONTRIBUTING.md](CONTRIBUTING.md). Licensed under [MIT](LICENSE).
