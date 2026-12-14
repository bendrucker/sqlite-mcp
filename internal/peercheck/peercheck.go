// Package peercheck accepts Unix socket connections only from allowed peers.
//
// A socket's file permissions decide who can connect, which on a single-user
// machine means every process the user runs. The server holds privacy grants
// that those processes may not have, so each connection's peer is checked on
// accept and rejected connections are closed before any byte is read.
package peercheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// Peer is a verified connection peer.
type Peer struct {
	UID int `json:"uid"`
	PID int `json:"pid,omitempty"`
	// Identity names what was verified, such as a code-signing identity.
	Identity string `json:"identity,omitempty"`
}

func (p Peer) String() string {
	s := fmt.Sprintf("uid=%d", p.UID)
	if p.PID != 0 {
		s += fmt.Sprintf(" pid=%d", p.PID)
	}
	if p.Identity != "" {
		s += " " + p.Identity
	}
	return s
}

// Check verifies a connection's peer, returning an error to reject it.
type Check func(*net.UnixConn) (Peer, error)

// Listener wraps a Unix socket listener and returns only checked connections.
type Listener struct {
	*net.UnixListener
	check    Check
	onReject func(error)
}

// Listen prepares the socket's directory, removes a stale socket and listens.
// onReject, if set, is told about each rejected connection.
func Listen(path string, check Check, onReject func(error)) (*Listener, error) {
	if err := PrepareDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return &Listener{UnixListener: ln, check: check, onReject: onReject}, nil
}

// Accept returns the next connection whose peer passes the check.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		peer, err := l.check(c)
		if err != nil {
			c.Close()
			if l.onReject != nil {
				l.onReject(err)
			}
			continue
		}
		return &Conn{UnixConn: c, Peer: peer}, nil
	}
}

// Conn is an accepted connection with its verified peer.
type Conn struct {
	*net.UnixConn
	Peer Peer
}

type peerKey struct{}

// ConnContext is an http.Server.ConnContext that records the peer.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	if pc, ok := c.(*Conn); ok {
		return context.WithValue(ctx, peerKey{}, pc.Peer)
	}
	return ctx
}

// FromContext returns the peer recorded by ConnContext.
func FromContext(ctx context.Context) (Peer, bool) {
	p, ok := ctx.Value(peerKey{}).(Peer)
	return p, ok
}

// SameUser accepts peers running as the server's own user. On macOS this is
// not enough on its own; see the README.
func SameUser(c *net.UnixConn) (Peer, error) {
	p, err := credentials(c)
	if err != nil {
		return Peer{}, err
	}
	if p.UID != os.Getuid() {
		return Peer{}, fmt.Errorf("peer %s is not uid %d", p, os.Getuid())
	}
	return p, nil
}

var errUnsupported = errors.New("peer credentials are not supported on this platform")
