#!/bin/sh
# Runs a command against a real server, with SQLITE_MCP_SOCKET set to its
# socket. The server has two fixture databases, app and hidden, and one
# caller, the current user, which can use only app. Run from the repo root:
#
#   sh examples/clients/conformance.sh sh -c 'cd examples/clients/python && python -m unittest -v'
set -eu

export GOFLAGS=-tags=sqlite_omit_load_extension

# Unix socket paths are limited to about 100 bytes, so stay out of $TMPDIR.
dir=$(mktemp -d /tmp/smc.XXXXXX)
pid=
trap 'if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; fi; rm -rf "$dir"' EXIT

go build -o "$dir/sqlite-mcp" ./cmd/sqlite-mcp
go run ./internal/testdb/fixture "$dir/app.db" "$dir/hidden.db"
cat >"$dir/config.toml" <<TOML
socket = "$dir/run/s.sock"

[[callers]]
name = "test"
databases = ["app"]

[[databases]]
name = "app"
path = "$dir/app.db"

[[databases]]
name = "hidden"
path = "$dir/hidden.db"
TOML

"$dir/sqlite-mcp" -config "$dir/config.toml" -allow-same-user serve 2>"$dir/server.log" &
pid=$!
i=0
until [ -S "$dir/run/s.sock" ]; do
  i=$((i + 1))
  if [ "$i" -gt 100 ] || ! kill -0 "$pid" 2>/dev/null; then
    cat "$dir/server.log" >&2
    echo "conformance.sh: server did not start" >&2
    exit 1
  fi
  sleep 0.1
done

SQLITE_MCP_SOCKET="$dir/run/s.sock" "$@"
