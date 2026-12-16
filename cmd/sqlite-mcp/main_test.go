package main

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bendrucker/sqlite-mcp/internal/config"
)

func TestPeerCheck(t *testing.T) {
	sameUser := []config.Caller{{Name: "default", Databases: []string{"*"}}}
	_, err := peerCheck(sameUser, false)
	if runtime.GOOS == "darwin" {
		if err == nil || !strings.Contains(err.Error(), "-allow-same-user") {
			t.Errorf("darwin without a requirement: %v", err)
		}
	} else if err != nil {
		t.Errorf("same-user default: %v", err)
	}
	if _, err := peerCheck(sameUser, true); err != nil {
		t.Errorf("-allow-same-user: %v", err)
	}
	bad := []config.Caller{{Name: "tailgate", Requirement: "identifier (", Databases: []string{"*"}}}
	if _, err := peerCheck(bad, true); err == nil || !strings.Contains(err.Error(), `caller "tailgate"`) {
		t.Errorf("unparseable or unsupported requirement: %v", err)
	}
}

func TestLaunchdPlist(t *testing.T) {
	dir, err := os.MkdirTemp("", "lp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "run", "s.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	// A socket left by the server running on its own.
	stale, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	var b bytes.Buffer
	cfg := &config.Config{Socket: socket}
	if err := launchdPlist(&b, cfg, "/etc/sqlite-mcp.toml", true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>" + socket + "</string>",
		"<string>/etc/sqlite-mcp.toml</string>\n    <string>-allow-same-user</string>\n    <string>serve</string>",
		"<key>Sockets</key>",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("plist lacks %q:\n%s", want, b.String())
		}
	}
	if _, err := os.Lstat(socket); err == nil {
		t.Error("stale socket left in place")
	}

	os.Chmod(filepath.Dir(socket), 0o755)
	if err := launchdPlist(io.Discard, cfg, "/etc/sqlite-mcp.toml", false); err == nil || !strings.Contains(err.Error(), "want 0700") {
		t.Errorf("directory others can read: %v", err)
	}
}
