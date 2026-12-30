.PHONY: build test test-server test-page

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
