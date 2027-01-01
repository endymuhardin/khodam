.PHONY: build test test-server test-page screenshots

build:
	go build -o khodam ./cmd/khodam

test: test-server test-page

# Server, command-line client and terminal relay against a stand-in for claude.
test-server:
	go vet ./...
	go test -count=1 ./...

# The page in headless Chromium. Needs Playwright among the global npm packages.
test-page:
	./test/browser/run.sh

# The README's screenshots, from a temporary workspace with invented items.
# Needs Playwright among the global npm packages.
screenshots:
	NODE_PATH="$$(npm root -g)" node test/browser/screenshots.cjs
