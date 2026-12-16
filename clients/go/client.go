// Package sqlitemcp calls a local sqlite-mcp server over its Unix socket.
//
// It speaks the sessionless MCP revision, one HTTP request per call, and has
// no dependencies. The server decides what a caller may read from the
// code-signing identity of the calling process, so a program using this
// package is checked as itself.
package sqlitemcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
)

// ProtocolVersion is the MCP revision the client speaks.
const ProtocolVersion = "2026-07-28"

const (
	clientName          = "sqlite-mcp-go"
	protocolVersionMeta = "io.modelcontextprotocol/protocolVersion"
	errorMeta           = "com.bendrucker.sqlite-mcp/error"
	maxResponse         = 64 << 20
)

// DefaultSocket is the socket path in the example configuration.
func DefaultSocket() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "sqlite-mcp", "sqlite-mcp.sock")
}

// Client calls one server. It is safe for concurrent use.
type Client struct {
	socket string
	http   *http.Client
	id     atomic.Int64
}

// New returns a client for the server listening at socket.
func New(socket string) *Client {
	var d net.Dialer
	return &Client{
		socket: socket,
		http: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, "unix", socket)
			},
		}},
	}
}

// Database is one entry from ListDatabases.
type Database struct {
	Name          string     `json:"name"`
	Path          string     `json:"path"`
	SizeBytes     int64      `json:"size_bytes,omitempty"`
	SnapshotTaken *time.Time `json:"snapshot_taken_at,omitempty"`
	SnapshotAge   float64    `json:"snapshot_age_seconds,omitempty"`
	// Error is why the last snapshot failed. Queries use the previous
	// snapshot, if there is one.
	Error string `json:"error,omitempty"`
	Views []View `json:"views,omitempty"`
	Notes string `json:"notes_summary,omitempty"`
}

// View is the status of a configured view.
type View struct {
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}

// ListDatabases lists the databases this caller can use.
func (c *Client) ListDatabases(ctx context.Context) ([]Database, error) {
	var out struct {
		Databases []Database `json:"databases"`
	}
	if err := c.call(ctx, "list_databases", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return out.Databases, nil
}

// Description is the result of Describe.
type Description struct {
	Database string   `json:"db"`
	Notes    string   `json:"notes,omitempty"`
	Objects  []Object `json:"objects,omitempty"`
	Table    *Table   `json:"table,omitempty"`
}

// Object is a table, view or index.
type Object struct {
	Type string `json:"type"`
	Name string `json:"name"`
	SQL  string `json:"sql,omitempty"`
	Rows *int64 `json:"rows,omitempty"`
}

// Table describes one table or view.
type Table struct {
	Object
	Columns []Column `json:"columns"`
}

// Column is one column of a table or view.
type Column struct {
	Name       string  `json:"name"`
	Type       string  `json:"type,omitempty"`
	NotNull    bool    `json:"not_null,omitempty"`
	Default    *string `json:"default,omitempty"`
	PrimaryKey int     `json:"primary_key,omitempty"`
}

// Describe returns a database's notes and schema, or with table set, that
// table's columns.
func (c *Client) Describe(ctx context.Context, db, table string) (*Description, error) {
	args := map[string]any{"db": db}
	if table != "" {
		args["table"] = table
	}
	var out Description
	if err := c.call(ctx, "describe", args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Result is the result of Query. Integers in Rows are json.Number, so large
// ones keep every digit; blobs are maps with blob_bytes and content_type.
type Result struct {
	Columns         []string `json:"columns"`
	Rows            [][]any  `json:"rows"`
	RowCount        int      `json:"row_count"`
	Truncated       bool     `json:"truncated,omitempty"`
	TruncatedReason string   `json:"truncated_reason,omitempty"`
	SnapshotAge     float64  `json:"snapshot_age_seconds"`
	SnapshotError   string   `json:"snapshot_error,omitempty"`
}

// QueryOption changes a query.
type QueryOption func(map[string]any)

// MaxRows lowers the row limit below the server's.
func MaxRows(n int) QueryOption {
	return func(args map[string]any) { args["max_rows"] = n }
}

// Query runs read-only SQL against a snapshot of db.
func (c *Client) Query(ctx context.Context, db, sql string, opts ...QueryOption) (*Result, error) {
	args := map[string]any{"db": db, "sql": sql}
	for _, o := range opts {
		o(args)
	}
	var out Result
	if err := c.call(ctx, "query", args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

type request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type response struct {
	Result *struct {
		IsError           bool                    `json:"isError"`
		Content           []struct{ Text string } `json:"content"`
		StructuredContent json.RawMessage         `json:"structuredContent"`
		Meta              map[string]struct {
			Code Code `json:"code"`
		} `json:"_meta"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Client) call(ctx context.Context, tool string, args map[string]any, out any) error {
	body, err := json.Marshal(request{
		JSONRPC: "2.0",
		ID:      c.id.Add(1),
		Method:  "tools/call",
		Params: map[string]any{
			"name":      tool,
			"arguments": args,
			// Sessionless requests carry what initialize used to.
			"_meta": map[string]any{
				"io.modelcontextprotocol/protocolVersion":    ProtocolVersion,
				"io.modelcontextprotocol/clientCapabilities": map[string]any{},
				"io.modelcontextprotocol/clientInfo":         map[string]any{"name": clientName, "version": "0"},
			},
		},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sqlite-mcp/mcp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	// The 2026-07-28 revision repeats the method and tool name in headers
	// so proxies can route without parsing the body.
	req.Header.Set("Mcp-Protocol-Version", ProtocolVersion)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", tool)

	res, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("%w at %s: %w", ErrNotRunning, c.socket, err)
		}
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return err
	}
	switch {
	case res.StatusCode == http.StatusForbidden:
		return ErrNotAuthorized
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("sqlite-mcp: HTTP %d: %s", res.StatusCode, bytes.TrimSpace(raw))
	}

	var rpc response
	if err := json.Unmarshal(raw, &rpc); err != nil {
		return fmt.Errorf("sqlite-mcp: decoding response: %w", err)
	}
	if rpc.Error != nil {
		return fmt.Errorf("sqlite-mcp: JSON-RPC error %d: %s", rpc.Error.Code, rpc.Error.Message)
	}
	if rpc.Result == nil {
		return errors.New("sqlite-mcp: response has no result")
	}
	if rpc.Result.IsError {
		e := &Error{Code: CodeInternal}
		if m, ok := rpc.Result.Meta[errorMeta]; ok && m.Code != "" {
			e.Code = m.Code
		}
		if len(rpc.Result.Content) > 0 {
			e.Message = rpc.Result.Content[0].Text
		}
		return e
	}
	dec := json.NewDecoder(bytes.NewReader(rpc.Result.StructuredContent))
	dec.UseNumber()
	return dec.Decode(out)
}
