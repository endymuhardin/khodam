#!/bin/sh
# Runs the browser tests. Playwright is taken from the global npm packages;
# the repository itself has no npm dependencies.
set -eu
cd "$(dirname "$0")"
NODE_PATH="$(npm root -g)" exec node --test --test-concurrency=1 page.test.cjs
