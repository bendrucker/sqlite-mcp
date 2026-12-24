#!/bin/sh
# Builds the bundle from source, copies it to ~/.local/libexec and runs it as a
# socket-activated launchd agent, in place of whichever build ran before.
set -eu

label=com.bendrucker.sqlite-mcp
config=${CONFIG:-$HOME/.config/sqlite-mcp/config.toml}
dest="$HOME/.local/libexec/SQLite MCP.app"
plist=$HOME/Library/LaunchAgents/$label.plist

if [ ! -f "$config" ]; then
  echo "install.sh: no config at $config; copy examples/config.toml there first" >&2
  exit 1
fi

goreleaser build --snapshot --clean --single-target
app=$(echo dist/sqlite-mcp_darwin_*/"SQLite MCP.app")

# macOS turns the Files & Folders grant off when a build it doesn't recognize
# runs under the same bundle ID, and only a person can turn it back on.
current=$(plutil -extract ProgramArguments.0 raw "$plist" 2>/dev/null || true)
if [ -e "$current" ] && [ "${NEW_IDENTITY:-}" != 1 ]; then
  requirement=$(codesign -d -r- "$current" 2>/dev/null | sed -n 's/^designated => //p')
  if ! codesign --verify -R="$requirement" "$app"; then
    cat >&2 <<MSG
install.sh: this build isn't signed like the one that runs now:
  $current
  $requirement
Installing it turns off its access to other apps' data until you turn that back
on in System Settings. Set SIGN_IDENTITY to the certificate that signed the
running build, or NEW_IDENTITY=1 to go ahead.
MSG
    exit 1
  fi
fi

launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
mkdir -p "$(dirname "$dest")"
rm -rf "$dest"
ditto "$app" "$dest"
"$dest/Contents/MacOS/sqlite-mcp" -config "$config" install-agent
