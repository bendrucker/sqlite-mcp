//go:build darwin && cgo

package xpc

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bendrucker/sqlite-mcp/internal/launchd"
	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
)

const (
	serveArg = "serve-xpc-for-launchd"
	serverID = "com.bendrucker.sqlite-mcp.test.server"
	clientID = "com.bendrucker.sqlite-mcp.test.client"
)

// TestMain makes a copy of this test binary the job launchd runs: only launchd
// can register a Mach service.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == serveArg {
		fmt.Fprintln(os.Stderr, serveJob(os.Args[2]))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func serveJob(service string) error {
	var rules []peercheck.Rule[peercheck.Message]
	for _, name := range []string{"first", "second"} {
		req, err := peercheck.CodeRequirement(fmt.Sprintf("identifier %q", clientID+"."+name))
		if err != nil {
			return err
		}
		rules = append(rules, peercheck.Rule[peercheck.Message]{Name: name, Check: req.CheckMessage})
	}
	l, err := Listen(service, peercheck.FirstMatch(rules...), func(err error) { fmt.Fprintln(os.Stderr, "rejected:", err) })
	if err != nil {
		return err
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer c.Close()
			bufio.NewReader(c).ReadString('\n')
			p := c.(*peercheck.Conn).Peer
			fmt.Fprintf(c, "OK %s %s\n", p.Caller, p.Identity)
		}()
	}
}

func sign(t *testing.T, bin, identifier string) {
	t.Helper()
	if out, err := exec.Command("codesign", "--force", "--sign", "-", "--identifier", identifier, bin).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v\n%s", err, out)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestListenWithLaunchd(t *testing.T) {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if err := exec.Command("launchctl", "print", domain).Run(); err != nil {
		t.Skipf("no launchd login session: %v", err)
	}
	dir := t.TempDir()
	client := filepath.Join(dir, "xpcclient")
	if out, err := exec.Command("go", "build", "-o", client, "./testdata/xpcclient").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	run := func(identifier, service, requirement string) string {
		t.Helper()
		bin := filepath.Join(dir, identifier)
		if _, err := os.Stat(bin); err != nil {
			copyFile(t, client, bin)
			sign(t, bin, identifier)
		}
		out, err := exec.Command(bin, service, requirement).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", identifier, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(dir, "server")
	copyFile(t, exe, server)
	sign(t, server, serverID)
	service := "com.bendrucker.sqlite-mcp.test.xpc." + strconv.Itoa(os.Getpid())
	agent := launchd.Agent{
		Label:       service,
		Program:     server,
		Args:        []string{serveArg, service},
		MachService: service,
		Log:         filepath.Join(dir, "server.log"),
	}
	t.Cleanup(func() {
		exec.Command("launchctl", "bootout", domain+"/"+service).Run()
		if t.Failed() {
			log, _ := os.ReadFile(agent.Log)
			t.Logf("server log:\n%s", log)
		}
	})
	if _, err := agent.Install(filepath.Join(dir, "x.plist"), func() error { return nil }); err != nil {
		t.Fatal(err)
	}

	trusted := fmt.Sprintf("identifier %q", serverID)
	for _, tt := range []struct{ name, identifier, service, requirement, want string }{
		// The first client also starts the server.
		{"first caller", clientID + ".first", service, trusted, "OK first " + clientID + ".first"},
		{"second caller", clientID + ".second", service, trusted, "OK second " + clientID + ".second"},
		{"not a caller", "com.example.other", service, trusted, "ERR sqlite-mcp: this process is not an allowed caller"},
		{"server signed by someone else", clientID + ".first", service, `identifier "com.example.server"`, "ERR sqlite-mcp: the server isn't signed as required"},
		{"no such service", clientID + ".first", service + ".missing", trusted, "ERR sqlite-mcp is not running: launchd has no such service"},
		{"bad requirement", clientID + ".first", service, "identifier (", `ERR code requirement "identifier (" doesn't parse`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := run(tt.identifier, tt.service, tt.requirement); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Only launchd can register a Mach service, and it hasn't for this process.
func TestListenWithoutLaunchd(t *testing.T) {
	l, err := Listen("com.bendrucker.sqlite-mcp.test.unregistered", func(peercheck.Message) (peercheck.Peer, error) {
		return peercheck.Peer{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan error, 1)
	go func() { _, err := l.Accept(); failed <- err }()
	select {
	case err := <-failed:
		if err == nil || !strings.Contains(err.Error(), "no Mach service") {
			t.Errorf("got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("Accept is still waiting")
	}
}
