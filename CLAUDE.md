# CLAUDE.md

Read `README.md` first: what the app does, how to run and test it, and the
package layout.

## Rules

- Commit and push without asking. Never force-push, and never change the
  repository's visibility, without asking.
- The repository is public. Code, tests, fixtures, documentation and commit
  messages contain no client or prospect names, no real item data, no
  personal details and no paths into private repositories. Test data is
  invented.
- No fallbacks and no default values. A missing or invalid setting, file or
  argument is an error that says what is wrong; nothing is guessed or
  repaired silently. A figure that is a matter of the user's judgment goes
  in the rules file, not in the code.
- macOS and Linux only. No Windows-specific code.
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

A copy may be serving real items. After a change that should go live:
`make build`, stop that process (`pgrep -f "khodam serve"`), start it again
with the same command (`ps -o command= -p <pid>` before stopping it). Background
sessions keep running across the restart; the page's terminal drops and
reconnects. If you are the worker shown in that page, your own session is
not affected.
