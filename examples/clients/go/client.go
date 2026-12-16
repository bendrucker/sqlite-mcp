// Package sqlitemcp is an example client for a local sqlite-mcp server: the
// official Go MCP SDK on the server's Unix socket, with typed results and
// errors on top.
//
// The server decides what a caller may read from the code-signing identity of
// the calling process, so a program using this package is checked as itself.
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
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const errorMeta = "com.bendrucker.sqlite-mcp/error"

// DefaultSocket is the socket path in the example configuration.
func DefaultSocket() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "sqlite-mcp", "sqlite-mcp.sock")
}

// Client is a session with one server. It is safe for concurrent use.
type Client struct {
	session *mcp.ClientSession
}

// Connect opens a session with the server listening at socket.
func Connect(ctx context.Context, socket string) (*Client, error) {
	var d net.Dialer
	transport := &mcp.StreamableClientTransport{
		// The host is ignored; every request goes to the socket.
		Endpoint: "http://sqlite-mcp/mcp",
		HTTPClient: &http.Client{Transport: rejectForbidden{&http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, "unix", socket)
			},
		}}},
		// The server sends nothing unprompted.
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "sqlite-mcp-go-example", Version: "0"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, connectError(socket, err)
	}
	return &Client{session: session}, nil
}

func connectError(socket string, err error) error {
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("%w at %s: %w", ErrNotRunning, socket, err)
	}
	return err
}

// rejectForbidden turns the 403 the server sends a peer it won't serve into
// ErrNotAuthorized. The SDK reports other statuses only as text.
type rejectForbidden struct{ http.RoundTripper }

func (t rejectForbidden) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		return resp, err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	resp.Body.Close()
	return nil, fmt.Errorf("%w: %s", ErrNotAuthorized, bytes.TrimSpace(body))
}

// Close ends the session.
func (c *Client) Close() error { return c.session.Close() }

// Database is one entry from ListDatabases.
type Database struct {
	Name        string  `json:"name"`
	Path        string  `json:"path"`
	SizeBytes   int64   `json:"size_bytes,omitempty"`
	SnapshotAge float64 `json:"snapshot_age_seconds,omitempty"`
	// Error is why the last snapshot failed. Queries use the previous
	// snapshot, if there is one.
	Error string `json:"error,omitempty"`
	Notes string `json:"notes_summary,omitempty"`
}

// ListDatabases lists the databases this caller can use.
func (c *Client) ListDatabases(ctx context.Context) ([]Database, error) {
	var out struct {
		Databases []Database `json:"databases"`
	}
	return out.Databases, c.call(ctx, "list_databases", map[string]any{}, &out)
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
	Name       string `json:"name"`
	Type       string `json:"type,omitempty"`
	NotNull    bool   `json:"not_null,omitempty"`
	PrimaryKey int    `json:"primary_key,omitempty"`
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

func (c *Client) call(ctx context.Context, tool string, args map[string]any, out any) error {
	res, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err
	}
	if res.IsError {
		return toolError(res)
	}
	// The SDK decodes structured content into float64s; the text content
	// carries the same JSON, which decodes without losing digits.
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return err
	}
	if len(res.Content) > 0 {
		if t, ok := res.Content[0].(*mcp.TextContent); ok && json.Valid([]byte(t.Text)) {
			raw = []byte(t.Text)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(out)
}

func toolError(res *mcp.CallToolResult) error {
	e := &Error{Code: CodeInternal}
	if m, ok := res.Meta[errorMeta].(map[string]any); ok {
		if code, ok := m["code"].(string); ok && code != "" {
			e.Code = Code(code)
		}
	}
	if len(res.Content) > 0 {
		if t, ok := res.Content[0].(*mcp.TextContent); ok {
			e.Message = t.Text
		}
	}
	return e
}
