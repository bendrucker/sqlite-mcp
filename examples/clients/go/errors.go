package sqlitemcp

import "errors"

// ErrNotRunning means nothing is listening on the socket, or no launchd agent
// registered the Mach service.
var ErrNotRunning = errors.New("sqlite-mcp is not running")

// ErrNotAuthorized means the server checked this process and matched no
// caller. Add one for it to the server's config.
var ErrNotAuthorized = errors.New("sqlite-mcp: this process is not an allowed caller")

// ErrWrongServer means the process that answered over XPC doesn't satisfy the
// code requirement the client gave.
var ErrWrongServer = errors.New("sqlite-mcp: the server isn't signed as required")

// Code is a stable error code. New codes may be added; treat an unknown one
// like CodeInternal.
type Code string

const (
	CodeUnknownDatabase Code = "unknown_database"
	CodeUnknownTable    Code = "unknown_table"
	CodeDenied          Code = "denied"
	CodeSQLError        Code = "sql_error"
	CodeTimeout         Code = "timeout"
	CodeUnavailable     Code = "unavailable"
	CodeInvalidArgument Code = "invalid_argument"
	CodeInternal        Code = "internal"
)

// Error is a failed tool call.
type Error struct {
	Code    Code
	Message string
}

func (e *Error) Error() string { return "sqlite-mcp: " + string(e.Code) + ": " + e.Message }

// HasCode reports whether err is an *Error with code.
func HasCode(err error, code Code) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
