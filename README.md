# khodam

Personal work harness: one web page to coordinate Claude Code background
sessions across repositories.

- Work is tracked as items. An item has a weight (heavy or light), a value,
  an optional due date and a state: active, waiting, parked or closed.
- An item with a repository and a task has a worker: a Claude Code
  background session named `<repository folder>:<task>`, shown in a terminal
  in the page.
- A coordinator session is started with the server and pinned on top. It
  files items and starts workers through the same server, using the
  `khodam` command.
- The top bar shows the weighted load of the active items against a limit,
  and the nearest hard deadline.
- Two flags are raised as a banner, each dismissed once: load at the limit,
  and a run of consecutive evenings with input after a set hour.
- A reason is asked for only on a trade-off: an activation that brings the
  load to the limit, or parking an item with a hard deadline.

## Screenshots

Taken by `make screenshots` against the test stand-in for `claude`, with
invented items; the terminal therefore shows the stand-in's output where a
Claude Code session would be.

The coordinator selected, with the overview: deadlines, items waiting on
others, what was filed today.

![Overview](docs/screenshots/overview.png)

A worker that waits on the user, with its item record.

![Worker](docs/screenshots/worker.png)

The plan across twelve months, with the load per month.

![Plan](docs/screenshots/plan.png)

## Requirements

- macOS or Linux. Windows is not supported: the terminal relay needs a
  Unix pseudo-terminal. Linux builds; it has not been run there yet.
- Go 1.26 to build, and git.
- Claude Code with background sessions (`claude --bg`, `claude agents`,
  `claude attach`), logged in, as `claude` in `PATH`. Developed against
  2.1.358. `internal/runner` reads that program's output and transcript
  files, so another version can break it.
- The usage figures shown are those of a Claude subscription plan.
- `make test-page` needs Node.js and Playwright among the global npm
  packages.

## Run

```sh
make build
./khodam serve -listen 127.0.0.1:7070 -workspace ~/workspace \
  -data /path/inside/a/git/repo -uploads /path/to/existing/dir \
  -uploads-keep 24h -usage /path/to/existing/dir/usage.json -usage-probe 10m \
  -coordinator-repo <repo> -coordinator-instructions /path/to/file.md \
  -coordinator-context /path/to/existing/dir/coordinator-context.txt \
  -rules /path/to/rules.json
```

Every setting is required; there are no defaults.

- `-listen`: loopback address only. The page gives a terminal on this
  machine and has no login. State-changing requests and WebSocket
  connections from another origin are refused.
- `-workspace`: directory under which the repositories live. Workers are
  started only in git repositories below it.
- `-data`: existing directory inside a git repository. Items, notes, logs and
  flag state are files there; every change is committed with the prefix
  `khodam: `. Nothing is pushed.
- `-uploads`: existing directory outside any repository. Images dropped on
  or pasted into the page are stored there and their path is typed into the
  session.
- `-uploads-keep`: how long a stored image is kept, as a Go duration
  (`90m`, `24h`). Images older than this are removed at start and then
  every minute, or every `-uploads-keep` if that is shorter. Only files the
  app stored are removed. The session's conversation keeps its own copy of
  an image it has read.
- `-usage`: file in an existing directory outside any repository. Claude
  Code gives a plan's usage (5-hour and 7-day window) only to a session's
  status line command, so every session started here gets
  `khodam statusline -out <file>` as that command, passed with
  `--settings`; it writes the figures to the file and the page shows them
  at the top right. Sessions started before this setting do not report.
- `-usage-probe`: a duration, or `off`. At this interval the server gives
  one small session, `<coordinator repo>:usage-probe` on the model
  `haiku`, a one-word turn, so that the figures stay current when no other
  session started here is at work, and reflect usage made elsewhere. Each
  turn is a real request against the plan, so a turn is skipped when some
  session has reported within the interval. The session is not shown on
  the board; one that has ended is removed and replaced.
  `khodam -url URL usage refresh` gives it a turn on demand, also when the
  setting is `off`, and prints the figures.
- `-coordinator-repo`: repository, relative to the workspace, in which the
  coordinator session `<repo>:coordinator` runs.
- `-coordinator-instructions`: file the coordinator is told to read when it
  is first started. `examples/coordinator.md` is a starting point.
- `-coordinator-context`: file in an existing directory outside any
  repository. At each start the server writes there what the coordinator's
  first message says: the instructions file and the `khodam` command with
  this run's address. The first message is lost when the coordinator's
  conversation is cleared (`/clear`) or compacted, so its session is
  started with a `SessionStart` hook, `khodam coordinator-context -file
  <file>`, that Claude Code runs at those two moments and whose output it
  adds to the conversation. A file that cannot be read gives the
  coordinator an error that says so in place of the command. A coordinator
  session started before this setting has no hook; stop and remove it
  (`claude stop`, `claude rm`) and start the server again to replace it.
- `-rules`: JSON file with the figures the harness judges by, as in
  `examples/rules.json`. Every field is required and an unknown field is an
  error.
  - `loadLimit`: the load at which the load flag is raised and a reason is
    asked for. `loadHigh`: the load from which the page shows amber.
  - `weights`: what an active `heavy` and `light` item add to the load.
  - `lateHour`: input from this hour (0 to 23) makes an evening late.
    `lateRun`: the number of consecutive late evenings that raises the flag.
  - `fadeAfter`: three rising Go durations of idle time after which a
    worker's row is shown fainter.
  - `values`: what an item can serve, in the order shown. An item file
    whose value is not listed is reported on the page and left out.

## Colours

Each colour on the page has one meaning; the overview in the right pane
lists them.

- green: in progress (active item, running worker), or load and usage with
  room left
- amber: needs you (a worker's question, a draft), or load and usage
  getting high
- red: hard date, limit reached, error, or an action that is not undone
  (Stop worker, Close)
- violet: waiting on others
- blue: the selected row, the current month, the main action of a form
- grey: parked, ended, secondary

In the plan an item's months are drawn in the colour of its state.

## Data

```
<data>/items/<id>.json   one item per file
<data>/notes/<id>.md     handoff note, written when a worker is set aside
<data>/log/events.jsonl  what happened to each item
<data>/log/priority.jsonl  activations and parkings with reason and load
<data>/flags.json        which raised flags were dismissed
```

Item files are decoded strictly. A file that does not parse, has an unknown
field or fails validation is reported on the page and left out; it is not
repaired. Session state, idle time and the last reply are read from Claude
Code when the page asks and are not stored.

## Command-line client

```sh
khodam -url http://127.0.0.1:7070 board
khodam -url http://127.0.0.1:7070 item create -kind item -state active \
  -repo <repo> -task <task> -weight heavy -value paid-delivery -instruction "..."
khodam -url http://127.0.0.1:7070 item park <id> -reason "..."
khodam -url http://127.0.0.1:7070 item edit <id> -due 2031-03-04 -hardness hard
khodam -url http://127.0.0.1:7070 item send <id> -instruction "..."
```

`item edit` changes only the fields that are given: `-title`, `-weight`,
`-value`, `-due`, `-hardness`; `-no-due` removes the due date and
`-confirmed` removes the draft mark. The id does not change. Each edit is
logged on the item and committed.

`-earliest YYYY-MM` and `-length` place an item in the plan, a rough
intention and not a deadline: the month it can start at the earliest, and
about how long it takes, as `weeks` (under a month), `months` (2 to 5) or
`long` (6 to 12). `-no-plan` takes it out. "Plan" in the page's list shows
the next twelve months: each placed item as a bar from its start, solid
for the shortest length and lighter up to the longest, hard and soft due
dates as marks, and per month the load if every item planned there were
active. An item that is not active starts no earlier than the current
month.

`item start ID -instruction "..."` starts the worker of an existing item and
prints the item with the worker under `worker`: its short id, session id
and `running`. A worker that is not running once started is an error. A
parked or waiting item is activated first, under the rules of
`item activate`: at the load limit the call asks for `-reason` and starts
nothing. When the worker does not start, the item stays as it was.

`item send` relays an instruction to the item's running worker. The server
runs `claude --resume <session> "<text>"` in a pseudo-terminal, which hands
the text, prefixed with "From the coordinator: ", to the running session as
its next turn, and leaves once the session's transcript shows it. A busy
worker queues it. It is refused when the worker has ended or is waiting on
the user; Claude Code itself sends nothing to a session that waits on an
answer. `item sent` only logs an instruction that was delivered another way,
by a message from the coordinator's session, which the server cannot send
itself. Relayed text does not count as the user's own input for the idle fade
or the late-evening count.

Run `khodam` without arguments for the full list.

## Test

```sh
make test
```

`test/fakeclaude` stands in for the `claude` executable, so no session is
started and nothing is spent. `make test-server` runs the built server over
HTTP, WebSocket and the command-line client. `make test-page` drives the page
in headless Chromium and needs Playwright among the global npm packages; the
repository has no npm dependencies.

## Layout

- `cmd/khodam` — server and command-line client
- `internal/store` — item files, logs, notes, git commits
- `internal/harness` — the rules: load, flags, reasons, item actions
- `internal/runner` — the only code that calls the `claude` executable or
  reads its transcripts
- `internal/web` — HTTP server, terminal relay, static page
- `internal/web/static/vendor` — xterm.js 6.0.0 and addon-fit 0.11.0, copied
  from the npm packages `@xterm/xterm` and `@xterm/addon-fit` (MIT)
- `examples` — a rules file and coordinator instructions to start from

## Roadmap

Intentions, without dates.

Planned:

- Remote runner: workers on another machine, so that sessions keep running
  when the laptop sleeps. Today `internal/runner` calls the local `claude`
  and reads its transcripts from the local disk; that package is the only
  place that has to learn to do both over SSH.
- Linux: run the test suite and the checks against the real `claude` there.
- Worker names: two repositories with the same folder name under different
  parents give the same worker name for the same task.

Not planned:

- Windows (see Requirements).
- Login, several users, or listening on anything but loopback.
- A phone or chat channel; "needs you" is a state on the page.

## License

MIT, see `LICENSE`.
