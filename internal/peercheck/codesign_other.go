//go:build !darwin || !cgo

package peercheck

import "errors"

// CodeRequirement is only supported on macOS, built with cgo.
func CodeRequirement(string) (Check, error) {
	return nil, errors.New("code requirements are only supported on macOS, built with cgo")
}
