//go:build !darwin || !cgo

package sqlitemcp

import (
	"context"
	"errors"
	"net"
)

// DialXPC is only supported on macOS, built with cgo.
func DialXPC(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("sqlite-mcp: XPC is only supported on macOS, built with cgo")
}
