//go:build !darwin || !cgo

package peercheck

import "testing"

func TestCodeRequirementUnsupported(t *testing.T) {
	if _, err := CodeRequirement(`identifier "x"`); err == nil {
		t.Error("want an error off macOS")
	}
}
