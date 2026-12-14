//go:build !linux && !darwin

package peercheck

import "net"

func credentials(*net.UnixConn) (Peer, error) {
	return Peer{}, errUnsupported
}
