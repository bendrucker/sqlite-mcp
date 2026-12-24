//go:build darwin && cgo

package peercheck

import (
	"bufio"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testIdentifier = "com.bendrucker.sqlite-mcp.test.client"

// signedClient builds testdata/peerclient and signs it ad hoc with identifier.
func signedClient(t *testing.T, identifier string) string {
	t.Helper()
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	bin := filepath.Join(t.TempDir(), "peerclient")
	if out, err := exec.Command(gocmd, "build", "-o", bin, "./testdata/peerclient").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := exec.Command("codesign", "--force", "--sign", "-", "--identifier", identifier, bin).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v\n%s", err, out)
	}
	return bin
}

// serve accepts checked connections and answers each line with the peer's identity.
func serve(t *testing.T, check Check) (path string, rejected chan error) {
	return serveReply(t, check, func(p Peer) string { return p.Identity })
}

// serveReply accepts checked connections and answers each line with reply.
func serveReply(t *testing.T, check Check, reply func(Peer) string) (path string, rejected chan error) {
	t.Helper()
	path = socketPath(t)
	rejected = make(chan error, 8)
	ln, err := Listen(path, check, func(err error) { rejected <- err })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				bufio.NewReader(c).ReadString('\n')
				fmt.Fprintf(c, "OK %s\n", reply(c.(*Conn).Peer))
			}()
		}
	}()
	return path, rejected
}

func run(t *testing.T, bin, path string) string {
	t.Helper()
	out, err := exec.Command(bin, path).Output()
	if err != nil {
		t.Fatalf("%s: %v", bin, err)
	}
	return strings.TrimSpace(string(out))
}

func TestCodeRequirement(t *testing.T) {
	check, err := CodeRequirement(fmt.Sprintf("identifier %q", testIdentifier))
	if err != nil {
		t.Fatal(err)
	}
	path, rejected := serve(t, check.CheckConn)

	t.Run("matching identifier", func(t *testing.T) {
		if got, want := run(t, signedClient(t, testIdentifier), path), "OK "+testIdentifier; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("other identifier", func(t *testing.T) {
		if got := run(t, signedClient(t, "com.example.other"), path); !strings.HasPrefix(got, "ERR") {
			t.Errorf("got %q, want a rejection", got)
		}
		if err := <-rejected; !strings.Contains(err.Error(), "does not satisfy") {
			t.Errorf("reject: %v", err)
		}
	})

	t.Run("test process", func(t *testing.T) {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintln(c, "hello")
		if line, err := bufio.NewReader(c).ReadString('\n'); err == nil {
			t.Errorf("got %q, want a rejection", line)
		}
		if err := <-rejected; !strings.Contains(err.Error(), "does not satisfy") {
			t.Errorf("reject: %v", err)
		}
	})
}

func TestFirstMatchCallers(t *testing.T) {
	// Two callers distinguished only by signing identifier, as Tailgate and a
	// second compiled MCP server would be.
	var rules []Rule[*net.UnixConn]
	for _, name := range []string{"first", "second"} {
		check, err := CodeRequirement(fmt.Sprintf("identifier %q", testIdentifier+"."+name))
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, Rule[*net.UnixConn]{Name: name, Check: check.CheckConn})
	}
	path, rejected := serveReply(t, FirstMatch(rules...), func(p Peer) string { return p.Caller })

	for _, name := range []string{"first", "second"} {
		if got, want := run(t, signedClient(t, testIdentifier+"."+name), path), "OK "+name; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := run(t, signedClient(t, "com.example.other"), path); !strings.HasPrefix(got, "ERR") {
		t.Errorf("got %q, want a rejection", got)
	}
	if err := <-rejected; !strings.Contains(err.Error(), "first:") || !strings.Contains(err.Error(), "second:") {
		t.Errorf("reject: %v", err)
	}
}

func TestCodeRequirementAnchor(t *testing.T) {
	// An ad hoc signature has no certificate, so it cannot satisfy a
	// requirement on one even when the identifier matches.
	check, err := CodeRequirement(fmt.Sprintf("identifier %q and anchor apple generic", testIdentifier))
	if err != nil {
		t.Fatal(err)
	}
	path, rejected := serve(t, check.CheckConn)
	if got := run(t, signedClient(t, testIdentifier), path); !strings.HasPrefix(got, "ERR") {
		t.Errorf("got %q, want a rejection", got)
	}
	if err := <-rejected; !strings.Contains(err.Error(), "does not satisfy") {
		t.Errorf("reject: %v", err)
	}
}

func TestCodeRequirementInvalid(t *testing.T) {
	if _, err := CodeRequirement("identifier ("); err == nil {
		t.Error("want an error for an unparseable requirement")
	}
}
