//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
	"github.com/bendrucker/sqlite-mcp/internal/tools"
)

// A connection stays open across requests, so passing on accept isn't enough.
func TestWithPeerChecksEachRequest(t *testing.T) {
	dir, err := os.MkdirTemp("", "peer") // socket paths have to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "run", "s.sock")

	var denied atomic.Bool
	ln, err := peercheck.Listen(path, func(*net.UnixConn) (peercheck.Peer, error) {
		if denied.Load() {
			return peercheck.Peer{}, errors.New("denied")
		}
		return peercheck.Peer{Caller: "client"}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var served atomic.Int32
	srv := &http.Server{
		ConnContext: peercheck.ConnContext,
		Handler: withPeer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			served.Add(1)
			io.WriteString(w, r.Header.Get(tools.CallerHeader))
		}), slog.New(slog.DiscardHandler)),
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	var dials atomic.Int32
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		dials.Add(1)
		return new(net.Dialer).DialContext(ctx, "unix", path)
	}}}
	get := func() (int, string, bool) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://sqlite/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(tools.CallerHeader, "forged")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body), resp.Close
	}

	if status, body, _ := get(); status != http.StatusOK || body != "client" {
		t.Fatalf("got %d %q", status, body)
	}
	denied.Store(true)
	if status, _, closed := get(); status != http.StatusForbidden || !closed {
		t.Errorf("got %d, closed %v; want a 403 that closes the connection", status, closed)
	}
	if served.Load() != 1 || dials.Load() != 1 {
		t.Errorf("served %d requests over %d connections, want 1 over 1", served.Load(), dials.Load())
	}
}
