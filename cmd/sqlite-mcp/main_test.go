package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

func TestPrepareSocket(t *testing.T) {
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

	if err := prepareSocket(socket); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socket); err == nil {
		t.Error("stale socket left in place")
	}

	os.Chmod(filepath.Dir(socket), 0o755)
	if err := prepareSocket(socket); err == nil || !strings.Contains(err.Error(), "want 0700") {
		t.Errorf("directory others can read: %v", err)
	}
}

func TestNewAgent(t *testing.T) {
	a := newAgent("/x/sqlite-mcp", "/Users/me", "/s", "/etc/sqlite-mcp.toml", true)
	if want := []string{"-config", "/etc/sqlite-mcp.toml", "-allow-same-user", "serve"}; !slices.Equal(a.Args, want) {
		t.Errorf("args %q, want %q", a.Args, want)
	}
}
