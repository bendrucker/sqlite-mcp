# SQLite's authorizer cannot stop extension loading, so every build leaves the
# loader out. internal/sandbox refuses to compile without this tag.
export GOFLAGS := -tags=sqlite_omit_load_extension

.PHONY: build test vet check bundle install uninstall

build:
	go build -o bin/sqlite-mcp ./cmd/sqlite-mcp

test:
	go test -race ./...

vet:
	go vet ./...
	test -z "$$(gofmt -l .)"

check: vet test

# macOS: a signed app bundle, installed as a launchd agent. See the README and
# .goreleaser.yaml.
bundle:
	goreleaser build --snapshot --clean --single-target

install:
	sh scripts/install.sh

uninstall:
	sh scripts/uninstall.sh
