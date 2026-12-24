//go:build !unix

// Package rootowned checks that only root can change a file.
package rootowned

import "errors"

// Check is unsupported off Unix.
func Check(string) error {
	return errors.New("file ownership is not supported on this platform")
}
