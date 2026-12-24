// Package peercheck serves only allowed peers, over a Unix socket or XPC.
//
// A socket's file permissions decide who can connect, which on a single-user
// machine means every process the user runs. The server holds privacy grants
// that those processes may not have, so each connection's peer is checked on
// accept, and a rejected connection's input is never parsed. ConnContext and
// FromContext check it again for each HTTP request. Package xpc checks a peer
// when it asks for a connection, and hands the connection to that peer.
package peercheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"
)

// Peer is a verified connection peer.
type Peer struct {
	UID int `json:"uid"`
	PID int `json:"pid,omitempty"`
	// Identity names what was verified, such as a code-signing identity.
	Identity string `json:"identity,omitempty"`
	// Caller is the name of the rule the peer matched.
	Caller string `json:"caller,omitempty"`
}

func (p Peer) String() string {
	s := fmt.Sprintf("uid=%d", p.UID)
	if p.Caller != "" {
		s = "caller=" + p.Caller + " " + s
	}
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

// Message is an XPC message and the process that sent it.
type Message struct {
	// Object is the xpc_object_t. It is valid only during the check.
	Object   unsafe.Pointer
	UID, PID int
}

// Rule names the peers that pass a check. T is what the check looks at: a
// *net.UnixConn or a Message.
type Rule[T any] struct {
	Name  string
	Check func(T) (Peer, error)
}

// FirstMatch returns a check that tries rules in order and names the peer
// after the first that accepts it. A peer no rule accepts is rejected with
// every rule's reason.
func FirstMatch[T any](rules ...Rule[T]) func(T) (Peer, error) {
	return func(from T) (Peer, error) {
		errs := make([]error, 0, len(rules))
		for _, r := range rules {
			p, err := r.Check(from)
			if err == nil {
				p.Caller = r.Name
				return p, nil
			}
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
		}
		if len(errs) == 0 {
			return Peer{}, errors.New("no callers are configured")
		}
		return Peer{}, errors.Join(errs...)
	}
}

// Listener wraps a Unix socket listener and returns only checked connections.
type Listener struct {
	*net.UnixListener
	check    Check
	onReject func(error)

	// RejectReply, if set, is written to a rejected connection before it is
	// closed, such as a fixed HTTP 403. Nothing is read from the connection
	// first. Set it before the first Accept.
	RejectReply []byte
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

// Adopt checks connections on a socket someone else opened, such as launchd.
// The socket must be listening at path, in a directory PrepareDir accepts,
// and closed to other users.
//
// launchd binds an activated socket in a private directory under /var/run and
// then moves it to its SockPathName, so the listener reports that first path
// as its address. Adopt accepts that address too and checks the file at path.
func Adopt(path string, ln *net.UnixListener, check Check, onReject func(error)) (*Listener, error) {
	if got := ln.Addr().String(); got != path && !launchdBindPath(got) {
		return nil, fmt.Errorf("adopted socket listens at %q, not %q", got, path)
	}
	if err := PrepareDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s has mode %v; want a socket with 0600", path, fi.Mode())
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
			l.reject(c)
			if l.onReject != nil {
				l.onReject(err)
			}
			continue
		}
		return &Conn{UnixConn: c, Peer: peer, check: l.check}, nil
	}
}

// rejecting bounds the rejected connections held open at once.
var rejecting = make(chan struct{}, 16)

func (l *Listener) reject(c *net.UnixConn) {
	if len(l.RejectReply) == 0 {
		c.Close()
		return
	}
	select {
	case rejecting <- struct{}{}:
	default:
		c.Close()
		return
	}
	go func() {
		defer func() { <-rejecting }()
		defer c.Close()
		c.SetDeadline(time.Now().Add(time.Second))
		// Reply once the peer has started its request, since HTTP clients
		// drop a response that arrives before they send one. Closing with
		// the request unread would reset the connection and lose the reply,
		// so input is discarded until the peer closes. It is never parsed.
		if _, err := c.Read(make([]byte, 1)); err != nil {
			return
		}
		c.Write(l.RejectReply)
		c.CloseWrite()
		io.Copy(io.Discard, io.LimitReader(c, 1<<20))
	}()
}

// Conn is an accepted connection with its verified peer.
type Conn struct {
	*net.UnixConn
	Peer Peer
	// check is nil for a connection made for its peer after the check.
	check Check
}

// NewConn returns a connection that was made for peer, which has been checked.
func NewConn(c *net.UnixConn, peer Peer) *Conn {
	return &Conn{UnixConn: c, Peer: peer}
}

// Recheck checks the peer again and returns an error if it is no longer the
// one that was accepted.
func (c *Conn) Recheck() (Peer, error) {
	if c.check == nil {
		return c.Peer, nil
	}
	p, err := c.check(c.UnixConn)
	if err != nil {
		return Peer{}, err
	}
	if p != c.Peer {
		return Peer{}, fmt.Errorf("peer changed from %s to %s", c.Peer, p)
	}
	return p, nil
}

type connKey struct{}

// ConnContext is an http.Server.ConnContext that records the connection.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	if pc, ok := c.(*Conn); ok {
		return context.WithValue(ctx, connKey{}, pc)
	}
	return ctx
}

// FromContext rechecks and returns the peer of the connection recorded by
// ConnContext.
func FromContext(ctx context.Context) (Peer, error) {
	c, ok := ctx.Value(connKey{}).(*Conn)
	if !ok {
		return Peer{}, errors.New("no checked connection")
	}
	return c.Recheck()
}

// SameUser accepts peers running as the server's own user. On macOS this is
// not enough on its own; see the README.
func SameUser(c *net.UnixConn) (Peer, error) {
	p, err := credentials(c)
	if err != nil {
		return Peer{}, err
	}
	return p, sameUser(p)
}

// SameUserMessage is SameUser for XPC messages.
func SameUserMessage(m Message) (Peer, error) {
	p := Peer{UID: m.UID, PID: m.PID}
	return p, sameUser(p)
}

func sameUser(p Peer) error {
	if p.UID != os.Getuid() {
		return fmt.Errorf("peer %s is not uid %d", p, os.Getuid())
	}
	return nil
}

var errUnsupported = errors.New("peer credentials are not supported on this platform")

// launchdBindPath reports whether addr is where launchd first binds a socket
// it activates: /var/run/com.apple.launchd.XXXXXXXXXX/<socket key>.
func launchdBindPath(addr string) bool {
	dir := filepath.Dir(addr)
	parent := filepath.Dir(dir)
	return (parent == "/var/run" || parent == "/private/var/run") &&
		strings.HasPrefix(filepath.Base(dir), "com.apple.launchd.")
}
