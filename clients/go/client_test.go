package sqlitemcp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// fake serves handler on a Unix socket and returns a client for it.
func fake(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "smc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return New(path)
}

func TestRequest(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
				Meta      map[string]any `json:"_meta"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if r.Header.Get("Mcp-Protocol-Version") != ProtocolVersion || req.Params.Meta[protocolVersionMeta] != ProtocolVersion {
			t.Errorf("protocol version: header %q, meta %v", r.Header.Get("Mcp-Protocol-Version"), req.Params.Meta)
		}
		if r.Header.Get("Mcp-Method") != "tools/call" || r.Header.Get("Mcp-Name") != "query" {
			t.Errorf("headers: %v", r.Header)
		}
		if req.Method != "tools/call" || req.Params.Name != "query" || req.Params.Arguments["max_rows"] != float64(5) {
			t.Errorf("request: %+v", req)
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[],"structuredContent":{"columns":["id"],"rows":[[9007199254740993]],"row_count":1}}}`))
	})
	res, err := c.Query(context.Background(), "app", "SELECT 1", MaxRows(5))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := res.Rows[0][0].(json.Number); !ok || n.String() != "9007199254740993" {
		t.Errorf("large integer: %#v", res.Rows[0][0])
	}
}

func TestErrors(t *testing.T) {
	t.Run("code", func(t *testing.T) {
		c := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"no such table: x"}],"_meta":{"com.bendrucker.sqlite-mcp/error":{"code":"sql_error"}}}}`))
		})
		_, err := c.Query(context.Background(), "app", "SELECT * FROM x")
		if !HasCode(err, CodeSQLError) || !errors.Is(err, &Error{Code: CodeSQLError}) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("forbidden", func(t *testing.T) {
		c := fake(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "this peer is not allowed", http.StatusForbidden)
		})
		if _, err := c.ListDatabases(context.Background()); !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("not running", func(t *testing.T) {
		c := New(filepath.Join(t.TempDir(), "missing.sock"))
		if _, err := c.ListDatabases(context.Background()); !errors.Is(err, ErrNotRunning) {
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
