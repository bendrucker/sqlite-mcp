package launchd

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestPlist(t *testing.T) {
	got := Agent{
		Label:   "com.bendrucker.sqlite-mcp",
		Program: "/Users/me/.local/libexec/SQLite MCP.app/Contents/MacOS/sqlite-mcp",
		Args:    []string{"-config", "/Users/me/.config/sqlite-mcp/config.toml", "serve"},
		Socket:  "/Users/me/.local/state/sqlite-mcp/sqlite-mcp.sock",
		Log:     "/Users/me/Library/Logs/sqlite-mcp.log",

		MachService: "com.bendrucker.sqlite-mcp",
	}.Plist()
	golden := filepath.Join("testdata", "agent.plist")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("plist differs from %s (run with -update):\n%s", golden, got)
	}
}

func TestPlistWithoutSocket(t *testing.T) {
	got := Agent{Label: "x", Program: "/x", MachService: "x", Log: "/l"}.Plist()
	if bytes.Contains(got, []byte("Sockets")) {
		t.Errorf("a socket nobody configured:\n%s", got)
	}
}

func TestPlistEscapes(t *testing.T) {
	got := Agent{Label: "x", Program: "/a&b/<c>", Socket: "/s", Log: "/l"}.Plist()
	if !bytes.Contains(got, []byte("<string>/a&amp;b/&lt;c&gt;</string>")) {
		t.Errorf("not escaped:\n%s", got)
	}
}

func TestListenerNotActivated(t *testing.T) {
	// The test binary was not started by launchd with a socket.
	if _, err := Listener(); !errors.Is(err, ErrNotActivated) {
		t.Errorf("got %v, want ErrNotActivated", err)
	}
}

func TestPlistLint(t *testing.T) {
	plutil, err := exec.LookPath("plutil")
	if err != nil {
		t.Skip("plutil not found")
	}
	if out, err := exec.Command(plutil, "-lint", filepath.Join("testdata", "agent.plist")).CombinedOutput(); err != nil {
		t.Errorf("plutil: %v\n%s", err, out)
	}
}
