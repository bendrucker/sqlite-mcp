//go:build unix

package xpc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"

	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
)

func allow(m peercheck.Message) (peercheck.Peer, error) {
	return peercheck.Peer{UID: m.UID, PID: m.PID, Caller: "client"}, nil
}

func TestConnect(t *testing.T) {
	l := newListener("test", allow, nil)
	srv := &http.Server{
		ConnContext: peercheck.ConnContext,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := peercheck.FromContext(r.Context())
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			io.WriteString(w, p.String())
		}),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()

	f, refusal := l.connect(peercheck.Message{UID: 5, PID: 6})
	if f == nil {
		t.Fatal(refusal)
	}
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return c, nil },
	}}
	for range 2 {
		resp, err := client.Get("http://test/")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if got, want := string(body), "caller=client uid=5 pid=6"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	srv.Close()
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Error(err)
	}
}

func TestConnectRefused(t *testing.T) {
	denied := errors.New("denied")
	var rejected error
	l := newListener("test", func(peercheck.Message) (peercheck.Peer, error) {
		return peercheck.Peer{}, denied
	}, func(err error) { rejected = err })
	if f, refusal := l.connect(peercheck.Message{}); f != nil || refusal != forbidden {
		t.Errorf("got %v, %q", f, refusal)
	}
	if rejected != denied {
		t.Errorf("onReject got %v", rejected)
	}
	if len(l.conns) != 0 {
		t.Error("a refused client got a connection")
	}
}

func TestConnectBacklogFull(t *testing.T) {
	l := newListener("test", allow, nil)
	for i := range backlog {
		f, refusal := l.connect(peercheck.Message{})
		if f == nil {
			t.Fatalf("connection %d: %s", i, refusal)
		}
		defer f.Close()
	}
	if f, refusal := l.connect(peercheck.Message{}); f != nil || refusal != unavailable {
		t.Errorf("got %v, %q", f, refusal)
	}
	for range backlog {
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
}

func TestFail(t *testing.T) {
	l := newListener("test", allow, nil)
	waiting, _ := l.connect(peercheck.Message{})
	defer waiting.Close()
	first := errors.New("first")
	l.fail(first)
	l.Close()
	if _, err := l.Accept(); err != first {
		t.Errorf("got %v", err)
	}
	if _, err := waiting.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("a connection nobody accepted: got %v, want EOF", err)
	}
	if f, refusal := l.connect(peercheck.Message{}); f != nil || refusal != unavailable {
		t.Errorf("after Close: got %v, %q", f, refusal)
	}
}
