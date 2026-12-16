package main

import (
	"runtime"
	"strings"
	"testing"

	"github.com/bendrucker/sqlite-mcp/internal/config"
)

func TestPeerCheck(t *testing.T) {
	sameUser := []config.Caller{{Name: "default", Databases: []string{"*"}}}
	_, err := peerCheck(sameUser, false)
	if runtime.GOOS == "darwin" {
		if err == nil || !strings.Contains(err.Error(), "-allow-same-user") {
			t.Errorf("darwin without a requirement: %v", err)
		}
	} else if err != nil {
		t.Errorf("same-user default: %v", err)
	}
	if _, err := peerCheck(sameUser, true); err != nil {
		t.Errorf("-allow-same-user: %v", err)
	}
	bad := []config.Caller{{Name: "tailgate", Requirement: "identifier (", Databases: []string{"*"}}}
	if _, err := peerCheck(bad, true); err == nil || !strings.Contains(err.Error(), `caller "tailgate"`) {
		t.Errorf("unparseable or unsupported requirement: %v", err)
	}
}
