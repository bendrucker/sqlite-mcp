//go:build !unix

package peercheck

// PrepareDir is unsupported off Unix.
func PrepareDir(string) error { return errUnsupported }
