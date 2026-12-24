package launchd

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeLaunchctl puts a launchctl on PATH that records its calls and keeps
// whether the job is loaded in a file.
func fakeLaunchctl(t *testing.T) (calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
state='` + dir + `/loaded'
case $1 in
  print) [ -e "$state" ]; exit ;;
  bootstrap) touch "$state" ;;
  bootout) rm "$state" ;;
esac
echo "$@" >>'` + log + `'
`
	if err := os.WriteFile(filepath.Join(dir, "launchctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		b, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
}

func TestInstall(t *testing.T) {
	calls := fakeLaunchctl(t)
	home := t.TempDir()
	path := filepath.Join(home, "LaunchAgents", "x.plist")
	domain := "gui/" + strconv.Itoa(os.Getuid())
	agent := Agent{Label: "x", Program: "/0.1.0/x", Socket: "/s", Log: filepath.Join(home, "Logs", "x.log")}
	prepared := 0
	install := func(a Agent) bool {
		t.Helper()
		changed, err := a.Install(path, func() error { prepared++; return nil })
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	expect := func(want ...string) {
		t.Helper()
		if got := calls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("launchctl calls:\n got %q\nwant %q", got, want)
		}
	}

	if !install(agent) {
		t.Error("first install reports no change")
	}
	expect("bootstrap " + domain + " " + path)

	if install(agent) {
		t.Error("the same agent, loaded, reports a change")
	}
	expect()
	if prepared != 1 {
		t.Errorf("prepare ran %d times; it removes the socket, so an unchanged agent must not run it", prepared)
	}

	agent.Program = "/0.2.0/x"
	if !install(agent) {
		t.Error("a new program reports no change")
	}
	expect("bootout "+domain+"/x", "bootstrap "+domain+" "+path)
	if got, _ := os.ReadFile(path); string(got) != string(agent.Plist()) {
		t.Errorf("plist on disk:\n%s", got)
	}
}

func TestInstallLoadsAnUnloadedAgent(t *testing.T) {
	calls := fakeLaunchctl(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "x.plist")
	agent := Agent{Label: "x", Program: "/x", Socket: "/s", Log: filepath.Join(dir, "x.log")}
	if err := os.WriteFile(path, agent.Plist(), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, err := agent.Install(path, func() error { return nil }); err != nil || !changed {
		t.Errorf("changed %v, err %v", changed, err)
	}
	if got := calls(); len(got) != 1 || !strings.HasPrefix(got[0], "bootstrap ") {
		t.Errorf("launchctl calls: %q", got)
	}
}

func TestInstallStopsWhenPrepareFails(t *testing.T) {
	calls := fakeLaunchctl(t)
	path := filepath.Join(t.TempDir(), "x.plist")
	refused := errors.New("refused")
	if _, err := (Agent{Label: "x"}).Install(path, func() error { return refused }); !errors.Is(err, refused) {
		t.Errorf("got %v, want %v", err, refused)
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("launchctl calls: %q", got)
	}
}

// serveArg makes this test binary the job launchd runs. launchd moves the
// socket to its path only once the job takes it, so the job has to be real.
const serveArg = "serve-for-launchd"

func TestMain(m *testing.M) {
	if slices.Contains(os.Args, serveArg) {
		ln, err := Listener()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				os.Exit(1)
			}
			c.Close()
		}
	}
	os.Exit(m.Run())
}

// TestInstallWithLaunchd loads a job under a label of its own, since a fake
// can't show how launchd treats a replaced job or a socket already in place.
func TestInstallWithLaunchd(t *testing.T) {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if err := exec.Command("launchctl", "print", domain).Run(); err != nil {
		t.Skipf("no launchd login session: %v", err)
	}
	// A socket path is limited to 104 bytes, which t.TempDir can exceed.
	dir, err := os.MkdirTemp("/tmp", "la")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	agent := Agent{
		Label:   "com.bendrucker.sqlite-mcp.test." + strconv.Itoa(os.Getpid()),
		Program: exe,
		Socket:  filepath.Join(dir, "s.sock"),
		Log:     filepath.Join(dir, "x.log"),
	}
	path := filepath.Join(dir, "x.plist")
	target := domain + "/" + agent.Label
	t.Cleanup(func() { exec.Command("launchctl", "bootout", target).Run() })
	prepare := func() error {
		if err := os.Remove(agent.Socket); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	for _, step := range []struct {
		name    string
		args    []string
		changed bool
	}{
		{"first install", []string{serveArg, "first"}, true},
		{"unchanged", []string{serveArg, "first"}, false},
		{"replaced while running", []string{serveArg, "second"}, true},
	} {
		agent.Args = step.args
		changed, err := agent.Install(path, prepare)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if changed != step.changed {
			t.Errorf("%s: changed %v, want %v", step.name, changed, step.changed)
		}
		c, err := net.Dial("unix", agent.Socket)
		for deadline := time.Now().Add(5 * time.Second); err != nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			c, err = net.Dial("unix", agent.Socket)
		}
		if err != nil {
			t.Fatalf("%s: launchd isn't listening: %v", step.name, err)
		}
		c.Close()
		if out, err := exec.Command("launchctl", "print", target).Output(); err != nil || !strings.Contains(string(out), "\t"+step.args[1]+"\n") {
			t.Errorf("%s: loaded job lacks argument %s: %v\n%s", step.name, step.args[1], err, out)
		}
	}
}
