#!/bin/sh
# Installs the signed bundle to ~/.local/libexec and runs it as a launchd agent.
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

cat >"$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$label</string>
  <key>ProgramArguments</key>
  <array>
    <string>$dest/Contents/MacOS/sqlite-mcp</string>
    <string>-config</string>
    <string>$config</string>
    <string>serve</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>30</integer>
  <key>StandardOutPath</key><string>$log</string>
  <key>StandardErrorPath</key><string>$log</string>
</dict>
</plist>
PLIST
plutil -lint "$plist" >/dev/null
launchctl bootstrap "gui/$(id -u)" "$plist"

cat <<MSG
Installed $dest and started $label. Logs: $log

The first run is denied access to app containers and posts a "Data Access
Blocked" notification. Turn on the sqlite-mcp toggles under System Settings >
Privacy & Security > Files & Folders, then restart it:

  launchctl kickstart -k gui/$(id -u)/$label
MSG
