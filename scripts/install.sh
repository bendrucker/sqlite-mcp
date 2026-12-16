#!/bin/sh
# Installs the signed bundle to ~/.local/libexec and runs it as a
# socket-activated launchd agent.
set -eu

# internal/sandbox does not compile without this tag; see the Makefile.
export GOFLAGS=-tags=sqlite_omit_load_extension

label=com.bendrucker.sqlite-mcp
config=${CONFIG:-$HOME/.config/sqlite-mcp/config.toml}
dest="$HOME/.local/libexec/SQLite MCP.app"
plist=$HOME/Library/LaunchAgents/$label.plist
log=$HOME/Library/Logs/sqlite-mcp.log

if [ ! -f "$config" ]; then
  echo "install.sh: no config at $config; copy examples/config.toml there first" >&2
  exit 1
fi

sh scripts/bundle.sh

launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
mkdir -p "$(dirname "$dest")" "$(dirname "$plist")" "$(dirname "$log")"
rm -rf "$dest"
ditto "bin/SQLite MCP.app" "$dest"

# The binary writes the plist, so its socket matches the config. launchd owns
# the socket from here on and starts the server on the first connection.
"$dest/Contents/MacOS/sqlite-mcp" -config "$config" launchd-plist >"$plist"
plutil -lint "$plist" >/dev/null
launchctl bootstrap "gui/$(id -u)" "$plist"

cat <<MSG
Installed $dest as $label. launchd starts it on the first connection to its
socket. Logs: $log

The first run is denied access to app containers and posts a "Data Access
Blocked" notification. Turn on the sqlite-mcp toggles under System Settings >
Privacy & Security > Files & Folders, then restart it:

  launchctl kickstart -k gui/$(id -u)/$label
MSG
