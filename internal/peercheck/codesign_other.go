//go:build !darwin || !cgo

package peercheck

import (
	"errors"
	"net"
)

var errNoRequirements = errors.New("code requirements are only supported on macOS, built with cgo")

// Requirement is only supported on macOS, built with cgo.
type Requirement struct{}

// CodeRequirement is only supported on macOS, built with cgo.
func CodeRequirement(string) (*Requirement, error) { return nil, errNoRequirements }

func (*Requirement) CheckConn(*net.UnixConn) (Peer, error) { return Peer{}, errNoRequirements }
func (*Requirement) CheckMessage(Message) (Peer, error)    { return Peer{}, errNoRequirements }
