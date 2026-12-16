package sqlitemcp

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// socketDir returns a directory short enough for a socket path, which macOS
// caps at 104 bytes; t.TempDir is longer there.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "smc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestConnectErrors(t *testing.T) {
	t.Run("not running", func(t *testing.T) {
		if _, err := Connect(t.Context(), filepath.Join(socketDir(t), "missing.sock")); !errors.Is(err, ErrNotRunning) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("forbidden", func(t *testing.T) {
		path := filepath.Join(socketDir(t), "s.sock")
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "this peer is not allowed", http.StatusForbidden)
		})}
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
		if _, err := Connect(t.Context(), path); !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("got %v", err)
		}
	})
}

func TestScan(t *testing.T) {
	type item struct {
		ID    int64   `json:"id"`
		Name  string  `json:"name"`
		Price float64 `json:"price"`
	}
	res := &Result{
		Columns: []string{"id", "name", "price", "extra"},
		Rows:    [][]any{{json.Number("9007199254740993"), "chain", json.Number("12.5"), nil}},
	}
	items, err := Scan[item](res)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0] != (item{9007199254740993, "chain", 12.5}) {
		t.Errorf("got %+v", items)
	}
	if _, err := Scan[item](&Result{Columns: []string{"id"}, Rows: [][]any{{"x"}}}); err == nil {
		t.Error("wrong type: want an error")
	}
}
