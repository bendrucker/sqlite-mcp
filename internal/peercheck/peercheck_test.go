//go:build linux || darwin

package peercheck

import (
	"errors"
	"io"
	"net"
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
