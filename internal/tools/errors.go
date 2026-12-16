package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/mattn/go-sqlite3"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bendrucker/sqlite-mcp/internal/catalog"
)

// ErrorMetaKey is the result _meta key that carries a tool error's code.
const ErrorMetaKey = "com.bendrucker.sqlite-mcp/error"

// Code is a stable, machine-readable tool error code. Codes are only ever
// added, never repurposed.
type Code string

const (
	// CodeUnknownDatabase: no database by that name is visible to the caller.
	CodeUnknownDatabase Code = "unknown_database"
	// CodeUnknownTable: describe named no table or view in the database.
	CodeUnknownTable Code = "unknown_table"
	// CodeDenied: the authorizer refused the statement.
	CodeDenied Code = "denied"
	// CodeSQL: SQLite rejected the statement for another reason.
	CodeSQL Code = "sql_error"
	// CodeTimeout: the call ran past the query timeout.
	CodeTimeout Code = "timeout"
	// CodeUnavailable: the database has never produced a snapshot.
	CodeUnavailable Code = "unavailable"
	// CodeInvalidArgument: an argument is missing or malformed.
	CodeInvalidArgument Code = "invalid_argument"
	// CodeInternal: anything else.
	CodeInternal Code = "internal"
)

// Error is a tool error with a code.
type Error struct {
	Code Code
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func coded(code Code, format string, args ...any) error {
	return &Error{Code: code, Err: fmt.Errorf(format, args...)}
}

// Classify returns the code for err.
func Classify(err error) Code {
	var e *Error
	var serr sqlite3.Error
	switch {
	case errors.As(err, &e):
		return e.Code
	case errors.Is(err, context.DeadlineExceeded):
		return CodeTimeout
	case errors.Is(err, catalog.ErrUnknownDatabase):
		return CodeUnknownDatabase
	case errors.Is(err, catalog.ErrNoSnapshot):
		return CodeUnavailable
	case errors.As(err, &serr) && serr.Code == sqlite3.ErrAuth:
		return CodeDenied
	case errors.As(err, &serr):
		return CodeSQL
	default:
		return CodeInternal
	}
}

func errorResult(err error) *mcp.CallToolResult {
	res := &mcp.CallToolResult{Meta: mcp.Meta{ErrorMetaKey: map[string]any{"code": string(Classify(err))}}}
	res.SetError(err)
	return res
}

// handler adapts a handler that returns only output and error into an MCP
// handler whose error results carry a code.
func handler[In, Out any](h func(context.Context, *mcp.CallToolRequest, In) (Out, error)) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := h(ctx, req, in)
		if err != nil {
			var zero Out
			return errorResult(err), zero, nil
		}
		return nil, out, nil
	}
}

// codeArgumentErrors tags tool errors that carry no code. Every handler error
// has one, so an uncoded error comes from the SDK rejecting the arguments
// before the handler ran.
func codeArgumentErrors(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if r, ok := res.(*mcp.CallToolResult); ok && err == nil && r.IsError {
			if _, ok := r.Meta[ErrorMetaKey]; !ok {
				if r.Meta == nil {
					r.Meta = mcp.Meta{}
				}
				r.Meta[ErrorMetaKey] = map[string]any{"code": string(CodeInvalidArgument)}
			}
		}
		return res, err
	}
}
