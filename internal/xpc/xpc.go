// Package xpc hands out connections to clients that ask for one over XPC.
//
// A client sends the agent's Mach service any dictionary and wants a reply.
// macOS attaches the sender's identity to the message. A sender that passes the
// check gets one end of a new socket pair under "fd", and the server keeps
// the other. Anyone else gets a reason under "error". Everything after that,
// HTTP included, goes over the socket.
package xpc

import (
	"fmt"
	"net"
	"os"
	"sync"

	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
)

// What a refused client is told.
const (
	forbidden   = "forbidden"
	unavailable = "unavailable"
)

// Check verifies a message's sender, returning an error to refuse it.
type Check func(peercheck.Message) (peercheck.Peer, error)

// backlog bounds the connections handed out but not accepted yet.
const backlog = 128

// Listener is a net.Listener over the connections handed out for a Mach service.
type Listener struct {
	service  string
	check    Check
	onReject func(error)
	conns    chan net.Conn
	done     chan struct{}
	stop     sync.Once
	err      error
	cancel   func()

	// mu keeps connect from adding to conns once done is closed.
	mu sync.RWMutex
}

func newListener(service string, check Check, onReject func(error)) *Listener {
	return &Listener{
		service:  service,
		check:    check,
		onReject: onReject,
		conns:    make(chan net.Conn, backlog),
		done:     make(chan struct{}),
		cancel:   func() {},
	}
}

// Accept returns the next connection. Its peer has been checked.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, l.err
	}
}

// Close stops handing out connections. The ones already accepted stay open.
func (l *Listener) Close() error {
	l.fail(net.ErrClosed)
	return nil
}

func (l *Listener) fail(err error) {
	l.stop.Do(func() {
		l.err = err
		l.mu.Lock()
		defer l.mu.Unlock()
		close(l.done)
		l.cancel()
		for len(l.conns) > 0 {
			(<-l.conns).Close()
		}
	})
}

// Addr returns the service name.
func (l *Listener) Addr() net.Addr { return addr(l.service) }

type addr string

func (addr) Network() string  { return "xpc" }
func (a addr) String() string { return string(a) }

// connect checks m's sender. It returns the client's end of a new connection,
// or what to tell the client instead.
func (l *Listener) connect(m peercheck.Message) (client *os.File, refusal string) {
	peer, err := l.check(m)
	if err != nil {
		if l.onReject != nil {
			l.onReject(err)
		}
		return nil, forbidden
	}
	client, err = l.handOut(peer)
	if err != nil {
		if l.onReject != nil {
			l.onReject(fmt.Errorf("%s: %w", peer, err))
		}
		return nil, unavailable
	}
	return client, ""
}

func (l *Listener) handOut(peer peercheck.Peer) (*os.File, error) {
	server, client, err := socketPair()
	if err != nil {
		return nil, err
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	select {
	case <-l.done:
		err = net.ErrClosed
	default:
		select {
		case l.conns <- peercheck.NewConn(server, peer):
			return client, nil
		default:
			err = fmt.Errorf("%d connections are waiting", backlog)
		}
	}
	server.Close()
	client.Close()
	return nil, err
}
