//go:build linux || darwin

package peercheck

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func socketPath(t *testing.T) string {
	// Unix socket paths are limited to about 100 bytes, so keep it short.
	dir, err := os.MkdirTemp("", "pc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "run", "s.sock")
}

func TestSameUser(t *testing.T) {
	path := socketPath(t)
	ln, err := Listen(path, SameUser, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	if fi, _ := os.Stat(filepath.Dir(path)); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v", fi.Mode().Perm())
	}

	go func() {
		c, err := net.Dial("unix", path)
		if err == nil {
			c.Write([]byte("hi"))
			c.Close()
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	peer := c.(*Conn).Peer
	if peer.UID != os.Getuid() {
		t.Errorf("peer %+v", peer)
	}
	// The pid is informational. macOS CI runners return none for
	// LOCAL_PEERPID, and phase 2 identifies macOS peers by audit token.
	if runtime.GOOS == "linux" && peer.PID != os.Getpid() {
		t.Errorf("peer %+v, want pid %d", peer, os.Getpid())
	}
}

func TestReject(t *testing.T) {
	path := socketPath(t)
	rejected := make(chan error, 1)
	deny := func(c *net.UnixConn) (Peer, error) { return Peer{}, errors.New("denied") }
	ln, err := Listen(path, deny, func(err error) { rejected <- err })
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go ln.Accept()

	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := <-rejected; err.Error() != "denied" {
		t.Errorf("reject: %v", err)
	}
	if _, err := c.Read(make([]byte, 1)); err != io.EOF && (err == nil || !strings.Contains(err.Error(), "reset")) {
		t.Errorf("read after reject: %v", err)
	}
}

func TestPrepareDirRefusesOpenDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDir(dir); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Errorf("got %v", err)
	}
}

func TestListenRefusesNonSocket(t *testing.T) {
	path := socketPath(t)
	if err := PrepareDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path, SameUser, nil); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("got %v", err)
	}
}

func TestRejectReply(t *testing.T) {
	path := socketPath(t)
	deny := func(c *net.UnixConn) (Peer, error) { return Peer{}, errors.New("denied") }
	ln, err := Listen(path, deny, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ln.RejectReply = []byte("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	go ln.Accept()

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
	res, err := client.Post("http://sqlite-mcp/", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestFirstMatch(t *testing.T) {
	type rule = Rule[*net.UnixConn]
	deny := func(reason string) Check {
		return func(*net.UnixConn) (Peer, error) { return Peer{}, errors.New(reason) }
	}
	accept := func(*net.UnixConn) (Peer, error) { return Peer{UID: 7}, nil }

	p, err := FirstMatch(rule{"a", deny("no")}, rule{"b", accept}, rule{"c", accept})(nil)
	if err != nil || p.Caller != "b" || p.UID != 7 {
		t.Errorf("got %+v, %v; want caller b", p, err)
	}
	if !strings.HasPrefix(p.String(), "caller=b ") {
		t.Errorf("String() = %q", p.String())
	}

	_, err = FirstMatch(rule{"a", deny("wrong uid")}, rule{"b", deny("wrong code")})(nil)
	if err == nil || !strings.Contains(err.Error(), "a: wrong uid") || !strings.Contains(err.Error(), "b: wrong code") {
		t.Errorf("got %v, want both reasons", err)
	}
	if _, err := FirstMatch[*net.UnixConn]()(nil); err == nil {
		t.Error("no rules: want a rejection")
	}
}

func TestAdopt(t *testing.T) {
	path := socketPath(t)
	if err := PrepareDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	ul, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ul.Close()

	if _, err := Adopt(path+".other", ul, SameUser, nil); err == nil || !strings.Contains(err.Error(), "listens at") {
		t.Errorf("wrong path: %v", err)
	}
	os.Chmod(path, 0o666)
	if _, err := Adopt(path, ul, SameUser, nil); err == nil || !strings.Contains(err.Error(), "want a socket with 0600") {
		t.Errorf("open socket: %v", err)
	}
	os.Chmod(path, 0o600)
	ln, err := Adopt(path, ul, SameUser, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestLaunchdBindPath(t *testing.T) {
	for addr, want := range map[string]bool{
		"/var/run/com.apple.launchd.hXmIUs4x1I/Listener":         true,
		"/private/var/run/com.apple.launchd.hXmIUs4x1I/Listener": true,
		"/var/run/other/Listener":                                false,
		"/tmp/com.apple.launchd.hXmIUs4x1I/Listener":             false,
		"/var/run/com.apple.launchd.hXmIUs4x1I/sub/Listener":     false,
		"/Users/ben/.local/state/sqlite-mcp/sqlite-mcp.sock":     false,
	} {
		if got := launchdBindPath(addr); got != want {
			t.Errorf("launchdBindPath(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestRecheck(t *testing.T) {
	accepted := Peer{UID: 1, PID: 2, Identity: "client", Caller: "a"}
	for _, tt := range []struct {
		name string
		peer Peer
		err  error
		want string
	}{
		{name: "same peer", peer: accepted},
		{name: "no longer passes", err: errors.New("denied"), want: "denied"},
		{name: "another process", peer: Peer{UID: 1, PID: 3, Identity: "client", Caller: "a"}, want: "peer changed"},
		{name: "another caller", peer: Peer{UID: 1, PID: 2, Identity: "client", Caller: "b"}, want: "peer changed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &Conn{Peer: accepted, check: func(*net.UnixConn) (Peer, error) { return tt.peer, tt.err }}
			p, err := FromContext(ConnContext(t.Context(), c))
			if tt.want == "" {
				if err != nil || p != accepted {
					t.Errorf("got %v, %v", p, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
	if _, err := FromContext(t.Context()); err == nil {
		t.Error("a request with no checked connection passed")
	}
}
