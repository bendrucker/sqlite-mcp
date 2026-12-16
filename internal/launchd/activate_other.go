//go:build !darwin || !cgo

package launchd

import "net"

// Listener returns ErrNotActivated: socket activation is launchd's, on macOS.
func Listener() (*net.UnixListener, error) {
	return nil, ErrNotActivated
}
