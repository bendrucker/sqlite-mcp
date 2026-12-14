#!/bin/sh
# Builds bin/SQLite MCP.app and signs it.
#
# macOS grants access to app containers per app bundle, and keys the grant to
# the bundle's signature. Every build must be signed with the same certificate:
# a build signed ad hoc under the same bundle ID silently turns the grant off,
# for the certificate-signed build too. SIGN_IDENTITY names the certificate.
set -eu

# internal/sandbox does not compile without this tag; see the Makefile.
export GOFLAGS=-tags=sqlite_omit_load_extension

identity=${SIGN_IDENTITY:-sqlite-mcp dev}
if [ "$identity" = - ] && [ "${ALLOW_ADHOC:-}" != 1 ]; then
  echo "bundle.sh: refusing to sign ad hoc; it turns off the Files & Folders grant for every build of this bundle ID. Set ALLOW_ADHOC=1 only where no grant exists, such as CI." >&2
  exit 1
fi

app="bin/SQLite MCP.app"
rm -rf "$app"
mkdir -p "$app/Contents/MacOS"
go build -o "$app/Contents/MacOS/sqlite-mcp" ./cmd/sqlite-mcp
cp packaging/Info.plist "$app/Contents/Info.plist"
plutil -lint "$app/Contents/Info.plist" >/dev/null

# The hardened runtime stops other processes from injecting code into the
# signed binary to borrow its grant.
codesign --force --options runtime --identifier com.bendrucker.sqlite-mcp --sign "$identity" "$app"
codesign --verify --strict "$app"
codesign -d -r- "$app" 2>&1 | grep designated
