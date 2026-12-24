//go:build !darwin || !cgo

package xpc

import "errors"

// Listen is only supported on macOS, built with cgo.
func Listen(string, Check, func(error)) (*Listener, error) {
	return nil, errors.New("XPC is only supported on macOS, built with cgo")
}
