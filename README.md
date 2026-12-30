# khodam

Personal work harness: one web page to coordinate Claude Code background
sessions across repositories.

Status: proof of the session pane. The page lists sessions and attaches to a
background session in a browser terminal. Images can be dropped or pasted
into a session.

## Run

```sh
go build -o khodam ./cmd/khodam
./khodam -listen 127.0.0.1:7070 -workspace ~/workspace -uploads /path/to/existing/dir
```

`-workspace` is required: the directory under which the repositories live.
Workers are started only in git repositories below it and are named
`<repository folder>:<task>`.

`-uploads` is required: an existing directory outside any repository. Images
dropped on or pasted into the page are stored there and their path is typed
into the session.

`-listen` is required and must be a loopback address: the page gives a
terminal on this machine and has no login. WebSocket connections from other
origins are refused.

## Layout

- `cmd/khodam` — entry point
- `internal/runner` — the only code that calls the `claude` executable
- `internal/web` — HTTP server, terminal relay, static page
- `internal/web/static/vendor` — xterm.js 6.0.0 and addon-fit 0.11.0, copied
  from the npm packages `@xterm/xterm` and `@xterm/addon-fit` (MIT)
