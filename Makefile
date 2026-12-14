# SQLite's authorizer cannot stop extension loading, so every build leaves the
# loader out. internal/sandbox refuses to compile without this tag.
export GOFLAGS := -tags=sqlite_omit_load_extension

.PHONY: build test vet check

build:
	go build -o bin/sqlite-mcp ./cmd/sqlite-mcp

test:
	go test -race ./...

vet:
	go vet ./...
	test -z "$$(gofmt -l .)"

check: vet test
