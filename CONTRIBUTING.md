# Contributing

Bug reports and focused pull requests are welcome. For a new app or a large change, open an issue first.

## Layout

| Path | What |
|---|---|
| `main.go` | Commands, listening, HTTPS |
| `auth.go` | Password, TOTP, sessions, rate limit |
| `app.go` | Routes, security headers, embedded UI |
| `term.go`, `files.go`, `sys.go` | One API area each |
| `web/js/wm.js` | Window manager; `main.js` registers the apps |
| `web/js/*.js` | One module per app, on helpers from `ui.js` |

An app is an entry in `apps` (`main.js`) with an `open(win, args)` function that fills `win.body`. Whatever is in `args` is saved and passed back after a reload.

## Rules that keep it safe

- Never use `innerHTML` or inline scripts. Build elements with `h()`; it only sets text and attributes.
- New API routes go on the `api` mux in `app.go`, which requires a session. Add them to `TestAPIRequiresSession`.
- State-changing routes must not be `GET`.
- New dependencies need a strong reason.

## Check your change

```bash
gofmt -l . && go vet ./... && go test -race ./...
```

Most features work on macOS too; System Monitor needs Linux. CI also installs the real systemd service on Ubuntu.
