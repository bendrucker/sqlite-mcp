#!/bin/sh
# Checks that a locked build reads only the config that root controls. It writes
# that config with sudo, so it runs on CI machines and refuses to replace one:
#
#   sh scripts/test-locked.sh path/to/sqlite-mcp
set -eu

bin=$1
dir="/Library/Application Support/sqlite-mcp"
if [ -e "$dir" ]; then
  echo "test-locked.sh: $dir exists; this would replace it" >&2
  exit 1
fi
tmp=$(mktemp -d)
trap 'sudo rm -rf "$dir"; rm -rf "$tmp"' EXIT

# Database paths can't go through a symlink, and macOS's /tmp is one.
db="$(cd "$tmp" && pwd -P)/app.db"
go run ./internal/testdb/fixture "$db"
cat >"$tmp/config.toml" <<TOML
socket = "$tmp/run/s.sock"

[[databases]]
name = "app"
path = "$db"
pack = "pack"
TOML

refuses() {
  if out=$("$bin" "$@" 2>&1); then
    echo "test-locked.sh: $what was accepted" >&2
    exit 1
  fi
  case $out in
    *"$want"*) echo "ok: $what refused" ;;
    *) printf 'test-locked.sh: %s: want "%s", got:\n%s\n' "$what" "$want" "$out" >&2; exit 1 ;;
  esac
}

what="-config" want="flag provided but not defined: -config" refuses -config "$tmp/config.toml" check
what="-allow-same-user" want="flag provided but not defined" refuses -allow-same-user check
what="a missing config" want="no such file" refuses check
what="check-pack" want="no such file" refuses check-pack examples/pack

sudo mkdir -p "$dir"
sudo cp -R examples/pack "$dir/pack"
sudo install -m 644 "$tmp/config.toml" "$dir/config.toml"
"$bin" check >"$tmp/status.json"
grep -q '"item_fields"' "$tmp/status.json" || { cat "$tmp/status.json" >&2; exit 1; }
echo "ok: root's config accepted"

sudo chmod 666 "$dir/config.toml"
what="a config anyone can write" want="only root may write" refuses check
sudo chmod 644 "$dir/config.toml"

sudo chown nobody "$dir/pack/notes.md"
what="a pack with someone else's file" want="must be owned by root" refuses check
sudo chown 0 "$dir/pack/notes.md"

sudo chown nobody "$dir"
what="a config in someone else's folder" want="must be owned by root" refuses check
