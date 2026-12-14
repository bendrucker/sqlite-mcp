#!/bin/sh
# Stops the launchd agent and removes the installed bundle and its plist.
set -eu

label=com.bendrucker.sqlite-mcp
launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
rm -f "$HOME/Library/LaunchAgents/$label.plist"
rm -rf "$HOME/.local/libexec/SQLite MCP.app"

echo "Removed $label. Its Files & Folders entry stays until you remove it in System Settings."
