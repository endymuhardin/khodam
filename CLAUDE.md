# CLAUDE.md

Read `README.md` first: what the app does, how to run and test it, and the
package layout.

## Where the decisions are

The design record is outside this repository:
`~/workspace/life/_system/work-harness-design.md`. Its "Resume here" section
gives the current state and what is not yet verified. Every design decision
is marked SETTLED, PROPOSED, OPEN, SUPERSEDED or DEFERRED. Do not re-open a
SETTLED one; when a decision changes, edit its section and add a row to the
amendment log there. That file is in another repository with its own commit
rules.

## Rules

- Commit and push without asking. Never force-push, and never change the
  repository's visibility, without asking.
- The repository is private now and will be public later. Code, tests,
  fixtures, documentation and commit messages contain no client or prospect
  names, no real item data and no personal details. Test data is invented.
- No fallbacks and no default values. A missing or invalid setting, file or
  argument is an error that says what is wrong; nothing is guessed or
  repaired silently.
- `internal/runner` is the only package that calls the `claude` executable.
- The frontend is plain HTML and JavaScript. No npm dependencies in the
  repository; xterm.js is vendored.
- Documentation and messages are technical and short. No repeated content.

## Tests

- Order of preference: functional, then integration, then unit. A new
  behaviour gets a scenario in `test/functional` (server, command-line
  client, terminal relay) or `test/browser` (page), run against
  `test/fakeclaude`. Extend the stand-in when it lacks a behaviour.
- `make test` must pass before a commit.
- The stand-in only proves the app's side. Anything that depends on how
  Claude Code itself behaves is also checked once against the real
  `claude`, on a throwaway worker that is stopped and removed afterwards,
  with a temporary data folder so real items are not touched.

## The running copy

A copy serves the real items, started with the command in "Resume here".
After a change that should go live: `make build`, stop that process
(`pgrep -f "khodam serve"`), start it again with the same command. Background
sessions keep running across the restart; the page's terminal drops and
reconnects. If you are the worker shown in that page, your own session is
not affected.
