//go:build darwin && cgo && !locked

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	sqlitemcp "github.com/bendrucker/sqlite-mcp/examples/clients/go"
	"github.com/bendrucker/sqlite-mcp/internal/testdb"
)

// TestAgent installs the real server as a launchd agent under a label of its
// own and calls it over XPC and, when the config has one, the socket.
func TestAgent(t *testing.T) {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if err := exec.Command("launchctl", "print", domain).Run(); err != nil {
		t.Skipf("no launchd login session: %v", err)
	}
	// A socket path is limited to 104 bytes, which t.TempDir can exceed.
	home, err := os.MkdirTemp("/tmp", "sm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	label := "com.bendrucker.sqlite-mcp.test.agent." + strconv.Itoa(os.Getpid())
	t.Cleanup(func() { exec.Command("launchctl", "bootout", domain+"/"+label).Run() })

	bin := filepath.Join(home, "sqlite-mcp")
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	if out, err := exec.Command("go", "build", "-ldflags", "-X main.label="+label, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	run("codesign", "--force", "--sign", "-", "--identifier", label, bin)
	db := testdb.Create(t)
	socket := filepath.Join(home, "run", "s.sock")

	call := func(connect func(context.Context) (*sqlitemcp.Client, error)) error {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		c, err := connect(ctx)
		if err != nil {
			return err
		}
		defer c.Close()
		dbs, err := c.ListDatabases(ctx)
		if err == nil && (len(dbs) != 1 || dbs[0].Error != "") {
			err = fmt.Errorf("databases: %+v", dbs)
		}
		return err
	}
	overXPC := func(ctx context.Context) (*sqlitemcp.Client, error) {
		return sqlitemcp.ConnectXPC(ctx, label, fmt.Sprintf("identifier %q", label))
	}
	overSocket := func(ctx context.Context) (*sqlitemcp.Client, error) { return sqlitemcp.Connect(ctx, socket) }

	for _, tt := range []struct{ name, config string }{
		{"with a socket", fmt.Sprintf("socket = %q\n", socket)},
		{"without a socket", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(func() {
				if t.Failed() {
					log, _ := os.ReadFile(filepath.Join(home, "Library", "Logs", "sqlite-mcp.log"))
					t.Logf("server log:\n%s", log)
				}
			})
			cfg := filepath.Join(home, "config.toml")
			body := tt.config + fmt.Sprintf("[[databases]]\nname = \"app\"\npath = %q\n", db)
			if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			exec.Command("launchctl", "bootout", domain+"/"+label).Run()
			run(bin, "-config", cfg, "-allow-same-user", "install-agent")

			if err := call(overXPC); err != nil {
				t.Errorf("XPC: %v", err)
			}
			err := call(overSocket)
			if tt.config != "" && err != nil {
				t.Errorf("socket: %v", err)
			}
			if tt.config == "" && !errors.Is(err, sqlitemcp.ErrNotRunning) {
				t.Errorf("socket: got %v, want ErrNotRunning", err)
			}
		})
	}
}
