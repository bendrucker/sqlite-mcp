package main

import (
	"runtime"
	"strings"
	"testing"
)

func TestPeerCheck(t *testing.T) {
	if _, err := peerCheck(`identifier "x"`, true); err == nil || !strings.Contains(err.Error(), "cannot be used together") {
		t.Errorf("both set: %v", err)
	}
	if _, err := peerCheck("identifier (", false); err == nil {
		t.Error("unparseable or unsupported requirement: want an error")
	}
	_, err := peerCheck("", false)
	if runtime.GOOS == "darwin" {
		if err == nil || !strings.Contains(err.Error(), "peer_requirement") {
			t.Errorf("darwin without a requirement: %v", err)
		}
	} else if err != nil {
		t.Errorf("same-user default: %v", err)
	}
	if _, err := peerCheck("", true); err != nil {
		t.Errorf("-allow-same-user: %v", err)
	}
}
