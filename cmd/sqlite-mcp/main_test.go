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
	_, _, err := peerCheck(sameUser, false)
	if runtime.GOOS == "darwin" {
		if err == nil || !strings.Contains(err.Error(), "no requirement") {
			t.Errorf("darwin without a requirement: %v", err)
		}
	} else if err != nil {
		t.Errorf("same-user default: %v", err)
	}
	if _, _, err := peerCheck(sameUser, true); err != nil {
		t.Errorf("-allow-same-user: %v", err)
	}
	bad := []config.Caller{{Name: "tailgate", Requirement: "identifier (", Databases: []string{"*"}}}
	if _, _, err := peerCheck(bad, true); err == nil || !strings.Contains(err.Error(), `caller "tailgate"`) {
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

func TestAgentArgs(t *testing.T) {
	want := []string{"-config", "/etc/sqlite-mcp.toml", "-allow-same-user", "serve"}
	if locked {
		want = []string{"serve"}
	}
	if got := agentArgs("/etc/sqlite-mcp.toml", true); !slices.Equal(got, want) {
		t.Errorf("args %q, want %q", got, want)
	}
}

// The test's config is in a temporary folder, which root doesn't own.
func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("socket = \"/s\"\n[[databases]]\nname = \"app\"\npath = \"/app.db\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadConfig(path)
	if locked && err == nil {
		t.Error("a locked build read a config that others can change")
	}
	if !locked && err != nil {
		t.Error(err)
	}
}
